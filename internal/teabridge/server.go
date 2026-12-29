package teabridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxBridgeLineBytes = 2 * 1024 * 1024
	helloReadTimeout   = 5 * time.Second
)

var (
	ErrPeerUIDMismatch = errors.New("teabridge: peer uid mismatch")
	ErrSessionNotFound = errors.New("teabridge: tea session not connected")
	ErrSymlinkRefused  = errors.New("teabridge: refusing symlink socket path")
)

// ModelInfo describes a Tea/Pi model entry.
type ModelInfo struct {
	Provider  string `json:"provider"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Reasoning bool   `json:"reasoning,omitempty"`
}

// HelloMessage is the initial NDJSON announcement sent by tea's hc-bridge extension.
type HelloMessage struct {
	Type                string            `json:"type"`
	Protocol            int               `json:"protocol"`
	HCTerminalID        string            `json:"hcTerminalId,omitempty"`
	PID                 int               `json:"pid"`
	Cwd                 string            `json:"cwd"`
	SessionID           string            `json:"sessionId"`
	SessionFile         string            `json:"sessionFile,omitempty"`
	SessionName         string            `json:"sessionName,omitempty"`
	LeafID              string            `json:"leafId,omitempty"`
	Model               *ModelInfo        `json:"model,omitempty"`
	ThinkingLevel       string            `json:"thinkingLevel,omitempty"`
	Status              string            `json:"status,omitempty"`
	PendingInteractions []json.RawMessage `json:"pendingInteractions,omitempty"`
}

// SessionSnapshot is the live projection of a connected tea process.
type SessionSnapshot struct {
	Key                 string            `json:"key"`
	HCTerminalID        string            `json:"hcTerminalId,omitempty"`
	PID                 int               `json:"pid"`
	Cwd                 string            `json:"cwd"`
	SessionID           string            `json:"sessionId"`
	SessionFile         string            `json:"sessionFile,omitempty"`
	SessionName         string            `json:"sessionName,omitempty"`
	LeafID              string            `json:"leafId,omitempty"`
	Model               *ModelInfo        `json:"model,omitempty"`
	ThinkingLevel       string            `json:"thinkingLevel,omitempty"`
	Status              string            `json:"status"`
	PendingInteractions []json.RawMessage `json:"pendingInteractions,omitempty"`
}

// Event carries a raw NDJSON event emitted by a connected tea session.
type Event struct {
	Key     string
	Type    string
	Payload json.RawMessage
}

// Options configures the local Unix socket server for tea instances.
type Options struct {
	SocketPath string
	PeerUIDFn  func(*net.UnixConn) (uint32, error)
	OnEvent    func(Event)
	OnBind     func(SessionSnapshot)
	OnUnbind   func(key string)
}

// DefaultSocketPath returns $XDG_STATE_HOME/tea-hc/bridge.sock or ~/.local/state/tea-hc/bridge.sock.
func DefaultSocketPath() string {
	if state := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); state != "" {
		return filepath.Join(state, "tea-hc", "bridge.sock")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "tea-hc", "bridge.sock")
}

type teaConn struct {
	id   uint64
	key  string
	conn *net.UnixConn
	wmu  sync.Mutex

	snapMu sync.RWMutex
	snap   SessionSnapshot

	pendMu  sync.Mutex
	closed  bool
	pending map[string]chan json.RawMessage
}

func (tc *teaConn) snapshot() SessionSnapshot {
	tc.snapMu.RLock()
	defer tc.snapMu.RUnlock()
	cp := tc.snap
	if tc.snap.Model != nil {
		m := *tc.snap.Model
		cp.Model = &m
	}
	if len(tc.snap.PendingInteractions) > 0 {
		cp.PendingInteractions = make([]json.RawMessage, len(tc.snap.PendingInteractions))
		for i, raw := range tc.snap.PendingInteractions {
			cp.PendingInteractions[i] = append([]byte(nil), raw...)
		}
	}
	return cp
}

func (tc *teaConn) writeLine(line []byte) error {
	tc.wmu.Lock()
	defer tc.wmu.Unlock()
	_, err := tc.conn.Write(append(line, '\n'))
	return err
}

func (tc *teaConn) failAllPending() {
	tc.pendMu.Lock()
	tc.closed = true
	for id, ch := range tc.pending {
		close(ch)
		delete(tc.pending, id)
	}
	tc.pendMu.Unlock()
}

// Server accepts same-UID local tea hc-bridge connections on a 0600 Unix socket.
type Server struct {
	opts      Options
	peerUIDFn func(*net.UnixConn) (uint32, error)
	myUID     uint32

	ln        *net.UnixListener
	closeOnce sync.Once
	nextConn  atomic.Uint64
	nextCmd   atomic.Uint64

	mu       sync.RWMutex
	sessions map[string]*teaConn
}

// NewServer creates a teabridge Server.
func NewServer(opts Options) *Server {
	if opts.SocketPath == "" {
		opts.SocketPath = DefaultSocketPath()
	}
	fn := opts.PeerUIDFn
	if fn == nil {
		fn = defaultPeerUID
	}
	return &Server{
		opts:      opts,
		peerUIDFn: fn,
		myUID:     uint32(os.Getuid()),
		sessions:  make(map[string]*teaConn),
	}
}

// SocketPath returns the listening Unix socket path.
func (s *Server) SocketPath() string {
	return s.opts.SocketPath
}

// Start creates the 0700 parent directory, listens on the 0600 socket, and accepts connections.
func (s *Server) Start(ctx context.Context) error {
	dir := filepath.Dir(s.opts.SocketPath)
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrSymlinkRefused
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	} else {
		return err
	}

	if info, err := os.Lstat(s.opts.SocketPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrSymlinkRefused
		}
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("teabridge: refusing to remove non-socket path %s", s.opts.SocketPath)
		}
		if err := os.Remove(s.opts.SocketPath); err != nil {
			return err
		}
	}

	addr, err := net.ResolveUnixAddr("unix", s.opts.SocketPath)
	if err != nil {
		return err
	}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return err
	}
	if err := os.Chmod(s.opts.SocketPath, 0o600); err != nil {
		_ = ln.Close()
		return err
	}
	s.ln = ln

	go func() {
		<-ctx.Done()
		_ = s.Close()
	}()
	go s.acceptLoop(ctx)
	return nil
}

// Close shuts down the listener, closes active tea connections, and removes the socket file.
func (s *Server) Close() error {
	var err error
	s.closeOnce.Do(func() {
		if s.ln != nil {
			err = s.ln.Close()
		}
		s.mu.Lock()
		for k, tc := range s.sessions {
			_ = tc.conn.Close()
			tc.failAllPending()
			delete(s.sessions, k)
		}
		s.mu.Unlock()
		_ = os.Remove(s.opts.SocketPath)
	})
	return err
}

func (s *Server) acceptLoop(ctx context.Context) {
	for {
		conn, err := s.ln.AcceptUnix()
		if err != nil {
			return
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *Server) handleConn(ctx context.Context, conn *net.UnixConn) {
	defer conn.Close()

	peerUID, err := s.peerUIDFn(conn)
	if err != nil || peerUID != s.myUID {
		return
	}

	_ = conn.SetReadDeadline(time.Now().Add(helloReadTimeout))
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), maxBridgeLineBytes)
	if !sc.Scan() {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	var hello HelloMessage
	if err := json.Unmarshal(bytes.TrimSpace(sc.Bytes()), &hello); err != nil {
		return
	}
	if hello.Type != "hello" || hello.Protocol != 1 || (hello.HCTerminalID == "" && hello.SessionID == "") {
		return
	}

	key := "tea:" + hello.SessionID
	if tid := strings.TrimSpace(hello.HCTerminalID); tid != "" {
		key = "hc:" + tid
	}
	status := hello.Status
	if status == "" {
		status = "idle"
	}

	tc := &teaConn{
		id:   s.nextConn.Add(1),
		key:  key,
		conn: conn,
		snap: SessionSnapshot{
			Key:                 key,
			HCTerminalID:        strings.TrimSpace(hello.HCTerminalID),
			PID:                 hello.PID,
			Cwd:                 hello.Cwd,
			SessionID:           hello.SessionID,
			SessionFile:         hello.SessionFile,
			SessionName:         hello.SessionName,
			LeafID:              hello.LeafID,
			Model:               hello.Model,
			ThinkingLevel:       hello.ThinkingLevel,
			Status:              status,
			PendingInteractions: hello.PendingInteractions,
		},
		pending: make(map[string]chan json.RawMessage),
	}

	s.mu.Lock()
	old := s.sessions[key]
	s.sessions[key] = tc
	s.mu.Unlock()
	if old != nil {
		_ = old.conn.Close()
		old.failAllPending()
	}

	if s.opts.OnBind != nil {
		s.opts.OnBind(tc.snapshot())
	}

	defer func() {
		tc.failAllPending()
		removed := false
		s.mu.Lock()
		if cur, ok := s.sessions[key]; ok && cur.id == tc.id {
			delete(s.sessions, key)
			removed = true
		}
		s.mu.Unlock()
		if removed && s.opts.OnUnbind != nil {
			s.opts.OnUnbind(key)
		}
	}()

	for sc.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var env struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(line, &env); err != nil || env.Type == "" {
			continue
		}
		if (env.Type == "cmd_result" || env.Type == "models_list") && env.ID != "" {
			tc.pendMu.Lock()
			ch, ok := tc.pending[env.ID]
			if ok {
				delete(tc.pending, env.ID)
			}
			tc.pendMu.Unlock()
			if ok {
				ch <- append([]byte(nil), line...)
				close(ch)
			}
			continue
		}

		s.applyEventToSnapshot(tc, env.Type, line)
		if s.opts.OnEvent != nil {
			s.opts.OnEvent(Event{
				Key:     key,
				Type:    env.Type,
				Payload: append([]byte(nil), line...),
			})
		}
	}
}

func (s *Server) applyEventToSnapshot(tc *teaConn, typ string, raw []byte) {
	tc.snapMu.Lock()
	defer tc.snapMu.Unlock()
	switch typ {
	case "session_meta":
		var m struct {
			SessionID     string     `json:"sessionId"`
			SessionFile   string     `json:"sessionFile"`
			SessionName   string     `json:"sessionName"`
			Cwd           string     `json:"cwd"`
			LeafID        string     `json:"leafId"`
			Model         *ModelInfo `json:"model"`
			ThinkingLevel string     `json:"thinkingLevel"`
		}
		if json.Unmarshal(raw, &m) == nil {
			if m.SessionID != "" {
				tc.snap.SessionID = m.SessionID
			}
			if m.SessionFile != "" {
				tc.snap.SessionFile = m.SessionFile
			}
			tc.snap.SessionName = m.SessionName
			if m.Cwd != "" {
				tc.snap.Cwd = m.Cwd
			}
			if m.LeafID != "" {
				tc.snap.LeafID = m.LeafID
			}
			if m.Model != nil {
				tc.snap.Model = m.Model
			}
			if m.ThinkingLevel != "" {
				tc.snap.ThinkingLevel = m.ThinkingLevel
			}
		}
	case "agent_state":
		var st struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &st) == nil && st.Status != "" {
			tc.snap.Status = st.Status
		}
	case "turn_settled":
		var ts struct {
			LeafID string `json:"leafId"`
		}
		if json.Unmarshal(raw, &ts) == nil && ts.LeafID != "" {
			tc.snap.LeafID = ts.LeafID
		}
		tc.snap.Status = "idle"
	case "interaction_open":
		var ioMsg struct {
			Request json.RawMessage `json:"request"`
		}
		if json.Unmarshal(raw, &ioMsg) == nil && len(ioMsg.Request) > 0 {
			reqID := extractRequestID(ioMsg.Request)
			filtered := tc.snap.PendingInteractions[:0]
			for _, existing := range tc.snap.PendingInteractions {
				if reqID == "" || extractRequestID(existing) != reqID {
					filtered = append(filtered, existing)
				}
			}
			tc.snap.PendingInteractions = append(filtered, append([]byte(nil), ioMsg.Request...))
			tc.snap.Status = "blocked"
		}
	case "interaction_closed":
		var icMsg struct {
			RequestID string `json:"requestId"`
		}
		if json.Unmarshal(raw, &icMsg) == nil && icMsg.RequestID != "" {
			filtered := tc.snap.PendingInteractions[:0]
			for _, existing := range tc.snap.PendingInteractions {
				if extractRequestID(existing) != icMsg.RequestID {
					filtered = append(filtered, existing)
				}
			}
			tc.snap.PendingInteractions = filtered
		}
	}
}

func extractRequestID(raw json.RawMessage) string {
	var r struct {
		RequestID string `json:"requestId"`
	}
	_ = json.Unmarshal(raw, &r)
	return r.RequestID
}

// Sessions returns snapshots of all connected tea instances.
func (s *Server) Sessions() []SessionSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SessionSnapshot, 0, len(s.sessions))
	for _, tc := range s.sessions {
		out = append(out, tc.snapshot())
	}
	return out
}

// Get returns a snapshot for the given session key ("hc:<addr>" or "tea:<sessionId>").
func (s *Server) Get(key string) (SessionSnapshot, bool) {
	s.mu.RLock()
	tc, ok := s.sessions[key]
	s.mu.RUnlock()
	if !ok {
		return SessionSnapshot{}, false
	}
	return tc.snapshot(), true
}

// SendCommand sends an NDJSON command map to the connected tea process and waits for cmd_result/models_list.
func (s *Server) SendCommand(ctx context.Context, key string, cmd map[string]any) (json.RawMessage, error) {
	s.mu.RLock()
	tc, ok := s.sessions[key]
	s.mu.RUnlock()
	if !ok {
		return nil, ErrSessionNotFound
	}

	id := fmt.Sprintf("cmd-%d", s.nextCmd.Add(1))
	payloadMap := make(map[string]any, len(cmd)+1)
	for k, v := range cmd {
		payloadMap[k] = v
	}
	payloadMap["id"] = id

	raw, err := json.Marshal(payloadMap)
	if err != nil {
		return nil, err
	}

	respCh := make(chan json.RawMessage, 1)
	tc.pendMu.Lock()
	if tc.closed {
		tc.pendMu.Unlock()
		return nil, ErrSessionNotFound
	}
	tc.pending[id] = respCh
	tc.pendMu.Unlock()

	if err := tc.writeLine(raw); err != nil {
		tc.pendMu.Lock()
		delete(tc.pending, id)
		tc.pendMu.Unlock()
		return nil, err
	}

	select {
	case res, ok := <-respCh:
		if !ok {
			return nil, ErrSessionNotFound
		}
		return res, nil
	case <-ctx.Done():
		tc.pendMu.Lock()
		delete(tc.pending, id)
		tc.pendMu.Unlock()
		return nil, ctx.Err()
	}
}
