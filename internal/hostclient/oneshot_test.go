package hostclient_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

func TestDialOneShotAuthFailedAndOffline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 1. Invalid connectCode fails immediately with e2e.ErrProtocol.
	_, st, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "bad",
		LocalURL:    "ws://127.0.0.1:1/ws",
		ConnectCode: "not-valid",
	}, hostclient.ClientOptions{})
	if !errors.Is(err, e2e.ErrProtocol) || st.State != "auth_failed" {
		t.Fatalf("expected ErrProtocol/auth_failed, got err=%v st=%+v", err, st)
	}

	// 2. Relay close 4004 maps cleanly to ErrHostOffline.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.Close(4004, "host_offline")
	}))
	defer srv.Close()

	code, _ := e2e.GenerateConnectCode()
	codeStr, _ := e2e.EncodeConnectCode(code)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")
	_, st, err = hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "offline-host",
		RelayURL:    wsBase,
		ConnectCode: codeStr,
	}, hostclient.ClientOptions{})
	if !errors.Is(err, hostclient.ErrHostOffline) || st.State != "offline" {
		t.Fatalf("expected ErrHostOffline, got err=%v st=%+v", err, st)
	}
}
