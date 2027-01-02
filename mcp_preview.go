package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"image/jpeg"
	"io"
	"os"
	"regexp"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type previewInput struct {
	Path string `json:"path" jsonschema:"Exact relative file path returned by search_files."`
}

var previewKey = regexp.MustCompile(`^[a-f0-9]{64}\.thumb$`)
var noPreview = errors.New("thumbnail unavailable in the permitted snapshot")

func (r mcpReader) preview(ctx context.Context, _ *mcp.CallToolRequest, in previewInput) (*mcp.CallToolResult, any, error) {
	base, err := grantedPrefix(ctx)
	if err != nil || !validRelative(in.Path) || r.cache == nil || !ctx.Value(grantContextKey{}).(mcpGrant).Previews {
		return nil, nil, noPreview
	}
	var key string
	// Only use the server-selected cache key. Suppress known dirty paths and
	// pending directory moves. The index is a snapshot, not a live ACL check.
	err = r.catalog.db.QueryRowContext(ctx, `SELECT thumb FROM files
 WHERE path=? AND thumb<>'' AND NOT EXISTS(
 SELECT 1 FROM dirty WHERE dirty.path=files.path OR (tree=1 AND instr(files.path,dirty.path||'/')=1))`, base+in.Path).Scan(&key)
	if err != nil || !previewKey.MatchString(key) {
		return nil, nil, noPreview
	}
	data, err := readSmartThumb(r.cache, key)
	if err != nil {
		return nil, nil, noPreview
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: data, MIMEType: "image/jpeg"}}}, nil, nil
}
func readSmartThumb(cache *os.Root, key string) ([]byte, error) {
	if cache == nil || !previewKey.MatchString(key) {
		return nil, noPreview
	}
	st, err := cache.Lstat(key)
	const maxSize = (1 << 20) + sha256.Size
	if err != nil || !st.Mode().IsRegular() || isLink(st) || st.Size() > maxSize {
		return nil, noPreview
	}
	f, err := cache.Open(key)
	if err != nil {
		return nil, noPreview
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(raw) <= sha256.Size || len(raw) > maxSize {
		return nil, noPreview
	}
	// Filestash thumbnails-v1 stores SHA256(key || JPEG) followed by the JPEG.
	data := raw[sha256.Size:]
	h := sha256.New()
	h.Write([]byte(key))
	h.Write(data)
	if !bytes.Equal(raw[:sha256.Size], h.Sum(nil)) {
		return nil, noPreview
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > 400 || cfg.Height > 400 {
		return nil, noPreview
	}
	return data, nil
}
