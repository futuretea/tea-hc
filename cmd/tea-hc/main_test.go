package main

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/futuretea/tea-relay/pkg/e2e"
)

func TestRunPairCLIFormatsAndRotatesConnectCode(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "daemon.json")

	// Without relay URL, pair exits non-zero cleanly and MUST NOT create daemon.json.
	var out, errBuf bytes.Buffer
	if code := runPairCLI([]string{"-state", statePath}, &out, &errBuf); code == 0 {
		t.Fatalf("expected non-zero exit when no relay URL exists")
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("failed pair must not create daemon.json on disk, stat err=%v", err)
	}

	// LAN-only without --relay must fail cleanly instead of emitting an unconnectable URI.
	out.Reset()
	errBuf.Reset()
	if code := runPairCLI([]string{"-state", statePath, "-lan", "ws://192.168.1.5:9443/ws"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected non-zero exit for LAN-only pair without --relay")
	}

	// With --relay and --lan, outputs valid pairing URI.
	out.Reset()
	errBuf.Reset()
	if code := runPairCLI([]string{
		"-state", statePath,
		"-relay", "wss://relay.example.com",
		"-lan", "ws://192.168.1.5:9443/ws",
	}, &out, &errBuf); code != 0 {
		t.Fatalf("pair failed (%d): %s", code, errBuf.String())
	}
	uri1 := strings.TrimSpace(out.String())
	parsed1, err := e2e.ParsePairingURI(uri1)
	if err != nil {
		t.Fatalf("ParsePairingURI(%q): %v", uri1, err)
	}
	if parsed1.RelayURL != "wss://relay.example.com" || parsed1.LANURL != "ws://192.168.1.5:9443/ws" {
		t.Fatalf("unexpected parsed URI: %+v", parsed1)
	}
	if info, err := os.Stat(statePath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 daemon.json, got err=%v mode=%v", err, info.Mode().Perm())
	}

	// Failed --rotate with invalid relay URL MUST NOT mutate daemon.json on disk!
	beforeBadRotate, _ := os.ReadFile(statePath)
	out.Reset()
	errBuf.Reset()
	if code := runPairCLI([]string{"-state", statePath, "-relay", "http://bad.example.com", "-rotate"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected --rotate with http:// URL to fail")
	}
	afterBadRotate, _ := os.ReadFile(statePath)
	if !bytes.Equal(beforeBadRotate, afterBadRotate) {
		t.Fatalf("failed --rotate mutated daemon.json on disk")
	}

	// --rotate generates a distinct connectCode and prints restart notice to stderr.
	out.Reset()
	errBuf.Reset()
	if code := runPairCLI([]string{
		"-state", statePath,
		"-relay", "wss://relay.example.com",
		"-rotate",
	}, &out, &errBuf); code != 0 {
		t.Fatalf("pair --rotate failed (%d): %s", code, errBuf.String())
	}
	uri2 := strings.TrimSpace(out.String())
	parsed2, err := e2e.ParsePairingURI(uri2)
	if err != nil {
		t.Fatalf("ParsePairingURI rotated: %v", err)
	}
	if bytes.Equal(parsed1.ConnectCode, parsed2.ConnectCode) {
		t.Fatalf("expected --rotate to change connectCode")
	}
	if !strings.Contains(errBuf.String(), "rotated") {
		t.Fatalf("expected rotation warning on stderr, got %q", errBuf.String())
	}
}

func TestParseDaemonOptionsValidation(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	opts, err := parseDaemonOptions([]string{"-local-addr", "127.0.0.1:0", "-tea-bin", "/bin/echo"}, logger)
	if err != nil {
		t.Fatalf("parseDaemonOptions: %v", err)
	}
	if opts.LocalListenAddr != "127.0.0.1:0" || opts.TeaBinary != "/bin/echo" {
		t.Fatalf("unexpected options: %+v", opts)
	}

	if _, err := parseDaemonOptions([]string{"-notify-webhook", "ftp://bad.example.com"}, logger); err == nil {
		t.Fatalf("expected error on invalid webhook scheme")
	}
}
