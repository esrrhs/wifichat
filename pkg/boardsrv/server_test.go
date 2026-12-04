package boardsrv

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"wifichat/pkg/board"
	"wifichat/pkg/ssid"
)

func startServer(t *testing.T, frameLen, maxMembers int) *Server {
	t.Helper()
	s := New(Config{
		Listen:     "127.0.0.1:0",
		FrameLen:   frameLen,
		MaxMembers: maxMembers,
		Logger:     func(string, ...any) {},
	})
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve() }()
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestHandshakeAnnouncesFrameLen(t *testing.T) {
	s := startServer(t, 128, 8)
	c, err := Dial(s.Addr(), "lobby", "alice")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.FrameLen() != 128 {
		t.Fatalf("frame_len=%d want 128", c.FrameLen())
	}
	h := c.Hello()
	if h.MaxMembers != 8 || h.Room != "lobby" || h.You != "alice" {
		t.Fatalf("hello %+v", h)
	}
}

func TestWriterCapExcludesViewers(t *testing.T) {
	s := startServer(t, 64, 2)
	a, err := Dial(s.Addr(), "r1", "a")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Dial(s.Addr(), "r1", "b")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	_, err = Dial(s.Addr(), "r1", "c")
	if err == nil || !strings.Contains(err.Error(), "FULL") {
		t.Fatalf("expected FULL, got %v", err)
	}
	v, err := DialViewer(s.Addr(), "r1", "web-1")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if s.RoomMembers("r1") != 2 {
		t.Fatalf("members=%d want 2 (viewer must not count)", s.RoomMembers("r1"))
	}
}

func TestSetBroadcastAndLateJoinSnapshot(t *testing.T) {
	s := startServer(t, 32, 8)
	alice, err := Dial(s.Addr(), "lab", "alice")
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	if err := alice.Write(context.Background(), [][]byte{[]byte("hello-board")}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	bob, err := Dial(s.Addr(), "lab", "bob")
	if err != nil {
		t.Fatal(err)
	}
	defer bob.Close()
	waitBoard(t, bob, "alice", "hello-board")

	view, err := DialViewer(s.Addr(), "lab", "eye")
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	waitBoard(t, view, "alice", "hello-board")

	if err := bob.Write(context.Background(), [][]byte{[]byte("from-bob")}); err != nil {
		t.Fatal(err)
	}
	waitRead(t, alice, "from-bob")
}

func TestViewerCannotWrite(t *testing.T) {
	s := startServer(t, 32, 4)
	v, err := DialViewer(s.Addr(), "lab", "eye")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if err := v.Write(context.Background(), [][]byte{[]byte("nope")}); err == nil {
		t.Fatal("viewer write should fail")
	}
}

func TestGoneOnDisconnect(t *testing.T) {
	s := startServer(t, 32, 4)
	a, err := Dial(s.Addr(), "lab", "alice")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Dial(s.Addr(), "lab", "bob")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err := a.Write(context.Background(), [][]byte{[]byte("x")}); err != nil {
		t.Fatal(err)
	}
	waitBoard(t, b, "alice", "x")
	_ = a.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		found := false
		for _, f := range b.Snapshot() {
			if f.ID == "alice" {
				found = true
			}
		}
		if !found {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("alice board still present after disconnect")
}

func TestRejectOversizeFrame(t *testing.T) {
	s := startServer(t, 16, 4)
	c, err := Dial(s.Addr(), "lab", "alice")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Write(context.Background(), [][]byte{make([]byte, 17)}); err == nil {
		t.Fatal("expected oversize write to fail locally")
	}
}

func TestValidateConfig(t *testing.T) {
	if err := ValidateConfig(Config{FrameLen: 3}); err == nil {
		t.Fatal("expected too-small frame_len to fail")
	}
	if err := ValidateConfig(Config{FrameLen: ssid.MaxFrameLen}); err != nil {
		t.Fatal(err)
	}
}

func waitBoard(t *testing.T, c *Client, id, payload string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, f := range c.Snapshot() {
			if f.ID == id && f.SSID == payload {
				return
			}
		}
		_, _ = c.Read(context.Background())
		time.Sleep(15 * time.Millisecond)
	}
	var got []string
	for _, f := range c.Snapshot() {
		got = append(got, f.ID+"="+f.SSID)
	}
	t.Fatalf("timeout waiting for board %s=%q (have %v)", id, payload, got)
}

func waitRead(t *testing.T, c *Client, payload string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		frames, err := c.Read(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range frames {
			if f.SSID == payload && !f.Own {
				return
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timeout waiting to Read %q", payload)
}

var (
	_ board.Board       = (*Client)(nil)
	_ board.Snapshotter = (*Client)(nil)
)


func TestHTTPHealthAndInfo(t *testing.T) {
	s := startServer(t, 200, 5)
	resp, err := httpGet("http://" + s.Addr() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if resp != "ok\n" && resp != "ok" {
		t.Fatalf("healthz %q", resp)
	}
	info, err := httpGet("http://" + s.Addr() + "/api/info")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(info, `"frame_len":200`) || !strings.Contains(info, `"max_members":5`) {
		t.Fatalf("api/info %s", info)
	}
	page, err := httpGet("http://" + s.Addr() + "/")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, "WiFiChat") {
		t.Fatalf("index missing title, got %d bytes", len(page))
	}
}

func httpGet(url string) (string, error) {
	resp, err := http.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
