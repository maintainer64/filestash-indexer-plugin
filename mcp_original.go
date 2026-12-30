package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxReadChunk = 64 << 10

type readFileInput struct {
	Path    string `json:"path" jsonschema:"Exact relative file path from search_files."`
	Offset  int64  `json:"offset,omitempty" jsonschema:"Byte offset, default 0."`
	Size    *int   `json:"size,omitempty" jsonschema:"Requested bytes, 1 to 65536. Default 16384."`
	Version string `json:"version,omitempty" jsonschema:"Pass the initial response version to reject changes between chunks."`
}

type readFileResult struct {
	Offset  int64  `json:"offset"`
	Size    int    `json:"size"`
	Total   int64  `json:"total_bytes"`
	Next    int64  `json:"next_offset"`
	EOF     bool   `json:"eof"`
	Version string `json:"version"`
	Data    string `json:"data_base64"`
}

var originalUnavailable = errors.New("original unavailable or changed in the permitted snapshot")

func (r mcpReader) readFile(ctx context.Context, _ *mcp.CallToolRequest, in readFileInput) (*mcp.CallToolResult, readFileResult, error) {
	var out readFileResult
	base, err := grantedPrefix(ctx)
	if err != nil || !ctx.Value(grantContextKey{}).(mcpGrant).Originals || !validRelative(in.Path) {
		return nil, out, originalUnavailable
	}
	n := 16 << 10
	if in.Size != nil {
		n = *in.Size
	}
	if n < 1 || n > maxReadChunk || in.Offset < 0 {
		return nil, out, badQuery
	}
	v, ok := r.catalog.indexedOriginal(ctx, base+in.Path)
	if !ok || in.Offset > v.Size {
		return nil, out, originalUnavailable
	}
	// Expose no device or inode numbers. A version is a consistency guard,
	// never a capability: each request still needs an active scoped grant.
	sum := sha256.Sum256([]byte(v.stamp))
	version := base64.RawURLEncoding.EncodeToString(sum[:])
	if in.Version != "" && in.Version != version {
		return nil, out, originalUnavailable
	}
	data, err := r.catalog.readChunk(ctx, v, in.Offset, min(int64(n), v.Size-in.Offset))
	if err != nil {
		return nil, out, originalUnavailable
	}
	after, ok := r.catalog.indexedOriginal(ctx, v.Path)
	if _, err = grantedPrefix(ctx); err != nil || !ok || after != v {
		return nil, out, originalUnavailable
	}
	next := in.Offset + int64(len(data))
	return nil, readFileResult{Offset: in.Offset, Size: len(data), Total: v.Size, Next: next,
		EOF: next == v.Size, Version: version, Data: base64.StdEncoding.EncodeToString(data)}, nil
}

// Both the global folder selection and the client's subtree must permit this
// exact spelling. Skip legacy rows until they have an identity from indexing.
func (c *catalog) indexedOriginal(ctx context.Context, p string) (file, bool) {
	v := file{Path: p}
	if !c.includesFile(p) {
		return v, false
	}
	err := c.db.QueryRowContext(ctx, `SELECT size,created,modified,stamp FROM files
 WHERE path=? AND stamp<>'' AND NOT EXISTS(
 SELECT 1 FROM dirty WHERE dirty.path=files.path OR (tree=1 AND instr(files.path,dirty.path||'/')=1))`, p).
		Scan(&v.Size, &v.Created, &v.Modified, &v.stamp)
	return v, err == nil && ctx.Err() == nil && c.includesFile(p)
}

// Refuse symlinked parents, reparse points and hard links. Match the handle
// against the indexed version before reading and again before releasing bytes.
func (c *catalog) readChunk(ctx context.Context, v file, offset, n int64) ([]byte, error) {
	local, err := filepath.Localize(v.Path)
	if err != nil {
		return nil, err
	}
	parent := path.Dir(v.Path)
	verifyPath := func() (os.FileInfo, error) {
		ok, err := c.folderAvailable(parent)
		if err != nil || !ok || ctx.Err() != nil {
			return nil, originalUnavailable
		}
		st, err := c.root.Lstat(local)
		if err != nil || !st.Mode().IsRegular() || isLink(st) {
			return nil, originalUnavailable
		}
		return st, nil
	}
	before, err := verifyPath()
	if err != nil {
		return nil, err
	}
	flags := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flags |= syscall.O_NONBLOCK // A replacement FIFO must not stall a request.
	}
	f, err := c.root.OpenFile(local, flags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	matches := func(st os.FileInfo) bool {
		actual, err := f.Stat()
		if err != nil || isLink(actual) || !os.SameFile(st, actual) {
			return false
		}
		ok, err := exactName(f, local)
		return err == nil && ok && writerClosed(f) == nil && stable(f, &v, v.stamp)
	}
	if !matches(before) || ctx.Err() != nil {
		return nil, originalUnavailable
	}
	data := make([]byte, n)
	if n > 0 {
		if _, err = f.ReadAt(data, offset); err != nil {
			return nil, err
		}
	}
	after, err := verifyPath()
	if err != nil || !matches(after) {
		return nil, originalUnavailable
	}
	return data, nil
}
