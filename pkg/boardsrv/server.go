package boardsrv

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"wifichat/pkg/ssid"
)

// Config controls a Server.
type Config struct {
	Listen     string
	FrameLen   int
	MaxMembers int
	Logger     func(string, ...any)
	// JoinToken, when non-empty, must be presented as the optional fourth JOIN
	// field. It is a server admission secret only — never a room encryption key.
	JoinToken string
	// TLSCertFile / TLSKeyFile enable TLS on the shared listen port. When set,
	// TCP line clients, HTTP, and WebSocket all speak TLS first; after the
	// handshake the same first-bytes multiplex (HTTP vs JOIN) still applies.
	TLSCertFile string
	TLSKeyFile  string
	// TLSConfig, if set, overrides TLSCertFile/TLSKeyFile (useful in tests).
	TLSConfig *tls.Config
}

// Server is a self-hosted board broker: rooms, a member cap, a fixed frame
// length announced at handshake, and a web UI on the same listen address.
type Server struct {
	cfg    Config
	ln     net.Listener
	logf   func(string, ...any)
	closed atomic.Bool

	mu    sync.Mutex
	rooms map[string]*room
}

type room struct {
	name    string
	conns   map[*conn]struct{}
	writers map[string]*conn // writer id -> conn
}

type conn struct {
	c       net.Conn
	r       *bufio.Reader
	w       *bufio.Writer
	mu      sync.Mutex
	id      string
	room    string
	role    Role
	helloed bool
	rev     uint64
	last    []byte
}

// New constructs a server from cfg. Call Listen or ListenAndServe next.
func New(cfg Config) *Server {
	if cfg.Listen == "" {
		cfg.Listen = DefaultAddr
	}
	if cfg.FrameLen <= 0 {
		cfg.FrameLen = DefaultFrameLen
	}
	if cfg.MaxMembers <= 0 {
		cfg.MaxMembers = DefaultMaxMembers
	}
	logf := cfg.Logger
	if logf == nil {
		logf = log.Printf
	}
	return &Server{
		cfg:   cfg,
		logf:  logf,
		rooms: make(map[string]*room),
	}
}

// FrameLen is the carrier size this server was started with.
func (s *Server) FrameLen() int { return s.cfg.FrameLen }

// MaxMembers is the per-room writer cap.
func (s *Server) MaxMembers() int { return s.cfg.MaxMembers }

// ValidateConfig checks frame length against the engine codec limits.
func ValidateConfig(cfg Config) error {
	fl := cfg.FrameLen
	if fl <= 0 {
		fl = DefaultFrameLen
	}
	if fl < MinFrameLen {
		return fmt.Errorf("boardsrv: frame_len %d is below minimum %d", fl, MinFrameLen)
	}
	if fl > MaxFrameLen {
		return fmt.Errorf("boardsrv: frame_len %d exceeds maximum %d", fl, MaxFrameLen)
	}
	if fl > ssid.MaxFrameLen {
		return fmt.Errorf("boardsrv: frame_len %d exceeds codec maximum %d", fl, ssid.MaxFrameLen)
	}
	return nil
}

// Listen binds the listen address. HTTP (web UI + WebSocket) and the line
// protocol share this port: the first bytes of each connection decide.
// When TLS is configured, the listener wraps every accepted connection in TLS
// before that multiplex runs.
func (s *Server) Listen() error {
	if err := ValidateConfig(s.cfg); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return fmt.Errorf("boardsrv: listen %s: %w", s.cfg.Listen, err)
	}
	tlsCfg, err := s.tlsConfig()
	if err != nil {
		_ = ln.Close()
		return err
	}
	if tlsCfg != nil {
		ln = tls.NewListener(ln, tlsCfg)
	}
	s.ln = ln
	return nil
}

func (s *Server) tlsConfig() (*tls.Config, error) {
	if s.cfg.TLSConfig != nil {
		cfg := s.cfg.TLSConfig.Clone()
		if cfg.MinVersion == 0 {
			cfg.MinVersion = tls.VersionTLS12
		}
		return cfg, nil
	}
	if s.cfg.TLSCertFile == "" && s.cfg.TLSKeyFile == "" {
		return nil, nil
	}
	if s.cfg.TLSCertFile == "" || s.cfg.TLSKeyFile == "" {
		return nil, fmt.Errorf("boardsrv: both -tls-cert and -tls-key are required for TLS")
	}
	cert, err := tls.LoadX509KeyPair(s.cfg.TLSCertFile, s.cfg.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("boardsrv: load TLS cert: %w", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}, nil
}

// TLSEnabled reports whether the server wraps connections in TLS.
func (s *Server) TLSEnabled() bool {
	return s.cfg.TLSConfig != nil || (s.cfg.TLSCertFile != "" && s.cfg.TLSKeyFile != "")
}

// Addr is the actual bound address (useful when Listen is ":0").
func (s *Server) Addr() string {
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Serve accepts connections until Close. It always returns a non-nil error.
func (s *Server) Serve() error {
	if s.ln == nil {
		if err := s.Listen(); err != nil {
			return err
		}
	}
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if s.closed.Load() {
				return net.ErrClosed
			}
			return err
		}
		go s.handleRaw(c)
	}
}

// ListenAndServe is Listen followed by Serve.
func (s *Server) ListenAndServe() error {
	if err := s.Listen(); err != nil {
		return err
	}
	tlsTag := "plain"
	if s.TLSEnabled() {
		tlsTag = "tls"
	}
	tokTag := "open-join"
	if s.cfg.JoinToken != "" {
		tokTag = "token-required"
	}
	s.logf("boardsrv listening on %s (%s, %s, frame_len=%d max_members=%d)",
		s.Addr(), tlsTag, tokTag, s.cfg.FrameLen, s.cfg.MaxMembers)
	return s.Serve()
}

// Close stops the listener and disconnects every peer.
func (s *Server) Close() error {
	s.closed.Store(true)
	var err error
	if s.ln != nil {
		err = s.ln.Close()
	}
	s.mu.Lock()
	var conns []*conn
	for _, r := range s.rooms {
		for c := range r.conns {
			conns = append(conns, c)
		}
	}
	s.rooms = make(map[string]*room)
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.c.Close()
	}
	return err
}

func (s *Server) handleRaw(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
	br := bufio.NewReaderSize(c, maxLineBytes)
	peek, err := br.Peek(4)
	if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
		_ = c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	if looksHTTP(peek) {
		s.serveHTTP(newBufConn(c, br))
		return
	}
	s.handleLine(c, br)
}

func looksHTTP(p []byte) bool {
	if len(p) == 0 {
		return false
	}
	s := string(p)
	for _, m := range []string{"GET ", "POST", "HEAD", "PUT ", "OPTI", "PATC", "DELE", "CONN", "PRIO"} {
		if strings.HasPrefix(s, m) {
			return true
		}
	}
	return false
}

func (s *Server) handleLine(c net.Conn, br *bufio.Reader) {
	p := &conn{c: c, r: br, w: bufio.NewWriter(c)}
	defer func() {
		s.drop(p)
		_ = c.Close()
	}()
	for {
		line, err := readLine(br)
		if err != nil {
			if err != io.EOF {
				s.logf("boardsrv: read %s: %v", p.id, err)
			}
			return
		}
		if line == "" {
			continue
		}
		if err := s.dispatch(p, line); err != nil {
			_ = p.write(formatErr(err.Error()))
			if fatalJoin(err) && !p.helloed {
				return
			}
		}
	}
}

func readLine(br *bufio.Reader) (string, error) {
	s, err := br.ReadString('\n')
	if err != nil {
		if len(s) == 0 {
			return "", err
		}
	}
	return strings.TrimRight(s, "\r\n"), nil
}

func fatalJoin(err error) bool {
	msg := err.Error()
	return msg == "FULL" || msg == "BADTOKEN" || strings.HasPrefix(msg, "BADJOIN") || msg == "BADJOIN"
}

func (s *Server) dispatch(p *conn, line string) error {
	cmd, rest, _ := strings.Cut(line, " ")
	cmd = strings.ToUpper(strings.TrimSpace(cmd))
	switch cmd {
	case cmdJoin:
		return s.join(p, rest)
	case cmdSet:
		return s.set(p, rest)
	default:
		return fmt.Errorf("UNKNOWN")
	}
}

func (s *Server) join(p *conn, rest string) error {
	roomName, id, role, token, err := parseJoin(rest)
	if err != nil {
		return fmt.Errorf("BADJOIN")
	}
	if s.cfg.JoinToken != "" && token != s.cfg.JoinToken {
		return fmt.Errorf("BADTOKEN")
	}
	s.mu.Lock()
	r := s.rooms[roomName]
	if r == nil {
		r = &room{
			name:    roomName,
			conns:   make(map[*conn]struct{}),
			writers: make(map[string]*conn),
		}
		s.rooms[roomName] = r
	}
	if role == RoleWriter {
		if existing, ok := r.writers[id]; ok && existing != p {
			// Same id reconnecting: drop the old writer so the cap stays honest.
			s.mu.Unlock()
			s.drop(existing)
			_ = existing.c.Close()
			s.mu.Lock()
			r = s.rooms[roomName]
			if r == nil {
				r = &room{name: roomName, conns: make(map[*conn]struct{}), writers: make(map[string]*conn)}
				s.rooms[roomName] = r
			}
		}
		if _, ok := r.writers[id]; !ok && len(r.writers) >= s.cfg.MaxMembers {
			s.mu.Unlock()
			return fmt.Errorf("FULL")
		}
		r.writers[id] = p
	}
	r.conns[p] = struct{}{}
	members := len(r.writers)
	// Snapshot other writers' boards for the newcomer.
	var snap []*conn
	for _, w := range r.writers {
		if w != p && len(w.last) > 0 {
			snap = append(snap, w)
		}
	}
	s.mu.Unlock()

	p.mu.Lock()
	p.id = id
	p.room = roomName
	p.role = role
	p.helloed = true
	p.mu.Unlock()

	s.logf("boardsrv: join room=%s id=%s role=%s members=%d", roomName, id, role, members)
	if err := p.write(formatOK(Hello{
		FrameLen:   s.cfg.FrameLen,
		MaxMembers: s.cfg.MaxMembers,
		Members:    members,
		You:        id,
		Room:       roomName,
	})); err != nil {
		return err
	}
	for _, w := range snap {
		w.mu.Lock()
		line := formatBoard(w.id, w.rev, w.last)
		w.mu.Unlock()
		if err := p.write(line); err != nil {
			return err
		}
	}
	s.broadcastInfo(roomName)
	return nil
}

func (s *Server) set(p *conn, rest string) error {
	p.mu.Lock()
	if !p.helloed {
		p.mu.Unlock()
		return fmt.Errorf("NOJOIN")
	}
	if p.role != RoleWriter {
		p.mu.Unlock()
		return fmt.Errorf("NOTWRITER")
	}
	id := p.id
	p.mu.Unlock()

	raw, err := decodePayload(rest, s.cfg.FrameLen)
	if err != nil {
		return fmt.Errorf("BADFRAME")
	}
	p.mu.Lock()
	p.rev++
	rev := p.rev
	if len(raw) == 0 {
		p.last = nil
	} else {
		p.last = append([]byte(nil), raw...)
	}
	payload := append([]byte(nil), p.last...)
	p.mu.Unlock()

	line := formatBoard(id, rev, payload)
	n := s.broadcast(p, line)
	s.logf("boardsrv: set id=%s room=%s bytes=%d rev=%d relays=%d", id, p.room, len(payload), rev, n)
	return p.write(cmdOK)
}

func (s *Server) drop(p *conn) {
	p.mu.Lock()
	id, roomName, role, helloed := p.id, p.room, p.role, p.helloed
	p.last = nil
	p.helloed = false
	p.mu.Unlock()
	if !helloed || roomName == "" {
		return
	}

	s.mu.Lock()
	r := s.rooms[roomName]
	if r != nil {
		delete(r.conns, p)
		if role == RoleWriter && r.writers[id] == p {
			delete(r.writers, id)
		}
		if len(r.conns) == 0 {
			delete(s.rooms, roomName)
			r = nil
		}
	}
	s.mu.Unlock()

	if role == RoleWriter && id != "" {
		s.broadcastAll(roomName, formatGone(id))
		s.broadcastInfo(roomName)
		s.logf("boardsrv: leave room=%s id=%s", roomName, id)
	}
}

func (s *Server) broadcast(src *conn, line string) int {
	s.mu.Lock()
	r := s.rooms[src.room]
	var targets []*conn
	if r != nil {
		for c := range r.conns {
			if c != src {
				targets = append(targets, c)
			}
		}
	}
	s.mu.Unlock()
	n := 0
	for _, t := range targets {
		if err := t.write(line); err == nil {
			n++
		}
	}
	return n
}

func (s *Server) broadcastAll(roomName, line string) {
	s.mu.Lock()
	r := s.rooms[roomName]
	var targets []*conn
	if r != nil {
		for c := range r.conns {
			targets = append(targets, c)
		}
	}
	s.mu.Unlock()
	for _, t := range targets {
		_ = t.write(line)
	}
}

func (s *Server) broadcastInfo(roomName string) {
	s.mu.Lock()
	r := s.rooms[roomName]
	members := 0
	if r != nil {
		members = len(r.writers)
	}
	s.mu.Unlock()
	s.broadcastAll(roomName, formatInfo(members, s.cfg.MaxMembers))
}

// RoomMembers returns the current writer count for a room (tests / status).
func (s *Server) RoomMembers(room string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.rooms[room]; r != nil {
		return len(r.writers)
	}
	return 0
}

func (p *conn) write(line string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, err := p.w.WriteString(line + "\n"); err != nil {
		return err
	}
	return p.w.Flush()
}
