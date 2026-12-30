package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
)

// This is the same versioned key the Windows Filestash plugin derives
// from the authorized, open original. Never use a name as a cache key.
func mediaType(p string, n int64) string {
	if n <= 0 {
		return ""
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".mov":
		return "video/quicktime"
	case ".mp4":
		return "video/mp4"
	case ".m4v":
		return "video/x-m4v"
	}
	if n > 64<<20 {
		return ""
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".jpg", ".jpeg", ".jfif":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".heic", ".heif":
		return "image/heic"
	case ".tif", ".tiff":
		return "image/tiff"
	case ".webp":
		return "image/webp"
	}
	return ""
}

func thumbName(mime, version string) string {
	return fmt.Sprintf("%x.thumb", sha256.Sum256([]byte("jpeg-400-v1|"+mime+"|"+version)))
}

var errSpelling = errors.New("path spelling changed")

// Only inspect attributes. A burst of writes must settle before new work
// is handed to either decoder. No write handles or marker files in the library.
func (c *catalog) describe(p string, info fs.FileInfo, checkName bool) (file, error) {
	v := file{Path: p, Kind: kind(p), Size: info.Size(), Created: created(info), Modified: info.ModTime().UnixMilli()}
	mime := mediaType(p, v.Size)
	local, err := filepath.Localize(p)
	if err != nil {
		return v, err
	}
	f, err := c.root.Open(local)
	if err != nil {
		return v, err
	}
	defer f.Close()
	if checkName {
		ok, err := exactName(f, local)
		if err != nil {
			return v, err
		}
		if !ok {
			return v, errSpelling
		}
	}
	actual, err := f.Stat()
	if err != nil {
		return v, err
	}
	if !actual.Mode().IsRegular() || isLink(actual) || actual.Size() != v.Size ||
		actual.ModTime().UnixMilli() != v.Modified || created(actual) != v.Created {
		return v, errChanged
	}
	if err = writerClosed(f); err != nil {
		return v, err
	}
	// A unique file may never need a content hash. Its identity is still
	// required to authorize future reads of this exact indexed version.
	v.stamp, err = stamp(f, actual)
	if _, linked := err.(linkedFile); err != nil && !linked {
		return v, err
	}
	if mime != "" {
		version, err := mediaVersion(f, actual)
		if err != nil {
			return v, err
		}
		v.thumb = thumbName(mime, version)
	}
	return v, nil
}

func validRelative(p string) bool {
	if p == "." || !fs.ValidPath(p) || strings.ContainsAny(p, ":\\\x00") {
		return false
	}
	_, err := filepath.Localize(p)
	return err == nil
}
