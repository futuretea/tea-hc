package hcclient

import (
	"bytes"
	"encoding/json"
	"errors"
)

var ErrUnavailable = errors.New("hcclient: herdr-core unavailable")

// Terminal mirrors hc 0.1.23 Terminal OpenRPC schema fields used by tea-hc.
type Terminal struct {
	Address    string            `json:"address"`
	Name       *string           `json:"name,omitempty"`
	Title      string            `json:"title"`
	Cwd        string            `json:"cwd"`
	Cols       uint16            `json:"cols"`
	Rows       uint16            `json:"rows"`
	PID        *int              `json:"pid,omitempty"`
	Status     json.RawMessage   `json:"status,omitempty"`
	State      string            `json:"state,omitempty"`
	ExitCode   *int              `json:"exit_code,omitempty"`
	CreatedMs  uint64            `json:"created_ms,omitempty"`
	FinishedMs *uint64           `json:"finished_ms,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
}

// StatusText extracts a displayable status string from hc's Status object or string field.
func (t Terminal) StatusText() string {
	raw := bytes.TrimSpace(t.Status)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	var obj struct {
		State string `json:"state"`
		Kind  string `json:"kind"`
		Text  string `json:"text"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if obj.State != "" {
			return obj.State
		}
		if obj.Kind != "" {
			return obj.Kind
		}
		return obj.Text
	}
	return ""
}

// RunParams configures hc terminal.run.
type RunParams struct {
	Argv     []string          `json:"argv,omitempty"`
	Cwd      string            `json:"cwd,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	NoParent bool              `json:"no_parent,omitempty"`
	Keep     bool              `json:"keep,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
}

// EventNotification represents an hc events.subscribe event or missed snapshot.
type EventNotification struct {
	Kind      string          `json:"kind"`
	Seq       uint64          `json:"seq"`
	Terminal  *Terminal       `json:"terminal,omitempty"`
	Terminals []Terminal      `json:"terminals,omitempty"`
	Raw       json.RawMessage `json:"-"`
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      uint64 `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      uint64          `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}
