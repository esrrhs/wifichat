package protocol

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"wifichat/pkg/crypto"
)

type EnvelopeKind uint8

const (
	KindHello     EnvelopeKind = 1
	KindText      EnvelopeKind = 2
	KindFile      EnvelopeKind = 3
	KindGapReq    EnvelopeKind = 4 // reliability-layer: request missing MsgIDs
	KindSeqAdv    EnvelopeKind = 5 // reliability-layer: Direct DM window advertisement
	KindFileBlock EnvelopeKind = 6 // one block of a split file (same scope, own MsgID)

	envelopeVersion uint8 = 1
	flagDirect      uint8 = 1 << 3
	flagCompressed  uint8 = 1 << 4

	MaxEnvelopePlaintext = 8 * 1024 * 1024 // 8 MiB max uncompressed file/text payload
	MaxClockSkew         = 10 * time.Minute
	// FileBlockSize is the default reliability-layer file block size.
	// Each block is one send-window entry and is repaired independently.
	// 32 KiB is about two fountain generations on a 255-byte Aware/mock
	// body and many generations on a 32-byte SoftAP body; an 8 MiB file
	// is 256 blocks, subject to the 128-entry / 2 MiB send-window caps
	// (older blocks evict first).
	FileBlockSize = 32 * 1024
)

var (
	ErrBadEnvelope     = errors.New("protocol: malformed envelope")
	ErrNotForUs        = errors.New("protocol: direct E2EE envelope addressed to another peer")
	ErrSenderSpoof     = errors.New("protocol: sender PeerID does not match X25519 public key")
	ErrReplayTimestamp = errors.New("protocol: envelope timestamp outside allowed window")
	ErrFileIntegrity   = errors.New("protocol: file SHA-256 integrity mismatch")
)

type HelloPayload struct {
	Timestamp int64
	Slots     uint8
	X25519Pub [32]byte
	Nick      string
	// LatestSeq is the sender's most recently assigned logical message ID
	// on this broadcast channel (0 if none). OldestSeq is the oldest ID
	// still in that send buffer (0 if empty). DM IDs are never advertised here.
	LatestSeq uint16
	OldestSeq uint16
	// Epoch is the sender's current reliability session (0 on legacy hellos).
	Epoch uint16
	// Receipts are cheap broadcast cumulative acks ("I have through X /
	// oldest gap") for other senders on this channel. Never used for DMs.
	Receipts []SeqReceipt
}

type TextPayload struct {
	Timestamp int64
	MsgID     uint16
	Epoch     uint16
	Nick      string
	Text      string
}

type FilePayload struct {
	Timestamp  int64
	MsgID      uint16
	Epoch      uint16
	Nick       string
	FileName   string
	SHA256     [32]byte // full-file digest (every block carries the same value)
	FileSize   uint32
	BlockSize  uint32
	BlockIndex uint16
	BlockCount uint16
	Data       []byte // this block (or the whole file for a legacy KindFile)
}

type DecodedEnvelope struct {
	Kind        EnvelopeKind
	Direct      bool
	Compressed  bool
	SenderID    crypto.PeerID
	RecipientID crypto.PeerID
	SenderPub   [32]byte // populated on KindHello or Direct E2EE messages
	Salt        [4]byte
	MsgID       uint16 // logical ID for text/file; 0 on Hello / control / legacy
	Epoch       uint16
	Hello       *HelloPayload
	Text        *TextPayload
	File        *FilePayload
	GapReq      *GapReqPayload
	SeqAdv      *SeqAdvPayload
}

// SealOptions configures how an Envelope is encrypted (Room broadcast vs Direct X25519 E2EE).
type SealOptions struct {
	XferID        uint16
	Sender        *crypto.Identity
	Channel       *crypto.ChannelKeys
	Direct        bool
	RecipientID   crypto.PeerID
	RecipientXPub [32]byte
	// MsgID is the logical per-scope sequence for KindText / KindFile.
	MsgID uint16
	// Epoch is the sender's reliability session, carried on Hello and
	// sequenced PDUs so a restart does not collide with a previous life.
	Epoch uint16
	// LatestSeq / OldestSeq are piggybacked on KindHello (broadcast scope
	// of this channel) so receivers can detect trailing gaps.
	LatestSeq uint16
	OldestSeq uint16
	// Receipts are cheap broadcast cumulative acks piggybacked on Hello.
	Receipts []SeqReceipt
}

func SealHello(opts SealOptions, slots uint8) ([]byte, error) {
	pub := opts.Sender.Public()
	if slots == 0 {
		slots = 1
	}
	inner := encodeHello(HelloPayload{
		Timestamp: time.Now().Unix(),
		Slots:     slots,
		X25519Pub: pub.X25519Pub,
		Nick:      pub.Nick,
		LatestSeq: opts.LatestSeq,
		OldestSeq: opts.OldestSeq,
		Epoch:     opts.Epoch,
		Receipts:  opts.Receipts,
	})
	opts.Direct = false
	return sealRawEnvelope(opts, KindHello, inner)
}

func SealText(opts SealOptions, text string) ([]byte, error) {
	pub := opts.Sender.Public()
	inner := encodeText(TextPayload{
		Timestamp: time.Now().Unix(),
		MsgID:     opts.MsgID,
		Epoch:     opts.Epoch,
		Nick:      pub.Nick,
		Text:      text,
	})
	return sealRawEnvelope(opts, KindText, inner)
}

func SealFile(opts SealOptions, fileName string, data []byte) ([]byte, error) {
	if len(data) > MaxEnvelopePlaintext-256 {
		return nil, fmt.Errorf("file size %d exceeds limit (%d bytes)", len(data), MaxEnvelopePlaintext-256)
	}
	cleanName := SanitizeFileName(fileName)
	pub := opts.Sender.Public()
	inner := encodeFile(FilePayload{
		Timestamp:  time.Now().Unix(),
		MsgID:      opts.MsgID,
		Epoch:      opts.Epoch,
		Nick:       pub.Nick,
		FileName:   cleanName,
		SHA256:     sha256.Sum256(data),
		FileSize:   uint32(len(data)),
		BlockSize:  uint32(len(data)),
		BlockIndex: 0,
		BlockCount: 1,
		Data:       data,
	})
	return sealRawEnvelope(opts, KindFile, inner)
}

// SealFileBlock encodes one reliability-layer file block. sha is the
// SHA-256 of the complete file; data is only this block's bytes.
func SealFileBlock(opts SealOptions, fileName string, sha [32]byte, fileSize, blockSize uint32, index, count uint16, data []byte) ([]byte, error) {
	if int(fileSize) > MaxEnvelopePlaintext-256 {
		return nil, fmt.Errorf("file size %d exceeds limit (%d bytes)", fileSize, MaxEnvelopePlaintext-256)
	}
	if count == 0 || index >= count || blockSize == 0 {
		return nil, ErrBadEnvelope
	}
	cleanName := SanitizeFileName(fileName)
	pub := opts.Sender.Public()
	inner := encodeFileBlock(FilePayload{
		Timestamp:  time.Now().Unix(),
		MsgID:      opts.MsgID,
		Epoch:      opts.Epoch,
		Nick:       pub.Nick,
		FileName:   cleanName,
		SHA256:     sha,
		FileSize:   fileSize,
		BlockSize:  blockSize,
		BlockIndex: index,
		BlockCount: count,
		Data:       data,
	})
	return sealRawEnvelope(opts, KindFileBlock, inner)
}

// SplitFileBlocks partitions data into reliability-layer file blocks.
// A nil or empty file yields one empty block. blockSize <= 0 uses FileBlockSize.
func SplitFileBlocks(data []byte, blockSize int) (blocks [][]byte, size int) {
	if blockSize <= 0 {
		blockSize = FileBlockSize
	}
	if len(data) == 0 {
		return [][]byte{[]byte{}}, blockSize
	}
	n := (len(data) + blockSize - 1) / blockSize
	blocks = make([][]byte, n)
	for i := 0; i < n; i++ {
		start := i * blockSize
		end := start + blockSize
		if end > len(data) {
			end = len(data)
		}
		blocks[i] = append([]byte(nil), data[start:end]...)
	}
	return blocks, blockSize
}

func FileBlockCount(fileSize, blockSize int) int {
	if blockSize <= 0 {
		blockSize = FileBlockSize
	}
	if fileSize <= 0 {
		return 1
	}
	return (fileSize + blockSize - 1) / blockSize
}

func sealRawEnvelope(opts SealOptions, kind EnvelopeKind, inner []byte) ([]byte, error) {
	pub := opts.Sender.Public()
	salt := opts.Sender.NextSalt()

	payload, didCompress := compressDeflate(inner)
	flags := (envelopeVersion << 5) | (uint8(kind) & 0x07)
	if opts.Direct {
		flags |= flagDirect
	}
	if didCompress {
		flags |= flagCompressed
	}

	hdrLen := 1 + 4 + 4
	if opts.Direct {
		hdrLen += 4 + 32
	}
	hdr := make([]byte, hdrLen)
	hdr[0] = flags
	copy(hdr[1:5], pub.PeerID[:])
	copy(hdr[5:9], salt[:])
	if opts.Direct {
		copy(hdr[9:13], opts.RecipientID[:])
		copy(hdr[13:45], pub.X25519Pub[:])
	}

	var aeadKey [32]byte
	if opts.Direct {
		shared, err := opts.Sender.ECDH(opts.RecipientXPub)
		if err != nil {
			return nil, fmt.Errorf("x25519 ecdh: %w", err)
		}
		aeadKey = opts.Channel.DeriveDirectKey(shared)
	} else {
		aeadKey = opts.Channel.RoomKey()
	}

	ad := buildEnvelopeAD(opts.XferID, hdr)
	ct, err := crypto.SealAEAD(aeadKey, ad, payload, ad)
	if err != nil {
		return nil, err
	}

	bodyLen := len(hdr) + len(ct)
	var out []byte
	out = binary.AppendUvarint(out, uint64(bodyLen))
	out = append(out, hdr...)
	out = append(out, ct...)
	return out, nil
}

// OpenEnvelope parses, authenticates, and decrypts a reassembled multi-chunk Envelope.
func OpenEnvelope(xferID uint16, local *crypto.Identity, ck *crypto.ChannelKeys, raw []byte) (*DecodedEnvelope, error) {
	bodyLen, n := binary.Uvarint(raw)
	if n <= 0 || bodyLen == 0 || uint64(len(raw)-n) < bodyLen {
		return nil, ErrBadEnvelope
	}
	env := raw[n : n+int(bodyLen)]
	if len(env) < 1+4+4+16 {
		return nil, ErrBadEnvelope
	}

	flags := env[0]
	ver := flags >> 5
	if ver != envelopeVersion {
		return nil, ErrBadEnvelope
	}
	kind := EnvelopeKind(flags & 0x07)
	direct := (flags & flagDirect) != 0
	compressed := (flags & flagCompressed) != 0

	hdrLen := 1 + 4 + 4
	if direct {
		hdrLen += 4 + 32
	}
	if len(env) < hdrLen+16 {
		return nil, ErrBadEnvelope
	}
	hdr := env[:hdrLen]
	ct := env[hdrLen:]

	var senderID, recipientID crypto.PeerID
	var senderPub [32]byte
	var salt [4]byte
	copy(senderID[:], hdr[1:5])
	copy(salt[:], hdr[5:9])

	var aeadKey [32]byte
	if direct {
		copy(recipientID[:], hdr[9:13])
		copy(senderPub[:], hdr[13:45])
		if local == nil || local.Public().PeerID != recipientID {
			return nil, ErrNotForUs
		}
		if crypto.DerivePeerID(senderPub) != senderID {
			return nil, ErrSenderSpoof
		}
		shared, err := local.ECDH(senderPub)
		if err != nil {
			return nil, err
		}
		aeadKey = ck.DeriveDirectKey(shared)
	} else {
		aeadKey = ck.RoomKey()
	}

	ad := buildEnvelopeAD(xferID, hdr)
	pt, err := crypto.OpenAEAD(aeadKey, ad, ct, ad)
	if err != nil {
		return nil, err
	}
	if compressed {
		pt, err = decompressDeflate(pt, MaxEnvelopePlaintext)
		if err != nil {
			return nil, err
		}
	}

	dec := &DecodedEnvelope{
		Kind:        kind,
		Direct:      direct,
		Compressed:  compressed,
		SenderID:    senderID,
		RecipientID: recipientID,
		SenderPub:   senderPub,
		Salt:        salt,
	}

	switch kind {
	case KindHello:
		h, err := decodeHello(pt)
		if err != nil {
			return nil, err
		}
		if crypto.DerivePeerID(h.X25519Pub) != senderID {
			return nil, ErrSenderSpoof
		}
		if err := checkTimestamp(h.Timestamp); err != nil {
			return nil, err
		}
		dec.SenderPub = h.X25519Pub
		dec.Hello = &h
		dec.Epoch = h.Epoch
	case KindText:
		tm, err := decodeText(pt)
		if err != nil {
			return nil, err
		}
		if err := checkTimestamp(tm.Timestamp); err != nil {
			return nil, err
		}
		dec.Text = &tm
		dec.MsgID = tm.MsgID
		dec.Epoch = tm.Epoch
	case KindFile:
		fm, err := decodeFile(pt)
		if err != nil {
			return nil, err
		}
		if err := checkTimestamp(fm.Timestamp); err != nil {
			return nil, err
		}
		dec.File = &fm
		dec.MsgID = fm.MsgID
		dec.Epoch = fm.Epoch
	case KindFileBlock:
		fm, err := decodeFileBlock(pt)
		if err != nil {
			return nil, err
		}
		if err := checkTimestamp(fm.Timestamp); err != nil {
			return nil, err
		}
		dec.File = &fm
		dec.MsgID = fm.MsgID
		dec.Epoch = fm.Epoch
	case KindGapReq:
		g, err := decodeGapReq(pt)
		if err != nil {
			return nil, err
		}
		if err := checkTimestamp(g.Timestamp); err != nil {
			return nil, err
		}
		dec.GapReq = &g
	case KindSeqAdv:
		sa, err := decodeSeqAdv(pt)
		if err != nil {
			return nil, err
		}
		if err := checkTimestamp(sa.Timestamp); err != nil {
			return nil, err
		}
		dec.SeqAdv = &sa
		dec.Epoch = sa.Epoch
	default:
		return nil, ErrBadEnvelope
	}
	return dec, nil
}

func buildEnvelopeAD(xferID uint16, hdr []byte) []byte {
	ad := make([]byte, len("wifichat-env-v1")+2+len(hdr))
	n := copy(ad, "wifichat-env-v1")
	binary.BigEndian.PutUint16(ad[n:n+2], xferID)
	copy(ad[n+2:], hdr)
	return ad
}

func checkTimestamp(ts int64) error {
	skew := time.Since(time.Unix(ts, 0))
	if skew > MaxClockSkew || skew < -MaxClockSkew {
		return ErrReplayTimestamp
	}
	return nil
}

func encodeHello(h HelloPayload) []byte {
	nick := truncateUTF8(h.Nick, crypto.MaxNickBytes)
	nRec := len(h.Receipts)
	if nRec > MaxHelloReceipts {
		nRec = MaxHelloReceipts
	}
	extra := 6
	if nRec > 0 {
		extra += 1 + nRec*8
	}
	b := make([]byte, 8+1+32+1+len(nick)+extra)
	binary.BigEndian.PutUint64(b[0:8], uint64(h.Timestamp))
	b[8] = h.Slots
	copy(b[9:41], h.X25519Pub[:])
	b[41] = uint8(len(nick))
	copy(b[42:42+len(nick)], nick)
	off := 42 + len(nick)
	binary.BigEndian.PutUint16(b[off:off+2], h.LatestSeq)
	binary.BigEndian.PutUint16(b[off+2:off+4], h.OldestSeq)
	binary.BigEndian.PutUint16(b[off+4:off+6], h.Epoch)
	off += 6
	if nRec > 0 {
		b[off] = uint8(nRec)
		off++
		for i := 0; i < nRec; i++ {
			r := h.Receipts[i]
			copy(b[off:off+4], r.Peer[:])
			binary.BigEndian.PutUint16(b[off+4:off+6], r.Through)
			binary.BigEndian.PutUint16(b[off+6:off+8], r.OldestGap)
			off += 8
		}
	}
	return b
}

func decodeHello(b []byte) (HelloPayload, error) {
	var h HelloPayload
	if len(b) < 42 {
		return h, ErrBadEnvelope
	}
	h.Timestamp = int64(binary.BigEndian.Uint64(b[0:8]))
	h.Slots = b[8]
	if h.Slots == 0 {
		h.Slots = 1
	}
	copy(h.X25519Pub[:], b[9:41])
	nlen := int(b[41])
	base := 42 + nlen
	// Legacy hellos are exactly base bytes; a later revision appends
	// Latest/Oldest (4 bytes); then Epoch (2 bytes); current hellos may
	// also append a receipt trailer (1 + n*8 bytes).
	if nlen > crypto.MaxNickBytes || base > len(b) || !utf8.Valid(b[42:base]) {
		return h, ErrBadEnvelope
	}
	switch {
	case len(b) == base:
	case len(b) == base+4:
	case len(b) == base+6:
	case len(b) > base+6:
		nRec := int(b[base+6])
		if nRec < 1 || nRec > MaxHelloReceipts || len(b) != base+7+nRec*8 {
			return h, ErrBadEnvelope
		}
	default:
		return h, ErrBadEnvelope
	}
	h.Nick = string(b[42:base])
	if len(b) >= base+4 {
		h.LatestSeq = binary.BigEndian.Uint16(b[base : base+2])
		h.OldestSeq = binary.BigEndian.Uint16(b[base+2 : base+4])
	}
	if len(b) >= base+6 {
		h.Epoch = binary.BigEndian.Uint16(b[base+4 : base+6])
	}
	if len(b) > base+6 {
		nRec := int(b[base+6])
		h.Receipts = make([]SeqReceipt, nRec)
		off := base + 7
		for i := 0; i < nRec; i++ {
			copy(h.Receipts[i].Peer[:], b[off:off+4])
			h.Receipts[i].Through = binary.BigEndian.Uint16(b[off+4 : off+6])
			h.Receipts[i].OldestGap = binary.BigEndian.Uint16(b[off+6 : off+8])
			off += 8
		}
	}
	return h, nil
}

func encodeText(t TextPayload) []byte {
	nick := truncateUTF8(t.Nick, crypto.MaxNickBytes)
	b := make([]byte, 8+2+2+1+len(nick)+len(t.Text))
	binary.BigEndian.PutUint64(b[0:8], uint64(t.Timestamp))
	binary.BigEndian.PutUint16(b[8:10], t.MsgID)
	binary.BigEndian.PutUint16(b[10:12], t.Epoch)
	b[12] = uint8(len(nick))
	copy(b[13:13+len(nick)], nick)
	copy(b[13+len(nick):], t.Text)
	return b
}

func decodeText(b []byte) (TextPayload, error) {
	var t TextPayload
	if len(b) < 13 {
		return t, ErrBadEnvelope
	}
	t.Timestamp = int64(binary.BigEndian.Uint64(b[0:8]))
	t.MsgID = binary.BigEndian.Uint16(b[8:10])
	t.Epoch = binary.BigEndian.Uint16(b[10:12])
	nlen := int(b[12])
	if 13+nlen > len(b) || nlen > crypto.MaxNickBytes {
		return t, ErrBadEnvelope
	}
	if !utf8.Valid(b[13:13+nlen]) || !utf8.Valid(b[13+nlen:]) {
		return t, ErrBadEnvelope
	}
	t.Nick = string(b[13 : 13+nlen])
	t.Text = string(b[13+nlen:])
	return t, nil
}

func encodeFile(f FilePayload) []byte {
	nick := truncateUTF8(f.Nick, crypto.MaxNickBytes)
	name := truncateUTF8(SanitizeFileName(f.FileName), 128)
	b := make([]byte, 8+2+2+1+len(nick)+1+len(name)+32+len(f.Data))
	off := 0
	binary.BigEndian.PutUint64(b[off:off+8], uint64(f.Timestamp))
	off += 8
	binary.BigEndian.PutUint16(b[off:off+2], f.MsgID)
	off += 2
	binary.BigEndian.PutUint16(b[off:off+2], f.Epoch)
	off += 2
	b[off] = uint8(len(nick))
	off++
	copy(b[off:off+len(nick)], nick)
	off += len(nick)
	b[off] = uint8(len(name))
	off++
	copy(b[off:off+len(name)], name)
	off += len(name)
	copy(b[off:off+32], f.SHA256[:])
	off += 32
	copy(b[off:], f.Data)
	return b
}

func decodeFile(b []byte) (FilePayload, error) {
	var f FilePayload
	if len(b) < 8+2+2+1+1+32 {
		return f, ErrBadEnvelope
	}
	off := 0
	f.Timestamp = int64(binary.BigEndian.Uint64(b[off : off+8]))
	off += 8
	f.MsgID = binary.BigEndian.Uint16(b[off : off+2])
	off += 2
	f.Epoch = binary.BigEndian.Uint16(b[off : off+2])
	off += 2
	nlen := int(b[off])
	off++
	if off+nlen+1 > len(b) || nlen > crypto.MaxNickBytes || !utf8.Valid(b[off:off+nlen]) {
		return f, ErrBadEnvelope
	}
	f.Nick = string(b[off : off+nlen])
	off += nlen

	flen := int(b[off])
	off++
	if flen == 0 || flen > 128 || off+flen+32 > len(b) || !utf8.Valid(b[off:off+flen]) {
		return f, ErrBadEnvelope
	}
	f.FileName = SanitizeFileName(string(b[off : off+flen]))
	off += flen

	copy(f.SHA256[:], b[off:off+32])
	off += 32
	f.Data = append([]byte(nil), b[off:]...)

	if sha256.Sum256(f.Data) != f.SHA256 {
		return f, ErrFileIntegrity
	}
	// Legacy KindFile is a complete single-block file.
	f.FileSize = uint32(len(f.Data))
	f.BlockSize = f.FileSize
	if f.BlockSize == 0 {
		f.BlockSize = 1
	}
	f.BlockIndex = 0
	f.BlockCount = 1
	return f, nil
}

func encodeFileBlock(f FilePayload) []byte {
	nick := truncateUTF8(f.Nick, crypto.MaxNickBytes)
	name := truncateUTF8(SanitizeFileName(f.FileName), 128)
	b := make([]byte, 8+2+2+1+len(nick)+1+len(name)+32+4+4+2+2+len(f.Data))
	off := 0
	binary.BigEndian.PutUint64(b[off:off+8], uint64(f.Timestamp))
	off += 8
	binary.BigEndian.PutUint16(b[off:off+2], f.MsgID)
	off += 2
	binary.BigEndian.PutUint16(b[off:off+2], f.Epoch)
	off += 2
	b[off] = uint8(len(nick))
	off++
	copy(b[off:off+len(nick)], nick)
	off += len(nick)
	b[off] = uint8(len(name))
	off++
	copy(b[off:off+len(name)], name)
	off += len(name)
	copy(b[off:off+32], f.SHA256[:])
	off += 32
	binary.BigEndian.PutUint32(b[off:off+4], f.FileSize)
	off += 4
	binary.BigEndian.PutUint32(b[off:off+4], f.BlockSize)
	off += 4
	binary.BigEndian.PutUint16(b[off:off+2], f.BlockIndex)
	off += 2
	binary.BigEndian.PutUint16(b[off:off+2], f.BlockCount)
	off += 2
	copy(b[off:], f.Data)
	return b
}

func decodeFileBlock(b []byte) (FilePayload, error) {
	var f FilePayload
	if len(b) < 8+2+2+1+1+32+4+4+2+2 {
		return f, ErrBadEnvelope
	}
	off := 0
	f.Timestamp = int64(binary.BigEndian.Uint64(b[off : off+8]))
	off += 8
	f.MsgID = binary.BigEndian.Uint16(b[off : off+2])
	off += 2
	f.Epoch = binary.BigEndian.Uint16(b[off : off+2])
	off += 2
	nlen := int(b[off])
	off++
	if off+nlen+1 > len(b) || nlen > crypto.MaxNickBytes || !utf8.Valid(b[off:off+nlen]) {
		return f, ErrBadEnvelope
	}
	f.Nick = string(b[off : off+nlen])
	off += nlen

	flen := int(b[off])
	off++
	if flen == 0 || flen > 128 || off+flen+32+12 > len(b) || !utf8.Valid(b[off:off+flen]) {
		return f, ErrBadEnvelope
	}
	f.FileName = SanitizeFileName(string(b[off : off+flen]))
	off += flen

	copy(f.SHA256[:], b[off:off+32])
	off += 32
	f.FileSize = binary.BigEndian.Uint32(b[off : off+4])
	off += 4
	f.BlockSize = binary.BigEndian.Uint32(b[off : off+4])
	off += 4
	f.BlockIndex = binary.BigEndian.Uint16(b[off : off+2])
	off += 2
	f.BlockCount = binary.BigEndian.Uint16(b[off : off+2])
	off += 2
	f.Data = append([]byte(nil), b[off:]...)
	if err := validateFileBlock(f); err != nil {
		return f, err
	}
	return f, nil
}

func validateFileBlock(f FilePayload) error {
	if f.BlockCount == 0 || f.BlockIndex >= f.BlockCount || f.BlockSize == 0 {
		return ErrBadEnvelope
	}
	if f.FileSize == 0 {
		if f.BlockCount != 1 || len(f.Data) != 0 {
			return ErrBadEnvelope
		}
		return nil
	}
	wantCount := FileBlockCount(int(f.FileSize), int(f.BlockSize))
	if int(f.BlockCount) != wantCount {
		return ErrBadEnvelope
	}
	var want int
	if f.BlockIndex+1 == f.BlockCount {
		want = int(f.FileSize) - int(f.BlockIndex)*int(f.BlockSize)
	} else {
		want = int(f.BlockSize)
	}
	if want < 0 || len(f.Data) != want {
		return ErrBadEnvelope
	}
	return nil
}

// SanitizeFileName strips any directory traversal or control characters.
func SanitizeFileName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(strings.TrimSpace(name))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimLeft(name, ".")
	if name == "" || name == "_" {
		name = "received.bin"
	}
	return truncateUTF8(name, 120)
}

func truncateUTF8(s string, maxBytes int) string {
	for len(s) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}
