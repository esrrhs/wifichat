package mockairfs

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestServerRoundTripAndRename(t *testing.T) {
	dir := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	s := &Server{Dir: dir, Addr: addr}
	go func() {
		if err := s.ListenAndServe(); err != nil {
			t.Log(err)
		}
	}()
	cli := NewClient(addr)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := cli.List(); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not come up")
		}
		time.Sleep(20 * time.Millisecond)
	}

	frame := make([]byte, 255)
	for i := range frame {
		frame[i] = byte(i)
	}
	if err := cli.Put("alice", frame); err != nil {
		t.Fatal(err)
	}
	// Atomic publish via tmp + rename, the way FolderLinkHost writes.
	if err := cli.Put(".bob.tmp", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := cli.Rename(".bob.tmp", "bob"); err != nil {
		t.Fatal(err)
	}

	got, err := cli.Read("alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 255 || got[0] != 0 || got[254] != 254 {
		t.Fatalf("alice content: len=%d first=%d last=%d", len(got), got[0], got[254])
	}
	gotB, err := cli.Read("bob")
	if err != nil || string(gotB) != "hello" {
		t.Fatalf("bob content: %q %v", gotB, err)
	}
	list, err := cli.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list: %+v", list)
	}
	if err := cli.Delete("bob"); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Read("bob"); !os.IsNotExist(err) {
		t.Fatalf("expected missing bob, got %v", err)
	}
	// Host file is the source of truth.
	raw, err := os.ReadFile(filepath.Join(dir, "alice"))
	if err != nil || len(raw) != 255 {
		t.Fatalf("host file: len=%d err=%v", len(raw), err)
	}
}
