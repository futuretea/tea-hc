//go:build darwin

package main

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
)

const (
	ioctlReadTermios  = unix.TIOCGETA
	ioctlWriteTermios = unix.TIOCSETA
)

func startIdleSleepGuard(enabled bool, logger *slog.Logger) func() {
	if !enabled {
		return func() {}
	}
	bin, err := exec.LookPath("caffeinate")
	if err != nil {
		logger.Warn("prevent-sleep requested but caffeinate not found")
		return func() {}
	}
	// -i prevents idle system sleep while still allowing display sleep and screen lock.
	// -w <pid> guarantees caffeinate exits automatically if this daemon process terminates.
	cmd := exec.Command(bin, "-i", "-w", fmt.Sprintf("%d", os.Getpid()))
	if err := cmd.Start(); err != nil {
		logger.Warn("failed to start caffeinate idle-sleep guard", "err", err)
		return func() {}
	}
	logger.Info("macOS idle-sleep guard active (caffeinate -i)")
	return func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}
}
