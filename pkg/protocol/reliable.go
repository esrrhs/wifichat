package protocol

import (
	"encoding/binary"
	"time"

	"wifichat/pkg/crypto"
)

// Reliability sits above the datagram/coding layer (SSID frames, micro
// datagrams, fountain/erasure chunks and their ACKs — the "IP-like" path)
// and below the chat UI.
//
// It is not connection-oriented. Each reliability scope has its own
// monotonically increasing MsgID space and send window:
//
//   - Broadcast (public or a room/passphrase): one sequence for that
//     channel's public/room text and files. Hello LatestSeq/OldestSeq
//     advertise only this scope.
//   - Direct (one DM peer, on a channel): a separate sequence for
//     messages to that peer. Trailing gaps are advertised with a Direct
//     KindSeqAdv, never via the broadcast Hello.
//
// Receivers learn a sender's latest ID from a scoped advertisement
// (Hello or KindSeqAdv) or from a later message in the same scope, and
// emit a KindGapReq. Scope is implicit: a broadcast GapReq repairs the
// current channel; a Direct GapReq repairs the DM with that peer. The
// sender retransmits complete messages from the matching window over
// the same datagram path. Retransmitting a payload does not allocate a
// new MsgID.
//
// A MicroFrame is only a compact datagram encoding of a KindText
// reliability PDU (it carries the same MsgID and epoch). Hello, GapReq,
// SeqAdv, and CumAck prefer a compact FrameCtrl (one air frame). On a
// 32-byte SoftAP body Hello does not fit (the X25519 public key is 32
// bytes) and falls back to a fountain envelope; GapReq may carry fewer
// IDs so it still fits in one frame.
//
// Epoch is a random per-process session identifier (0 is reserved for
// legacy peers). When it changes, receivers reset that sender's receive
// state instead of colliding with a previous life's IDs.

const (
	// DefaultSendWindow is the default number of recent logical messages a
	// sender retains for retransmission in one reliability scope.
	DefaultSendWindow = 128
	// DefaultSendBufferBytes is the default byte budget of one send window.
	// A single oversized file may temporarily exceed this; older entries
	// are evicted until the window is at or under the budget. 2 MiB holds
	// a long chat history or a couple of modest files without approaching
	// 128 × 8 MiB of retained payloads.
	DefaultSendBufferBytes = 2 * 1024 * 1024
	// MaxGapReqIDs is the maximum number of missing IDs in one KindGapReq.
	MaxGapReqIDs = 8
)

// GapReqPayload is the reliability-layer request: "please resend these
// MsgIDs from Target's send window." The window is implied by the
// envelope: a room-key broadcast repairs Target's broadcast scope on
// this channel; a Direct envelope repairs Target's DM scope with the
// requester.
type GapReqPayload struct {
	Timestamp int64
	Target    crypto.PeerID
	IDs       []uint16
}

// SeqAdvPayload advertises a Direct (DM) send window so the recipient
// can detect a trailing gap without learning it from a later message.
// It is only sent as a Direct envelope; broadcast latest/oldest stay on Hello.
type SeqAdvPayload struct {
	Timestamp int64
	Epoch     uint16
	LatestSeq uint16
	OldestSeq uint16
}

// SealGapReq encodes a gap request as an envelope. For a one-to-one
// (DM) recovery, set opts.Direct and address the original sender. For
// one-to-many broadcast recovery, leave Direct unset so the request
// is bound to the channel and any peer can carry it; only Target should
// serve it.
func SealGapReq(opts SealOptions, target crypto.PeerID, ids []uint16) ([]byte, error) {
	if len(ids) > MaxGapReqIDs {
		ids = ids[:MaxGapReqIDs]
	}
	if len(ids) == 0 {
		return nil, ErrBadEnvelope
	}
	opts.MsgID = 0 // control PDU; not a sequenced chat/file message
	inner := encodeGapReq(GapReqPayload{
		Timestamp: time.Now().Unix(),
		Target:    target,
		IDs:       append([]uint16(nil), ids...),
	})
	return sealRawEnvelope(opts, KindGapReq, inner)
}

// SealSeqAdv encodes a Direct-only advertisement of a DM send window.
func SealSeqAdv(opts SealOptions, latest, oldest uint16) ([]byte, error) {
	if !opts.Direct {
		return nil, ErrBadEnvelope
	}
	opts.MsgID = 0
	inner := encodeSeqAdv(SeqAdvPayload{
		Timestamp: time.Now().Unix(),
		Epoch:     opts.Epoch,
		LatestSeq: latest,
		OldestSeq: oldest,
	})
	return sealRawEnvelope(opts, KindSeqAdv, inner)
}

func encodeGapReq(g GapReqPayload) []byte {
	ids := g.IDs
	if len(ids) > MaxGapReqIDs {
		ids = ids[:MaxGapReqIDs]
	}
	b := make([]byte, 8+4+1+2*len(ids))
	binary.BigEndian.PutUint64(b[0:8], uint64(g.Timestamp))
	copy(b[8:12], g.Target[:])
	b[12] = uint8(len(ids))
	for i, id := range ids {
		binary.BigEndian.PutUint16(b[13+2*i:15+2*i], id)
	}
	return b
}

func decodeGapReq(b []byte) (GapReqPayload, error) {
	var g GapReqPayload
	if len(b) < 8+4+1 {
		return g, ErrBadEnvelope
	}
	g.Timestamp = int64(binary.BigEndian.Uint64(b[0:8]))
	copy(g.Target[:], b[8:12])
	n := int(b[12])
	if n == 0 || n > MaxGapReqIDs || len(b) != 13+2*n {
		return g, ErrBadEnvelope
	}
	g.IDs = make([]uint16, n)
	for i := 0; i < n; i++ {
		g.IDs[i] = binary.BigEndian.Uint16(b[13+2*i : 15+2*i])
	}
	return g, nil
}

func encodeSeqAdv(s SeqAdvPayload) []byte {
	b := make([]byte, 8+2+2+2)
	binary.BigEndian.PutUint64(b[0:8], uint64(s.Timestamp))
	binary.BigEndian.PutUint16(b[8:10], s.Epoch)
	binary.BigEndian.PutUint16(b[10:12], s.LatestSeq)
	binary.BigEndian.PutUint16(b[12:14], s.OldestSeq)
	return b
}

func decodeSeqAdv(b []byte) (SeqAdvPayload, error) {
	var s SeqAdvPayload
	if len(b) != 14 {
		return s, ErrBadEnvelope
	}
	s.Timestamp = int64(binary.BigEndian.Uint64(b[0:8]))
	s.Epoch = binary.BigEndian.Uint16(b[8:10])
	s.LatestSeq = binary.BigEndian.Uint16(b[10:12])
	s.OldestSeq = binary.BigEndian.Uint16(b[12:14])
	return s, nil
}
