package boardsrv

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"wifichat/pkg/board"
)

// Client is one connection to a boardsrv room. It implements board.Board.
type Client struct {
	addr string
	room string
	id   string
	role Role

	mu       sync.Mutex
	conn     net.Conn
	w        *bufio.Writer
	hello    Hello
	helloed  bool
	closed   bool
	last     []byte
	inbox    []board.Frame
	boards   map[string]board.Frame // id -> latest, including own
	readDone chan struct{}
	helloCh  chan error
}

// DialOptions configures a client connection.
type DialOptions struct {
	Addr string
	Room string
	ID   string
	Role Role
	// Dial, if set, opens the transport (TCP by default). The web client
	// supplies a WebSocket connection here.
	Dial func(ctx context.Context, addr string) (net.Conn, error)
}

// Dial connects as a writer (a chatting client) and completes the handshake.
func Dial(addr, room, id string) (*Client, error) {
	return DialOpts(context.Background(), DialOptions{Addr: addr, Room: room, ID: id, Role: RoleWriter})
}

// DialViewer connects as a read-only observer that does not occupy a slot.
func DialViewer(addr, room, id string) (*Client, error) {
	return DialOpts(context.Background(), DialOptions{Addr: addr, Room: room, ID: id, Role: RoleViewer})
}

// DialOpts connects with the given options and waits for the handshake OK,
// which includes the server-announced frame length.
func DialOpts(ctx context.Context, opts DialOptions) (*Client, error) {
	if opts.Addr == "" {
		opts.Addr = "127.0.0.1:7480"
	}
	if opts.Room == "" {
		return nil, fmt.Errorf("boardsrv: room is required")
	}
	if opts.ID == "" {
		opts.ID = newClientID()
	}
	if opts.Role == "" {
		opts.Role = RoleWriter
	}
	if err := validateToken("room", opts.Room, maxRoomLen); err != nil {
		return nil, fmt.Errorf("boardsrv: %w", err)
	}
	if err := validateToken("clientID", opts.ID, maxIDLen); err != nil {
		return nil, fmt.Errorf("boardsrv: %w", err)
	}
	c := &Client{
		addr:     opts.Addr,
		room:     opts.Room,
		id:       opts.ID,
		role:     opts.Role,
		boards:   make(map[string]board.Frame),
		readDone: make(chan struct{}),
		helloCh:  make(chan error, 1),
	}
	dial := opts.Dial
	if dial == nil {
		dial = defaultDial
	}
	if ctx == nil {
		ctx = context.Background()
	}
	conn, err := dial(ctx, c.addr)
	if err != nil {
		return nil, fmt.Errorf("boardsrv: dial %s: %w", c.addr, err)
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	c.conn = conn
	c.w = bufio.NewWriter(conn)
	go c.readLoop(conn)

	if err := c.writeLine(formatJoin(c.room, c.id, c.role)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case err := <-c.helloCh:
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
	case <-ctx.Done():
		_ = conn.Close()
		return nil, ctx.Err()
	case <-timer.C:
		_ = conn.Close()
		return nil, fmt.Errorf("boardsrv: handshake timeout to %s", c.addr)
	}
	return c, nil
}

func defaultDial(ctx context.Context, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	return d.DialContext(ctx, "tcp", addr)
}

func (c *Client) ID() string      { return c.id }
func (c *Client) Room() string    { return c.room }
func (c *Client) Addr() string    { return c.addr }
func (c *Client) Role() Role      { return c.role }
func (c *Client) Hello() Hello    { c.mu.Lock(); defer c.mu.Unlock(); return c.hello }
func (c *Client) Name() string    { return "tcp:" + c.addr + "/" + c.room }
func (c *Client) FrameLen() int   { c.mu.Lock(); defer c.mu.Unlock(); return c.hello.FrameLen }
func (c *Client) MaxSlots() int   { return 1 }
func (c *Client) RecommendedDwell() time.Duration        { return 20 * time.Millisecond }
func (c *Client) RecommendedScanInterval() time.Duration { return 15 * time.Millisecond }

func (c *Client) readLoop(conn net.Conn) {
	defer close(c.readDone)
	br := bufio.NewReaderSize(conn, maxLineBytes)
	for {
		line, err := readLine(br)
		if err != nil {
			if err != io.EOF && !c.isClosed() {
				c.signalHello(fmt.Errorf("boardsrv: read: %w", err))
			}
			_ = conn.Close()
			return
		}
		if line == "" {
			continue
		}
		c.handleLine(line)
	}
}

func (c *Client) handleLine(line string) {
	cmd, rest, _ := strings.Cut(line, " ")
	switch strings.ToUpper(cmd) {
	case cmdOK:
		if !c.helloedOK() {
			if h, err := parseOK(rest); err != nil {
				c.signalHello(fmt.Errorf("boardsrv: bad handshake: %w", err))
			} else {
				c.mu.Lock()
				c.hello = h
				if h.You != "" {
					c.id = h.You
				}
				c.mu.Unlock()
				c.signalHello(nil)
			}
		}
	case cmdErr:
		code := strings.TrimSpace(rest)
		if code == "" {
			code = "ERROR"
		}
		err := fmt.Errorf("boardsrv: %s", code)
		if !c.helloedOK() {
			c.signalHello(err)
		}
	case cmdBoard:
		id, rev, payload, err := parseBoardLine(rest)
		if err != nil {
			return
		}
		fr := board.Frame{
			ID:   id,
			SSID: string(payload),
			Rev:  rev,
			Own:  id == c.id,
		}
		c.mu.Lock()
		c.boards[id] = fr
		if !fr.Own {
			c.inbox = append(c.inbox, fr)
			if len(c.inbox) > 128 {
				c.inbox = c.inbox[len(c.inbox)-128:]
			}
		}
		c.mu.Unlock()
	case cmdGone:
		id := strings.TrimSpace(rest)
		c.mu.Lock()
		delete(c.boards, id)
		c.mu.Unlock()
	case cmdInfo:
		vals, err := parseKV(rest)
		if err != nil {
			return
		}
		c.mu.Lock()
		if n, err := atoi(vals["members"]); err == nil {
			c.hello.Members = n
		}
		if n, err := atoi(vals["max_members"]); err == nil {
			c.hello.MaxMembers = n
		}
		c.mu.Unlock()
	}
}

func (c *Client) helloedOK() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.helloed
}

func (c *Client) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *Client) signalHello(err error) {
	c.mu.Lock()
	ch := c.helloCh
	done := c.helloed
	c.mu.Unlock()
	if done || ch == nil {
		return
	}
	select {
	case ch <- err:
	default:
	}
}

func (c *Client) writeLine(line string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("boardsrv: client closed")
	}
	if c.w == nil {
		return fmt.Errorf("boardsrv: not connected")
	}
	if _, err := c.w.WriteString(line + "\n"); err != nil {
		return err
	}
	return c.w.Flush()
}

func (c *Client) Write(ctx context.Context, slots [][]byte) error {
	if c.role != RoleWriter {
		return fmt.Errorf("boardsrv: viewers cannot write")
	}
	var payload []byte
	if len(slots) > 0 {
		payload = slots[0]
	}
	if n := c.FrameLen(); n > 0 && len(payload) > n {
		return fmt.Errorf("boardsrv: frame length %d exceeds %d", len(payload), n)
	}
	c.mu.Lock()
	c.last = append([]byte(nil), payload...)
	id := c.id
	c.boards[id] = board.Frame{ID: id, SSID: string(payload), Own: true, Rev: c.boards[id].Rev + 1}
	c.mu.Unlock()
	return c.writeLine(formatSet(payload))
}

func (c *Client) Read(_ context.Context) ([]board.Frame, error) {
	c.mu.Lock()
	out := c.inbox
	c.inbox = nil
	c.mu.Unlock()
	if out == nil {
		out = []board.Frame{}
	}
	return out, nil
}

// Snapshot returns every known board in the room, including this client's own.
func (c *Client) Snapshot() []board.Frame {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]board.Frame, 0, len(c.boards))
	for _, f := range c.boards {
		out = append(out, f)
	}
	return out
}

func (c *Client) RotateIdentity(_ context.Context) error { return nil }

func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	conn := c.conn
	c.mu.Unlock()
	var err error
	if conn != nil {
		err = conn.Close()
	}
	select {
	case <-c.readDone:
	case <-time.After(time.Second):
	}
	return err
}

// BoardsJSON is a compact snapshot for mobile / web UIs.
func (c *Client) BoardsJSON() string {
	return FramesJSON(c.Snapshot())
}

func newClientID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("cli-%x", b)
}

// FramesJSON serializes board frames for the UI.
func FramesJSON(frames []board.Frame) string {
	if len(frames) == 0 {
		return "[]"
	}
	var b strings.Builder
	b.WriteByte('[')
	for i, f := range frames {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":`)
		b.WriteString(jsonString(f.ID))
		b.WriteString(`,"bssid":`)
		b.WriteString(jsonString(f.BSSID))
		b.WriteString(`,"ssid":`)
		b.WriteString(jsonString(f.SSID))
		b.WriteString(`,"hex":`)
		b.WriteString(jsonString(fmt.Sprintf("%x", []byte(f.SSID))))
		b.WriteString(`,"signal":`)
		fmt.Fprintf(&b, "%d", f.Signal)
		b.WriteString(`,"channel":`)
		fmt.Fprintf(&b, "%d", f.Channel)
		b.WriteString(`,"rev":`)
		fmt.Fprintf(&b, "%d", f.Rev)
		b.WriteString(`,"own":`)
		if f.Own {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
		b.WriteByte('}')
	}
	b.WriteByte(']')
	return b.String()
}
