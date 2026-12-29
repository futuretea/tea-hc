package hcclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"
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

// Client speaks JSON-RPC 2.0 and binary framing over herdr-core's Unix socket.
type Client struct {
	socketPath string
	nextID     atomic.Uint64
}

// New constructs an hc Client for socketPath (defaults to DefaultSocketPath when empty).
func New(socketPath string) *Client {
	if socketPath == "" {
		socketPath = DefaultSocketPath()
	}
	return &Client{socketPath: socketPath}
}

// SocketPath returns the configured socket path.
func (c *Client) SocketPath() string {
	return c.socketPath
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return conn, nil
}

func (c *Client) callUnary(ctx context.Context, method string, params any, out any) error {
	conn, err := c.dial(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}
	if params == nil {
		params = map[string]any{}
	}
	reqBytes, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      c.nextID.Add(1),
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return err
	}
	reqBytes = append(reqBytes, '\n')
	if _, err := conn.Write(reqBytes); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	br := bufio.NewReaderSize(conn, 64*1024)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var resp rpcResponse
	if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
		return err
	}
	if resp.Error != nil {
		return fmt.Errorf("hcclient: rpc %s error %d: %s", method, resp.Error.Code, resp.Error.Message)
	}
	if out != nil && len(resp.Result) > 0 {
		return json.Unmarshal(resp.Result, out)
	}
	return nil
}

// ListTerminals calls terminal.list on hc.
func (c *Client) ListTerminals(ctx context.Context) ([]Terminal, error) {
	var res struct {
		Terminals []Terminal `json:"terminals"`
	}
	if err := c.callUnary(ctx, "terminal.list", map[string]any{"all": true}, &res); err != nil {
		return nil, err
	}
	return res.Terminals, nil
}

// RunTerminal starts a new terminal via terminal.run (hc 0.1.23 returns flat RunResult == Terminal).
func (c *Client) RunTerminal(ctx context.Context, params RunParams) (Terminal, error) {
	var term Terminal
	if err := c.callUnary(ctx, "terminal.run", params, &term); err != nil {
		return Terminal{}, err
	}
	return term, nil
}

// KillTerminal terminates an hc terminal.
func (c *Client) KillTerminal(ctx context.Context, address string) error {
	return c.callUnary(ctx, "terminal.kill", map[string]any{"terminal": address}, nil)
}

func applySetupDeadline(ctx context.Context, conn net.Conn) func() {
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	return func() {
		stop()
		_ = conn.SetDeadline(time.Time{})
	}
}

func (c *Client) openFramed(ctx context.Context) (net.Conn, *bufio.Reader, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, nil, err
	}
	clearDeadline := applySetupDeadline(ctx, conn)
	defer clearDeadline()
	helloBytes, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      0,
		Method:  "hello",
		Params:  map[string]any{"framed": true, "generation": 1},
	})
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	helloBytes = append(helloBytes, '\n')
	if _, err := conn.Write(helloBytes); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	br := bufio.NewReaderSize(conn, 64*1024)
	line, err := br.ReadBytes('\n')
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var resp rpcResponse
	if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if resp.Error != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("hcclient: hello error: %s", resp.Error.Message)
	}
	var hr struct {
		Framed bool `json:"framed"`
	}
	if err := json.Unmarshal(resp.Result, &hr); err != nil || !hr.Framed {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("hcclient: herdr-core refused framed mode")
	}
	return conn, br, nil
}

func (c *Client) openFramedRPC(ctx context.Context, method string, params any, out any) (net.Conn, *bufio.Reader, error) {
	conn, br, err := c.openFramed(ctx)
	if err != nil {
		return nil, nil, err
	}
	clearDeadline := applySetupDeadline(ctx, conn)
	reqBytes, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		clearDeadline()
		_ = conn.Close()
		return nil, nil, err
	}
	if _, err := conn.Write(EncodeFrame(0, FrameData, reqBytes)); err != nil {
		clearDeadline()
		_ = conn.Close()
		return nil, nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if err := readFramedRPCResult(br, method, 1, out); err != nil {
		clearDeadline()
		_ = conn.Close()
		return nil, nil, err
	}
	clearDeadline()
	return conn, br, nil
}

func readFramedRPCResult(br *bufio.Reader, method string, wantID uint64, out any) error {
	for {
		f, err := ReadFrame(br)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		if f.Channel != 0 || f.Type != FrameData {
			continue
		}
		var resp rpcResponse
		if err := json.Unmarshal(f.Payload, &resp); err != nil {
			return err
		}
		if resp.ID != wantID {
			continue
		}
		if resp.Error != nil {
			return fmt.Errorf("hcclient: %s error: %s", method, resp.Error.Message)
		}
		return json.Unmarshal(resp.Result, out)
	}
}

// Subscribe opens a framed events.subscribe stream, continuously replenishing FrameCredit
// and filtering out stale events whose seq <= snapshot.seq after missed snapshots.
func (c *Client) Subscribe(ctx context.Context) ([]Terminal, uint64, <-chan EventNotification, func() error, error) {
	var subRes struct {
		Channel   uint32     `json:"channel"`
		Seq       uint64     `json:"seq"`
		Terminals []Terminal `json:"terminals"`
	}
	conn, br, err := c.openFramedRPC(ctx, "events.subscribe", map[string]any{}, &subRes)
	if err != nil {
		return nil, 0, nil, nil, err
	}
	if subRes.Channel == 0 {
		_ = conn.Close()
		return nil, 0, nil, nil, fmt.Errorf("hcclient: events.subscribe returned channel 0")
	}

	subCtx, cancel := context.WithCancel(ctx)
	eventsCh := make(chan EventNotification, 64)
	var closeOnce sync.Once
	var wmu sync.Mutex
	closeFn := func() error {
		var closeErr error
		closeOnce.Do(func() {
			cancel()
			wmu.Lock()
			_, _ = conn.Write(EncodeFrame(subRes.Channel, FrameClose, nil))
			wmu.Unlock()
			closeErr = conn.Close()
		})
		return closeErr
	}

	go func() {
		<-subCtx.Done()
		_ = closeFn()
	}()
	go pumpSubscribeFrames(subCtx, conn, br, &wmu, subRes.Channel, subRes.Seq, eventsCh, closeFn)

	return subRes.Terminals, subRes.Seq, eventsCh, closeFn, nil
}

func pumpSubscribeFrames(
	subCtx context.Context,
	conn net.Conn,
	br *bufio.Reader,
	wmu *sync.Mutex,
	channel uint32,
	initialSeq uint64,
	eventsCh chan<- EventNotification,
	closeFn func() error,
) {
	defer close(eventsCh)
	defer closeFn()

	minSeq := initialSeq
	var lineBuf []byte
	for {
		f, err := ReadFrame(br)
		if err != nil {
			return
		}
		if f.Channel != channel {
			continue
		}
		if f.Type == FrameClose {
			return
		}
		if f.Type != FrameData {
			continue
		}
		if len(f.Payload) > 0 {
			wmu.Lock()
			_, werr := conn.Write(EncodeFrame(channel, FrameCredit, EncodeCredit(uint32(len(f.Payload)))))
			wmu.Unlock()
			if werr != nil {
				return
			}
		}
		lineBuf = append(lineBuf, f.Payload...)
		if !drainSubscribeLines(subCtx, &lineBuf, &minSeq, eventsCh) {
			return
		}
	}
}

func drainSubscribeLines(subCtx context.Context, lineBuf *[]byte, minSeq *uint64, eventsCh chan<- EventNotification) bool {
	for {
		idx := bytes.IndexByte(*lineBuf, '\n')
		if idx < 0 {
			return true
		}
		rawLine := bytes.TrimSpace((*lineBuf)[:idx])
		*lineBuf = (*lineBuf)[idx+1:]
		if len(rawLine) == 0 {
			continue
		}
		ev, ok := parseSubscribeNotification(rawLine, minSeq)
		if !ok {
			continue
		}
		select {
		case eventsCh <- ev:
		case <-subCtx.Done():
			return false
		}
	}
}

func parseSubscribeNotification(raw []byte, minSeq *uint64) (EventNotification, bool) {
	var msg struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return EventNotification{}, false
	}
	switch msg.Method {
	case "heartbeat":
		return EventNotification{}, false
	case "missed":
		return parseMissedNotification(msg.Params, minSeq)
	case "event":
		return parseEventNotification(msg.Params, minSeq)
	default:
		return EventNotification{}, false
	}
}

func parseMissedNotification(params json.RawMessage, minSeq *uint64) (EventNotification, bool) {
	var p struct {
		Seq       uint64     `json:"seq"`
		Terminals []Terminal `json:"terminals"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return EventNotification{}, false
	}
	if p.Seq > *minSeq {
		*minSeq = p.Seq
	}
	return EventNotification{
		Kind:      "missed",
		Seq:       p.Seq,
		Terminals: p.Terminals,
		Raw:       append([]byte(nil), params...),
	}, true
}

func parseEventNotification(params json.RawMessage, minSeq *uint64) (EventNotification, bool) {
	var p struct {
		Kind     string    `json:"kind"`
		Seq      uint64    `json:"seq"`
		Terminal *Terminal `json:"terminal,omitempty"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return EventNotification{}, false
	}
	if p.Seq > 0 && p.Seq <= *minSeq {
		return EventNotification{}, false
	}
	if p.Seq > *minSeq {
		*minSeq = p.Seq
	}
	return EventNotification{
		Kind:     p.Kind,
		Seq:      p.Seq,
		Terminal: p.Terminal,
		Raw:      append([]byte(nil), params...),
	}, true
}
