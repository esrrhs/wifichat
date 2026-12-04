// Package mockair is a NAN-like frame relay used to test the WiFiChat engine
// and Android UI without real Wi-Fi Aware hardware.
//
// Two (or more) peers connect to a broker. A published frame is forwarded to
// every other subscriber and is retained so a late joiner still sees it, just
// like a Wi-Fi Aware publish. Peers never receive their own frames. The
// carrier size is 255 bytes, matching WifiAwareHost.
//
// Line protocol (space-separated, one command per LF-terminated line):
//
//	HELLO <id> <bssid>
//	PUB <base64-frame>
//	UNPUB
//	FRAME <id> <bssid> <signal> <channel> <base64-frame>   (server → client)
//	OK
//	ERR <message>
package mockair

import (
	"encoding/base64"
	"fmt"
	"strings"
)

const (
	// DefaultAddr is the loopback address the Android emulator reaches via
	// `adb reverse tcp:17831 tcp:17831`.
	DefaultAddr = "127.0.0.1:17831"
	DefaultPort = 17831

	// MaxFrameLen matches Wi-Fi Aware service-specific-info and ssid.MaxFrameLen.
	MaxFrameLen = 255

	DefaultSignal  = -55
	DefaultChannel = 0

	maxLineBytes = 4096
)

const (
	cmdHello = "HELLO"
	cmdPub   = "PUB"
	cmdUnpub = "UNPUB"
	cmdFrame = "FRAME"
	cmdOK    = "OK"
	cmdErr   = "ERR"
)

func encodeFrame(frame []byte) string {
	if len(frame) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(frame)
}

func decodeFrame(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("mockair: bad frame encoding: %w", err)
	}
	if len(b) > MaxFrameLen {
		return nil, fmt.Errorf("mockair: frame length %d exceeds %d", len(b), MaxFrameLen)
	}
	return b, nil
}

func formatHello(id, bssid string) string {
	return cmdHello + " " + id + " " + bssid
}

func formatPub(frame []byte) string {
	if len(frame) == 0 {
		return cmdUnpub
	}
	return cmdPub + " " + encodeFrame(frame)
}

func formatFrame(id, bssid string, signal, channel int, frame []byte) string {
	return fmt.Sprintf("%s %s %s %d %d %s", cmdFrame, id, bssid, signal, channel, encodeFrame(frame))
}

func formatErr(msg string) string {
	return cmdErr + " " + msg
}

// Beacon is one discovered peer frame, identical in spirit to wifi.Beacon.
type Beacon struct {
	SSID    string
	BSSID   string
	Signal  int
	Channel int
}

func beaconsToJSON(beacons []Beacon) string {
	if len(beacons) == 0 {
		return "[]"
	}
	var b strings.Builder
	b.WriteByte('[')
	for i, be := range beacons {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"ssid":`)
		b.WriteString(jsonString(be.SSID))
		b.WriteString(`,"bssid":`)
		b.WriteString(jsonString(be.BSSID))
		b.WriteString(`,"signal":`)
		fmt.Fprintf(&b, "%d", be.Signal)
		b.WriteString(`,"channel":`)
		fmt.Fprintf(&b, "%d", be.Channel)
		b.WriteByte('}')
	}
	b.WriteByte(']')
	return b.String()
}

func jsonString(s string) string {
	// Frames are ASCII91 / ISO-8859-1; escape the JSON meta characters only.
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}
