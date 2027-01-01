package hcclient_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/hcclient"
)

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "thc-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestResolveSocketPathOrder(t *testing.T) {
	if got := hcclient.ResolveSocketPath(map[string]string{
		"HC_SOCKET":      "/custom/hc.sock",
		"HC_SESSION":     "work",
		"XDG_STATE_HOME": "/state",
		"HOME":           "/home/u",
	}, "darwin"); got != "/custom/hc.sock" {
		t.Fatalf("expected HC_SOCKET override, got %q", got)
	}

	if got := hcclient.ResolveSocketPath(map[string]string{
		"HC_SESSION":     "work",
		"XDG_STATE_HOME": "/state",
		"HOME":           "/home/u",
	}, "darwin"); got != "/state/herdr-core/work/work.sock" {
		t.Fatalf("expected darwin XDG_STATE_HOME + HC_SESSION, got %q", got)
	}

	if got := hcclient.ResolveSocketPath(map[string]string{
		"XDG_RUNTIME_DIR": "/run/user/501",
		"XDG_STATE_HOME":  "/state",
		"HOME":            "/home/u",
	}, "linux"); got != "/run/user/501/herdr-core/default/default.sock" {
		t.Fatalf("expected linux XDG_RUNTIME_DIR default, got %q", got)
	}
}

func TestSubscribeIgnoresStaleSeqAfterMissedAndSendsCredit(t *testing.T) {
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "hc.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	var creditsReceived atomic.Uint64
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		_, _ = br.ReadBytes('\n') // hello
		_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","id":0,"result":{"framed":true}}` + "\n"))

		// Read framed events.subscribe request on channel 0
		f, err := hcclient.ReadFrame(br)
		if err != nil || f.Channel != 0 {
			return
		}
		// Reply with channel 2, seq 10
		reply := `{"jsonrpc":"2.0","id":1,"result":{"channel":2,"seq":10,"terminals":[{"address":"t1","title":"init","cwd":"/tmp","cols":80,"rows":24}]}}`
		_, _ = conn.Write(hcclient.EncodeFrame(0, hcclient.FrameData, []byte(reply)))

		// Drain credit frames concurrently
		go func() {
			for {
				cf, err := hcclient.ReadFrame(br)
				if err != nil {
					return
				}
				if cf.Channel == 2 && cf.Type == hcclient.FrameCredit && len(cf.Payload) == 4 {
					creditsReceived.Add(uint64(binary.LittleEndian.Uint32(cf.Payload)))
				}
			}
		}()

		// Send missed snapshot with seq 20, then a stale seq 15 event (must be dropped), then fresh seq 21
		missed := `{"method":"missed","params":{"seq":20,"terminals":[{"address":"t1","title":"snap20","cwd":"/tmp","cols":80,"rows":24}]}}` + "\n"
		stale := `{"method":"event","params":{"kind":"title","seq":15,"terminal":{"address":"t1","title":"stale15","cwd":"/tmp","cols":80,"rows":24}}}` + "\n"
		fresh := `{"method":"event","params":{"kind":"title","seq":21,"terminal":{"address":"t1","title":"fresh21","cwd":"/tmp","cols":80,"rows":24}}}` + "\n"
		_, _ = conn.Write(hcclient.EncodeFrame(2, hcclient.FrameData, []byte(missed)))
		_, _ = conn.Write(hcclient.EncodeFrame(2, hcclient.FrameData, []byte(stale)))
		_, _ = conn.Write(hcclient.EncodeFrame(2, hcclient.FrameData, []byte(fresh)))
		time.Sleep(300 * time.Millisecond)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c := hcclient.New(sock)
	terms, seq, events, closeFn, err := c.Subscribe(ctx)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer closeFn()
	if seq != 10 || len(terms) != 1 || terms[0].Address != "t1" {
		t.Fatalf("unexpected initial snapshot: seq=%d terms=%+v", seq, terms)
	}

	var got []hcclient.EventNotification
	for len(got) < 2 {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("events closed early; got %+v", got)
			}
			got = append(got, ev)
		case <-ctx.Done():
			t.Fatalf("timeout waiting for events; got %+v", got)
		}
	}
	if got[0].Kind != "missed" || got[0].Seq != 20 {
		t.Fatalf("expected missed seq 20 first, got %+v", got[0])
	}
	if got[1].Kind != "title" || got[1].Seq != 21 {
		t.Fatalf("expected fresh seq 21 (with stale seq 15 dropped), got %+v", got[1])
	}
	for deadline := time.Now().Add(500 * time.Millisecond); creditsReceived.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if creditsReceived.Load() == 0 {
		t.Fatalf("expected subscribe channel to send FrameCredit")
	}
}

func TestAttachSendsCreditBeyond256KBAndForwardsResizeAndClose(t *testing.T) {
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "hc-pty.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	var gotResizeCols, gotResizeRows atomic.Uint32
	var gotClose atomic.Bool
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		_, _ = br.ReadBytes('\n') // hello
		_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","id":0,"result":{"framed":true}}` + "\n"))

		reqFrame, err := hcclient.ReadFrame(br)
		if err != nil || reqFrame.Channel != 0 {
			return
		}
		reply := `{"jsonrpc":"2.0","id":1,"result":{"channel":3,"resize_notifications":true,"automatic_input":false,"terminal":{"address":"t7","title":"tea","cwd":"/tmp","cols":80,"rows":24}}}`
		_, _ = conn.Write(hcclient.EncodeFrame(0, hcclient.FrameData, []byte(reply)))

		// Enforce real 256 KB credit window like hc 0.1.23
		creditCh := make(chan int, 64)
		go func() {
			for {
				cf, err := hcclient.ReadFrame(br)
				if err != nil {
					close(creditCh)
					return
				}
				if cf.Channel != 3 {
					continue
				}
				switch cf.Type {
				case hcclient.FrameCredit:
					if len(cf.Payload) == 4 {
						creditCh <- int(binary.LittleEndian.Uint32(cf.Payload))
					}
				case hcclient.FrameResize:
					if len(cf.Payload) == 4 {
						gotResizeCols.Store(uint32(binary.LittleEndian.Uint16(cf.Payload[0:2])))
						gotResizeRows.Store(uint32(binary.LittleEndian.Uint16(cf.Payload[2:4])))
					}
				case hcclient.FrameClose:
					gotClose.Store(true)
					return
				}
			}
		}()

		window := 256 * 1024
		chunk := bytes.Repeat([]byte("X"), 64*1024)
		// Send 512 KB total: strictly requires FrameCredit replenishment to pass 256 KB!
		for range 8 {
			for window < len(chunk) {
				add, ok := <-creditCh
				if !ok {
					return
				}
				window += add
			}
			window -= len(chunk)
			if _, err := conn.Write(hcclient.EncodeFrame(3, hcclient.FrameData, chunk)); err != nil {
				return
			}
		}
		// Keep connection alive briefly for resize + close frames
		time.Sleep(500 * time.Millisecond)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	c := hcclient.New(sock)
	pty, term, err := c.Attach(ctx, "t7", 80, 24, 0)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if term.Address != "t7" {
		t.Fatalf("unexpected terminal: %+v", term)
	}

	total := 0
	for total < 512*1024 {
		select {
		case b, ok := <-pty.Data():
			if !ok {
				t.Fatalf("pty closed at %d bytes", total)
			}
			total += len(b)
		case <-ctx.Done():
			t.Fatalf("timed out at %d bytes (frozen at 256KB credit window?)", total)
		}
	}

	if err := pty.Resize(120, 40); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	if err := pty.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) && (!gotClose.Load() || gotResizeCols.Load() != 120) {
		time.Sleep(10 * time.Millisecond)
	}
	if gotResizeCols.Load() != 120 || gotResizeRows.Load() != 40 {
		t.Fatalf("expected resize 120x40, got %dx%d", gotResizeCols.Load(), gotResizeRows.Load())
	}
	if !gotClose.Load() {
		t.Fatalf("expected FrameClose sent to hc on PTY Close")
	}
	_ = io.EOF
	_ = json.RawMessage{}
}
