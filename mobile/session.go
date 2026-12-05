package wifichat

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"wifichat/pkg/engine"
	"wifichat/pkg/ssid"
)

// randomRoomKey returns a fresh 128-bit CSPRNG room key as 32 lowercase hex
// characters. It deliberately does not use math/rand: the room key is the only
// secret protecting broadcast chat.
func randomRoomKey() (string, error) {
	var b [16]byte
	if _, err := crand.Read(b[:]); err != nil {
		return "", fmt.Errorf("wifichat: cannot generate room key: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// SessionConfig holds the start-up parameters for a mobile chat session.
// All fields are optional; empty values use engine defaults. An empty Key is
// replaced with a freshly generated 128-bit room key — never with the public
// open channel.
type SessionConfig struct {
	Nick        string
	Key         string
	Prefix      string
	Decoy       string
	Stealth     bool
	RXOnly      bool
	DownloadDir string
	// FrameLen is the carrier frame length; 0 means 32 (802.11 SSID). Set 255
	// when the Host relays frames over Wi-Fi Aware service info. Both ends of a
	// conversation must use the same value or they will not decode each other.
	FrameLen int
	// NoDecoy skips the idle camouflage SSID; set it for non-scan carriers such
	// as Wi-Fi Aware.
	NoDecoy bool
}

// Session is the gomobile-facing handle around the WiFiChat engine.
type Session struct {
	mu       sync.Mutex
	host     Host
	listener EventListener
	eng      *engine.Engine
	cfg      SessionConfig
	started  bool
}

// NewSession wires a platform Host and UI EventListener into a WiFiChat engine.
func NewSession(host Host, cfg *SessionConfig, listener EventListener) (*Session, error) {
	if host == nil {
		return nil, errors.New("wifichat: Host is required")
	}
	if cfg == nil {
		cfg = &SessionConfig{}
	}
	conf := *cfg
	// Never fall back to the fixed-key public open channel. If the platform did
	// not persist a room key yet, create one here so every session is encrypted
	// from the first frame, and let the UI read/persist it via RoomKey().
	if conf.Key == "" {
		key, err := randomRoomKey()
		if err != nil {
			return nil, err
		}
		conf.Key = key
	}
	s := &Session{
		host:     host,
		listener: listener,
		cfg:      conf,
	}
	if err := s.buildEngine(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Session) buildEngine() error {
	drv := &hostDriver{host: s.host, rxOnly: s.cfg.RXOnly}
	download := s.cfg.DownloadDir
	if download == "" {
		download = "/data/local/tmp/wifichat-downloads"
	}
	opts := engine.Options{
		Driver:            drv,
		Nick:              s.cfg.Nick,
		Passphrase:        s.cfg.Key,
		RequirePassphrase: true,
		Encoding:          ssid.ModeASCII91,
		Prefix:            s.cfg.Prefix,
		FrameLen:          s.cfg.FrameLen,
		NoDecoy:           s.cfg.NoDecoy,
		DecoySSID:         s.cfg.Decoy,
		Stealth:           s.cfg.Stealth,
		RXOnly:            s.cfg.RXOnly,
		DownloadDir:       download,
		OnChat: func(m engine.ChatMessage) {
			if s.listener == nil {
				return
			}
			s.listener.OnChat(m.Nick, m.SenderID.Hex(), m.Text, m.Direct, m.Micro, m.Time.UnixMilli())
		},
		OnFile: func(rf engine.ReceivedFile) {
			if s.listener == nil {
				return
			}
			s.listener.OnFile(rf.Nick, rf.SenderID.Hex(), rf.FileName, rf.SavedPath, rf.SHA256Hex, rf.Size, rf.Direct)
		},
		OnPeer: func(p engine.PeerInfo) {
			if s.listener == nil {
				return
			}
			s.listener.OnPeer(p.Nick, p.PeerID.Hex(), p.SAS, p.Signal)
		},
		OnPeerLost: func(p engine.PeerInfo) {
			if s.listener == nil {
				return
			}
			s.listener.OnPeerLost(p.Nick, p.PeerID.Hex())
		},
		OnProgress: func(p engine.Progress) {
			if s.listener == nil {
				return
			}
			s.listener.OnProgress(p.Direction, p.Label, p.DoneGens, p.TotalGens, p.Bytes, p.TotalBytes, p.BytesPerSec, p.Complete)
		},
		OnEvent: func(msg string) {
			if s.listener == nil {
				return
			}
			s.listener.OnEvent(msg)
		},
	}
	eng, err := engine.New(opts)
	if err != nil {
		return err
	}
	s.eng = eng
	return nil
}

// Start begins scan/TX loops.
func (s *Session) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return errors.New("session already started")
	}
	if err := s.eng.Start(); err != nil {
		return err
	}
	s.started = true
	return nil
}

// Stop halts the engine and releases SoftAP resources.
func (s *Session) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started {
		return
	}
	s.eng.Stop()
	s.started = false
}

// IdentityJSON returns {"nick":"...","peerId":"..."}.
func (s *Session) IdentityJSON() string {
	pub := s.eng.PublicIdentity()
	b, _ := json.Marshal(map[string]string{
		"nick":   pub.Nick,
		"peerId": pub.PeerID.Hex(),
	})
	return string(b)
}

// StatusJSON returns a compact status snapshot for the UI.
func (s *Session) StatusJSON() string {
	tx, rx := s.eng.FrameCounters()
	pub := s.eng.PublicIdentity()
	payload := map[string]any{
		"nick":       pub.Nick,
		"peerId":     pub.PeerID.Hex(),
		"driver":     s.eng.DriverName(),
		"rxOnly":     s.cfg.RXOnly,
		"stealth":    s.cfg.Stealth,
		"open":       s.eng.IsOpenChannel(),
		"encrypted":  !s.eng.IsOpenChannel(),
		"keyTag":     s.KeyTag(),
		"peers":      len(s.eng.ListPeers()),
		"txFrames":   tx,
		"rxFrames":   rx,
		"ssids":      s.eng.CurrentSSIDs(),
		"codec":      string(s.eng.Codec().Mode()),
		"rawPerSsid": s.eng.Codec().RawBytes(),
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

// BoardsJSON returns the current carrier boards for the board-list UI.
func (s *Session) BoardsJSON() string {
	if s.eng == nil {
		return "[]"
	}
	return boardsToJSON(s.eng.ListBoards())
}

func boardsToJSON(list []engine.BoardView) string {
	type row struct {
		ID      string `json:"id"`
		BSSID   string `json:"bssid"`
		SSID    string `json:"ssid"`
		Hex     string `json:"hex"`
		Signal  int    `json:"signal"`
		Channel int    `json:"channel"`
		Rev     uint64 `json:"rev"`
		Own     bool   `json:"own"`
		Decoded bool   `json:"decoded"`
	}
	rows := make([]row, 0, len(list))
	for _, b := range list {
		rows = append(rows, row{
			ID: b.ID, BSSID: b.BSSID, SSID: b.Payload, Hex: b.Hex,
			Signal: b.Signal, Channel: b.Channel, Rev: b.Rev, Own: b.Own, Decoded: b.Decoded,
		})
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// ListPeersJSON returns discovered nearby peers.
func (s *Session) ListPeersJSON() string {
	peers := s.eng.ListPeers()
	type row struct {
		Nick   string `json:"nick"`
		PeerID string `json:"peerId"`
		SAS    string `json:"sas"`
		Signal int    `json:"signal"`
		Slots  uint8  `json:"slots"`
		AgeMs  int64  `json:"ageMs"`
	}
	out := make([]row, 0, len(peers))
	now := time.Now()
	for _, p := range peers {
		out = append(out, row{
			Nick:   p.Nick,
			PeerID: p.PeerID.Hex(),
			SAS:    p.SAS,
			Signal: p.Signal,
			Slots:  p.Slots,
			AgeMs:  now.Sub(p.LastSeen).Milliseconds(),
		})
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// SendText broadcasts a room chat message (blocks until air TX finishes).
func (s *Session) SendText(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	return s.eng.SendText(ctx, text)
}

// SendDirect sends an X25519 E2EE direct message to a peer nick/id prefix.
func (s *Session) SendDirect(peer, text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := s.waitPeer(ctx, peer); err != nil {
		return err
	}
	return s.eng.SendDirectText(ctx, peer, text)
}

// SendFile broadcasts a binary file from an absolute path.
func (s *Session) SendFile(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	return s.eng.SendFile(ctx, "", path)
}

// SendDirectFile sends a binary file to a specific peer.
func (s *Session) SendDirectFile(peer, path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := s.waitPeer(ctx, peer); err != nil {
		return err
	}
	return s.eng.SendFile(ctx, peer, path)
}

// RoomKey returns the 128-bit room key in use. It is never empty once the
// session exists; the platform should persist it so restarts keep the same
// encrypted room and can share it as an invite.
func (s *Session) RoomKey() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Key
}

// KeyTag is the short key id shown in the UI (same convention as the web
// client: first six hex characters of the room key).
func (s *Session) KeyTag() string {
	k := s.RoomKey()
	if len(k) > 6 {
		return k[:6]
	}
	return k
}

// RotateRoomKey replaces the room key with a fresh random one and returns it.
// Callers should persist and re-share the returned value.
func (s *Session) RotateRoomKey() string {
	key, err := randomRoomKey()
	if err != nil {
		if s.listener != nil {
			s.listener.OnEvent("cannot rotate room key: " + err.Error())
		}
		return s.RoomKey()
	}
	s.SetKey(key)
	return key
}

// SetKey switches the room passphrase (Argon2id). Empty keys are refused: the
// engine's fixed-key public open channel is not an acceptable fallback for a
// chat session.
func (s *Session) SetKey(key string) {
	if key == "" {
		if s.listener != nil {
			s.listener.OnEvent("refusing empty passphrase: encrypted channel required")
		}
		return
	}
	s.mu.Lock()
	s.cfg.Key = key
	s.mu.Unlock()
	s.eng.SetPassphrase(key)
}

// SetNick updates the display nickname at runtime; returns IdentityJSON.
func (s *Session) SetNick(nick string) string {
	s.cfg.Nick = nick
	_ = s.eng.SetNick(nick)
	return s.IdentityJSON()
}

// SetStealth toggles idle decoy / quiet Hello mode.
func (s *Session) SetStealth(on bool) {
	s.cfg.Stealth = on
	s.eng.SetStealth(on)
}

// Rotate regenerates ephemeral identity; returns IdentityJSON.
func (s *Session) Rotate() (string, error) {
	if _, err := s.eng.RotateIdentity(); err != nil {
		return "", err
	}
	return s.IdentityJSON(), nil
}

func (s *Session) waitPeer(ctx context.Context, peer string) error {
	if peer == "" {
		return nil
	}
	_ = s.eng.QueueHello()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := s.eng.ResolvePeer(peer); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("peer %q not discovered on air yet", peer)
}
