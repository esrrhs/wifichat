package wifi

import (
	"context"
	"time"

	"wifichat/pkg/board"
	"wifichat/pkg/ssid"
)

// AsBoard wraps a Wi-Fi Driver as a board.Board. The driver already follows
// the single-writer, broadcast-read model (SetSSIDs / Scan). frameLen is the
// carrier size (32 for an 802.11 SSID, 255 for Wi-Fi Aware).
func AsBoard(d Driver, frameLen int) board.Board {
	if frameLen <= 0 {
		frameLen = ssid.MaxSSIDBytes
	}
	return &driverBoard{d: d, frameLen: frameLen}
}

type driverBoard struct {
	d        Driver
	frameLen int
}

func (b *driverBoard) Name() string                           { return b.d.Name() }
func (b *driverBoard) FrameLen() int                          { return b.frameLen }
func (b *driverBoard) MaxSlots() int                          { return b.d.MaxSlots() }
func (b *driverBoard) RecommendedDwell() time.Duration        { return b.d.RecommendedDwell() }
func (b *driverBoard) RecommendedScanInterval() time.Duration { return b.d.RecommendedScanInterval() }

func (b *driverBoard) Write(ctx context.Context, slots [][]byte) error {
	return b.d.SetSSIDs(ctx, board.StringSlots(slots))
}

func (b *driverBoard) Read(ctx context.Context) ([]board.Frame, error) {
	beacons, err := b.d.Scan(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]board.Frame, 0, len(beacons))
	for _, be := range beacons {
		if be.SSID == "" {
			continue
		}
		id := be.BSSID
		if id == "" {
			id = be.SSID
		}
		out = append(out, board.Frame{
			ID:      id,
			BSSID:   be.BSSID,
			SSID:    be.SSID,
			Signal:  be.Signal,
			Channel: be.Channel,
		})
	}
	return out, nil
}

func (b *driverBoard) RotateIdentity(ctx context.Context) error {
	return b.d.RotateIdentity(ctx)
}

func (b *driverBoard) Close() error { return b.d.Close() }
