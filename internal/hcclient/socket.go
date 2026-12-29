package hcclient

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	FrameData   byte = 0
	FrameCredit byte = 1
	FrameClose  byte = 2
	FrameResize byte = 3

	FrameHeaderSize = 9
	maxFrameLen     = 16 * 1024 * 1024
)

// Frame is one binary frame on an hc framed Unix socket connection.
type Frame struct {
	Channel uint32
	Type    byte
	Payload []byte
}

// ResolveSocketPath resolves the herdr-core Unix socket path from env and OS.
// Priority: HC_SOCKET > HC_SESSION under XDG_RUNTIME_DIR (Linux) / XDG_STATE_HOME / ~/.local/state.
func ResolveSocketPath(env map[string]string, goos string) string {
	if s := strings.TrimSpace(env["HC_SOCKET"]); s != "" {
		return s
	}
	session := strings.TrimSpace(env["HC_SESSION"])
	if session == "" {
		session = "default"
	}
	sockName := session + ".sock"
	if goos == "linux" {
		if rt := strings.TrimSpace(env["XDG_RUNTIME_DIR"]); rt != "" {
			return filepath.Join(rt, "herdr-core", session, sockName)
		}
	}
	if state := strings.TrimSpace(env["XDG_STATE_HOME"]); state != "" {
		return filepath.Join(state, "herdr-core", session, sockName)
	}
	home := strings.TrimSpace(env["HOME"])
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".local", "state", "herdr-core", session, sockName)
}

// DefaultSocketPath resolves the socket path from the current process environment.
func DefaultSocketPath() string {
	env := make(map[string]string, 4)
	for _, k := range []string{"HC_SOCKET", "HC_SESSION", "XDG_RUNTIME_DIR", "XDG_STATE_HOME", "HOME"} {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	return ResolveSocketPath(env, runtime.GOOS)
}

// EncodeFrame serializes one 9-byte framed header followed by payload.
func EncodeFrame(channel uint32, typ byte, payload []byte) []byte {
	out := make([]byte, FrameHeaderSize+len(payload))
	binary.LittleEndian.PutUint32(out[0:4], channel)
	out[4] = typ
	binary.LittleEndian.PutUint32(out[5:9], uint32(len(payload)))
	copy(out[FrameHeaderSize:], payload)
	return out
}

// ReadFrame reads one complete binary frame from r.
func ReadFrame(r io.Reader) (Frame, error) {
	var hdr [FrameHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Frame{}, err
	}
	channel := binary.LittleEndian.Uint32(hdr[0:4])
	typ := hdr[4]
	n := binary.LittleEndian.Uint32(hdr[5:9])
	if n > maxFrameLen {
		return Frame{}, fmt.Errorf("hcclient: frame payload too large (%d bytes)", n)
	}
	payload := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return Frame{}, err
		}
	}
	return Frame{Channel: channel, Type: typ, Payload: payload}, nil
}

// EncodeCredit encodes a 4-byte little-endian byte credit replenishment payload.
func EncodeCredit(n uint32) []byte {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], n)
	return b[:]
}

// EncodeResize encodes cols and rows as two little-endian uint16 values.
func EncodeResize(cols, rows uint16) []byte {
	var b [4]byte
	binary.LittleEndian.PutUint16(b[0:2], cols)
	binary.LittleEndian.PutUint16(b[2:4], rows)
	return b[:]
}
