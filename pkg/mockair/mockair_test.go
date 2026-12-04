package mockair

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func startBroker(t *testing.T) *Server {
	t.Helper()
	s, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.SetLogger(func(string, ...any) {})
	go func() { _ = s.Serve() }()
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestRelayNoSelfEchoAndMaxFrame(t *testing.T) {
	s := startBroker(t)
	a, err := DialIdentity(s.Addr(), "alice", "02:00:00:00:00:0a")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := DialIdentity(s.Addr(), "bob", "02:00:00:00:00:0b")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	frame := bytes.Repeat([]byte("A"), MaxFrameLen)
	if err := a.SetSSID(string(frame)); err != nil {
		t.Fatal(err)
	}

	got := waitScan(t, b, 2*time.Second)
	if len(got) != 1 {
		t.Fatalf("bob should see exactly 1 beacon, got %d (%q)", len(got), beaconsToJSON(got))
	}
	if got[0].SSID != string(frame) {
		t.Fatalf("frame mismatch: len=%d want=%d", len(got[0].SSID), len(frame))
	}
	if got[0].BSSID != "02:00:00:00:00:0a" {
		t.Fatalf("bssid=%s", got[0].BSSID)
	}

	// Alice must not see her own publish, even after a scan delay.
	time.Sleep(50 * time.Millisecond)
	self, err := a.ScanJSON()
	if err != nil {
		t.Fatal(err)
	}
	if self != "[]" {
		t.Fatalf("self-echo: %s", self)
	}

	tooBig := strings.Repeat("B", MaxFrameLen+1)
	if err := a.SetSSID(tooBig); err == nil {
		t.Fatal("expected oversize SetSSID to fail")
	}
}

func TestLateJoinerSeesRetainedFrame(t *testing.T) {
	s := startBroker(t)
	a, err := Dial(s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.SetSSID("held-frame"); err != nil {
		t.Fatal(err)
	}
	// Give the broker a tick to retain the publish before the late joiner HELLO.
	time.Sleep(30 * time.Millisecond)

	c, err := Dial(s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got := waitScan(t, c, 2*time.Second)
	if len(got) != 1 || got[0].SSID != "held-frame" {
		t.Fatalf("late joiner expected retained frame, got %#v", got)
	}
	if got[0].BSSID == c.BSSID() {
		t.Fatal("late joiner saw its own bssid")
	}
}

func TestDistinctIdentities(t *testing.T) {
	s := startBroker(t)
	a, err := Dial(s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Dial(s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if a.ID() == b.ID() || a.BSSID() == b.BSSID() {
		t.Fatalf("clients must have distinct id/bssid: %s/%s vs %s/%s", a.ID(), a.BSSID(), b.ID(), b.BSSID())
	}
}

func waitScan(t *testing.T, c *Client, d time.Duration) []Beacon {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		raw, err := c.ScanJSON()
		if err != nil {
			t.Fatal(err)
		}
		if raw != "[]" {
			// Re-parse via a private drain: pull from a tiny JSON walk.
			return parseTestBeacons(raw)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for beacons on %s", c.ID())
	return nil
}

func parseTestBeacons(raw string) []Beacon {
	// Tiny parser for the format we emit: [{"ssid":"...","bssid":"...","signal":-55,"channel":0}]
	var out []Beacon
	s := strings.TrimSpace(raw)
	if s == "[]" || s == "" {
		return out
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	for _, chunk := range strings.Split(s, "},{") {
		chunk = strings.Trim(chunk, "{}")
		var b Beacon
		for _, field := range strings.Split(chunk, ",") {
			k, v, ok := strings.Cut(field, ":")
			if !ok {
				continue
			}
			k = strings.Trim(k, `"`)
			switch k {
			case "ssid":
				b.SSID = strings.Trim(v, `"`)
			case "bssid":
				b.BSSID = strings.Trim(v, `"`)
			case "signal":
				b.Signal = atoi(v)
			case "channel":
				b.Channel = atoi(v)
			}
		}
		out = append(out, b)
	}
	return out
}

func atoi(s string) int {
	n := 0
	sign := 1
	for i, c := range s {
		if i == 0 && c == '-' {
			sign = -1
			continue
		}
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n * sign
}
