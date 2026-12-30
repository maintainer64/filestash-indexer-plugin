package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Read only the changed object. A directory write notification (e.g. adding
// one child) must not turn into a recursive walk of an existing album.
type inspection struct {
	files   map[string]file
	blocked []notification
	skip    bool
}

func (c *catalog) inspect(ctx context.Context, j dirtyPath) (inspection, error) {
	var out inspection
	// Check ancestors before resolving any descendants. If an old directory
	// becomes a junction or a regular file, its old children must disappear.
	for offset := 0; ; {
		end := strings.IndexByte(j.path[offset:], '/')
		if end < 0 {
			break
		}
		offset += end + 1
		parent, err := c.root.Lstat(filepath.FromSlash(j.path[:offset-1]))
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		if isLink(parent) || !parent.IsDir() {
			return out, nil
		}
	}
	local := filepath.FromSlash(j.path)
	st, err := c.root.Lstat(local)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if isLink(st) {
		return out, nil
	}
	if !st.IsDir() {
		if !st.Mode().IsRegular() || !c.includesFile(j.path) {
			return out, nil
		}
		v, err := c.describe(j.path, st, true)
		if errors.Is(err, errSpelling) {
			return out, nil
		}
		if err == nil {
			out.files = map[string]file{j.path: v}
		}
		return out, err
	}
	if !j.tree {
		out.skip = true
		return out, nil
	}
	dir, err := c.root.Open(local)
	if err != nil {
		return out, err
	}
	ok, err := exactName(dir, local)
	dir.Close()
	if err != nil || !ok {
		return out, err
	}
	out.files = make(map[string]file)
	err = fs.WalkDir(c.root.FS(), j.path, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if isLink(info) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		// The directory listing already supplied the exact spelling.
		v, e := c.describe(p, info, false)
		if e != nil {
			// A writer inside a newly imported directory must not block
			// its siblings or trigger another full walk of the directory.
			out.blocked = append(out.blocked, notification{p, false})
		} else {
			out.files[p] = v
		}
		return nil
	})
	return out, err
}

// Only rows belonging to a changed path or one of the old/new size buckets
// are loaded. Nothing in the rest of the tree is opened, hashed or rewritten.
func (c *catalog) apply(ctx context.Context, jobs []dirtyPath) (err error) {
	ctx, options, finish := c.beginPass(ctx, false)
	defer finish(&err)
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(jobs) == 0 {
		return nil
	}
	old, next := map[string]file{}, map[string]file{}
	var done []dirtyPath
	var subtrees []string
	// Cover child notifications once when importing a complete directory.
	slices.SortFunc(jobs, func(a, b dirtyPath) int { return strings.Compare(a.path, b.path) })
	for _, j := range jobs {
		if !validRelative(j.path) {
			return badQuery
		}
		if !options.includesFile(j.path) && !slices.Contains(options.Folders, j.path) {
			done = append(done, j)
			continue
		}
		covered := false
		for _, prefix := range subtrees {
			if strings.HasPrefix(j.path, prefix) {
				covered = true
				break
			}
		}
		if covered {
			done = append(done, j)
			continue
		}
		current, err := c.inspect(ctx, j)
		if err != nil {
			if e := c.postpone(ctx, j); e != nil {
				return e
			}
			c.observed.deferred.Add(1)
			continue
		}
		done = append(done, j)
		if current.skip {
			continue
		}
		if err = c.loadFiles(ctx, old, "WHERE path=? OR (path>=? AND path<?)", j.path, j.path+"/", j.path+"0"); err != nil {
			return err
		}
		maps.Copy(next, current.files)
		if len(current.blocked) > 0 {
			if err := c.enqueue(ctx, current.blocked, time.Now()); err != nil {
				return err
			}
			c.observed.deferred.Add(uint64(len(current.blocked)))
			for _, blocked := range current.blocked {
				if prev, ok := old[blocked.path]; ok {
					next[blocked.path] = prev
				}
			}
		}
		if j.tree {
			subtrees = append(subtrees, j.path+"/")
		}
	}
	if len(done) == 0 {
		return nil
	}
	if len(old) == 0 && len(next) == 0 {
		return c.publish(ctx, nil, nil, stats{}, done...)
	}
	sizes := map[int64]bool{}
	for _, data := range []map[string]file{old, next} {
		for _, v := range data {
			if v.Size > 0 {
				sizes[v.Size] = true
			}
		}
	}
	neighbours := map[string]file{}
	for size := range sizes {
		if err := c.loadFiles(ctx, neighbours, "WHERE size=?", size); err != nil {
			return err
		}
	}
	for p, v := range neighbours {
		if _, touched := old[p]; !touched {
			next[p] = v
		}
		old[p] = v
	}
	var raw string
	var s stats
	if err := c.db.QueryRowContext(ctx, "SELECT report FROM library WHERE id=1").Scan(&raw); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return err
	}
	if s.Kinds == nil && s.Files == 0 {
		s.Kinds = make(map[string]totals)
	}
	if s.Completed == 0 || s.Kinds == nil {
		return errors.New("initial reconciliation incomplete")
	}
	s.Started = time.Now().UnixMilli()
	s.Indexed = max(s.Started, s.Indexed+1)
	s.Hashed, s.Reused = 0, 0
	subtract(&s, old)
	paths := slices.Sorted(maps.Keys(next))
	files := make([]file, 0, len(paths))
	buckets := map[int64][]int{}
	for _, p := range paths {
		v := next[p]
		v.duplicate = false
		s.Files++
		t := s.Kinds[v.Kind]
		t.Files++
		t.Bytes += v.Size
		s.Kinds[v.Kind] = t
		if v.Size > 0 {
			buckets[v.Size] = append(buckets[v.Size], len(files))
		}
		files = append(files, v)
	}
	known := byStamp(old)
	buf := make([]byte, 256*1024)
	for _, ids := range buckets {
		if len(ids) < 2 {
			continue
		}
		s.Candidates += len(ids)
		if err := c.verifySize(ctx, files, ids, known, buf, &s); err != nil {
			return err
		}
	}
	s.Completed = max(s.Indexed, time.Now().UnixMilli())
	return c.publish(ctx, files, old, s, done...)
}

func subtract(s *stats, old map[string]file) {
	sizes := map[int64]int{}
	groups := map[string]int{}
	for _, v := range old {
		s.Files--
		k := s.Kinds[v.Kind]
		k.Files--
		k.Bytes -= v.Size
		s.Kinds[v.Kind] = k
		if v.Size > 0 {
			sizes[v.Size]++
		}
		if v.duplicate {
			if groups[v.digest] == 0 {
				s.Groups--
			} else {
				s.ExtraBytes -= v.Size
			}
			groups[v.digest]++
		}
	}
	for _, v := range old {
		if sizes[v.Size] > 1 {
			s.Candidates--
			s.Checked--
			if v.digest == "" && s.Skipped > 0 {
				s.Skipped--
			}
		}
	}
}
