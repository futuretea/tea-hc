package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Event describes a redacted host notification emitted on interaction_open or turn_settled.
type Event struct {
	Kind      string    `json:"kind"`
	SessionID string    `json:"sessionId"`
	Title     string    `json:"title,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	RequestID string    `json:"requestId,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// Sink is the pluggable notification extension point (Noop / Webhook / future Bark/ntfy).
type Sink interface {
	Notify(ctx context.Context, ev Event) error
}

// NoopSink discards notifications.
type NoopSink struct{}

func (NoopSink) Notify(_ context.Context, _ Event) error { return nil }

// WebhookSink POSTs redacted event summaries to an http(s) webhook with bounded timeout.
type WebhookSink struct {
	endpoint string
	client   *http.Client
}

// NewWebhookSink validates an http(s) endpoint and creates a WebhookSink.
func NewWebhookSink(endpoint string, timeout time.Duration) (*WebhookSink, error) {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("notify: webhook URL must be valid http:// or https://")
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &WebhookSink{
		endpoint: u.String(),
		client:   &http.Client{Timeout: timeout},
	}, nil
}

func (w *WebhookSink) Notify(ctx context.Context, ev Event) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return errors.New("notify: webhook returned non-2xx status")
	}
	return nil
}
