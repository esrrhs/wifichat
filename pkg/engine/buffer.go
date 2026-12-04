package engine

import (
	"encoding/binary"
	"time"

	"wifichat/pkg/crypto"
	"wifichat/pkg/protocol"
)

const (
	// DefaultSendBuffer is an alias for the protocol send-window entry cap.
	DefaultSendBuffer = protocol.DefaultSendWindow

	// defaultRepairBase is the minimum spacing (before jitter) between
	// gap-requests to one sender after a request has actually gone on the air.
	// 2s is a few SoftAP dwells and much less aggressive than 200ms on a
	// beacon/NAN medium. Tests may lower RepairInterval.
	defaultRepairBase = 2 * time.Second
	// defaultRepairMax caps exponential backoff, aligned with the default
	// Hello interval so a request is not retried faster than presence itself.
	defaultRepairMax = 20 * time.Second
	// defaultMaxRepairAttempts is how many actually-aired GapReqs we send
	// for a missing ID before we stop asking. Give-up never refuses a
	// late payload.
	defaultMaxRepairAttempts = 8
	// defaultRetransmitCool is how long a sender ignores a second request
	// for a payload it just retransmitted, so N requesters do not cause
	// N immediate rebroadcasts.
	defaultRetransmitCool = 3 * time.Second
)

// relScope identifies one reliability sequence space: a broadcast channel,
// or a DM with one peer on that channel.
type relScope struct {
	ch     [8]byte
	direct bool
	peer   crypto.PeerID
}

func broadcastScope(ck *crypto.ChannelKeys) relScope {
	if ck == nil {
		return relScope{}
	}
	return relScope{ch: ck.ScopeID()}
}

func dmScope(ck *crypto.ChannelKeys, peer crypto.PeerID) relScope {
	s := broadcastScope(ck)
	s.direct = true
	s.peer = peer
	return s
}

func newEpoch() uint16 {
	var b [2]byte
	// crypto/rand is imported by engine.go; keep this self-contained.
	if _, err := readRand(b[:]); err != nil || binary.BigEndian.Uint16(b[:]) == 0 {
		return 1
	}
	v := binary.BigEndian.Uint16(b[:])
	if v == 0 {
		v = 1
	}
	return v
}

// sentMsg is one logical message stored in the sender's ring, so a gap
// request can resend the complete payload (not a single fountain shard).
type sentMsg struct {
	id             uint16
	micro          bool
	direct         bool
	kind           protocol.EnvelopeKind
	recipient      crypto.PeerID
	recipXPub      [32]byte
	text           string
	fileName       string
	fileData       []byte
	fileSHA        [32]byte
	fileSize       uint32
	blockSize      uint32
	blockIndex     uint16
	blockCount     uint16
	ck             *crypto.ChannelKeys
	lastRetransmit time.Time
}

func (m sentMsg) size() int {
	n := len(m.text) + len(m.fileName) + len(m.fileData)
	if n <= 0 {
		return 1
	}
	return n
}

type sendLog struct {
	cap     int
	byteCap int
	bytes   int
	next    uint16 // next ID to assign; 0 means "start at 1"
	last    uint16 // last assigned ID (0 if none)
	items   []sentMsg
}

func newSendLog(n, byteCap int) *sendLog {
	if n <= 0 {
		n = DefaultSendBuffer
	}
	if byteCap <= 0 {
		byteCap = protocol.DefaultSendBufferBytes
	}
	return &sendLog{cap: n, byteCap: byteCap, next: 1}
}

func (s *sendLog) assign() uint16 {
	id := s.next
	if id == 0 {
		id = 1
	}
	s.next = id + 1
	if s.next == 0 {
		s.next = 1
	}
	s.last = id
	return id
}

func (s *sendLog) put(m sentMsg) {
	if s.cap <= 0 {
		return
	}
	s.items = append(s.items, m)
	s.bytes += m.size()
	s.evict()
}

func (s *sendLog) evict() {
	// Keep at least the newest entry, even if it alone exceeds the byte budget.
	for len(s.items) > 1 && (len(s.items) > s.cap || s.bytes > s.byteCap) {
		s.bytes -= s.items[0].size()
		s.items = s.items[1:]
	}
	if s.bytes < 0 {
		s.bytes = 0
	}
}

func (s *sendLog) get(id uint16) (sentMsg, bool) {
	for i := range s.items {
		if s.items[i].id == id {
			return s.items[i], true
		}
	}
	return sentMsg{}, false
}

func (s *sendLog) update(m sentMsg) {
	for i := range s.items {
		if s.items[i].id == m.id {
			s.items[i] = m
			return
		}
	}
}

func (s *sendLog) latest() uint16 { return s.last }

func (s *sendLog) oldest() uint16 {
	if len(s.items) == 0 {
		return 0
	}
	return s.items[0].id
}

func (s *sendLog) reset() {
	s.next = 1
	s.last = 0
	s.bytes = 0
	s.items = nil
}

func (s *sendLog) inFlight(id uint16, scope relScope, active *txJob, queue []*txJob) bool {
	if active != nil && active.msgID == id && active.msgScope == scope && !active.completed {
		return true
	}
	for _, q := range queue {
		if q != nil && q.msgID == id && q.msgScope == scope && !q.completed {
			return true
		}
	}
	return false
}

// peerRX tracks IDs received from one sender in one reliability scope.
type peerRX struct {
	epoch          uint16
	hasBaseline    bool
	wrapped        bool
	latest         uint16
	oldestHint     uint16
	have           map[uint16]struct{}
	giveUp         map[uint16]struct{} // stop asking; still accept a late payload
	deferUntil     map[uint16]time.Time
	contig         uint16
	nextReq        time.Time
	lastReq        time.Time
	attempts       map[uint16]int
	lastAckSent    time.Time
	lastAckThrough uint16
	lastAckGap     uint16
	lastAckBitmap  uint16
}

func newPeerRX() *peerRX {
	return &peerRX{
		have:       make(map[uint16]struct{}),
		giveUp:     make(map[uint16]struct{}),
		deferUntil: make(map[uint16]time.Time),
		attempts:   make(map[uint16]int),
	}
}

// seqLess reports whether a precedes b in uint16 serial arithmetic.
func seqLess(a, b uint16) bool { return int16(a-b) < 0 }

func skipZero(id uint16) uint16 {
	if id == 0 {
		return 1
	}
	return id
}

func incSeq(id uint16) uint16 {
	id++
	if id == 0 {
		return 1
	}
	return id
}

func decSeq(id uint16) uint16 {
	if id <= 1 {
		return 0
	}
	return id - 1
}

// applyEpoch resets receive state when the sender starts a new session.
// A zero epoch (legacy peer) is ignored so we do not flap on old hellos.
func (p *peerRX) applyEpoch(epoch uint16) {
	if epoch == 0 {
		return
	}
	if p.epoch == 0 {
		p.epoch = epoch
		return
	}
	if p.epoch != epoch {
		*p = *newPeerRX()
		p.epoch = epoch
	}
}

func (p *peerRX) noteWrapped(oldest, latest uint16) {
	if oldest != 0 && latest != 0 && seqLess(oldest, latest) && oldest > latest {
		p.wrapped = true
	}
}

func (p *peerRX) windowFloor(bufSize int) uint16 {
	if bufSize <= 0 {
		bufSize = DefaultSendBuffer
	}
	if p.latest == 0 {
		return 1
	}
	floor := p.latest - uint16(bufSize) + 1
	if floor == 0 {
		floor = 1
	}
	if !p.wrapped && int(p.latest) < bufSize {
		floor = 1
	}
	if p.oldestHint != 0 && seqLess(floor, p.oldestHint) {
		floor = p.oldestHint
	}
	return skipZero(floor)
}

func (p *peerRX) evictOld(bufSize int) {
	if p.latest == 0 || !p.hasBaseline {
		return
	}
	floor := p.windowFloor(bufSize)
	trim := func(m map[uint16]struct{}) {
		for id := range m {
			if seqLess(id, floor) {
				delete(m, id)
			}
		}
	}
	trim(p.have)
	trim(p.giveUp)
	for id := range p.attempts {
		if seqLess(id, floor) {
			delete(p.attempts, id)
		}
	}
	for id := range p.deferUntil {
		if seqLess(id, floor) {
			delete(p.deferUntil, id)
		}
	}
}

func (p *peerRX) noteRecv(id uint16, bufSize int) (duplicate bool) {
	if id == 0 {
		return false
	}
	if _, ok := p.have[id]; ok {
		return true
	}
	// giveUp only means "stop asking"; a late payload is still delivered.
	delete(p.giveUp, id)
	delete(p.attempts, id)
	delete(p.deferUntil, id)

	if !p.hasBaseline {
		p.hasBaseline = true
		p.have[id] = struct{}{}
		p.latest = id
		p.contig = id
		return false
	}

	if seqLess(p.latest, id) {
		if p.latest != 0 && id < p.latest {
			p.wrapped = true
		}
		p.latest = id
	}
	p.have[id] = struct{}{}
	p.advanceContig()
	p.evictOld(bufSize)
	return false
}

func (p *peerRX) noteAdvertised(latest, oldest uint16, bufSize int) (unrecoverable []uint16) {
	return p.noteAdvertisedOpt(latest, oldest, bufSize, false)
}

// catchUp is set for Direct window advertisements: the recipient is the
// intended peer and should request the live send window, not treat the
// first advert as a late-joiner baseline.
func (p *peerRX) noteAdvertisedOpt(latest, oldest uint16, bufSize int, catchUp bool) (unrecoverable []uint16) {
	p.noteWrapped(oldest, latest)
	if oldest != 0 {
		p.oldestHint = oldest
	}

	if !p.hasBaseline {
		p.hasBaseline = true
		p.latest = latest
		if catchUp && latest != 0 {
			// Request the live window [oldest, latest], not history
			// behind oldest.
			if oldest != 0 {
				p.contig = decSeq(oldest)
			} else {
				p.contig = 0
			}
		} else {
			// Late joiner / first broadcast Hello: take latest as the
			// sync baseline and do not automatically fetch history.
			p.contig = latest
		}
		p.evictOld(bufSize)
		return nil
	}

	if latest != 0 && (p.latest == 0 || seqLess(p.latest, latest)) {
		if p.latest != 0 && latest < p.latest {
			p.wrapped = true
		}
		p.latest = latest
	}
	if oldest != 0 && p.latest != 0 {
		// IDs strictly older than the sender's buffer can no longer be fetched.
		// Walk [contig+1, oldest) only, bounded so wraparound cannot spin 65k times.
		// Do not clamp the start up to oldest itself (windowFloor would do that
		// once oldestHint is set, and we would skip the IDs we need to give up).
		id := incSeq(p.contig)
		for n := 0; n < bufSize+2 && seqLess(id, oldest); n++ {
			if _, has := p.have[id]; !has {
				if _, already := p.giveUp[id]; !already {
					p.giveUp[id] = struct{}{}
					unrecoverable = append(unrecoverable, id)
				}
			}
			id = incSeq(id)
		}
	}
	p.advanceContig()
	p.evictOld(bufSize)
	return unrecoverable
}

func (p *peerRX) advanceContig() {
	if !p.hasBaseline || p.latest == 0 {
		return
	}
	for {
		next := incSeq(p.contig)
		_, has := p.have[next]
		_, gone := p.giveUp[next]
		if !has && !gone {
			return
		}
		if seqLess(p.latest, next) && !has {
			return
		}
		p.contig = next
		if p.contig == p.latest {
			return
		}
	}
}

// gaps returns missing IDs after the sync baseline that may still be in a
// send buffer of size bufSize, limited to `limit` entries. give-up IDs
// are skipped (we stopped asking) but a later payload can still be accepted.
func (p *peerRX) gaps(bufSize, limit int, now time.Time) []uint16 {
	if !p.hasBaseline || p.latest == 0 || limit <= 0 {
		return nil
	}
	if bufSize <= 0 {
		bufSize = DefaultSendBuffer
	}
	floor := p.windowFloor(bufSize)
	start := incSeq(p.contig)
	if seqLess(start, floor) {
		start = floor
	}
	var out []uint16
	for n, id := 0, start; n <= bufSize+2; n, id = n+1, incSeq(id) {
		if seqLess(p.latest, id) {
			break
		}
		if _, has := p.have[id]; has {
			if id == p.latest {
				break
			}
			continue
		}
		if _, gone := p.giveUp[id]; gone {
			if id == p.latest {
				break
			}
			continue
		}
		if until, ok := p.deferUntil[id]; ok && now.Before(until) {
			if id == p.latest {
				break
			}
			continue
		}
		out = append(out, id)
		if len(out) >= limit {
			break
		}
		if id == p.latest {
			break
		}
	}
	return out
}

func (p *peerRX) markAttempt(ids []uint16, maxAttempts int) {
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxRepairAttempts
	}
	for _, id := range ids {
		p.attempts[id]++
		if p.attempts[id] >= maxAttempts {
			p.giveUp[id] = struct{}{}
		}
	}
	p.advanceContig()
}

func (p *peerRX) deferIDs(ids []uint16, until time.Time) {
	if p.deferUntil == nil {
		p.deferUntil = make(map[uint16]time.Time)
	}
	for _, id := range ids {
		if until.After(p.deferUntil[id]) {
			p.deferUntil[id] = until
		}
	}
}

func (p *peerRX) canRequest(now time.Time, interval time.Duration) bool {
	if !p.hasBaseline {
		return false
	}
	if p.nextReq.IsZero() {
		return false
	}
	return !now.Before(p.nextReq)
}

func (p *peerRX) scheduleFirst(now time.Time, base time.Duration) {
	if !p.nextReq.IsZero() {
		return
	}
	if base <= 0 {
		base = defaultRepairBase
	}
	// Random delay before the first GapReq so listeners that see the same
	// hole do not all transmit at once.
	p.nextReq = now.Add(randDuration(base))
}

func (p *peerRX) scheduleNext(now time.Time, base, cap time.Duration, ids []uint16) {
	if base <= 0 {
		base = defaultRepairBase
	}
	if cap <= 0 {
		cap = defaultRepairMax
	}
	n := 0
	for _, id := range ids {
		if p.attempts[id] > n {
			n = p.attempts[id]
		}
	}
	d := base
	for i := 0; i < n && d < cap; i++ {
		if d > cap/2 {
			d = cap
			break
		}
		d *= 2
	}
	if d > cap {
		d = cap
	}
	p.nextReq = now.Add(jitterDuration(d))
	p.lastReq = now
}

// readRand / duration helpers live in repair.go so crypto/rand is imported once.
