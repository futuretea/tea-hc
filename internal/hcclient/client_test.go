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

func TestSubscribeParsesRealHerdrCoreEventWireFormat(t *testing.T) {
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "hc-real-wire.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		_, _ = br.ReadBytes('\n')
		_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","id":0,"result":{"framed":true}}` + "\n"))
		_, _ = hcclient.ReadFrame(br)
		reply := `{"jsonrpc":"2.0","id":1,"result":{"channel":2,"seq":100,"terminals":[]}}`
		_, _ = conn.Write(hcclient.EncodeFrame(0, hcclient.FrameData, []byte(reply)))

		events := []string{
			`{"jsonrpc":"2.0","method":"event","params":{"type":"created","terminal":"t12","seq":101,"data":{"address":"t12","title":"zsh","cwd":"/Users/tea","cols":100,"rows":39,"state":"live"}}}`,
			`{"jsonrpc":"2.0","method":"event","params":{"type":"title","terminal":"t12","seq":102,"data":{"title":"herdr-desktop"}}}`,
			`{"jsonrpc":"2.0","method":"event","params":{"type":"foreground","terminal":"t12","seq":103,"data":{"cwd":"/Users/tea/dev"}}}`,
			`{"jsonrpc":"2.0","method":"event","params":{"type":"finished","terminal":"t12","seq":104,"data":{"exit_code":0,"finished_ms":1798876742188,"signal":null}}}`,
			`{"jsonrpc":"2.0","method":"event","params":{"type":"removed","terminal":"t12","seq":105,"data":{}}}`,
		}
		for _, line := range events {
			_, _ = conn.Write(hcclient.EncodeFrame(2, hcclient.FrameData, []byte(line+"\n")))
		}
		time.Sleep(200 * time.Millisecond)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, ch, closeFn, err := hcclient.New(sock).Subscribe(ctx)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer closeFn()

	var got []hcclient.EventNotification
	for len(got) < 5 {
		select {
		case ev := <-ch:
			got = append(got, ev)
		case <-ctx.Done():
			t.Fatalf("timeout waiting for real-format events; got %d: %+v", len(got), got)
		}
	}
	if got[0].Kind != "created" || got[0].Address != "t12" || got[0].Terminal == nil || got[0].Terminal.Cwd != "/Users/tea" {
		t.Fatalf("unexpected created event: %+v", got[0])
	}
	term := *got[0].Terminal
	if !term.ApplyEventDelta(got[1].Kind, got[1].Data) || term.Title != "herdr-desktop" {
		t.Fatalf("title delta failed: %+v", term)
	}
	if !term.ApplyEventDelta(got[2].Kind, got[2].Data) || term.Cwd != "/Users/tea/dev" {
		t.Fatalf("foreground delta failed: %+v", term)
	}
	if !term.ApplyEventDelta(got[3].Kind, got[3].Data) || term.State != "finished" || term.ExitCode == nil || *term.ExitCode != 0 {
		t.Fatalf("finished delta failed: %+v", term)
	}
	if got[4].Kind != "removed" || got[4].Address != "t12" {
		t.Fatalf("unexpected removed event: %+v", got[4])
	}
}

func TestApplyStatusAndFinishedDeltaHC0123(t *testing.T) {
	term := hcclient.Terminal{Address: "t1", State: "live"}
	if !term.ApplyEventDelta("status", json.RawMessage(`{"records":{"sub":{"state":"working"}},"reported":true,"status":{"app":"agy","kind":"permission","msg":"Trust /repo?","state":"blocked","title":"Workspace trust"},"status_ms":1798882824620}`)) {
		t.Fatalf("expected status delta applied")
	}
	st := term.ParsedStatus()
	if !term.Reported || term.StatusMs == nil || *term.StatusMs != 1798882824620 || st == nil || st.State != "blocked" || st.Kind != "permission" || st.Msg != "Trust /repo?" {
		t.Fatalf("unexpected parsed status after delta: term=%+v st=%+v", term, st)
	}
	if term.Records["sub"].State != "working" {
		t.Fatalf("expected records preserved, got %+v", term.Records)
	}
	if !term.ApplyEventDelta("turn", json.RawMessage(`{"state":"done","turn":2}`)) || term.Turn != 2 {
		t.Fatalf("expected turn delta applied, got %+v", term)
	}
	if !term.ApplyEventDelta("status", json.RawMessage(`{"records":{},"reported":true,"status":null,"status_ms":1798882825446}`)) {
		t.Fatalf("expected null status clear delta applied")
	}
	if term.ParsedStatus() != nil || !term.Reported {
		t.Fatalf("expected cleared status while preserving reported=true: term=%+v st=%+v", term, term.ParsedStatus())
	}
	if !term.ApplyEventDelta("finished", json.RawMessage(`{"exit_code":0,"finished_ms":1798882825446,"reason":"exited","signal":null}`)) {
		t.Fatalf("expected finished delta applied")
	}
	if term.State != "finished" || term.Reason == nil || *term.Reason != "exited" || term.ExitCode == nil || *term.ExitCode != 0 {
		t.Fatalf("unexpected finished terminal state: %+v", term)
	}
	unreported := hcclient.Terminal{Address: "t2", State: "live"}
	if !unreported.ApplyEventDelta("status", json.RawMessage(`{"status":{"state":"done"}}`)) || unreported.Reported {
		t.Fatalf("omitted reported field must NOT promote Reported=true: %+v", unreported)
	}
}
