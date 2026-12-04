package engine

import (
	"fmt"
	"time"

	"wifichat/pkg/crypto"
	"wifichat/pkg/protocol"
)

func (e *Engine) ctrlHoldTicks() int {
	return defaultCtrlHoldTicks
}

func (p *peerRX) snapshotAck() protocol.CumAckPayload {
	var c protocol.CumAckPayload
	if p == nil || !p.hasBaseline {
		return c
	}
	c.Epoch = p.epoch
	c.Through = p.contig
	start := incSeq(p.contig)
	if p.oldestHint != 0 && seqLess(start, p.oldestHint) {
		start = p.oldestHint
	}
	var gap uint16
	for n, id := 0, start; n < 16+DefaultSendBuffer && (p.latest == 0 || !seqLess(p.latest, id)); n, id = n+1, incSeq(id) {
		_, has := p.have[id]
		if !has && gap == 0 && (p.latest == 0 || !seqLess(p.latest, id)) {
			if p.latest != 0 && (id == p.latest || seqLess(id, p.latest) || id == p.latest) {
				if _, gone := p.giveUp[id]; !gone {
					gap = id
					break
				}
			}
		}
		if p.latest != 0 && id == p.latest {
			if !has {
				if _, gone := p.giveUp[id]; !gone && gap == 0 {
					gap = id
				}
			}
			break
		}
	}
	// Prefer gaps() so deferred/give-up rules match repair.
	if gs := p.gaps(DefaultSendBuffer, 1, time.Now()); len(gs) > 0 {
		gap = gs[0]
	}
	c.OldestGap = gap
	bitStart := gap
	if bitStart == 0 {
		bitStart = incSeq(c.Through)
	}
	if bitStart != 0 {
		id := bitStart
		for i := 0; i < 16; i++ {
			if _, has := p.have[id]; has {
				c.Bitmap |= uint16(1) << i
			}
			if p.latest != 0 && id == p.latest {
				break
			}
			id = incSeq(id)
		}
	}
	return c
}

func ackCovers(c protocol.CumAckPayload, id uint16) bool {
	if id == 0 {
		return false
	}
	if c.Through != 0 && (id == c.Through || seqLess(id, c.Through)) {
		return true
	}
	start := c.OldestGap
	if start == 0 {
		if c.Through == 0 {
			return false
		}
		start = incSeq(c.Through)
	}
	idCur := start
	for i := 0; i < 16; i++ {
		if idCur == id {
			return c.Bitmap&(uint16(1)<<i) != 0
		}
		idCur = incSeq(idCur)
	}
	return false
}

func missingAfterAck(c protocol.CumAckPayload, oldest, latest uint16) []uint16 {
	if latest == 0 {
		return nil
	}
	var out []uint16
	id := oldest
	if id == 0 {
		id = 1
	}
	if c.Through != 0 {
		id = incSeq(c.Through)
	}
	if oldest != 0 && seqLess(id, oldest) {
		id = oldest
	}
	if c.OldestGap != 0 && (id == 0 || seqLess(c.OldestGap, id) || c.OldestGap == id) {
		if !ackCovers(c, c.OldestGap) {
			id = c.OldestGap
		}
	}
	for n := 0; n < DefaultSendBuffer+2; n++ {
		if seqLess(latest, id) {
			break
		}
		if !ackCovers(c, id) {
			out = append(out, id)
		}
		if id == latest {
			break
		}
		id = incSeq(id)
	}
	return out
}

func (e *Engine) collectBroadcastReceiptsLocked() []protocol.SeqReceipt {
	ch := e.currentKeys().ScopeID()
	var out []protocol.SeqReceipt
	for scope, st := range e.rxSeq {
		if st == nil || scope.direct || scope.ch != ch || scope.peer.IsZero() || !st.hasBaseline {
			continue
		}
		c := st.snapshotAck()
		out = append(out, protocol.SeqReceipt{
			Peer:      scope.peer,
			Through:   c.Through,
			OldestGap: c.OldestGap,
		})
		if len(out) >= protocol.MaxHelloReceipts {
			break
		}
	}
	return out
}

func (e *Engine) applyHelloReceipts(from crypto.PeerID, recs []protocol.SeqReceipt) {
	my := e.id.Public().PeerID
	for _, r := range recs {
		if r.Peer != my {
			continue
		}
		e.handleBroadcastReceipt(from, r)
	}
}

func (e *Engine) handleBroadcastReceipt(from crypto.PeerID, r protocol.SeqReceipt) {
	// One listener's receipt must not cancel a broadcast retransmit (others
	// may still be missing the same ID). It can still prompt a repair of a
	// tail gap the sender had not yet learned about.
	_ = from
	c := protocol.CumAckPayload{Through: r.Through, OldestGap: r.OldestGap}
	e.retransmitFromAck(broadcastScope(e.currentKeys()), c, false)
}

func (e *Engine) handleDMCumAck(from crypto.PeerID, c protocol.CumAckPayload) {
	e.retransmitFromAck(dmScope(e.currentKeys(), from), c, true)
}

func (e *Engine) retransmitFromAck(scope relScope, c protocol.CumAckPayload, cancelAcked bool) {
	if e.opts.RXOnly || e.opts.Stealth {
		return
	}
	cool := e.retransmitCooldown()
	now := time.Now()
	e.mu.Lock()
	log := e.sendLogs[scope]
	if log == nil || len(log.items) == 0 {
		e.mu.Unlock()
		return
	}
	if cancelAcked {
		e.dropAckedJobsLocked(scope, c)
	}
	missing := missingAfterAck(c, log.oldest(), log.latest())
	var toSend []sentMsg
	for _, id := range missing {
		m, ok := log.get(id)
		if !ok {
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

func (e *Engine) dropAckedJobsLocked(scope relScope, c protocol.CumAckPayload) {
	drop := func(j *txJob) bool {
		if j == nil || j.completed || j.msgScope != scope || j.msgID == 0 {
			return false
		}
		if !ackCovers(c, j.msgID) {
			return false
		}
		j.finish(nil)
		return true
	}
	if drop(e.activeJob) {
		e.activeJob = nil
	}
	filtered := e.txQueue[:0]
	for _, q := range e.txQueue {
		if drop(q) {
			continue
		}
		filtered = append(filtered, q)
	}
	e.txQueue = filtered
}

func (e *Engine) queueCumAck(ck *crypto.ChannelKeys, peer crypto.PeerID, xpub [32]byte, c protocol.CumAckPayload) {
	if e.opts.Stealth {
		return
	}
	shared, err := e.id.ECDH(xpub)
	if err != nil {
		return
	}
	body, ok := protocol.TryEncodeCtrlBody(ck, protocol.CtrlEncodeOpts{
		Direct:    true,
		Sender:    e.id.Public().PeerID,
		Recipient: peer,
		Salt:      e.id.NextSalt(),
		Shared:    shared,
		CumAck:    &c,
	}, e.frameBodySize())
	if !ok {
		return
	}
	job := newCtrlJob("cum-ack", body, e.ctrlHoldTicks(), peer)
	e.enqueueJob(job)
}

func (e *Engine) maybeQueueDMCumAcks() {
	if e.opts.Stealth {
		return
	}
	ck := e.currentKeys()
	ch := ck.ScopeID()
	minIval := e.repairBase()
	if minIval < 200*time.Millisecond {
		minIval = 200 * time.Millisecond
	}
	type pending struct {
		peer crypto.PeerID
		xpub [32]byte
		ack  protocol.CumAckPayload
	}
	now := time.Now()
	var list []pending
	e.mu.Lock()
	for scope, st := range e.rxSeq {
		if !scope.direct || scope.ch != ch || st == nil || !st.hasBaseline {
			continue
		}
		ack := st.snapshotAck()
		if ack.Through == 0 && ack.OldestGap == 0 {
			continue
		}
		if !st.lastAckSent.IsZero() && now.Sub(st.lastAckSent) < minIval &&
			st.lastAckThrough == ack.Through && st.lastAckGap == ack.OldestGap && st.lastAckBitmap == ack.Bitmap {
			continue
		}
		// If nothing changed and we recently sent, skip. If the snapshot
		// changed (new through, new gap), allow after a shorter floor.
		if !st.lastAckSent.IsZero() && now.Sub(st.lastAckSent) < minIval/2 {
			continue
		}
		xpub := [32]byte{}
		if p := e.peers[scope.peer]; p != nil && p.HasPubKey {
			xpub = p.X25519Pub
		}
		if xpub == ([32]byte{}) {
			continue
		}
		st.lastAckSent = now
		st.lastAckThrough = ack.Through
		st.lastAckGap = ack.OldestGap
		st.lastAckBitmap = ack.Bitmap
		list = append(list, pending{peer: scope.peer, xpub: xpub, ack: ack})
	}
	e.mu.Unlock()
	for _, p := range list {
		e.queueCumAck(ck, p.peer, p.xpub, p.ack)
	}
}

func indexQueuedCompactCtrl(q []*txJob) int {
	best, bestPri := -1, 99
	for i, j := range q {
		if !isCompactCtrl(j) {
			continue
		}
		pri := 4
		switch j.label {
		case "gap-req":
			pri = 0
		case "cum-ack":
			pri = 1
		case "seq-adv":
			pri = 2
		case "hello":
			pri = 3
		}
		if pri < bestPri {
			best, bestPri = i, pri
		}
	}
	return best
}

func (e *Engine) handleCtrl(cf *protocol.CtrlFrame, signal int) {
	if cf == nil {
		return
	}
	ck := e.currentKeys()
	my := e.id.Public()
	var senderID crypto.PeerID

	if cf.Direct {
		if cf.RecipShort != my.PeerID.Short2() {
			return
		}
		e.mu.Lock()
		id, ok := e.shortPeers[cf.SenderShort]
		var peer *PeerInfo
		if ok {
			peer = e.peers[id]
		}
		e.mu.Unlock()
		if !ok || peer == nil || !peer.HasPubKey {
			return
		}
		senderID = id
		shared, err := e.id.ECDH(peer.X25519Pub)
		if err != nil {
			return
		}
		if err := protocol.OpenDirectCtrlFrame(ck, shared, cf); err != nil {
			return
		}
	} else if !cf.Opened {
		return
	}

	if cf.Kind == protocol.CtrlHello && cf.Hello != nil {
		derived := crypto.DerivePeerID(cf.Hello.X25519Pub)
		if derived.Short2() != cf.SenderShort {
			return
		}
		senderID = derived
	} else if senderID.IsZero() {
		e.mu.Lock()
		if id, ok := e.shortPeers[cf.SenderShort]; ok {
			senderID = id
		}
		e.mu.Unlock()
	}

	dedupKey := fmt.Sprintf("ctrl:%x:%04x:%d", cf.SenderShort, cf.CtrlID, cf.Kind)
	e.mu.Lock()
	if e.isSeenLocked(dedupKey) {
		e.mu.Unlock()
		return
	}
	e.markSeenLocked(dedupKey)
	e.mu.Unlock()

	switch cf.Kind {
	case protocol.CtrlHello:
		if cf.Hello == nil {
			return
		}
		dec := &protocol.DecodedEnvelope{
			Kind:      protocol.KindHello,
			SenderID:  senderID,
			SenderPub: cf.Hello.X25519Pub,
			Hello:     cf.Hello,
			Epoch:     cf.Hello.Epoch,
		}
		e.mu.Lock()
		wasKnown := e.peers[senderID] != nil && e.peers[senderID].HasPubKey
		peerSnap := e.recordPeerLocked(dec, signal)
		shouldReplyHello := !wasKnown && !e.opts.RXOnly && !e.opts.Stealth && time.Since(e.lastHelloResp) > 250*time.Millisecond
		if shouldReplyHello {
			e.lastHelloResp = time.Now()
		}
		e.mu.Unlock()
		e.observeHelloSeq(senderID, cf.Hello.LatestSeq, cf.Hello.OldestSeq, cf.Hello.Epoch)
		e.applyHelloReceipts(senderID, cf.Hello.Receipts)
		if shouldReplyHello {
			_ = e.QueueHello()
		}
		if peerSnap != nil && e.opts.OnPeer != nil {
			e.opts.OnPeer(*peerSnap)
		}

	case protocol.CtrlGapReq:
		if cf.GapReq == nil {
			return
		}
		g := *cf.GapReq
		if cf.Direct {
			g.Target = my.PeerID
		}
		e.handleGapReq(&protocol.DecodedEnvelope{
			Kind:     protocol.KindGapReq,
			Direct:   cf.Direct,
			SenderID: senderID,
			GapReq:   &g,
		})

	case protocol.CtrlSeqAdv:
		if cf.SeqAdv == nil || !cf.Direct || senderID.IsZero() {
			return
		}
		e.observeDMSeq(senderID, cf.SeqAdv.LatestSeq, cf.SeqAdv.OldestSeq, cf.SeqAdv.Epoch)

	case protocol.CtrlCumAck:
		if cf.CumAck == nil || !cf.Direct || senderID.IsZero() {
			return
		}
		e.handleDMCumAck(senderID, *cf.CumAck)
	}
}
