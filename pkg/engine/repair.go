package engine

import (
	"crypto/rand"
	"encoding/binary"
	"time"

	"wifichat/pkg/crypto"
	"wifichat/pkg/protocol"
)

func readRand(b []byte) (int, error) { return rand.Read(b) }

func randDuration(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	var b [2]byte
	_, _ = rand.Read(b[:])
	return time.Duration(uint64(max) * uint64(binary.BigEndian.Uint16(b[:])) / 65535)
}

func jitterDuration(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	// 0.5× … 1.5×
	return d/2 + randDuration(d)
}

func (e *Engine) sendBufferSize() int {
	n := e.opts.SendBufferSize
	if n <= 0 {
		n = protocol.DefaultSendWindow
	}
	return n
}

func (e *Engine) sendBufferBytes() int {
	n := e.opts.SendBufferBytes
	if n <= 0 {
		n = protocol.DefaultSendBufferBytes
	}
	return n
}

func (e *Engine) repairBase() time.Duration {
	if e.opts.RepairInterval > 0 {
		return e.opts.RepairInterval
	}
	return defaultRepairBase
}

func (e *Engine) repairMax() time.Duration {
	if e.opts.RepairMaxInterval > 0 {
		return e.opts.RepairMaxInterval
	}
	return defaultRepairMax
}

func (e *Engine) maxRepairAttempts() int {
	if e.opts.MaxRepairAttempts > 0 {
		return e.opts.MaxRepairAttempts
	}
	return defaultMaxRepairAttempts
}

func (e *Engine) retransmitCooldown() time.Duration {
	if e.opts.RetransmitCooldown > 0 {
		return e.opts.RetransmitCooldown
	}
	return defaultRetransmitCool
}

func (e *Engine) sendLogLocked(s relScope) *sendLog {
	if e.sendLogs[s] == nil {
		e.sendLogs[s] = newSendLog(e.sendBufferSize(), e.sendBufferBytes())
	}
	return e.sendLogs[s]
}

func (e *Engine) peerRXLocked(s relScope) *peerRX {
	st := e.rxSeq[s]
	if st == nil {
		st = newPeerRX()
		e.rxSeq[s] = st
	}
	return st
}

func (e *Engine) currentBroadcastScope() relScope {
	return broadcastScope(e.currentKeys())
}

// rememberOutgoing assigns a new logical ID in the message's reliability
// scope, stores the complete payload in that send window, and returns the ID.
// The ID is not incremented again when the same payload is merely re-held
// on the air or retransmitted.
func (e *Engine) rememberOutgoing(m sentMsg) uint16 {
	e.mu.Lock()
	defer e.mu.Unlock()
	scope := broadcastScope(m.ck)
	if m.direct {
		scope = dmScope(m.ck, m.recipient)
	}
	log := e.sendLogLocked(scope)
	id := log.assign()
	m.id = id
	log.put(m)
	return id
}

func (e *Engine) observeAdvertised(scope relScope, sender crypto.PeerID, latest, oldest, epoch uint16, catchUp bool) {
	if sender == e.id.Public().PeerID {
		return
	}
	var lost []uint16
	e.mu.Lock()
	st := e.peerRXLocked(scope)
	st.applyEpoch(epoch)
	lost = st.noteAdvertisedOpt(latest, oldest, e.sendBufferSize(), catchUp)
	if len(st.gaps(e.sendBufferSize(), 1, time.Now())) > 0 {
		st.scheduleFirst(time.Now(), e.repairBase())
	}
	e.mu.Unlock()
	for _, id := range lost {
		e.emitEvent("cannot recover msg %d from %s (older than send buffer)", id, sender.Short())
	}
}

func (e *Engine) observeHelloSeq(sender crypto.PeerID, latest, oldest, epoch uint16) {
	scope := broadcastScope(e.currentKeys())
	scope.peer = sender
	e.observeAdvertised(scope, sender, latest, oldest, epoch, false)
}

func (e *Engine) observeDMSeq(sender crypto.PeerID, latest, oldest, epoch uint16) {
	e.observeAdvertised(dmScope(e.currentKeys(), sender), sender, latest, oldest, epoch, true)
}

// maybeTakeGapLocked rate-limits and returns missing IDs that should be
// requested now. Caller must hold e.mu. Attempts are not counted here;
// they are counted when the GapReq actually goes on the air.
func (e *Engine) maybeTakeGapLocked(scope relScope, st *peerRX) ([]uint16, bool) {
	if e.opts.Stealth {
		return nil, false
	}
	now := time.Now()
	if len(st.gaps(e.sendBufferSize(), 1, now)) == 0 {
		return nil, false
	}
	st.scheduleFirst(now, e.repairBase())
	if !st.canRequest(now, e.repairBase()) {
		return nil, false
	}
	if e.gapReqPendingLocked(scope) {
		return nil, false
	}
	ids := st.gaps(e.sendBufferSize(), protocol.MaxGapReqIDs, now)
	if len(ids) == 0 {
		return nil, false
	}
	// Provisional next slot so we do not enqueue a burst; attempts increment on air.
	st.scheduleNext(now, e.repairBase(), e.repairMax(), ids)
	return ids, true
}

func (e *Engine) gapReqPendingLocked(scope relScope) bool {
	match := func(j *txJob) bool {
		return j != nil && j.label == "gap-req" && j.msgScope == scope && !j.completed
	}
	if match(e.activeJob) {
		return true
	}
	for _, q := range e.txQueue {
		if match(q) {
			return true
		}
	}
	return false
}

func (e *Engine) tickRepairs() {
	e.mu.Lock()
	stealth := e.opts.Stealth
	e.mu.Unlock()
	if stealth {
		return
	}
	type pending struct {
		scope  relScope
		target crypto.PeerID
		ids    []uint16
	}
	ck := e.currentKeys()
	ch := ck.ScopeID()
	var out []pending
	e.mu.Lock()
	for scope, st := range e.rxSeq {
		if scope.ch != ch {
			continue
		}
		ids, ask := e.maybeTakeGapLocked(scope, st)
		if ask {
			out = append(out, pending{scope: scope, target: scope.peer, ids: ids})
		}
	}
	e.mu.Unlock()
	for _, p := range out {
		e.queueGapReq(p.target, p.ids, p.scope)
	}
}

func (e *Engine) markGapReqAiredLocked(job *txJob) {
	if job == nil || job.repairCounted || job.label != "gap-req" || len(job.repairIDs) == 0 {
		return
	}
	job.repairCounted = true
	st := e.peerRXLocked(job.msgScope)
	st.markAttempt(job.repairIDs, e.maxRepairAttempts())
	st.scheduleNext(time.Now(), e.repairBase(), e.repairMax(), job.repairIDs)
}

func (e *Engine) queueGapReq(target crypto.PeerID, ids []uint16, scope relScope) {
	if len(ids) == 0 || e.opts.Stealth {
		return
	}
	ck := e.currentKeys()
	sopts := protocol.SealOptions{
		XferID:  e.randomXferID(),
		Sender:  e.id,
		Channel: ck,
		Epoch:   e.epoch,
	}
	// Scope is implicit in the Direct flag: Direct repairs the DM with
	// this peer; a broadcast GapReq repairs the current channel.
	if scope.direct {
		e.mu.Lock()
		p := e.peers[target]
		var hasPub bool
		var xpub [32]byte
		if p != nil {
			hasPub = p.HasPubKey
			xpub = p.X25519Pub
		}
		e.mu.Unlock()
		if !hasPub {
			return
		}
		sopts.Direct = true
		sopts.RecipientID = target
		sopts.RecipientXPub = xpub
	}

	ctrlIDs := ids
	if n := protocol.MaxCompactGapIDs(e.frameBodySize(), sopts.Direct); n > 0 && len(ctrlIDs) > n {
		ctrlIDs = ctrlIDs[:n]
	}
	opts := protocol.CtrlEncodeOpts{
		Direct:    sopts.Direct,
		Sender:    e.id.Public().PeerID,
		Recipient: target,
		Salt:      e.id.NextSalt(),
		GapReq:    &protocol.GapReqPayload{Target: target, IDs: ctrlIDs},
	}
	if sopts.Direct {
		shared, err := e.id.ECDH(sopts.RecipientXPub)
		if err != nil {
			e.emitEvent("gap-req ecdh failed: %v", err)
			return
		}
		opts.Shared = shared
	}
	if body, ok := protocol.TryEncodeCtrlBody(ck, opts, e.frameBodySize()); ok {
		job := newCtrlJob("gap-req", body, e.ctrlHoldTicks(), target)
		job.msgScope = scope
		job.repairIDs = append([]uint16(nil), ctrlIDs...)
		e.enqueueJob(job)
		return
	}

	env, err := protocol.SealGapReq(sopts, target, ids)
	if err != nil {
		e.emitEvent("gap-req seal failed: %v", err)
		return
	}
	// Fountain fallback if the compact frame cannot fit (should be rare).
	job, err := newEnvelopeJob("gap-req", sopts.XferID, env, e.chunkSize(), sopts.Direct, target, 0.3)
	if err != nil {
		e.emitEvent("gap-req job failed: %v", err)
		return
	}
	job.requireAck = false
	job.msgScope = scope
	job.repairIDs = append([]uint16(nil), ids...)
	e.enqueueJob(job)
}

func (e *Engine) noteOverheardGapReq(target crypto.PeerID, ids []uint16) {
	if len(ids) == 0 {
		return
	}
	// Overheard requests are always broadcast (we cannot open a Direct
	// GapReq for someone else), so they repair the target's broadcast scope.
	scope := broadcastScope(e.currentKeys())
	scope.peer = target
	until := time.Now().Add(e.repairBase())
	e.mu.Lock()
	if st := e.rxSeq[scope]; st != nil {
		st.deferIDs(ids, until)
	}
	e.mu.Unlock()
}

func (e *Engine) handleGapReq(dec *protocol.DecodedEnvelope) {
	if dec == nil || dec.GapReq == nil {
		return
	}
	myID := e.id.Public().PeerID
	if dec.GapReq.Target != myID {
		if !dec.Direct {
			e.noteOverheardGapReq(dec.GapReq.Target, dec.GapReq.IDs)
		}
		return
	}
	if e.opts.RXOnly || e.opts.Stealth {
		return
	}
	ck := e.currentKeys()
	scope := broadcastScope(ck)
	if dec.Direct {
		scope = dmScope(ck, dec.SenderID)
	}

	cool := e.retransmitCooldown()
	now := time.Now()
	e.mu.Lock()
	log := e.sendLogLocked(scope)
	var toSend []sentMsg
	for _, id := range dec.GapReq.IDs {
		m, ok := log.get(id)
		if !ok {
			e.mu.Unlock()
			e.emitEvent("cannot recover msg %d from %s (older than send buffer)", id, myID.Short())
			e.mu.Lock()
			continue
		}
		if m.direct && dec.SenderID != m.recipient {
			continue
		}
		if !m.lastRetransmit.IsZero() && now.Sub(m.lastRetransmit) < cool {
			continue
		}
		if log.inFlight(id, scope, e.activeJob, e.txQueue) {
			continue
		}
		m.lastRetransmit = now
		log.update(m)
		toSend = append(toSend, m)
	}
	e.mu.Unlock()
	for _, m := range toSend {
		if err := e.queueRetransmit(m); err != nil {
			e.emitEvent("retransmit msg %d failed: %v", m.id, err)
		}
	}
}

func (e *Engine) queueRetransmit(m sentMsg) error {
	ck := m.ck
	if ck == nil {
		ck = e.currentKeys()
	}
	bodySize := e.frameBodySize()
	pub := e.id.Public()
	scope := broadcastScope(ck)
	if m.direct {
		scope = dmScope(ck, m.recipient)
	}

	if m.micro && !m.direct && m.kind != protocol.KindFile {
		if body, mid, ok := protocol.TryEncodeMicroBody(ck, pub.PeerID, e.id.NextSalt(), m.text, bodySize, m.id, e.epoch); ok {
			job := newMicroJob(mid, body, e.opts.MicroHoldTicks)
			job.msgID = m.id
			job.msgScope = scope
			e.enqueueJob(job)
			return nil
		}
	}

	xid := e.randomXferID()
	sopts := protocol.SealOptions{
		XferID:        xid,
		Sender:        e.id,
		Channel:       ck,
		MsgID:         m.id,
		Epoch:         e.epoch,
		Direct:        m.direct,
		RecipientID:   m.recipient,
		RecipientXPub: m.recipXPub,
	}
	var (
		env   []byte
		err   error
		label string
	)
	if m.kind == protocol.KindFileBlock {
		env, err = protocol.SealFileBlock(sopts, m.fileName, m.fileSHA, m.fileSize, m.blockSize, m.blockIndex, m.blockCount, m.fileData)
		label = "file:" + m.fileName
	} else if m.kind == protocol.KindFile {
		env, err = protocol.SealFile(sopts, m.fileName, m.fileData)
		label = "file:" + m.fileName
	} else {
		env, err = protocol.SealText(sopts, m.text)
		if m.direct {
			label = "dm-repair"
		} else {
			label = "text"
		}
	}
	if err != nil {
		return err
	}
	job, err := newEnvelopeJob(label, xid, env, e.chunkSize(), m.direct, m.recipient, e.opts.BlindRedundancy)
	if err != nil {
		return err
	}
	job.msgID = m.id
	job.msgScope = scope
	if m.kind == protocol.KindFileBlock || m.kind == protocol.KindFile {
		job.fileTotal = int(m.fileSize)
		job.filePlain = len(m.fileData)
	}
	e.enqueueJob(job)
	return nil
}

func (e *Engine) queueDMSeqAdvs() {
	if e.opts.RXOnly || e.opts.Stealth {
		return
	}
	ck := e.currentKeys()
	ch := ck.ScopeID()
	type adv struct {
		peer           crypto.PeerID
		xpub           [32]byte
		latest, oldest uint16
	}
	var list []adv
	e.mu.Lock()
	for scope, log := range e.sendLogs {
		if !scope.direct || scope.ch != ch || log == nil || len(log.items) == 0 {
			continue
		}
		xpub := [32]byte{}
		if p := e.peers[scope.peer]; p != nil && p.HasPubKey {
			xpub = p.X25519Pub
		} else if len(log.items) > 0 {
			xpub = log.items[0].recipXPub
		}
		if xpub == ([32]byte{}) {
			continue
		}
		list = append(list, adv{peer: scope.peer, xpub: xpub, latest: log.latest(), oldest: log.oldest()})
	}
	e.mu.Unlock()
	for _, a := range list {
		e.queueSeqAdv(ck, a.peer, a.xpub, a.latest, a.oldest)
	}
}

func (e *Engine) queueSeqAdv(ck *crypto.ChannelKeys, peer crypto.PeerID, xpub [32]byte, latest, oldest uint16) {
	shared, err := e.id.ECDH(xpub)
	if err != nil {
		e.emitEvent("seq-adv ecdh failed: %v", err)
		return
	}
	if body, ok := protocol.TryEncodeCtrlBody(ck, protocol.CtrlEncodeOpts{
		Direct:    true,
		Sender:    e.id.Public().PeerID,
		Recipient: peer,
		Salt:      e.id.NextSalt(),
		Shared:    shared,
		SeqAdv:    &protocol.SeqAdvPayload{Epoch: e.epoch, LatestSeq: latest, OldestSeq: oldest},
	}, e.frameBodySize()); ok {
		e.enqueueJob(newCtrlJob("seq-adv", body, e.ctrlHoldTicks(), peer))
		return
	}
	xid := e.randomXferID()
	sopts := protocol.SealOptions{
		XferID:        xid,
		Sender:        e.id,
		Channel:       ck,
		Direct:        true,
		RecipientID:   peer,
		RecipientXPub: xpub,
		Epoch:         e.epoch,
	}
	env, err := protocol.SealSeqAdv(sopts, latest, oldest)
	if err != nil {
		e.emitEvent("seq-adv seal failed: %v", err)
		return
	}
	job, err := newEnvelopeJob("seq-adv", xid, env, e.chunkSize(), true, peer, 0.3)
	if err != nil {
		e.emitEvent("seq-adv job failed: %v", err)
		return
	}
	job.requireAck = false
	e.enqueueJob(job)
}

// testBroadcastLog is for tests; the caller should treat the log as read-only
// unless it already holds e.mu.
func (e *Engine) testBroadcastLog() *sendLog {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sendLogs[broadcastScope(e.currentKeys())]
}

func (e *Engine) testDMLog(peer crypto.PeerID) *sendLog {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sendLogs[dmScope(e.currentKeys(), peer)]
}

func (e *Engine) testBroadcastRX(peer crypto.PeerID) *peerRX {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := broadcastScope(e.currentKeys())
	s.peer = peer
	return e.rxSeq[s]
}
