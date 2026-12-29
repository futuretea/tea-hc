package notify_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/notify"
)

func TestWebhookSinkValidatesURLAndPostsJSON(t *testing.T) {
	if _, err := notify.NewWebhookSink("ftp://bad", time.Second); err == nil {
		t.Fatalf("expected invalid scheme error")
	}

	gotCh := make(chan notify.Event, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev notify.Event
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotCh <- ev
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	sink, err := notify.NewWebhookSink(srv.URL, 2*time.Second)
	if err != nil {
		t.Fatalf("NewWebhookSink: %v", err)
	}
	err = sink.Notify(context.Background(), notify.Event{
		Kind:      "interaction.open",
		SessionID: "hc:t7",
		Title:     "Approve Plan",
		RequestID: "req-1",
		Timestamp: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}
	ev := <-gotCh
	if ev.Kind != "interaction.open" || ev.RequestID != "req-1" {
		t.Fatalf("unexpected webhook payload: %+v", ev)
	}
}
