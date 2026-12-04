package engine

import (
	"context"
	"sync"
	"testing"
	"time"

	"wifichat/pkg/boardsrv"
	"wifichat/pkg/ssid"
)

func TestChatOverBoardServer(t *testing.T) {
	srv := boardsrv.New(boardsrv.Config{
		Listen:     "127.0.0.1:0",
		FrameLen:   255,
		MaxMembers: 8,
		Logger:     func(string, ...any) {},
	})
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve() }()
	t.Cleanup(func() { _ = srv.Close() })

	aliceBoard, err := boardsrv.Dial(srv.Addr(), "lab", "alice")
	if err != nil {
		t.Fatal(err)
	}
	bobBoard, err := boardsrv.Dial(srv.Addr(), "lab", "bob")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var bobMsgs []ChatMessage
	alice, err := New(Options{
		Board:      aliceBoard,
		Nick:       "alice",
		Passphrase: "secret-room",
		Encoding:   ssid.ModeRaw32,
		FrameLen:   aliceBoard.FrameLen(),
		NoDecoy:    true,
		DownloadDir: t.TempDir(),
		Dwell:       8 * time.Millisecond,
		ScanInterval: 6 * time.Millisecond,
		HelloInterval: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := New(Options{
		Board:      bobBoard,
		Nick:       "bob",
		Passphrase: "secret-room",
		Encoding:   ssid.ModeRaw32,
		FrameLen:   bobBoard.FrameLen(),
		NoDecoy:    true,
		DownloadDir: t.TempDir(),
		Dwell:       8 * time.Millisecond,
		ScanInterval: 6 * time.Millisecond,
		HelloInterval: 200 * time.Millisecond,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := alice.Start(); err != nil {
		t.Fatal(err)
	}
	if err := bob.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(alice.Stop)
	t.Cleanup(bob.Stop)

	waitPeers(t, alice, bob)
	if err := alice.SendText(context.Background(), "hello over tcp board"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, m := range bobMsgs {
			if m.Text == "hello over tcp board" && m.Nick == "alice" {
				mu.Unlock()
				return
			}
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	t.Fatalf("bob did not receive chat, got %#v", bobMsgs)
}
