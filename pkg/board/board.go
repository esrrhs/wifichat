// Package board is the single-writer, broadcast-read carrier abstraction.
//
// A Board is a named slot (or a small set of parallel slots) that only its
// owner may write. Everyone else, including a self-hosted TCP server, a
// Wi-Fi SSID radio, a shared folder, or a piece of hardware, can read the
// latest values. The chat engine talks only to this interface; concrete
// transports implement it.
package board

import (
	"context"
	"time"
)

// Frame is one observed board (one writer's current payload).
type Frame struct {
	// ID is the writer's stable board identity (client id on a TCP server,
	// BSSID on a Wi-Fi radio, file name in a shared folder).
	ID string
	// BSSID is an optional radio-style address; empty on non-radio boards.
	BSSID string
	// SSID is the raw carrier payload as an 8-bit string (an 802.11 SSID, or
	// a TCP board blob). It is not necessarily UTF-8.
	SSID    string
	Signal  int
	Channel int
	Rev     uint64
	Own     bool
}

// Board is a single-writer, broadcast-read carrier.
type Board interface {
	Name() string
	// FrameLen is the carrier payload length in bytes. Every participant on
	// the same medium must use the same value. A TCP server announces it
	// during the handshake.
	FrameLen() int
	MaxSlots() int
	RecommendedDwell() time.Duration
	RecommendedScanInterval() time.Duration
	// Write publishes this client's own slot(s). An empty or nil slice clears
	// the board (goes off-air). Only the local client may write these slots.
	Write(ctx context.Context, slots [][]byte) error
	// Read returns other writers' current boards (never the local one).
	Read(ctx context.Context) ([]Frame, error)
	RotateIdentity(ctx context.Context) error
	Close() error
}

// Snapshotter is implemented by boards that can also report the local
// client's own published slots alongside everyone else's. Used by the
// board-list UI. Implementations should still omit the local board from Read.
type Snapshotter interface {
	Snapshot() []Frame
}

// StringSlots converts raw slot payloads to 8-bit strings.
func StringSlots(slots [][]byte) []string {
	out := make([]string, len(slots))
	for i, s := range slots {
		out[i] = string(s)
	}
	return out
}

// BytesSlots converts 8-bit strings to raw slot payloads.
func BytesSlots(ssids []string) [][]byte {
	out := make([][]byte, len(ssids))
	for i, s := range ssids {
		out[i] = []byte(s)
	}
	return out
}
