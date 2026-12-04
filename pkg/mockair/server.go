package mockair

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
)

// Server is a shared "air" that relays published frames to every other
// connected peer. It is not a chat socket: upper layers still run the real
// engine and only see beacons.
type Server struct {
	ln     net.Listener
	logf   func(string, ...any)
	closed atomic.Bool
	mu     sync.Mutex
	peers  map[*peerConn]struct{}
	nextID atomic.Uint64
}

type peerConn struct {
	c       net.Conn
	w       *bufio.Writer
	mu      sync.Mutex
	id      string
	bssid   string
	last    []byte // retained publish; nil if unpublished
	helloed bool
}

// Listen starts a broker on addr (host:port). Pass "127.0.0.1:0" in tests to
// get an ephemeral port, then read it back with Addr.
func Listen(addr string) (*Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("mockair: listen %s: %w", addr, err)
	}
	return &Server{
		ln:    ln,
		logf:  log.Printf,
		peers: make(map[*peerConn]struct{}),
	}, nil
}

// Addr is the actual bound address, e.g. 127.0.0.1:17831.
func (s *Server) Addr() string {
	return s.ln.Addr().String()
}

// SetLogger replaces the default log.Printf diagnostics. A nil logger silences output.
func (s *Server) SetLogger(fn func(string, ...any)) {
	if fn == nil {
		fn = func(string, ...any) {}
	}
	s.logf = fn
}

// Serve accepts connections until Close. It always returns a non-nil error.
func (s *Server) Serve() error {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if s.closed.Load() {
				return net.ErrClosed
			}
			return err
		}
		go s.handle(c)
	}
}

// Close stops the listener and disconnects every peer (their last frames vanish).
func (s *Server) Close() error {
	s.closed.Store(true)
	err := s.ln.Close()
	s.mu.Lock()
	peers := make([]*peerConn, 0, len(s.peers))
	for p := range s.peers {
		peers = append(peers, p)
	}
	s.peers = make(map[*peerConn]struct{})
	s.mu.Unlock()
	for _, p := range peers {
		_ = p.c.Close()
	}
	return err
}

func (s *Server) handle(c net.Conn) {
	p := &peerConn{c: c, w: bufio.NewWriter(c)}
	s.mu.Lock()
	s.peers[p] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.drop(p)
		_ = c.Close()
	}()

	sc := bufio.NewScanner(c)
	buf := make([]byte, 0, 1024)
	sc.Buffer(buf, maxLineBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if err := s.dispatch(p, line); err != nil {
			_ = p.write(formatErr(err.Error()))
		}
	}
	if err := sc.Err(); err != nil && err != io.EOF {
		s.logf("mockair: read %s: %v", p.id, err)
	}
}

func (s *Server) dispatch(p *peerConn, line string) error {
	cmd, rest, _ := strings.Cut(line, " ")
	cmd = strings.ToUpper(cmd)
	switch cmd {
	case cmdHello:
		id, bssid, ok := split2(rest)
		if !ok || id == "" || bssid == "" {
			return fmt.Errorf("HELLO needs <id> <bssid>")
		}
		p.mu.Lock()
		p.id = id
		p.bssid = bssid
		p.helloed = true
		p.mu.Unlock()
		s.logf("mockair: hello id=%s bssid=%s from %s", id, bssid, p.c.RemoteAddr())
		// Snapshot everyone else's retained publish so a late joiner sees them.
		for _, fr := range s.snapshotOthers(p) {
			if err := p.write(fr); err != nil {
				return err
			}
		}
		return p.write(cmdOK)
	case cmdPub:
		raw, err := decodeFrame(rest)
		if err != nil {
			return err
		}
		if len(raw) == 0 {
			return s.unpub(p)
		}
		return s.pub(p, raw)
	case cmdUnpub:
		return s.unpub(p)
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func (s *Server) pub(p *peerConn, frame []byte) error {
	p.mu.Lock()
	if !p.helloed {
		p.mu.Unlock()
		return fmt.Errorf("HELLO first")
	}
	p.last = append([]byte(nil), frame...)
	id, bssid := p.id, p.bssid
	p.mu.Unlock()

	line := formatFrame(id, bssid, DefaultSignal, DefaultChannel, frame)
	n := s.broadcast(p, line)
	s.logf("mockair: pub id=%s bytes=%d relays=%d", id, len(frame), n)
	return p.write(cmdOK)
}

func (s *Server) unpub(p *peerConn) error {
	p.mu.Lock()
	p.last = nil
	p.mu.Unlock()
	return p.write(cmdOK)
}

func (s *Server) drop(p *peerConn) {
	s.mu.Lock()
	delete(s.peers, p)
	s.mu.Unlock()
	p.mu.Lock()
	id := p.id
	p.last = nil
	p.mu.Unlock()
	if id != "" {
		s.logf("mockair: leave id=%s", id)
	}
}

func (s *Server) snapshotOthers(self *peerConn) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for o := range s.peers {
		if o == self {
			continue
		}
		o.mu.Lock()
		if o.helloed && len(o.last) > 0 {
			out = append(out, formatFrame(o.id, o.bssid, DefaultSignal, DefaultChannel, o.last))
		}
		o.mu.Unlock()
	}
	return out
}

func (s *Server) broadcast(src *peerConn, line string) int {
	s.mu.Lock()
	targets := make([]*peerConn, 0, len(s.peers))
	for o := range s.peers {
		if o != src {
			targets = append(targets, o)
		}
	}
	s.mu.Unlock()
	n := 0
	for _, o := range targets {
		if err := o.write(line); err == nil {
			n++
		}
	}
	return n
}

func (p *peerConn) write(line string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, err := p.w.WriteString(line + "\n"); err != nil {
		return err
	}
	return p.w.Flush()
}

func split2(s string) (a, b string, ok bool) {
	a, b, ok = strings.Cut(strings.TrimSpace(s), " ")
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return "", "", false
	}
	return a, b, true
}
