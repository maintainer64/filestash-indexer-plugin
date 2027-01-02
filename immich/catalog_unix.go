//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

func catalogLink(st os.FileInfo) bool { return st.Mode()&os.ModeSymlink != 0 }

func catalogDir(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
}

// Portable test/development reader. Open one name at a time to refuse
// symlinks even within the root. O_NONBLOCK prevents FIFO replacements
// from hanging the reader.
func catalogOpen(root *os.File, rel string) (*os.File, error) {
	if !catalogPath(rel) {
		return nil, os.ErrInvalid
	}
	defer runtime.KeepAlive(root)
	dir := int(root.Fd())
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		leaf := i == len(parts)-1
		flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
		if !leaf {
			flags |= unix.O_DIRECTORY
		}
		fd, err := unix.Openat(dir, part, flags, 0)
		if err != nil {
			return nil, err
		}
		if !leaf {
			defer unix.Close(fd)
			dir = fd
			continue
		}
		var st unix.Stat_t
		if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
			unix.Close(fd)
			return nil, os.ErrInvalid
		}
		return os.NewFile(uintptr(fd), rel), nil
	}
	return nil, os.ErrInvalid
}

func catalogVersion(f *os.File) (string, int64, error) {
	defer runtime.KeepAlive(f)
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return "", 0, err
	}
	if st.Nlink != 1 || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return "", 0, os.ErrInvalid
	}
	return fmt.Sprintf("%x:%x:%x", st.Dev, st.Ino, st.Ctim.Nano()), catalogCreated(&st), nil
}

func openRankingKey(path string) (*os.File, string, error) {
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, "", err
	}
	parent, err := catalogDir(dir)
	if err != nil {
		return nil, "", err
	}
	defer parent.Close()
	f, err := catalogOpen(parent, filepath.Base(path))
	return f, filepath.Join(dir, filepath.Base(path)), err
}
