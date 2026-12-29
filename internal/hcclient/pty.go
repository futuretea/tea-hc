package hcclient

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"sync"
)

// PTYStream represents an interactive framed terminal.attach session with continuous CREDIT replenishment.
type PTYStream struct {
	conn      net.Conn
	channel   uint32
	dataCh    chan []byte
	ctx       context.Context
	cancel    context.CancelFunc
	wmu       sync.Mutex
	closeOnce sync.Once
}

// Attach attaches interactively to an hc terminal and starts streaming live ANSI output.
func (c *Client) Attach(ctx context.Context, address string, cols, rows uint16, history int) (*PTYStream, Terminal, error) {
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	var attachRes struct {
		Channel  uint32   `json:"channel"`
		Terminal Terminal `json:"terminal"`
	}
	conn, br, err := c.openFramedRPC(ctx, "terminal.attach", map[string]any{
		"terminal": address,
		"cols":     cols,
		"rows":     rows,
		"history":  history,
		"observe":  false,
	}, &attachRes)
	if err != nil {
		return nil, Terminal{}, err
	}
	if attachRes.Channel == 0 {
		_ = conn.Close()
		return nil, Terminal{}, fmt.Errorf("hcclient: terminal.attach returned channel 0")
	}

	pctx, cancel := context.WithCancel(ctx)
	stream := &PTYStream{
		conn:    conn,
		channel: attachRes.Channel,
		dataCh:  make(chan []byte, 128),
		ctx:     pctx,
		cancel:  cancel,
	}
	go func() {
		<-pctx.Done()
		_ = stream.Close()
	}()
	go stream.readLoop(br)
	return stream, attachRes.Terminal, nil
}

func (p *PTYStream) readLoop(br *bufio.Reader) {
	defer close(p.dataCh)
	defer p.Close()
	for {
		f, err := ReadFrame(br)
		if err != nil {
			return
		}
		if f.Channel != p.channel {
			continue
		}
		if f.Type == FrameClose {
			return
		}
		if f.Type != FrameData || len(f.Payload) == 0 {
			continue
		}
		// Replenish byte credit immediately so hc never stalls at its 256 KiB window.
		p.wmu.Lock()
		_, werr := p.conn.Write(EncodeFrame(p.channel, FrameCredit, EncodeCredit(uint32(len(f.Payload)))))
		p.wmu.Unlock()
		if werr != nil {
			return
		}
		select {
		case p.dataCh <- f.Payload:
		case <-p.ctx.Done():
			return
		}
	}
}

// Data returns the incoming ANSI byte stream channel.
func (p *PTYStream) Data() <-chan []byte {
	return p.dataCh
}

// WriteInput sends raw terminal keystroke bytes to hc.
func (p *PTYStream) WriteInput(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_, err := p.conn.Write(EncodeFrame(p.channel, FrameData, data))
	return err
}

// Resize sends a FrameResize (cols, rows as u16 LE) to hc.
func (p *PTYStream) Resize(cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return nil
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_, err := p.conn.Write(EncodeFrame(p.channel, FrameResize, EncodeResize(cols, rows)))
	return err
}

// Close sends FrameClose and closes the underlying hc socket.
func (p *PTYStream) Close() error {
	var closeErr error
	p.closeOnce.Do(func() {
		p.cancel()
		p.wmu.Lock()
		_, _ = p.conn.Write(EncodeFrame(p.channel, FrameClose, nil))
		p.wmu.Unlock()
		closeErr = p.conn.Close()
	})
	return closeErr
}
