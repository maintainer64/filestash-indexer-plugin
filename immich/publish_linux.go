package main

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func moveUpload(src string, dir int, leaf string, _, modified time.Time) error {
	// Linux has no portable setter for birth time. catalogCreated uses mtime.
	if err := os.Chtimes(src, modified, modified); err != nil {
		return err
	}
	return unix.Renameat2(unix.AT_FDCWD, src, dir, leaf, unix.RENAME_NOREPLACE)
}
