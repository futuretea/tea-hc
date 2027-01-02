package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
)

// ModelInfo describes a Tea/Pi model entry shared across teabridge and proto DTOs.
type ModelInfo struct {
	Provider  string `json:"provider"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Reasoning bool   `json:"reasoning,omitempty"`
}

const (
	PTYSubData   byte = 0
	PTYSubResize byte = 1
	PTYSubClose  byte = 2

	PTYHeaderSize = 5
)

var ErrInvalidPTYFrame = errors.New("proto: invalid PTY frame")

type RPCError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Envelope struct {
	Type   string          `json:"type"`
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
	Event  string          `json:"event,omitempty"`
	Seq    uint64          `json:"seq,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// TerminalStatus mirrors herdr-core's OSC 7501 terminal status record.
type TerminalStatus struct {
	State    string `json:"state"` // "idle" | "working" | "done" | "blocked" | "error"
	Kind     string `json:"kind,omitempty"` // "permission" | "question" | "auth"
	App      string `json:"app,omitempty"`
	Title    string `json:"title,omitempty"`
	Msg      string `json:"msg,omitempty"`
	Progress *uint8 `json:"progress,omitempty"`
}

type SessionItem struct {
	ID                  string            `json:"id"`
	Kind                string            `json:"kind"` // "tea" | "terminal"
	HCTerminalID        string            `json:"hcTerminalId,omitempty"`
	Title               string            `json:"title"`
	Cwd                 string            `json:"cwd"`
	Cols                uint16            `json:"cols,omitempty"`
	Rows                uint16            `json:"rows,omitempty"`
	Status              string            `json:"status"` // "idle" | "running" | "blocked" | "exited"
	HCStatus            *TerminalStatus   `json:"hcStatus,omitempty"`
	Keep                bool              `json:"keep,omitempty"`
	HasPTY              bool              `json:"hasPty"`
	TeaBound            bool              `json:"teaBound"`
	SessionID           string            `json:"sessionId,omitempty"`
	SessionFile         string            `json:"sessionFile,omitempty"`
	SessionName         string            `json:"sessionName,omitempty"`
	LeafID              string            `json:"leafId,omitempty"`
	Model               *ModelInfo        `json:"model,omitempty"`
	ThinkingLevel       string            `json:"thinkingLevel,omitempty"`
	PendingInteractions []json.RawMessage `json:"pendingInteractions,omitempty"`
}

type HostInfo struct {
	HostID          string            `json:"hostId"`
	Hostname        string            `json:"hostname"`
	HCConnected     bool              `json:"hcConnected"`
	HCVersion       string            `json:"hcVersion,omitempty"`
	TeaCount        int               `json:"teaCount"`
	TerminalCount   int               `json:"terminalCount"`
	FinishedCount   int               `json:"finishedCount,omitempty"`
	ActiveTasks     int               `json:"activeTasks,omitempty"`
	ActiveClients   int               `json:"activeClients,omitempty"`
	Version         string            `json:"version"`
	Role            string            `json:"role,omitempty"`
	TokenID         string            `json:"tokenId,omitempty"`
	Capabilities    []string          `json:"capabilities,omitempty"`
	AllowedRoots    []string          `json:"allowedRoots,omitempty"`
	AvailableAgents []AgentCapability `json:"availableAgents,omitempty"`
}

type SessionsListParams struct {
	All bool `json:"all,omitempty"`
}

type SessionCreateParams struct {
	Cwd  string   `json:"cwd"`
	Kind string   `json:"kind"` // "tea" | "shell"
	Name string   `json:"name,omitempty"`
	Argv []string `json:"argv,omitempty"`
	Line string   `json:"line,omitempty"`
}

type SessionIDParams struct {
	SessionID string `json:"sessionId"`
	Remove    bool   `json:"remove,omitempty"`
}

type SessionHistoryParams struct {
	SessionID    string `json:"sessionId"`
	BeforeCursor string `json:"beforeCursor,omitempty"`
	Limit        int    `json:"limit,omitempty"`
}

type SessionPromptParams struct {
	SessionID string `json:"sessionId"`
	Text      string `json:"text"`
	DeliverAs string `json:"deliverAs,omitempty"`
}

type InteractionRespondParams struct {
	SessionID string          `json:"sessionId"`
	RequestID string          `json:"requestId"`
	Response  json.RawMessage `json:"response"`
}

type SetModelParams struct {
	SessionID string `json:"sessionId"`
	Provider  string `json:"provider"`
	ModelID   string `json:"modelId"`
}

type SetThinkingParams struct {
	SessionID string `json:"sessionId"`
	Level     string `json:"level"`
}

type TerminalAttachParams struct {
	SessionID string `json:"sessionId"`
	Cols      uint16 `json:"cols"`
	Rows      uint16 `json:"rows"`
	History   int    `json:"history,omitempty"`
}

type TerminalAttachResult struct {
	TermChannelID uint32 `json:"termChannelId"`
	Cols          uint16 `json:"cols"`
	Rows          uint16 `json:"rows"`
}

type TerminalResizeParams struct {
	TermChannelID uint32 `json:"termChannelId"`
	Cols          uint16 `json:"cols"`
	Rows          uint16 `json:"rows"`
}

type TerminalDetachParams struct {
	TermChannelID uint32 `json:"termChannelId"`
}

// EncodePTYFrame packs [termChannelID:4B BE][subType:1B][payload].
func EncodePTYFrame(termChanID uint32, subType byte, payload []byte) []byte {
	out := make([]byte, PTYHeaderSize+len(payload))
	binary.BigEndian.PutUint32(out[0:4], termChanID)
	out[4] = subType
	copy(out[PTYHeaderSize:], payload)
	return out
}

// DecodePTYFrame unpacks [termChannelID:4B BE][subType:1B][payload].
func DecodePTYFrame(raw []byte) (uint32, byte, []byte, error) {
	if len(raw) < PTYHeaderSize {
		return 0, 0, nil, ErrInvalidPTYFrame
	}
	sub := raw[4]
	if sub > PTYSubClose {
		return 0, 0, nil, ErrInvalidPTYFrame
	}
	return binary.BigEndian.Uint32(raw[0:4]), sub, raw[PTYHeaderSize:], nil
}

// EncodePTYResize encodes cols/rows as big-endian uint16 pair.
func EncodePTYResize(cols, rows uint16) []byte {
	var b [4]byte
	binary.BigEndian.PutUint16(b[0:2], cols)
	binary.BigEndian.PutUint16(b[2:4], rows)
	return b[:]
}

// DecodePTYResize decodes cols/rows from a 4-byte resize payload.
func DecodePTYResize(payload []byte) (uint16, uint16, error) {
	if len(payload) != 4 {
		return 0, 0, ErrInvalidPTYFrame
	}
	return binary.BigEndian.Uint16(payload[0:2]), binary.BigEndian.Uint16(payload[2:4]), nil
}
