package main

import (
	"context"
	"encoding/binary"
	"errors"
	"log"
	"strings"
	"time"
	"unicode/utf16"
)

// FILE_NOTIFY_INFORMATION contains byte lengths, not NUL-terminated strings.
// Never guess a path if a native buffer was truncated or overflowed.
var lostEvents = errors.New("directory notification gap")

func parseEvents(b []byte) ([]notification, error) {
	var events []notification
	for {
		if len(b) < 12 {
			return nil, lostEvents
		}
		next := int(binary.LittleEndian.Uint32(b))
		action := binary.LittleEndian.Uint32(b[4:])
		n := int(binary.LittleEndian.Uint32(b[8:]))
		if action < 1 || action > 5 || n <= 0 || n%2 != 0 || n > len(b)-12 {
			return nil, lostEvents
		}
		u := make([]uint16, n/2)
		for i := range u {
			u[i] = binary.LittleEndian.Uint16(b[12+i*2:])
		}
		p := strings.ReplaceAll(string(utf16.Decode(u)), "\\", "/")
		if !validRelative(p) || strings.ContainsRune(p, '\uFFFD') {
			return nil, lostEvents
		}
		events = append(events, notification{path: p, tree: action != 3})
		if next == 0 {
			return events, nil
		}
		if next < 12+n || next%4 != 0 || next > len(b) {
			return nil, lostEvents
		}
		b = b[next:]
	}
}

func (c *catalog) reconcile(ctx context.Context) error {
	c.observed.running.Store(true)
	defer c.observed.running.Store(false)
	// Notifications arriving during the walk must survive the commit.
	var cutoff int64
	if err := c.db.QueryRowContext(ctx, "SELECT coalesce(max(id),0) FROM dirty").Scan(&cutoff); err != nil {
		return err
	}
	report, err := c.scan(ctx)
	if err != nil {
		return err
	}
	if cutoff > 0 {
		if _, err = c.db.ExecContext(ctx, "DELETE FROM dirty WHERE id<=?", cutoff); err != nil {
			return err
		}
	}
	wake(c.live)
	c.observed.reconciled.Store(time.Now().Unix())
	log.Printf("files=%d groups=%d skipped=%d", report.Files, report.Groups, report.Skipped)
	return nil
}

func (c *catalog) events(ctx context.Context) error {
	// ReadDirectoryChangesW has no offline cursor. Subscribe first, then
	// recover the startup gap once. No recurring walks while subscribed.
	full := true
	for ctx.Err() == nil {
		if full {
			if err := c.reconcile(ctx); errors.Is(err, errFoldersChanged) {
				continue
			} else if err != nil {
				return err
			}
			full = false
		}
		wait, err := c.nextDue(ctx)
		if err != nil {
			return err
		}
		var timer <-chan time.Time
		if wait > 0 {
			timer = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.settings.resync:
			full = true
			continue
		case <-c.work:
		case <-timer:
		}
		jobs, err := c.due(ctx, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		if len(jobs) == 0 {
			continue
		}
		c.observed.running.Store(true)
		err = c.apply(ctx, jobs)
		if err == nil {
			wake(c.live)
		}
		c.observed.running.Store(false)
		if errors.Is(err, errFoldersChanged) {
			full = true
			continue
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Coalesce write bursts before touching SQLite. There is no polling timer
// until Windows actually delivers work. Startup reconciliation covers a crash
// between receiving a notification and committing its batch.
func (c *catalog) collect(ctx context.Context, batches <-chan []notification) error {
	for {
		var changes []notification
		select {
		case <-ctx.Done():
			return ctx.Err()
		case changes = <-batches:
		}
		timer := time.NewTimer(350 * time.Millisecond)
	gather:
		for len(changes) < 1024 {
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case more := <-batches:
				changes = append(changes, more...)
			case <-timer.C:
				break gather
			}
		}
		timer.Stop()
		if err := c.enqueue(ctx, changes, time.Now()); err != nil {
			return err
		}
	}
}

func (c *catalog) watchOnce(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	ready := make(chan struct{})
	batches := make(chan []notification, 32)
	done := make(chan error, 2)
	go func() {
		done <- watchDirectory(ctx, c.root, ready, func(batch []notification) error {
			select {
			case batches <- batch:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		cancel()
	}()
	go func() { done <- c.collect(ctx, batches); cancel() }()
	var err error
	select {
	case <-ready:
		c.observed.watching.Store(true)
		err = c.events(ctx)
		c.observed.watching.Store(false)
	case <-ctx.Done():
	}
	cancel()
	for range 2 {
		if e := <-done; e != nil && !errors.Is(e, context.Canceled) {
			err = e
		}
	}
	return err
}

func (c *catalog) monitor(ctx context.Context, watch bool) {
	c.settings.watch.Store(watch)
	backoff := 10 * time.Second
	for ctx.Err() == nil {
		var err error
		var retry <-chan time.Time
		if watch {
			before := c.observed.reconciled.Load()
			err = c.watchOnce(ctx)
			if c.observed.reconciled.Load() != before {
				backoff = 10 * time.Second
			}
		} else {
			err = c.reconcile(ctx)
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errFoldersChanged) {
			continue
		}
		if err != nil {
			c.observed.errors.Add(1)
			log.Print("catalog update failed, retaining last committed snapshot")
			if watch {
				retry = time.After(backoff)
				backoff = min(10*time.Minute, backoff*2)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-retry:
		case <-c.settings.resync:
		}
	}
}
