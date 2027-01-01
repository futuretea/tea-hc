package hcclient

import "context"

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
