//go:build !darwin && !linux

package main

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

func isStdinTTY() bool { return false }

func readSecretLineFromTTY(reader *bufio.Reader, prompt string, out io.Writer) (string, error) {
	fmt.Fprint(out, prompt)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func startIdleSleepGuard(_ bool, _ *slog.Logger) func() {
	return func() {}
}
