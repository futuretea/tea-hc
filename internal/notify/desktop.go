package notify

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// MultiSink fans out notifications to multiple sinks, returning the first error if any.
type MultiSink struct {
	Sinks []Sink
}

func (m MultiSink) Notify(ctx context.Context, ev Event) error {
	var firstErr error
	for _, s := range m.Sinks {
		if s == nil {
			continue
		}
		if err := s.Notify(ctx, ev); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// DesktopNotificationSink delivers redacted macOS native notifications on interaction.open.
// On non-macOS platforms it is a safe no-op.
type DesktopNotificationSink struct {
	osascriptPath string
}

// NewDesktopNotificationSink returns a native macOS notification sink (or NoopSink on other OSes).
func NewDesktopNotificationSink() Sink {
	if runtime.GOOS != "darwin" {
		return NoopSink{}
	}
	bin, err := exec.LookPath("osascript")
	if err != nil {
		return NoopSink{}
	}
	return DesktopNotificationSink{osascriptPath: bin}
}

func (d DesktopNotificationSink) Notify(ctx context.Context, ev Event) error {
	if d.osascriptPath == "" || ev.Kind != "interaction.open" {
		return nil
	}
	title := "tea-hc: Approval Required"
	body := formatNotificationBody(ev)
	// Strictly pass title and body via argv (never string interpolation) to prevent AppleScript injection.
	cmd := exec.CommandContext(ctx, d.osascriptPath,
		"-e", "on run argv",
		"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
		"-e", "end run",
		"--", title, body,
	)
	return cmd.Run()
}

func formatNotificationBody(ev Event) string {
	clean := func(s string, maxLen int) string {
		s = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return ' '
			}
			return r
		}, strings.TrimSpace(s))
		runes := []rune(s)
		if len(runes) > maxLen {
			return string(runes[:maxLen]) + "..."
		}
		return s
	}
	t := clean(ev.Title, 80)
	sid := clean(ev.SessionID, 40)
	if t == "" {
		return fmt.Sprintf("Session %s is waiting for your confirmation.", sid)
	}
	return fmt.Sprintf("%s (%s)", t, sid)
}
