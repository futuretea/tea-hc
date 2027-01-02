//go:build linux

package main

import (
	"log/slog"

	"golang.org/x/sys/unix"
)

const (
	ioctlReadTermios  = unix.TCGETS
	ioctlWriteTermios = unix.TCSETS
)

func startIdleSleepGuard(_ bool, _ *slog.Logger) func() {
	return func() {}
}
