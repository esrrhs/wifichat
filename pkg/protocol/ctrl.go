package protocol

import (
	"encoding/binary"
	"time"
	"unicode/utf8"

	"wifichat/pkg/crypto"
)

// FrameCtrl is the datagram/coding-layer type for a compact single-air-frame
// reliability control PDU (Hello, GapReq, SeqAdv, CumAck). It is to those
// PDUs what FrameMicro is to KindText: a 1-frame encoding that does not use
// the fountain path and does not occupy a multi-chunk transfer slot.
//
// SoftAP 32-byte bodies (typically 22 bytes after the frame MAC) cannot
// hold a Hello: the X25519 public key alone is 32 bytes. TryEncodeCtrlBody
// returns ok=false in that case and the engine falls back to a fountain
// envelope. GapReq, SeqAdv, and CumAck are sized to fit in a 22-byte body
// (GapReq may include fewer IDs). All four always fit in a 255-byte
// Aware/mock body (203–251 bytes after the frame MAC, depending on encoding).

const (
	FrameCtrl FrameType = 2

	CtrlHello  uint8 = 1
	CtrlGapReq uint8 = 2
	CtrlSeqAdv uint8 = 3
	CtrlCumAck uint8 = 4

	ctrlFlagDirect uint8 = 1 << 5
	ctrlKindMask   uint8 = 0x1F

	// CtrlBroadcastHdr is flags + sender-short(2) + salt(4) + plen(1).
	CtrlBroadcastHdr = 8
	// CtrlDirectHdr is flags + sender-short(2) + recipient-short(2) + salt(4) + plen(1).
	CtrlDirectHdr = 10
	CtrlMACSize   = 4
)

// CumAckPayload is a cheap cumulative acknowledgement for one reliability
// scope: "I have received every ID through Through, my oldest missing ID
// is OldestGap (0 if none), and Bitmap describes the next 16 IDs."
type CumAckPayload struct {
	Epoch     uint16
	Through   uint16
	OldestGap uint16
	Bitmap    uint16
}

// SeqReceipt is a compact "I have through X / oldest gap" report about one
// sender, piggybacked on a broadcast Hello.
type SeqReceipt struct {
	Peer      crypto.PeerID
	Through   uint16
	OldestGap uint16
}

// MaxHelloReceipts is the maximum number of SeqReceipts on one Hello.
const MaxHelloReceipts = 4

// CtrlFrame is a decoded compact control frame. Direct frames are returned
// with Opened=false so the engine can derive the ECDH key from a cached
// peer public key and call OpenDirectCtrlFrame.
type CtrlFrame struct {
	Kind        uint8
	Direct      bool
	SenderShort [2]byte
	RecipShort  [2]byte
	Salt        [4]byte
	CtrlID      uint16
	Opened      bool

	hdr []byte
	mac [4]byte
	ct  []byte

	Hello  *HelloPayload
	GapReq *GapReqPayload
	SeqAdv *SeqAdvPayload
	CumAck *CumAckPayload
}

// CtrlEncodeOpts configures a compact control frame.
type CtrlEncodeOpts struct {
	Direct    bool
	Sender    crypto.PeerID
	Recipient crypto.PeerID
	Salt      [4]byte
	// Shared is required when Direct is set (X25519 ECDH secret).
	Shared [32]byte
	Hello  *HelloPayload
	GapReq *GapReqPayload
	SeqAdv *SeqAdvPayload
	CumAck *CumAckPayload
}

// CtrlOverhead is the number of bytes consumed by header + MAC.
func CtrlOverhead(direct bool) int {
	if direct {
		return CtrlDirectHdr + CtrlMACSize
	}
	return CtrlBroadcastHdr + CtrlMACSize
}

// MaxCompactGapIDs is how many missing IDs fit in a GapReq at this body size.
func MaxCompactGapIDs(bodySize int, direct bool) int {
	budget := bodySize - CtrlOverhead(direct)
	if direct {
		// n(1) + 2*n
		n := (budget - 1) / 2
		if n > MaxGapReqIDs {
			n = MaxGapReqIDs
		}
		if n < 0 {
			return 0
		}
		return n
	}
	// target(4) + n(1) + 2*n
	n := (budget - 5) / 2
	if n > MaxGapReqIDs {
		n = MaxGapReqIDs
	}
	if n < 0 {
		return 0
	}
	return n
}

// TryEncodeCtrlBody writes a compact control PDU into a single air-frame body.
// ok is false when the PDU does not fit (notably Hello on a 32-byte SoftAP body).
func TryEncodeCtrlBody(ck *crypto.ChannelKeys, opts CtrlEncodeOpts, bodySize int) (body []byte, ok bool) {
	if ck == nil || bodySize < CtrlOverhead(opts.Direct)+1 {
		return nil, false
	}
	kind, pt, ok := encodeCtrlPayload(opts, bodySize)
	if !ok {
		return nil, false
	}
	if len(pt) > 255 {
		return nil, false
	}
	var hdr []byte
	if opts.Direct {
		hdr = make([]byte, CtrlDirectHdr)
		hdr[0] = (uint8(FrameCtrl) << 6) | ctrlFlagDirect | (kind & ctrlKindMask)
		copy(hdr[1:3], opts.Sender[:2])
		copy(hdr[3:5], opts.Recipient[:2])
		copy(hdr[5:9], opts.Salt[:])
		hdr[9] = uint8(len(pt))
	} else {
		hdr = make([]byte, CtrlBroadcastHdr)
		hdr[0] = (uint8(FrameCtrl) << 6) | (kind & ctrlKindMask)
		copy(hdr[1:3], opts.Sender[:2])
		copy(hdr[3:7], opts.Salt[:])
		hdr[7] = uint8(len(pt))
	}
	var (
		mac [4]byte
		ct  []byte
		err error
	)
	if opts.Direct {
		mac, ct, err = ck.SealDirectCtrl(opts.Shared, hdr, pt)
	} else {
		mac, ct, err = ck.SealBroadcastCtrl(hdr, pt)
	}
	if err != nil || CtrlOverhead(opts.Direct)+len(ct) > bodySize {
		return nil, false
	}
	out := make([]byte, bodySize)
	copy(out, hdr)
	copy(out[len(hdr):], mac[:])
	copy(out[len(hdr)+CtrlMACSize:], ct)
	return out, true
}

func encodeCtrlPayload(opts CtrlEncodeOpts, bodySize int) (kind uint8, pt []byte, ok bool) {
	budget := bodySize - CtrlOverhead(opts.Direct)
	switch {
	case opts.Hello != nil:
		if opts.Direct {
			return 0, nil, false
		}
		pt = encodeCompactHello(*opts.Hello)
		if len(pt) > budget {
			return 0, nil, false
		}
		return CtrlHello, pt, true
	case opts.GapReq != nil:
		g := *opts.GapReq
		maxN := MaxCompactGapIDs(bodySize, opts.Direct)
		if maxN < 1 || len(g.IDs) == 0 {
			return 0, nil, false
		}
		if len(g.IDs) > maxN {
			g.IDs = g.IDs[:maxN]
		}
		pt = encodeCompactGapReq(g, opts.Direct)
		if len(pt) > budget {
			return 0, nil, false
		}
		return CtrlGapReq, pt, true
	case opts.SeqAdv != nil:
		if !opts.Direct {
			return 0, nil, false
		}
		pt = encodeCompactSeqAdv(*opts.SeqAdv)
		if len(pt) > budget {
			return 0, nil, false
		}
		return CtrlSeqAdv, pt, true
	case opts.CumAck != nil:
		if !opts.Direct {
			return 0, nil, false
		}
		pt = encodeCompactCumAck(*opts.CumAck)
		if len(pt) > budget {
			return 0, nil, false
		}
		return CtrlCumAck, pt, true
	default:
		return 0, nil, false
	}
}

func encodeCompactHello(h HelloPayload) []byte {
	nick := truncateUTF8(h.Nick, crypto.MaxNickBytes)
	nRec := len(h.Receipts)
	if nRec > MaxHelloReceipts {
		nRec = MaxHelloReceipts
	}
	b := make([]byte, 4+1+32+1+len(nick)+2+2+2+1+nRec*8)
	binary.BigEndian.PutUint32(b[0:4], uint32(h.Timestamp))
	b[4] = h.Slots
	copy(b[5:37], h.X25519Pub[:])
	b[37] = uint8(len(nick))
	copy(b[38:38+len(nick)], nick)
	off := 38 + len(nick)
	binary.BigEndian.PutUint16(b[off:off+2], h.Epoch)
	binary.BigEndian.PutUint16(b[off+2:off+4], h.LatestSeq)
	binary.BigEndian.PutUint16(b[off+4:off+6], h.OldestSeq)
	off += 6
	b[off] = uint8(nRec)
	off++
	for i := 0; i < nRec; i++ {
		r := h.Receipts[i]
		copy(b[off:off+4], r.Peer[:])
		binary.BigEndian.PutUint16(b[off+4:off+6], r.Through)
		binary.BigEndian.PutUint16(b[off+6:off+8], r.OldestGap)
		off += 8
	}
	return b
}

func decodeCompactHello(pt []byte) (HelloPayload, error) {
	var h HelloPayload
	if len(pt) < 4+1+32+1+6+1 {
		return h, ErrBadFrame
	}
	h.Timestamp = int64(binary.BigEndian.Uint32(pt[0:4]))
	h.Slots = pt[4]
	if h.Slots == 0 {
		h.Slots = 1
	}
	copy(h.X25519Pub[:], pt[5:37])
	nlen := int(pt[37])
	off := 38 + nlen
	if nlen > crypto.MaxNickBytes || off+7 > len(pt) || !utf8.Valid(pt[38:off]) {
		return h, ErrBadFrame
	}
	h.Nick = string(pt[38:off])
	h.Epoch = binary.BigEndian.Uint16(pt[off : off+2])
	h.LatestSeq = binary.BigEndian.Uint16(pt[off+2 : off+4])
	h.OldestSeq = binary.BigEndian.Uint16(pt[off+4 : off+6])
	nRec := int(pt[off+6])
	off += 7
	if nRec < 0 || nRec > MaxHelloReceipts || off+nRec*8 != len(pt) {
		return h, ErrBadFrame
	}
	if nRec > 0 {
		h.Receipts = make([]SeqReceipt, nRec)
		for i := 0; i < nRec; i++ {
			copy(h.Receipts[i].Peer[:], pt[off:off+4])
			h.Receipts[i].Through = binary.BigEndian.Uint16(pt[off+4 : off+6])
			h.Receipts[i].OldestGap = binary.BigEndian.Uint16(pt[off+6 : off+8])
			off += 8
		}
	}
	return h, nil
}

func encodeCompactGapReq(g GapReqPayload, direct bool) []byte {
	ids := g.IDs
	if len(ids) > MaxGapReqIDs {
		ids = ids[:MaxGapReqIDs]
	}
	if direct {
		b := make([]byte, 1+2*len(ids))
		b[0] = uint8(len(ids))
		for i, id := range ids {
			binary.BigEndian.PutUint16(b[1+2*i:3+2*i], id)
		}
		return b
	}
	b := make([]byte, 4+1+2*len(ids))
	copy(b[0:4], g.Target[:])
	b[4] = uint8(len(ids))
	for i, id := range ids {
		binary.BigEndian.PutUint16(b[5+2*i:7+2*i], id)
	}
	return b
}

func decodeCompactGapReq(pt []byte, direct bool, defaultTarget crypto.PeerID) (GapReqPayload, error) {
	var g GapReqPayload
	if direct {
		if len(pt) < 1+2 {
			return g, ErrBadFrame
		}
		n := int(pt[0])
		if n == 0 || n > MaxGapReqIDs || len(pt) != 1+2*n {
			return g, ErrBadFrame
		}
		g.Target = defaultTarget
		g.IDs = make([]uint16, n)
		for i := 0; i < n; i++ {
			g.IDs[i] = binary.BigEndian.Uint16(pt[1+2*i : 3+2*i])
		}
		g.Timestamp = time.Now().Unix()
		return g, nil
	}
	if len(pt) < 4+1+2 {
		return g, ErrBadFrame
	}
	copy(g.Target[:], pt[0:4])
	n := int(pt[4])
	if n == 0 || n > MaxGapReqIDs || len(pt) != 5+2*n {
		return g, ErrBadFrame
	}
	g.IDs = make([]uint16, n)
	for i := 0; i < n; i++ {
		g.IDs[i] = binary.BigEndian.Uint16(pt[5+2*i : 7+2*i])
	}
	g.Timestamp = time.Now().Unix()
	return g, nil
}

func encodeCompactSeqAdv(s SeqAdvPayload) []byte {
	b := make([]byte, 6)
	binary.BigEndian.PutUint16(b[0:2], s.Epoch)
	binary.BigEndian.PutUint16(b[2:4], s.LatestSeq)
	binary.BigEndian.PutUint16(b[4:6], s.OldestSeq)
	return b
}

func decodeCompactSeqAdv(pt []byte) (SeqAdvPayload, error) {
	var s SeqAdvPayload
	if len(pt) != 6 {
		return s, ErrBadFrame
	}
	s.Epoch = binary.BigEndian.Uint16(pt[0:2])
	s.LatestSeq = binary.BigEndian.Uint16(pt[2:4])
	s.OldestSeq = binary.BigEndian.Uint16(pt[4:6])
	s.Timestamp = time.Now().Unix()
	return s, nil
}

func encodeCompactCumAck(c CumAckPayload) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint16(b[0:2], c.Epoch)
	binary.BigEndian.PutUint16(b[2:4], c.Through)
	binary.BigEndian.PutUint16(b[4:6], c.OldestGap)
	binary.BigEndian.PutUint16(b[6:8], c.Bitmap)
	return b
}

func decodeCompactCumAck(pt []byte) (CumAckPayload, error) {
	var c CumAckPayload
	if len(pt) != 8 {
		return c, ErrBadFrame
	}
	c.Epoch = binary.BigEndian.Uint16(pt[0:2])
	c.Through = binary.BigEndian.Uint16(pt[2:4])
	c.OldestGap = binary.BigEndian.Uint16(pt[4:6])
	c.Bitmap = binary.BigEndian.Uint16(pt[6:8])
	return c, nil
}

func parseCtrlHeader(body []byte) (cf *CtrlFrame, hdrLen int, err error) {
	if len(body) < CtrlBroadcastHdr+CtrlMACSize+1 {
		return nil, 0, ErrBadFrame
	}
	flags := body[0]
	if FrameType(flags>>6) != FrameCtrl {
		return nil, 0, ErrBadFrame
	}
	kind := flags & ctrlKindMask
	direct := (flags & ctrlFlagDirect) != 0
	hdrLen = CtrlBroadcastHdr
	if direct {
		hdrLen = CtrlDirectHdr
	}
	if kind != CtrlHello && kind != CtrlGapReq && kind != CtrlSeqAdv && kind != CtrlCumAck {
		return nil, 0, ErrBadFrame
	}
	if direct && kind == CtrlHello {
		return nil, 0, ErrBadFrame
	}
	if !direct && (kind == CtrlSeqAdv || kind == CtrlCumAck) {
		return nil, 0, ErrBadFrame
	}
	if len(body) < hdrLen+CtrlMACSize {
		return nil, 0, ErrBadFrame
	}
	plen := int(body[hdrLen-1])
	if plen < 1 || hdrLen+CtrlMACSize+plen > len(body) {
		return nil, 0, ErrBadFrame
	}
	cf = &CtrlFrame{Kind: kind, Direct: direct}
	copy(cf.SenderShort[:], body[1:3])
	if direct {
		copy(cf.RecipShort[:], body[3:5])
		copy(cf.Salt[:], body[5:9])
	} else {
		copy(cf.Salt[:], body[3:7])
	}
	cf.CtrlID = binary.BigEndian.Uint16(cf.Salt[0:2]) ^ binary.BigEndian.Uint16(cf.Salt[2:4])
	cf.hdr = append([]byte(nil), body[:hdrLen]...)
	copy(cf.mac[:], body[hdrLen:hdrLen+CtrlMACSize])
	cf.ct = append([]byte(nil), body[hdrLen+CtrlMACSize:hdrLen+CtrlMACSize+plen]...)
	return cf, hdrLen, nil
}

func finishCtrlOpen(cf *CtrlFrame, pt []byte) error {
	switch cf.Kind {
	case CtrlHello:
		h, err := decodeCompactHello(pt)
		if err != nil {
			return err
		}
		if err := checkTimestamp(h.Timestamp); err != nil {
			return err
		}
		cf.Hello = &h
	case CtrlGapReq:
		var implicit crypto.PeerID
		g, err := decodeCompactGapReq(pt, cf.Direct, implicit)
		if err != nil {
			return err
		}
		cf.GapReq = &g
	case CtrlSeqAdv:
		s, err := decodeCompactSeqAdv(pt)
		if err != nil {
			return err
		}
		cf.SeqAdv = &s
	case CtrlCumAck:
		c, err := decodeCompactCumAck(pt)
		if err != nil {
			return err
		}
		cf.CumAck = &c
	default:
		return ErrBadFrame
	}
	cf.Opened = true
	cf.ct = nil
	return nil
}

// openBroadcastCtrlFrame authenticates a room-key compact control frame.
func openBroadcastCtrlFrame(ck *crypto.ChannelKeys, cf *CtrlFrame) error {
	if cf == nil || cf.Direct {
		return ErrBadFrame
	}
	pt, err := ck.OpenBroadcastCtrl(cf.hdr, cf.mac, cf.ct)
	if err != nil {
		return err
	}
	return finishCtrlOpen(cf, pt)
}

// OpenDirectCtrlFrame authenticates a Direct compact control frame using the
// ECDH shared secret with the sender. Recipient short must already have been
// checked by the caller.
func OpenDirectCtrlFrame(ck *crypto.ChannelKeys, shared [32]byte, cf *CtrlFrame) error {
	if cf == nil || !cf.Direct {
		return ErrBadFrame
	}
	pt, err := ck.OpenDirectCtrl(shared, cf.hdr, cf.mac, cf.ct)
	if err != nil {
		return err
	}
	return finishCtrlOpen(cf, pt)
}
