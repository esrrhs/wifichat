package engine

import (
	"testing"
	"time"

	"wifichat/pkg/protocol"
)

func TestSendLogAssignEvictAndLookup(t *testing.T) {
	s := newSendLog(4, 1024)
	for i := 1; i <= 5; i++ {
		id := s.assign()
		if id != uint16(i) {
			t.Fatalf("id %d, want %d", id, i)
		}
		s.put(sentMsg{id: id, text: string(rune('a' + i - 1))})
	}
	if s.latest() != 5 || s.oldest() != 2 {
		t.Fatalf("latest=%d oldest=%d", s.latest(), s.oldest())
	}
	if _, ok := s.get(1); ok {
		t.Fatal("id 1 should have been evicted")
	}
	m, ok := s.get(2)
	if !ok || m.text != "b" {
		t.Fatalf("id 2: %+v ok=%v", m, ok)
	}
}

func TestSendLogByteBudgetEvictsOldest(t *testing.T) {
	s := newSendLog(128, 30)
	s.put(sentMsg{id: s.assign(), text: "aaaaaaaaaaaa"}) // 12
	s.put(sentMsg{id: s.assign(), text: "bbbbbbbbbbbb"}) // 12, total 24
	s.put(sentMsg{id: s.assign(), text: "cccccccccccc"}) // 12, total 36 -> evict first, maybe second
	if _, ok := s.get(1); ok {
		t.Fatal("id 1 should have been evicted by byte budget")
	}
	if s.bytes > s.byteCap && len(s.items) != 1 {
		t.Fatalf("over budget with %d items, %d bytes", len(s.items), s.bytes)
	}
	// A single oversized entry is kept alone.
	s.put(sentMsg{id: s.assign(), fileData: make([]byte, 200)})
	if len(s.items) != 1 || s.items[0].id != 4 {
		t.Fatalf("expected only oversized id 4, have %d items oldest=%d", len(s.items), s.oldest())
	}
}

func TestSendLogWrapsIDsAndKeepsWindow(t *testing.T) {
	s := newSendLog(4, 1024)
	s.next = 0xFFFE
	s.last = 0xFFFD
	var ids []uint16
	for i := 0; i < 5; i++ {
		id := s.assign()
		ids = append(ids, id)
		s.put(sentMsg{id: id, text: "x"})
	}
	if ids[0] != 0xFFFE || ids[1] != 0xFFFF || ids[2] != 1 || ids[3] != 2 || ids[4] != 3 {
		t.Fatalf("wrap assign: %v", ids)
	}
	if s.latest() != 3 || s.oldest() != 0xFFFF {
		t.Fatalf("latest=%d oldest=%d", s.latest(), s.oldest())
	}
	if _, ok := s.get(0xFFFE); ok {
		t.Fatal("0xFFFE should have been evicted")
	}
	if _, ok := s.get(0xFFFF); !ok {
		t.Fatal("expected 0xFFFF still in window")
	}
}

func TestPeerRXGapsHelloAndEviction(t *testing.T) {
	p := newPeerRX()
	now := time.Now()
	// First advertisements (latest=0) establish a baseline so later holes are real gaps.
	p.noteAdvertised(0, 0, 128)
	if p.noteRecv(1, 128) || p.noteRecv(3, 128) {
		t.Fatal("first delivery must not be duplicate")
	}
	if !p.noteRecv(3, 128) {
		t.Fatal("second delivery of 3 is a duplicate")
	}
	g := p.gaps(128, 8, now)
	if len(g) != 1 || g[0] != 2 {
		t.Fatalf("mid-stream gap: %v", g)
	}

	p.noteAdvertised(6, 0, 128)
	g = p.gaps(128, 8, now)
	if len(g) != 4 {
		t.Fatalf("trailing gaps: %v", g)
	}

	lost := p.noteAdvertised(6, 3, 128)
	if len(lost) != 1 || lost[0] != 2 {
		t.Fatalf("unrecoverable: %v", lost)
	}
	g = p.gaps(128, 8, now)
	if len(g) != 3 || g[0] != 4 {
		t.Fatalf("after eviction floor: %v", g)
	}
}

func TestPeerRXLateJoinerDoesNotRequestHistory(t *testing.T) {
	p := newPeerRX()
	lost := p.noteAdvertised(20, 8, 128)
	if len(lost) != 0 {
		t.Fatalf("late joiner must not mark history unrecoverable: %v", lost)
	}
	if g := p.gaps(128, 8, time.Now()); len(g) != 0 {
		t.Fatalf("late joiner must not fetch the advertised window: %v", g)
	}
	if !p.hasBaseline || p.contig != 20 || p.latest != 20 {
		t.Fatalf("baseline latest=%d contig=%d", p.latest, p.contig)
	}
	// A later message after the baseline is a real gap.
	p.noteRecv(22, 128)
	g := p.gaps(128, 8, time.Now())
	if len(g) != 1 || g[0] != 21 {
		t.Fatalf("post-baseline gap: %v", g)
	}
}

func TestPeerRXGiveUpStillAcceptsLatePayload(t *testing.T) {
	p := newPeerRX()
	p.noteAdvertised(0, 0, 128)
	p.noteRecv(1, 128)
	p.noteAdvertised(3, 0, 128)
	p.markAttempt([]uint16{2, 3}, 1)
	if _, gone := p.giveUp[2]; !gone {
		t.Fatal("expected give-up after max attempts")
	}
	if g := p.gaps(128, 8, time.Now()); len(g) != 0 {
		t.Fatalf("give-up IDs must not be requested again: %v", g)
	}
	if p.noteRecv(2, 128) {
		t.Fatal("late payload after give-up must not be treated as a duplicate")
	}
	if _, ok := p.have[2]; !ok {
		t.Fatal("late payload should be recorded")
	}
}

func TestPeerRXWrapDoesNotDropNewIDs(t *testing.T) {
	p := newPeerRX()
	p.noteAdvertised(0, 0, 128)
	// Fill almost a wrap, then receive around 0.
	p.noteRecv(0xFFF0, 128)
	p.hasBaseline = true
	p.contig = 0xFFF0
	p.latest = 0xFFF0
	p.wrapped = false
	for id := uint16(0xFFF1); id != 0; id++ {
		if p.noteRecv(id, 128) {
			t.Fatalf("unexpected dup %d", id)
		}
	}
	// New life of IDs 1..3 after skip-0 wrap.
	if p.noteRecv(1, 128) {
		t.Fatal("id 1 after wrap must not be a duplicate")
	}
	if p.noteRecv(3, 128) {
		t.Fatal("id 3 after wrap must not be a duplicate")
	}
	g := p.gaps(128, 8, time.Now())
	if len(g) != 1 || g[0] != 2 {
		t.Fatalf("wrap mid-stream gap: %v (latest=%d contig=%d wrapped=%v floor=%d)", g, p.latest, p.contig, p.wrapped, p.windowFloor(128))
	}
	// A reused ID from the previous cycle that has slid out of the window
	// must be receivable again after eviction, but 0xFFF0 is still near the
	// floor of a 128-entry window (floor ≈ 0xFF83). Evict far older only.
	// Receiving 3 set latest=3, floor wraps to 3-128+1=0xFF84. 0xFFF0 is still in window and in have.
	if !p.noteRecv(1, 128) {
		t.Fatal("id 1 just received should still be a duplicate")
	}
}

func TestPeerRXNoteAdvertisedAfterWrap(t *testing.T) {
	p := newPeerRX()
	p.hasBaseline = true
	p.wrapped = true
	p.contig = 0xFFF0
	p.latest = 0xFFF8
	p.have[0xFFF0] = struct{}{}
	p.have[0xFFF8] = struct{}{}
	lost := p.noteAdvertised(5, 0xFF90, 128)
	if p.latest != 5 {
		t.Fatalf("latest=%d want 5", p.latest)
	}
	g := p.gaps(128, 16, time.Now())
	// Missing between contig+1 and latest, inside [oldest, latest].
	// contig is still 0xFFF0; should include 0xFFF1..0xFFFF and 1..4, not pre-oldest.
	if len(g) == 0 {
		t.Fatalf("expected wrap gaps, lost=%v", lost)
	}
	for _, id := range g {
		if id >= 0xFF90 || id <= 5 {
			continue
		}
		t.Fatalf("gap id %d outside wrapped window", id)
	}
}

func TestPeerRXEpochChangeResetsState(t *testing.T) {
	p := newPeerRX()
	p.applyEpoch(7)
	p.noteAdvertised(0, 0, 128)
	p.noteRecv(1, 128)
	p.noteRecv(2, 128)
	p.applyEpoch(7)
	if p.noteRecv(2, 128) != true {
		t.Fatal("same epoch must still detect duplicates")
	}
	p.applyEpoch(8)
	if p.epoch != 8 || p.hasBaseline || len(p.have) != 0 {
		t.Fatalf("epoch change should reset rx: %+v have=%d", p, len(p.have))
	}
	if p.noteRecv(2, 128) {
		t.Fatal("id 2 in a new session must not be a duplicate")
	}
}

func TestPeerRXFiniteHaveMap(t *testing.T) {
	p := newPeerRX()
	p.noteAdvertised(0, 0, 8)
	for i := uint16(1); i <= 20; i++ {
		p.noteRecv(i, 8)
	}
	if len(p.have) > 8 {
		t.Fatalf("have map grew to %d, want <= window 8", len(p.have))
	}
	if _, ok := p.have[1]; ok {
		t.Fatal("id 1 should have been evicted from the receive window")
	}
	if _, ok := p.have[20]; !ok {
		t.Fatal("latest id should remain")
	}
}

func TestDefaultByteBudgetConstant(t *testing.T) {
	if protocol.DefaultSendBufferBytes != 2*1024*1024 {
		t.Fatalf("unexpected default byte budget %d", protocol.DefaultSendBufferBytes)
	}
}
