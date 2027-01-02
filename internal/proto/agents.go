package proto

// AgentCapability advertises an installed or supported coding agent on the host.
type AgentCapability struct {
	Name              string   `json:"name"`
	Available         bool     `json:"available"`
	Protocol          string   `json:"protocol"` // "hc-bridge" | "cli-json" | "acp"
	DefaultBackend    string   `json:"defaultBackend,omitempty"`
	SupportedBackends []string `json:"supportedBackends,omitempty"`
	SupportsSession   bool     `json:"supportsSession"`
	SupportsApproval  bool     `json:"supportsApproval"`
}

// AgentAskParams invokes a non-interactive coding agent adapter on the host daemon.
type AgentAskParams struct {
	Agent      string  `json:"agent"`
	Prompt     string  `json:"prompt"`
	Cwd        string  `json:"cwd,omitempty"`
	SessionID  string  `json:"sessionId,omitempty"`
	Model      string  `json:"model,omitempty"`
	TimeoutSec float64 `json:"timeoutSec,omitempty"`
}

// AgentAskResult returns the unified structured output from a host agent turn.
type AgentAskResult struct {
	Agent             string `json:"agent"`
	Status            string `json:"status"` // "settled" | "pending_interaction" | "error" | "timed_out" | "canceled"
	SessionID         string `json:"sessionId,omitempty"`
	Reply             string `json:"reply"`
	Error             string `json:"error,omitempty"`
	ExitCode          int    `json:"exitCode,omitempty"`
	Kept              bool   `json:"kept,omitempty"`
	ApprovalSupported bool   `json:"approvalSupported"`
	Protocol          string `json:"protocol,omitempty"`
	RequestID         string `json:"requestId,omitempty"`
	PendingDetail     string `json:"pendingDetail,omitempty"`
}
