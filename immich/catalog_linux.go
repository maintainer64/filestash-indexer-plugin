package main

import "golang.org/x/sys/unix"

func catalogCreated(st *unix.Stat_t) int64 { return st.Mtim.Nano() / 1e6 }
