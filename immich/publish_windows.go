package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

func uploadAvailable(dir *os.File) (uint64, error) {
	defer runtime.KeepAlive(dir)
	path, err := windows.UTF16PtrFromString(dir.Name())
	if err != nil {
		return 0, err
	}
	var available uint64
	err = windows.GetDiskFreeSpaceEx(path, &available, nil, nil)
	return available, err
}

// The caller pins the staging and destination directories (including parents)
// without delete sharing. Only the service and administrators can change the
// staging directory. On NTFS the staged file keeps its ACL after the move.
func publishUpload(src, dir *os.File, leaf string, created, modified time.Time) error {
	defer runtime.KeepAlive(dir)
	if !catalogPath(leaf) || strings.Contains(leaf, "/") || !catalogExact(windows.Handle(dir.Fd()), dir.Name()) {
		src.Close()
		return os.ErrInvalid
	}
	err := src.Sync()
	if err == nil {
		c, m := windows.NsecToFiletime(created.UnixNano()), windows.NsecToFiletime(modified.UnixNano())
		err = windows.SetFileTime(windows.Handle(src.Fd()), &c, nil, &m)
	}
	if closeErr := src.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	from, err := windows.UTF16PtrFromString(src.Name())
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(dir.Name(), leaf))
	if err != nil {
		return err
	}
	// No REPLACE_EXISTING or COPY_ALLOWED. Only a same-volume rename may
	// succeed, and a concurrent winner leaves this source available for cleanup.
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}
