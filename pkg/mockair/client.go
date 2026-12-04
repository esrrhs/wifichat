package mockair

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"wifichat/pkg/wifi"
)

// Client is one peer on a mockair broker. It implements the gomobile Host
// surface (SetSSID / ScanJSON / RotateMAC) and can also be wrapped as a
// wifi.Driver for engine tests.
type Client struct {
	addr  string
	id    string
	bssid string

	mu       sync.Mutex
	conn     net.Conn
	w        *bufio.Writer
	last     []byte
	inbox    []Beacon
	closed   bool
	helloed  bool
	readDone chan struct{}
	helloOK  chan error
}

// Dial connects to a broker at addr (host:port). A unique peer id and BSSID
// are generated so two clients never collapse into one radio identity.
func Dial(addr string) (*Client, error) {
	return DialIdentity(addr, newPeerID(), randomLocalMAC())
}

// DialIdentity is Dial with an explicit id and BSSID (useful in tests).
func DialIdentity(addr, id, bssid string) (*Client, error) {
	if addr == "" {
		addr = DefaultAddr
	}
	if id == "" {
		id = newPeerID()
	}
	if bssid == "" {
		bssid = randomLocalMAC()
	}
	c := &Client{addr: addr, id: id, bssid: bssid, readDone: make(chan struct{})}
	if err := c.connect(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Client) ID() string    { return c.id }
func (c *Client) BSSID() string { return c.bssid }
func (c *Client) Addr() string  { return c.addr }

func (c *Client) connect() error {
	conn, err := net.DialTimeout("tcp", c.addr, 3*time.Second)
	if err != nil {
		return fmt.Errorf("mockair: dial %s: %w", c.addr, err)
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	c.mu.Lock()
	c.conn = conn
	c.w = bufio.NewWriter(conn)
	c.helloed = false
	c.helloOK = make(chan error, 1)
	c.mu.Unlock()

	go c.readLoop(conn)

	if err := c.writeLine(formatHello(c.id, c.bssid)); err != nil {
		_ = conn.Close()
		return err
	}
	select {
	case err := <-c.helloOK:
		if err != nil {
			_ = conn.Close()
			return err
		}
	case <-time.After(3 * time.Second):
		_ = conn.Close()
		return fmt.Errorf("mockair: hello timeout to %s", c.addr)
	}
	c.mu.Lock()
	c.helloed = true
	last := append([]byte(nil), c.last...)
	c.mu.Unlock()
	if len(last) > 0 {
		if err := c.writeLine(formatPub(last)); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) readLoop(conn net.Conn) {
	defer close(c.readDone)
	sc := bufio.NewScanner(conn)
	buf := make([]byte, 0, 1024)
	sc.Buffer(buf, maxLineBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		c.handleLine(line)
	}
	_ = conn.Close()
}

func (c *Client) handleLine(line string) {
	cmd, rest, _ := strings.Cut(line, " ")
	switch strings.ToUpper(cmd) {
	case cmdFrame:
		be, err := parseFrameLine(rest)
		if err != nil {
			return
		}
		// The broker already suppresses self-echo, but drop it here too so a
		// misbehaving or looped path cannot inject our own frames.
		if be.id == c.id || be.BSSID == c.bssid {
			return
		}
		c.mu.Lock()
		c.inbox = append(c.inbox, be.Beacon)
		if len(c.inbox) > 64 {
			c.inbox = c.inbox[len(c.inbox)-64:]
		}
		c.mu.Unlock()
	case cmdOK:
		c.signalHello(nil)
	case cmdErr:
		msg := strings.TrimSpace(rest)
		if msg == "" {
			msg = "broker error"
		}
		c.signalHello(fmt.Errorf("mockair: %s", msg))
	}
}

type frameBeacon struct {
	Beacon
	id string
}

func parseFrameLine(rest string) (frameBeacon, error) {
	// <id> <bssid> <signal> <channel> <base64>
	fields := strings.SplitN(strings.TrimSpace(rest), " ", 5)
	if len(fields) < 5 {
		return frameBeacon{}, fmt.Errorf("bad FRAME")
	}
	sig, err := strconv.Atoi(fields[2])
	if err != nil {
		return frameBeacon{}, err
	}
	ch, err := strconv.Atoi(fields[3])
	if err != nil {
		return frameBeacon{}, err
	}
	raw, err := decodeFrame(fields[4])
	if err != nil {
		return frameBeacon{}, err
	}
	return frameBeacon{
		id: fields[0],
		Beacon: Beacon{
			SSID:    string(raw),
			BSSID:   fields[1],
			Signal:  sig,
			Channel: ch,
		},
	}, nil
}

func (c *Client) signalHello(err error) {
	c.mu.Lock()
	ch := c.helloOK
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
		return fmt.Errorf("mockair: client closed")
	}
	if c.w == nil {
		return fmt.Errorf("mockair: not connected")
	}
	if _, err := c.w.WriteString(line + "\n"); err != nil {
		return err
	}
	return c.w.Flush()
}

// SetSSID publishes a frame (or unpublishes when ssid is empty). Matches Host.
func (c *Client) SetSSID(ssid string) error {
	var frame []byte
	if ssid != "" {
		frame = []byte(ssid)
		if len(frame) > MaxFrameLen {
			return fmt.Errorf("mockair: frame length %d exceeds %d", len(frame), MaxFrameLen)
		}
	}
	c.mu.Lock()
	c.last = append([]byte(nil), frame...)
	c.mu.Unlock()
	return c.writeLine(formatPub(frame))
}

// ScanJSON drains frames received from other peers since the last poll.
func (c *Client) ScanJSON() (string, error) {
	c.mu.Lock()
	out := c.inbox
	c.inbox = nil
	c.mu.Unlock()
	return beaconsToJSON(out), nil
}

// RotateMAC assigns a fresh mock BSSID and re-announces to the broker.
func (c *Client) RotateMAC() error {
	c.bssid = randomLocalMAC()
	return c.writeLine(formatHello(c.id, c.bssid))
}

// Close disconnects from the broker and unpublishes.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	conn := c.conn
	w := c.w
	c.mu.Unlock()
	if w != nil {
		_, _ = w.WriteString(cmdUnpub + "\n")
		_ = w.Flush()
	}
	var err error
	if conn != nil {
		err = conn.Close()
	}
	// readLoop closes c.readDone; don't block forever if it already exited.
	select {
	case <-c.readDone:
	case <-time.After(time.Second):
	}
	return err
}

// NewDriver returns a wifi.Driver with short dwell times for engine tests.
func (c *Client) NewDriver() wifi.Driver {
	return &driver{c: c}
}

type driver struct {
	c *Client
}

func (d *driver) Name() string                           { return "mockair" }
func (d *driver) MaxSlots() int                          { return 1 }
func (d *driver) RecommendedDwell() time.Duration        { return 10 * time.Millisecond }
func (d *driver) RecommendedScanInterval() time.Duration { return 8 * time.Millisecond }

func (d *driver) SetSSIDs(_ context.Context, ssids []string) error {
	s := ""
	if len(ssids) > 0 {
		s = ssids[0]
	}
	return d.c.SetSSID(s)
}

func (d *driver) Scan(_ context.Context) ([]wifi.Beacon, error) {
	d.c.mu.Lock()
	out := make([]wifi.Beacon, 0, len(d.c.inbox))
	for _, b := range d.c.inbox {
		out = append(out, wifi.Beacon{
			SSID:    b.SSID,
			BSSID:   b.BSSID,
			Signal:  b.Signal,
			Channel: b.Channel,
		})
	}
	d.c.inbox = nil
	d.c.mu.Unlock()
	return out, nil
}

func (d *driver) RotateIdentity(_ context.Context) error { return d.c.RotateMAC() }

func (d *driver) Close() error { return d.c.Close() }

func newPeerID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("mock-%x", b)
}

func randomLocalMAC() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	b[0] = (b[0] & 0xFC) | 0x02
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", b[0], b[1], b[2], b[3], b[4], b[5])
}
