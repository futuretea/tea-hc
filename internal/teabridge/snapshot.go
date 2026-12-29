package teabridge

import (
	"encoding/json"

	"github.com/futuretea/tea-hc/internal/proto"
)

// ModelInfo aliases proto.ModelInfo so internal/proto remains a zero-dependency leaf.
type ModelInfo = proto.ModelInfo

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

func (s *Server) applyEventToSnapshot(tc *teaConn, typ string, raw []byte) {
	tc.snapMu.Lock()
	defer tc.snapMu.Unlock()
	switch typ {
	case "session_meta":
		applySessionMeta(&tc.snap, raw)
	case "agent_state":
		applyAgentState(&tc.snap, raw)
	case "turn_settled":
		applyTurnSettled(&tc.snap, raw)
	case "interaction_open":
		applyInteractionOpen(&tc.snap, raw)
	case "interaction_closed":
		applyInteractionClosed(&tc.snap, raw)
	}
}

func applySessionMeta(snap *SessionSnapshot, raw []byte) {
	var m struct {
		SessionID     string     `json:"sessionId"`
		SessionFile   string     `json:"sessionFile"`
		SessionName   string     `json:"sessionName"`
		Cwd           string     `json:"cwd"`
		LeafID        string     `json:"leafId"`
		Model         *ModelInfo `json:"model"`
		ThinkingLevel string     `json:"thinkingLevel"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	if m.SessionID != "" {
		snap.SessionID = m.SessionID
	}
	if m.SessionFile != "" {
		snap.SessionFile = m.SessionFile
	}
	snap.SessionName = m.SessionName
	if m.Cwd != "" {
		snap.Cwd = m.Cwd
	}
	if m.LeafID != "" {
		snap.LeafID = m.LeafID
	}
	if m.Model != nil {
		snap.Model = m.Model
	}
	if m.ThinkingLevel != "" {
		snap.ThinkingLevel = m.ThinkingLevel
	}
}

func applyAgentState(snap *SessionSnapshot, raw []byte) {
	var st struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(raw, &st) == nil && st.Status != "" {
		snap.Status = st.Status
	}
}

func applyTurnSettled(snap *SessionSnapshot, raw []byte) {
	var ts struct {
		LeafID string `json:"leafId"`
	}
	if json.Unmarshal(raw, &ts) == nil && ts.LeafID != "" {
		snap.LeafID = ts.LeafID
	}
	snap.Status = "idle"
}

func applyInteractionOpen(snap *SessionSnapshot, raw []byte) {
	var ioMsg struct {
		Request json.RawMessage `json:"request"`
	}
	if json.Unmarshal(raw, &ioMsg) != nil || len(ioMsg.Request) == 0 {
		return
	}
	reqID := extractRequestID(ioMsg.Request)
	filtered := snap.PendingInteractions[:0]
	for _, existing := range snap.PendingInteractions {
		if reqID == "" || extractRequestID(existing) != reqID {
			filtered = append(filtered, existing)
		}
	}
	snap.PendingInteractions = append(filtered, append([]byte(nil), ioMsg.Request...))
	snap.Status = "blocked"
}

func applyInteractionClosed(snap *SessionSnapshot, raw []byte) {
	var icMsg struct {
		RequestID string `json:"requestId"`
	}
	if json.Unmarshal(raw, &icMsg) != nil || icMsg.RequestID == "" {
		return
	}
	filtered := snap.PendingInteractions[:0]
	for _, existing := range snap.PendingInteractions {
		if extractRequestID(existing) != icMsg.RequestID {
			filtered = append(filtered, existing)
		}
	}
	snap.PendingInteractions = filtered
}

func extractRequestID(raw json.RawMessage) string {
	var r struct {
		RequestID string `json:"requestId"`
	}
	_ = json.Unmarshal(raw, &r)
	return r.RequestID
}
