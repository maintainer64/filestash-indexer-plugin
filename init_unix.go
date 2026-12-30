//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"syscall"
)

func createPrivateState(parent *os.Root, name string) (*os.Root, error) {
	if err := parent.Mkdir(name, 0700); err != nil {
		return nil, err
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if err = checkPrivateDir(dir); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func checkPrivateDir(dir *os.Root) error {
	info, err := dir.Stat(".")
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("directory must be private to its owner (0700)")
	}
	return nil
}
