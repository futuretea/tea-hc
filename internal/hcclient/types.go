package hcclient

import (
	"bytes"
	"encoding/json"
	"errors"
)

var ErrUnavailable = errors.New("hcclient: herdr-core unavailable")

// HCStatus mirrors herdr-core's OSC 7501 Status object.
type HCStatus struct {
	State    string `json:"state"`
	Kind     string `json:"kind,omitempty"`
	App      string `json:"app,omitempty"`
	Title    string `json:"title,omitempty"`
	Msg      string `json:"msg,omitempty"`
	Progress *uint8 `json:"progress,omitempty"`
}

// ServerStatusResult mirrors herdr-core's server.status response.
type ServerStatusResult struct {
	Version                 string  `json:"version"`
	PID                     int     `json:"pid"`
	UptimeMs                uint64  `json:"uptime_ms"`
	Live                    int     `json:"live"`
	Finished                int     `json:"finished"`
	Holders                 []any   `json:"holders,omitempty"`
	KeepsRunningAfterLogout *bool   `json:"keeps_running_after_logout,omitempty"`
	LogoutLingerUser        *string `json:"logout_linger_user,omitempty"`
}

// Terminal mirrors hc 0.1.23 Terminal OpenRPC schema fields used by tea-hc.
type Terminal struct {
	Address    string              `json:"address"`
	Name       *string             `json:"name,omitempty"`
	Title      string              `json:"title"`
	Cwd        string              `json:"cwd"`
	Cols       uint16              `json:"cols"`
	Rows       uint16              `json:"rows"`
	PID        *int                `json:"pid,omitempty"`
	Status     json.RawMessage     `json:"status,omitempty"`
	StatusMs   *uint64             `json:"status_ms,omitempty"`
	Reported   bool                `json:"reported,omitempty"`
	Records    map[string]HCStatus `json:"records,omitempty"`
	State      string              `json:"state,omitempty"`
	Reason     *string             `json:"reason,omitempty"`
	Keep       bool                `json:"keep,omitempty"`
	Turn       uint64              `json:"turn,omitempty"`
	ExitCode   *int                `json:"exit_code,omitempty"`
	Signal     *int                `json:"signal,omitempty"`
	CreatedMs  uint64              `json:"created_ms,omitempty"`
	FinishedMs *uint64             `json:"finished_ms,omitempty"`
	Labels     map[string]string   `json:"labels,omitempty"`
}

func (s HCStatus) hasContent() bool {
	return s.State != "" || s.Kind != "" || s.Title != "" || s.Msg != ""
}

// ParsedStatus decodes herdr-core's structured OSC 7501 Status record (or string fallback).
func (t Terminal) ParsedStatus() *HCStatus {
	raw := bytes.TrimSpace(t.Status)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			return &HCStatus{State: s}
		}
		return nil
	}
	var st HCStatus
	if json.Unmarshal(raw, &st) == nil && st.hasContent() {
		return &st
	}
	return nil
}

// StatusText extracts a displayable status string from hc's Status object or string field.
func (t Terminal) StatusText() string {
	st := t.ParsedStatus()
	if st == nil {
		return ""
	}
	if st.State != "" {
		return st.State
	}
	return st.Kind
}

// RunParams configures hc terminal.run.
type RunParams struct {
	Argv     []string          `json:"argv,omitempty"`
	Line     string            `json:"line,omitempty"`
	Name     string            `json:"name,omitempty"`
	Cwd      string            `json:"cwd,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	NoParent bool              `json:"no_parent,omitempty"`
	NoNotify bool              `json:"no_notify,omitempty"`
	Keep     bool              `json:"keep,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
}

// ReadParams configures hc terminal.read.
type ReadParams struct {
	Terminal string `json:"terminal"`
	Lines    int    `json:"lines,omitempty"`
}

// ReadResult mirrors hc OpenRPC ReadResult.
type ReadResult struct {
	Text     string  `json:"text"`
	Complete bool    `json:"complete"`
	How      string  `json:"how"`
	Why      *string `json:"why,omitempty"`
}

// SendParams configures hc terminal.send.
type SendParams struct {
	Terminal string   `json:"terminal"`
	Text     string   `json:"text"`
	Force    bool     `json:"force,omitempty"`
	If       string   `json:"if,omitempty"`
	Wait     bool     `json:"wait,omitempty"`
	Timeout  *float64 `json:"timeout,omitempty"`
}

// SendResult mirrors hc OpenRPC SendResult.
type SendResult struct {
	Started *bool       `json:"started,omitempty"`
	Status  *string     `json:"status,omitempty"`
	Turn    uint64      `json:"turn"`
	Wait    *WaitResult `json:"wait,omitempty"`
}

// KeysParams configures hc terminal.keys.
type KeysParams struct {
	Terminal string   `json:"terminal"`
	Keys     []string `json:"keys"`
}

// KeysResult mirrors hc OpenRPC KeysResult.
type KeysResult struct {
	Status *string `json:"status,omitempty"`
	Turn   uint64  `json:"turn"`
}

// InterruptParams configures hc terminal.interrupt.
type InterruptParams struct {
	Terminal string   `json:"terminal"`
	Timeout  *float64 `json:"timeout,omitempty"`
}

// InterruptResult mirrors hc OpenRPC InterruptResult.
type InterruptResult struct {
	Key     string `json:"key"`
	Outcome string `json:"outcome"`
}

// WaitParams configures hc terminal.wait.
type WaitParams struct {
	Terminal string   `json:"terminal,omitempty"`
	Output   string   `json:"output,omitempty"`
	Timeout  *float64 `json:"timeout,omitempty"`
}

// WaitResult mirrors hc OpenRPC WaitResult.
type WaitResult struct {
	Terminal string  `json:"terminal"`
	Ended    bool    `json:"ended"`
	ExitCode *int    `json:"exit_code,omitempty"`
	Signal   *int    `json:"signal,omitempty"`
	Reason   string  `json:"reason"`
	Status   *string `json:"status,omitempty"`
	Turn     uint64  `json:"turn"`
}

// ExecParams configures hc machine.exec.
type ExecParams struct {
	Argv    []string          `json:"argv,omitempty"`
	Line    string            `json:"line,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Input   string            `json:"input,omitempty"`
	Timeout *float64          `json:"timeout,omitempty"`
}

// ExecResult mirrors hc OpenRPC ExecResult.
type ExecResult struct {
	Code      *int   `json:"code,omitempty"`
	Signal    *int   `json:"signal,omitempty"`
	Ms        uint64 `json:"ms"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	TimedOut  bool   `json:"timed_out"`
	Truncated bool   `json:"truncated"`
}

// EventNotification represents an hc events.subscribe event or missed snapshot.
type EventNotification struct {
	Kind      string          `json:"kind"`
	Seq       uint64          `json:"seq"`
	Address   string          `json:"address,omitempty"`
	Terminal  *Terminal       `json:"terminal,omitempty"`
	Terminals []Terminal      `json:"terminals,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	Raw       json.RawMessage `json:"-"`
}

// ApplyEventDelta mutates t in-place from a herdr-core 0.1.23 fact-change event payload.
func (t *Terminal) ApplyEventDelta(kind string, data json.RawMessage) bool {
	switch kind {
	case "finished":
		return t.applyFinishedDelta(data)
	case "title":
		return t.applyTitleDelta(data)
	case "foreground":
		return t.applyForegroundDelta(data)
	case "size":
		return t.applySizeDelta(data)
	case "status":
		return t.applyStatusDelta(data)
	case "labels":
		return t.applyLabelsDelta(data)
	case "keep":
		return t.applyKeepDelta(data)
	case "turn":
		return t.applyTurnDelta(data)
	case "lost":
		t.State = "lost"
		return true
	default:
		return false
	}
}

func (t *Terminal) applyKeepDelta(data json.RawMessage) bool {
	var p struct {
		Keep bool `json:"keep"`
	}
	if json.Unmarshal(data, &p) != nil {
		return false
	}
	t.Keep = p.Keep
	return true
}

func (t *Terminal) applyTurnDelta(data json.RawMessage) bool {
	var p struct {
		Turn uint64 `json:"turn"`
	}
	if json.Unmarshal(data, &p) != nil {
		return false
	}
	t.Turn = p.Turn
	return true
}

func (t *Terminal) applyFinishedDelta(data json.RawMessage) bool {
	var p struct {
		ExitCode   *int    `json:"exit_code"`
		Signal     *int    `json:"signal"`
		FinishedMs *uint64 `json:"finished_ms"`
		Reason     *string `json:"reason"`
	}
	if json.Unmarshal(data, &p) != nil {
		return false
	}
	t.State = "finished"
	t.ExitCode = p.ExitCode
	t.Signal = p.Signal
	t.FinishedMs = p.FinishedMs
	if p.Reason != nil {
		t.Reason = p.Reason
	}
	return true
}

func (t *Terminal) applyTitleDelta(data json.RawMessage) bool {
	var p struct {
		Title string `json:"title"`
	}
	if json.Unmarshal(data, &p) != nil {
		return false
	}
	t.Title = p.Title
	return true
}

func (t *Terminal) applyForegroundDelta(data json.RawMessage) bool {
	var p struct {
		Cwd string `json:"cwd"`
	}
	if json.Unmarshal(data, &p) != nil || len(bytes.TrimSpace([]byte(p.Cwd))) == 0 {
		return false
	}
	t.Cwd = p.Cwd
	return true
}

func (t *Terminal) applySizeDelta(data json.RawMessage) bool {
	var p struct {
		Cols uint16 `json:"cols"`
		Rows uint16 `json:"rows"`
	}
	if json.Unmarshal(data, &p) != nil || p.Cols == 0 || p.Rows == 0 {
		return false
	}
	t.Cols = p.Cols
	t.Rows = p.Rows
	return true
}

type statusDeltaPayload struct {
	Status   json.RawMessage     `json:"status"`
	Reported *bool               `json:"reported"`
	StatusMs *uint64             `json:"status_ms"`
	Records  map[string]HCStatus `json:"records"`
}

func (t *Terminal) applyStatusDelta(data json.RawMessage) bool {
	var p statusDeltaPayload
	if json.Unmarshal(data, &p) == nil && (len(p.Status) > 0 || p.Reported != nil || p.StatusMs != nil || p.Records != nil) {
		t.applyStatusPayload(p)
		return true
	}
	if len(data) == 0 {
		return false
	}
	t.Status = append([]byte(nil), data...)
	return true
}

func (t *Terminal) applyStatusPayload(p statusDeltaPayload) {
	if len(p.Status) > 0 {
		t.Status = append([]byte(nil), p.Status...)
	}
	if p.Reported != nil {
		t.Reported = *p.Reported
	}
	if p.StatusMs != nil {
		t.StatusMs = p.StatusMs
	}
	if p.Records != nil {
		t.Records = p.Records
	}
}

func (t *Terminal) applyLabelsDelta(data json.RawMessage) bool {
	var p struct {
		Labels map[string]string `json:"labels"`
	}
	if json.Unmarshal(data, &p) != nil {
		return false
	}
	t.Labels = p.Labels
	return true
}

func decodeEventTerminal(kind string, rawTerm, rawData json.RawMessage) (string, *Terminal) {
	trimmed := bytes.TrimSpace(rawTerm)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	if trimmed[0] == '"' {
		var addr string
		if json.Unmarshal(trimmed, &addr) != nil {
			return "", nil
		}
		if kind == "created" || kind == "restarted" {
			return addr, decodeTerminalObject(rawData, addr)
		}
		return addr, nil
	}
	if trimmed[0] == '{' {
		if term := decodeTerminalObject(trimmed, ""); term != nil {
			return term.Address, term
		}
	}
	return "", nil
}

func decodeTerminalObject(raw json.RawMessage, fallbackAddr string) *Terminal {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var t Terminal
	if json.Unmarshal(trimmed, &t) != nil {
		return nil
	}
	if t.Address == "" {
		t.Address = fallbackAddr
	}
	if t.Address == "" {
		return nil
	}
	return &t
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
