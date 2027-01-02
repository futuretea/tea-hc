package hcclient

import (
	"context"
	"encoding/json"
)

// ReadTerminal reads clean screen or scrollback text via hc terminal.read.
func (c *Client) ReadTerminal(ctx context.Context, params ReadParams) (ReadResult, error) {
	var res ReadResult
	if err := c.callUnary(ctx, "terminal.read", params, &res); err != nil {
		return ReadResult{}, err
	}
	return res, nil
}

// SendTerminal sends text input to a terminal via hc terminal.send.
func (c *Client) SendTerminal(ctx context.Context, params SendParams) (SendResult, error) {
	var res SendResult
	if err := c.callUnary(ctx, "terminal.send", params, &res); err != nil {
		return SendResult{}, err
	}
	return res, nil
}

// KeysTerminal sends named key presses via hc terminal.keys.
func (c *Client) KeysTerminal(ctx context.Context, params KeysParams) (KeysResult, error) {
	var res KeysResult
	if err := c.callUnary(ctx, "terminal.keys", params, &res); err != nil {
		return KeysResult{}, err
	}
	return res, nil
}

// InterruptTerminal interrupts a running terminal via hc terminal.interrupt.
func (c *Client) InterruptTerminal(ctx context.Context, params InterruptParams) (InterruptResult, error) {
	var res InterruptResult
	if err := c.callUnary(ctx, "terminal.interrupt", params, &res); err != nil {
		return InterruptResult{}, err
	}
	return res, nil
}

// WaitTerminal waits for terminal status change, exit, or output match via hc terminal.wait.
func (c *Client) WaitTerminal(ctx context.Context, params WaitParams) (WaitResult, error) {
	var res WaitResult
	if err := c.callUnary(ctx, "terminal.wait", params, &res); err != nil {
		return WaitResult{}, err
	}
	return res, nil
}

// Exec runs a one-shot command on the host via hc machine.exec.
func (c *Client) Exec(ctx context.Context, params ExecParams) (ExecResult, error) {
	var res ExecResult
	if err := c.callUnary(ctx, "machine.exec", params, &res); err != nil {
		return ExecResult{}, err
	}
	return res, nil
}

// RemoveTerminal deletes a finished terminal record via hc terminal.rm.
func (c *Client) RemoveTerminal(ctx context.Context, address string) error {
	return c.callUnary(ctx, "terminal.rm", map[string]any{"terminal": address}, nil)
}

// GetTerminal fetches one live or finished terminal's facts via hc terminal.get.
func (c *Client) GetTerminal(ctx context.Context, address string) (Terminal, error) {
	var raw json.RawMessage
	if err := c.callUnary(ctx, "terminal.get", map[string]any{"terminal": address}, &raw); err != nil {
		return Terminal{}, err
	}
	var wrapped struct {
		Terminal Terminal `json:"terminal"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Terminal.Address != "" {
		return wrapped.Terminal, nil
	}
	var flat Terminal
	if err := json.Unmarshal(raw, &flat); err != nil {
		return Terminal{}, err
	}
	return flat, nil
}

// ServerStatus queries herdr-core's version, holder, and live/finished counts via server.status.
func (c *Client) ServerStatus(ctx context.Context) (ServerStatusResult, error) {
	var res ServerStatusResult
	if err := c.callUnary(ctx, "server.status", nil, &res); err != nil {
		return ServerStatusResult{}, err
	}
	return res, nil
}
