package proto

// TerminalReadParams requests screen or scrollback text from an hc terminal.
type TerminalReadParams struct {
	SessionID string `json:"sessionId"`
	Lines     int    `json:"lines,omitempty"`
}

// TerminalReadResult returns clean terminal screen/scrollback text.
type TerminalReadResult struct {
	Text      string `json:"text"`
	Complete  bool   `json:"complete"`
	How       string `json:"how"`
	Why       string `json:"why,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// TerminalSendParams sends text input to an hc terminal via terminal.send.
type TerminalSendParams struct {
	SessionID  string  `json:"sessionId"`
	Text       string  `json:"text"`
	Force      bool    `json:"force,omitempty"`
	If         string  `json:"if,omitempty"` // "idle" | "working"
	Wait       bool    `json:"wait,omitempty"`
	TimeoutSec float64 `json:"timeoutSec,omitempty"`
}

// TerminalSendResult describes the outcome of terminal.send.
type TerminalSendResult struct {
	Started *bool               `json:"started,omitempty"`
	Status  string              `json:"status,omitempty"`
	Turn    uint64              `json:"turn"`
	Wait    *TerminalWaitResult `json:"wait,omitempty"`
}

// TerminalKeysParams sends named key strokes (enter, esc, ctrl+c, ...) to an hc terminal.
type TerminalKeysParams struct {
	SessionID string   `json:"sessionId"`
	Keys      []string `json:"keys"`
}

// TerminalKeysResult reports terminal state after terminal.keys.
type TerminalKeysResult struct {
	Status string `json:"status,omitempty"`
	Turn   uint64 `json:"turn"`
}

// TerminalInterruptParams interrupts a running hc terminal.
type TerminalInterruptParams struct {
	SessionID  string  `json:"sessionId"`
	TimeoutSec float64 `json:"timeoutSec,omitempty"`
}

// TerminalInterruptResult reports which interrupt key was sent and the resulting outcome.
type TerminalInterruptResult struct {
	Key     string `json:"key"`
	Outcome string `json:"outcome"`
}

// TerminalWaitParams waits for an hc terminal to settle, exit, or emit matching output.
type TerminalWaitParams struct {
	SessionID  string  `json:"sessionId"`
	Output     string  `json:"output,omitempty"`
	TimeoutSec float64 `json:"timeoutSec,omitempty"`
}

// TerminalWaitResult reports why terminal.wait returned.
type TerminalWaitResult struct {
	Terminal string `json:"terminal"`
	Ended    bool   `json:"ended"`
	ExitCode *int   `json:"exitCode,omitempty"`
	Signal   *int   `json:"signal,omitempty"`
	Reason   string `json:"reason"`
	Status   string `json:"status,omitempty"`
	Turn     uint64 `json:"turn"`
}

// HostExecParams executes a one-shot command on the host via hc machine.exec.
type HostExecParams struct {
	Argv        []string          `json:"argv,omitempty"`
	Line        string            `json:"line,omitempty"`
	Cwd         string            `json:"cwd,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	InputBase64 string            `json:"inputBase64,omitempty"`
	TimeoutSec  float64           `json:"timeoutSec,omitempty"`
}

// HostExecResult returns bounded one-shot command output and exit metadata.
type HostExecResult struct {
	ExitCode     *int   `json:"exitCode,omitempty"`
	Signal       *int   `json:"signal,omitempty"`
	Ms           uint64 `json:"ms"`
	StdoutBase64 string `json:"stdoutBase64,omitempty"`
	StderrBase64 string `json:"stderrBase64,omitempty"`
	TimedOut     bool   `json:"timedOut,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
}
