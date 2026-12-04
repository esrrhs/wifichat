package mockair_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"wifichat/pkg/engine"
	"wifichat/pkg/mockair"
	"wifichat/pkg/ssid"
)

func startAir(t *testing.T) *mockair.Server {
	t.Helper()
	s, err := mockair.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.SetLogger(func(string, ...any) {})
	go func() { _ = s.Serve() }()
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func startEngine(t *testing.T, addr, nick, key string, onChat func(engine.ChatMessage)) *engine.Engine {
	t.Helper()
	c, err := mockair.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	eng, err := engine.New(engine.Options{
		Driver:         c.NewDriver(),
		Nick:           nick,
		Passphrase:     key,
		Encoding:       ssid.ModeASCII91,
		FrameLen:       mockair.MaxFrameLen,
		NoDecoy:        true,
		DownloadDir:    t.TempDir(),
		Dwell:          8 * time.Millisecond,
		ScanInterval:   6 * time.Millisecond,
		HelloInterval:  5 * time.Second,
		MicroHoldTicks: 8,
		OnChat:         onChat,
	})
	if err != nil {
		t.Fatal(err)
	}
	if eng.Codec().SSIDLength() != mockair.MaxFrameLen {
		t.Fatalf("codec frame len = %d, want %d", eng.Codec().SSIDLength(), mockair.MaxFrameLen)
	}
	if err := eng.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Stop)
	return eng
}

func waitPeers(t *testing.T, a, b *engine.Engine) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		ap, bp := a.ListPeers(), b.ListPeers()
		if len(ap) > 0 && ap[0].HasPubKey && len(bp) > 0 && bp[0].HasPubKey {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for Hello discovery (a=%d b=%d)", len(a.ListPeers()), len(b.ListPeers()))
}

func TestEnginePublicAndDirectOverMockAir255(t *testing.T) {
	air := startAir(t)

	var mu sync.Mutex
	var bobMsgs []engine.ChatMessage

	alice := startEngine(t, air.Addr(), "alice", "", nil)
	bob := startEngine(t, air.Addr(), "bob", "", func(m engine.ChatMessage) {
		mu.Lock()
		bobMsgs = append(bobMsgs, m)
		mu.Unlock()
	})

	waitPeers(t, alice, bob)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := alice.SendText(ctx, "hello-mock-public"); err != nil {
		t.Fatal(err)
	}
	if err := alice.SendDirectText(ctx, "bob", "hello-mock-dm"); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(bobMsgs)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bobMsgs) < 2 {
		t.Fatalf("bob expected public + DM, got %d: %+v", len(bobMsgs), bobMsgs)
	}
	var sawPublic, sawDM bool
	for _, m := range bobMsgs {
		if !m.Direct && m.Text == "hello-mock-public" {
			sawPublic = true
		}
		if m.Direct && m.Text == "hello-mock-dm" {
			sawDM = true
		}
	}
	if !sawPublic || !sawDM {
		t.Fatalf("missing messages public=%v dm=%v msgs=%+v", sawPublic, sawDM, bobMsgs)
	}
}

func TestEngineRoomChatOverMockAir255(t *testing.T) {
	air := startAir(t)

	var mu sync.Mutex
	var bobMsgs []engine.ChatMessage
	alice := startEngine(t, air.Addr(), "alice", "room-key", nil)
	bob := startEngine(t, air.Addr(), "bob", "room-key", func(m engine.ChatMessage) {
		mu.Lock()
		bobMsgs = append(bobMsgs, m)
		mu.Unlock()
	})
	// Wrong-key peer must not decrypt the room message.
	var eveMsgs []engine.ChatMessage
	_ = startEngine(t, air.Addr(), "eve", "wrong-key", func(m engine.ChatMessage) {
		mu.Lock()
		eveMsgs = append(eveMsgs, m)
		mu.Unlock()
	})

	waitPeers(t, alice, bob)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := alice.SendText(ctx, "hello-mock-room"); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(bobMsgs)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bobMsgs) != 1 || bobMsgs[0].Text != "hello-mock-room" || bobMsgs[0].Direct {
		t.Fatalf("bob expected one room chat, got %+v", bobMsgs)
	}
	for _, m := range eveMsgs {
		if strings.Contains(m.Text, "hello-mock-room") {
			t.Fatalf("eve decrypted room message: %+v", m)
		}
	}
}
