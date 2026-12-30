//go:build !windows

package main

import (
	"context"
	"os"
)

const nativeWatch = false

func watchDirectory(context.Context, *os.Root, chan<- struct{}, func([]notification) error) error {
	return lostEvents
}
func backgroundPriority() {}
