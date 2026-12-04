//go:build js && wasm

package main

import (
	"context"
	"errors"
	"net"
	"sync"
	"syscall/js"
	"time"
)

type wsAddr string

func (a wsAddr) Network() string { return "websocket" }
func (a wsAddr) String() string  { return string(a) }

type jsWS struct {
	ws     js.Value
	url    string
	readCh chan []byte
	buf    []byte
	mu     sync.Mutex
	closed bool
	done   chan struct{}
}

func dialWS(ctx context.Context, url string) (net.Conn, error) {
	ws := js.Global().Get("WebSocket").New(url)
	ws.Set("binaryType", "arraybuffer")
	c := &jsWS{ws: ws, url: url, readCh: make(chan []byte, 32), done: make(chan struct{})}

	openCh := make(chan error, 1)
	ws.Set("onopen", js.FuncOf(func(this js.Value, args []js.Value) any {
		select {
		case openCh <- nil:
		default:
		}
		return nil
	}))
	ws.Set("onerror", js.FuncOf(func(this js.Value, args []js.Value) any {
		select {
		case openCh <- errors.New("websocket error"):
		default:
		}
		c.Close()
		return nil
	}))
	ws.Set("onclose", js.FuncOf(func(this js.Value, args []js.Value) any {
		c.Close()
		return nil
	}))
	ws.Set("onmessage", js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) == 0 {
			return nil
		}
		data := args[0].Get("data")
		var b []byte
		if data.Type() == js.TypeString {
			b = []byte(data.String())
		} else {
			// ArrayBuffer
			uint8 := js.Global().Get("Uint8Array").New(data)
			n := uint8.Length()
			b = make([]byte, n)
			js.CopyBytesToGo(b, uint8)
		}
		if len(b) == 0 || b[len(b)-1] != '\n' {
			b = append(b, '\n')
		}
		select {
		case c.readCh <- b:
		case <-c.done:
		}
		return nil
	}))

	select {
	case err := <-openCh:
		if err != nil {
			c.Close()
			return nil, err
		}
	case <-ctx.Done():
		c.Close()
		return nil, ctx.Err()
	case <-time.After(8 * time.Second):
		c.Close()
		return nil, errors.New("websocket open timeout")
	}
	return c, nil
}

func (c *jsWS) Read(p []byte) (int, error) {
	if len(c.buf) > 0 {
		n := copy(p, c.buf)
		c.buf = c.buf[n:]
		return n, nil
	}
	select {
	case b, ok := <-c.readCh:
		if !ok {
			return 0, errors.New("websocket closed")
		}
		n := copy(p, b)
		c.buf = b[n:]
		return n, nil
	case <-c.done:
		return 0, errors.New("websocket closed")
	}
}

func (c *jsWS) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, errors.New("websocket closed")
	}
	// Send as a text frame (line protocol).
	c.ws.Call("send", string(p))
	return len(p), nil
}

func (c *jsWS) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	close(c.done)
	c.ws.Call("close")
	return nil
}

func (c *jsWS) LocalAddr() net.Addr                { return wsAddr("local") }
func (c *jsWS) RemoteAddr() net.Addr               { return wsAddr(c.url) }
func (c *jsWS) SetDeadline(time.Time) error        { return nil }
func (c *jsWS) SetReadDeadline(time.Time) error    { return nil }
func (c *jsWS) SetWriteDeadline(time.Time) error   { return nil }
