package wifichat

import (
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wifichat/pkg/mockair"
)

type memHost struct {
	mu    sync.Mutex
	ssid  string
	dir   string
	scans int
}

func (h *memHost) SetSSID(ssid string) error {
	h.mu.Lock()
	h.ssid = ssid
	h.mu.Unlock()
	return nil
}

func (h *memHost) ScanJSON() (string, error) {
	h.mu.Lock()
	h.scans++
	ssid := h.ssid
	h.mu.Unlock()
	if ssid == "" {
		return "[]", nil
	}
	b, _ := json.Marshal([]map[string]any{{
		"ssid": ssid, "bssid": "02:00:00:00:00:01", "signal": -40, "channel": 6,
	}})
	return string(b), nil
}

func (h *memHost) RotateMAC() error { return nil }

type memListener struct {
	mu     sync.Mutex
	chats  int
	events []string
}

func (l *memListener) OnChat(nick, peerID, text string, direct, micro bool, unixMs int64) {
	l.mu.Lock()
	l.chats++
	l.mu.Unlock()
}
func (l *memListener) OnFile(nick, peerID, fileName, savedPath, sha256 string, size int, direct bool) {
}
func (l *memListener) OnPeer(nick, peerID, sas string, signal int) {}
func (l *memListener) OnPeerLost(nick, peerID string)              {}
func (l *memListener) OnProgress(direction, label string, doneGens, totalGens, bytes, totalBytes int, bps float64, complete bool) {
}
func (l *memListener) OnEvent(msg string) {
	l.mu.Lock()
	l.events = append(l.events, msg)
	l.mu.Unlock()
}

type airPair struct {
	mu    sync.Mutex
	ssids map[string]string
}

func TestSessionSimRoundTrip(t *testing.T) {
	dir := t.TempDir()
	air := filepath.Join(dir, "air")

	shared := &airPair{ssids: map[string]string{}}

	makeHost := func(id string) *pairHost {
		return &pairHost{id: id, pair: shared, air: air}
	}

	l1 := &memListener{}
	l2 := &memListener{}
	s1, err := NewSession(makeHost("a"), &SessionConfig{Nick: "alice", Key: "room", DownloadDir: filepath.Join(dir, "dl1")}, l1)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := NewSession(makeHost("b"), &SessionConfig{Nick: "bob", Key: "room", DownloadDir: filepath.Join(dir, "dl2")}, l2)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Start(); err != nil {
		t.Fatal(err)
	}
	defer s1.Stop()
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()

	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		_ = s1.SendText("hi-phone")
		l2.mu.Lock()
		n := l2.chats
		l2.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("message was not received by peer session")
}

type pairHost struct {
	id   string
	pair *airPair
	air  string
}

func (h *pairHost) SetSSID(ssid string) error {
	h.pair.mu.Lock()
	h.pair.ssids[h.id] = ssid
	h.pair.mu.Unlock()
	return nil
}

func (h *pairHost) ScanJSON() (string, error) {
	h.pair.mu.Lock()
	defer h.pair.mu.Unlock()
	type row struct {
		SSID    string `json:"ssid"`
		BSSID   string `json:"bssid"`
		Signal  int    `json:"signal"`
		Channel int    `json:"channel"`
	}
	var beacons []row
	for id, ssid := range h.pair.ssids {
		if id == h.id || ssid == "" {
			continue
		}
		beacons = append(beacons, row{SSID: ssid, BSSID: "02:00:00:00:00:0" + id, Signal: -35, Channel: 6})
	}
	b, _ := json.Marshal(beacons)
	return string(b), nil
}

func (h *pairHost) RotateMAC() error { return nil }

func TestSessionEncryptedByDefault(t *testing.T) {
	l := &memListener{}
	s, err := NewSession(&memHost{}, &SessionConfig{Nick: "alice"}, l)
	if err != nil {
		t.Fatal(err)
	}
	key := s.RoomKey()
	if len(key) != 32 {
		t.Fatalf("room key should be 128 bits (32 hex chars), got %q", key)
	}
	if _, err := hex.DecodeString(key); err != nil {
		t.Fatalf("room key is not hex: %v", err)
	}
	assertEncrypted := func(when string) {
		var st map[string]any
		if err := json.Unmarshal([]byte(s.StatusJSON()), &st); err != nil {
			t.Fatal(err)
		}
		if st["open"] != false || st["encrypted"] != true {
			t.Fatalf("%s: session fell back to the open channel: %v", when, st)
		}
	}
	assertEncrypted("initial")

	// An empty key must never disable encryption.
	s.SetKey("")
	if s.RoomKey() != key {
		t.Fatal("SetKey(\"\") changed the room key")
	}
	assertEncrypted("after SetKey(\"\")")
	l.mu.Lock()
	refused := false
	for _, e := range l.events {
		if strings.Contains(e, "refusing empty passphrase") {
			refused = true
		}
	}
	l.mu.Unlock()
	if !refused {
		t.Fatal("SetKey(\"\") did not report the refused empty passphrase")
	}

	s.SetKey("shared-invite-key")
	if s.RoomKey() != "shared-invite-key" {
		t.Fatal("SetKey did not apply a shared invite key")
	}
	assertEncrypted("after SetKey")

	rotated := s.RotateRoomKey()
	if rotated == "shared-invite-key" || rotated != s.RoomKey() {
		t.Fatalf("RotateRoomKey returned %q, room key is %q", rotated, s.RoomKey())
	}
	if len(rotated) != 32 {
		t.Fatalf("rotated key is not 128 bits: %q", rotated)
	}
	assertEncrypted("after RotateRoomKey")
	if s.KeyTag() != rotated[:6] {
		t.Fatalf("KeyTag = %q, want %q", s.KeyTag(), rotated[:6])
	}
}

func TestSessionMockAirRoundTrip255(t *testing.T) {
	s, err := mockair.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.SetLogger(func(string, ...any) {})
	go func() { _ = s.Serve() }()
	t.Cleanup(func() { _ = s.Close() })

	h1, err := mockair.Dial(s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer h1.Close()
	h2, err := mockair.Dial(s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Close()

	dir := t.TempDir()
	l1 := &memListener{}
	l2 := &memListener{}
	s1, err := NewSession(h1, &SessionConfig{
		Nick: "alice", FrameLen: 255, NoDecoy: true,
		DownloadDir: filepath.Join(dir, "dl1"),
	}, l1)
	if err != nil {
		t.Fatal(err)
	}
	// s1 generated its own random room key; s2 must share it to decrypt.
	s2, err := NewSession(h2, &SessionConfig{
		Nick: "bob", Key: s1.RoomKey(), FrameLen: 255, NoDecoy: true,
		DownloadDir: filepath.Join(dir, "dl2"),
	}, l2)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Start(); err != nil {
		t.Fatal(err)
	}
	defer s1.Stop()
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()

	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		_ = s1.SendText("hello-mock-session")
		l2.mu.Lock()
		n := l2.chats
		l2.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("session message was not received over mockair (FrameLen=255)")
}
