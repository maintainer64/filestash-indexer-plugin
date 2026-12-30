//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"syscall"
)

func isLink(i os.FileInfo) bool { return i.Mode()&os.ModeSymlink != 0 }
func stamp(_ *os.File, i os.FileInfo) (string, error) {
	st := i.Sys().(*syscall.Stat_t)
	if st.Nlink != 1 {
		return "", linkedFile(fmt.Sprintf("%x:%x", st.Dev, st.Ino))
	}
	return fmt.Sprintf("%x:%x:%x", st.Dev, st.Ino, change(st)), nil
}

func writerClosed(_ *os.File) error { return nil }
func mediaVersion(_ *os.File, i os.FileInfo) (string, error) {
	st := i.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d:%d", st.Dev, st.Ino, i.Size(), i.ModTime().UnixNano()), nil
}

func exactName(_ *os.File, _ string) (bool, error) { return true, nil }
