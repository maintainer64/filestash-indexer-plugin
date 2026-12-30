package main

import (
	"os"
	"syscall"
)

func created(i os.FileInfo) int64     { return i.Sys().(*syscall.Stat_t).Birthtimespec.Nano() / 1e6 }
func change(st *syscall.Stat_t) int64 { return st.Ctimespec.Nano() }
