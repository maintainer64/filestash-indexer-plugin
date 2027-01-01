//go:build darwin || linux

package main

import (
	"os"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func uploadAvailable(dir *os.File) (uint64, error) {
	defer runtime.KeepAlive(dir)
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(dir.Fd()), &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

func publishUpload(src, dir *os.File, leaf string, created, modified time.Time) error {
	defer runtime.KeepAlive(dir)
	if !catalogPath(leaf) || strings.Contains(leaf, "/") {
		src.Close()
		return os.ErrInvalid
	}
	err := src.Sync()
	if closeErr := src.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return moveUpload(src.Name(), int(dir.Fd()), leaf, created, modified)
}
