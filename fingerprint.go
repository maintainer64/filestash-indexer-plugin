package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/zeebo/blake3"
)

var errChanged = errors.New("file changed, linked or unavailable")

// Stable portion of a stamp, excluding the change time. Adding a hard link
// only notifies the new path, but invalidates the cached source as well.
type linkedFile string

func (linkedFile) Error() string { return "multiple hard links" }

func measure(f *os.File, v *file) (string, error) {
	i, e := f.Stat()
	if e != nil {
		return "", e
	}
	if !i.Mode().IsRegular() || i.Size() != v.Size || i.ModTime().UnixMilli() != v.Modified || created(i) != v.Created {
		return "", errChanged
	}
	return stamp(f, i)
}

func (c *catalog) open(v *file) (*os.File, string, error) {
	name, err := filepath.Localize(v.Path)
	if err != nil {
		return nil, "", err
	}
	f, e := c.root.Open(name)
	if e != nil {
		return nil, "", e
	}
	if c.observed.watching.Load() {
		if e = writerClosed(f); e != nil {
			f.Close()
			return nil, "", e
		}
	}
	st, e := measure(f, v)
	if e != nil {
		f.Close()
		return nil, "", e
	}
	return f, st, nil
}

func stable(f *os.File, v *file, st string) bool {
	now, e := measure(f, v)
	return e == nil && now == st
}

func (c *catalog) fingerprint(ctx context.Context, v *file, known map[string]file, buf []byte) (bool, error) {
	f, st, e := c.open(v)
	if e != nil {
		return false, e
	}
	defer f.Close()
	old := known[st]
	if old.stamp == st && old.Size == v.Size && old.Modified == v.Modified && old.digest != "" {
		v.stamp = st
		v.digest = old.digest
		return true, nil
	}
	h := blake3.New()
	var written int64
	for {
		if e := ctx.Err(); e != nil {
			return false, e
		}
		n, err := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
			written += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, err
		}
		if written > v.Size {
			return false, errChanged
		}
	}
	if written != v.Size || !stable(f, v, st) {
		return false, errChanged
	}
	v.stamp = st
	v.digest = hex.EncodeToString(h.Sum(nil))
	return false, nil
}

func (c *catalog) equal(ctx context.Context, a, b *file, buf []byte) bool {
	if a.Size != b.Size || a.stamp == b.stamp {
		return false
	}
	left, x, e := c.open(a)
	if e != nil {
		return false
	}
	defer left.Close()
	right, y, e := c.open(b)
	if e != nil {
		return false
	}
	defer right.Close()
	if x != a.stamp || y != b.stamp {
		return false
	}
	m := len(buf) / 2
	for remaining := a.Size; remaining > 0; {
		if ctx.Err() != nil {
			return false
		}
		n := int(min(int64(m), remaining))
		if _, e := io.ReadFull(left, buf[:n]); e != nil {
			return false
		}
		if _, e := io.ReadFull(right, buf[m:m+n]); e != nil {
			return false
		}
		if !bytes.Equal(buf[:n], buf[m:m+n]) {
			return false
		}
		remaining -= int64(n)
	}
	return stable(left, a, x) && stable(right, b, y)
}
