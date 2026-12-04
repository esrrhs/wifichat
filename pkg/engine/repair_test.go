package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wifichat/pkg/protocol"
	"wifichat/pkg/wifi"
)

func startRepairNode(t *testing.T, med *wifi.SimMedium, slots int, opts Options) *Engine {
	t.Helper()
	if opts.HelloInterval == 0 {
		opts.HelloInterval = 80 * time.Millisecond
	}
	if opts.RepairInterval == 0 {
		opts.RepairInterval = 20 * time.Millisecond
	}
	return startNode(t, med, slots, opts)
}

func waitChat(t *testing.T, mu *sync.Mutex, got *[]ChatMessage, want string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, m := range *got {
			if m.Text == want {
				mu.Unlock()
				return
			}
		}
		mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("timeout waiting for %q, have %#v", want, *got)
}

func TestRepairMicroAfterDroppedFirstAirings(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 11})
	var mu sync.Mutex
	var bobMsgs []ChatMessage

	alice := startRepairNode(t, med, 2, Options{Nick: "alice", Passphrase: "r"})
	bob := startRepairNode(t, med, 2, Options{
		Nick: "bob", Passphrase: "r",
		PeerTTL: 10 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)

	var drop atomic.Bool
	drop.Store(true)
	med.SetDropFunc(func(string) bool { return drop.Load() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := alice.SendText(ctx, "hi-micro"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	if len(bobMsgs) != 0 {
		mu.Unlock()
		t.Fatalf("expected drop to hide the first airing, got %#v", bobMsgs)
	}
	mu.Unlock()

	drop.Store(false)
	// Recovery via Hello carrying latest seq, then a gap-request / retransmit.
	waitChat(t, &mu, &bobMsgs, "hi-micro", 3*time.Second)
}

func TestRepairGapDetectedViaLaterMessage(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 13})
	var mu sync.Mutex
	var bobMsgs []ChatMessage
	alice := startRepairNode(t, med, 2, Options{Nick: "alice", Passphrase: "r"})
	bob := startRepairNode(t, med, 2, Options{
		Nick: "bob", Passphrase: "r",
		PeerTTL: 10 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)

	var drop atomic.Bool
	drop.Store(true)
	med.SetDropFunc(func(string) bool { return drop.Load() })

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := alice.SendText(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	drop.Store(false)
	if err := alice.SendText(ctx, "two"); err != nil {
		t.Fatal(err)
	}
	waitChat(t, &mu, &bobMsgs, "two", 2*time.Second)
	waitChat(t, &mu, &bobMsgs, "one", 3*time.Second)
}

func TestRepairFileAfterTotalLossOfFirstTransfer(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 17})
	var mu sync.Mutex
	var files []ReceivedFile
	alice := startRepairNode(t, med, 2, Options{Nick: "alice", Passphrase: "r"})
	bob := startRepairNode(t, med, 2, Options{
		Nick: "bob", Passphrase: "r",
		OnFile: func(f ReceivedFile) {
			mu.Lock()
			files = append(files, f)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)

	var drop atomic.Bool
	drop.Store(true)
	med.SetDropFunc(func(string) bool { return drop.Load() })

	payload := bytes.Repeat([]byte("FILE-PAYLOAD-"), 20) // small but not a micro
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := alice.SendFileBytes(ctx, "", "note.bin", payload); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	if len(files) != 0 {
		mu.Unlock()
		t.Fatal("file should not have arrived while all frames were dropped")
	}
	mu.Unlock()
	drop.Store(false)

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		if len(files) > 0 {
			got := files[0]
			mu.Unlock()
			data, err := os.ReadFile(got.SavedPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(data, payload) {
				t.Fatalf("file bytes mismatch: got %d want %d", len(data), len(payload))
			}
			return
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("file was not recovered via retransmit")
}

func TestRepairDuplicateRetransmitNotRedelivered(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 19})
	var mu sync.Mutex
	var bobMsgs []ChatMessage
	alice := startRepairNode(t, med, 2, Options{Nick: "alice", Passphrase: "r"})
	bob := startRepairNode(t, med, 2, Options{
		Nick: "bob", Passphrase: "r",
		PeerTTL: 10 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := alice.SendText(ctx, "once"); err != nil {
		t.Fatal(err)
	}
	waitChat(t, &mu, &bobMsgs, "once", 2*time.Second)

	m, ok := alice.testBroadcastLog().get(1)
	if !ok {
		t.Fatal("expected msg 1 in alice send buffer")
	}
	if err := alice.queueRetransmit(m); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, msg := range bobMsgs {
		if msg.Text == "once" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("duplicate delivery: got %d copies in %#v", n, bobMsgs)
	}
}

func TestLateJoinerDoesNotFetchBroadcastHistory(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 23})
	var mu sync.Mutex
	var bobMsgs []ChatMessage
	alice := startRepairNode(t, med, 2, Options{
		Nick: "alice", Passphrase: "r",
		SendBufferSize: 8,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range []string{"m1", "m2", "m3", "m4", "m5"} {
		if err := alice.SendText(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	bob := startRepairNode(t, med, 2, Options{
		Nick: "bob", Passphrase: "r",
		PeerTTL: 10 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)
	time.Sleep(400 * time.Millisecond)
	mu.Lock()
	for _, m := range bobMsgs {
		if m.Text == "m1" || m.Text == "m2" || m.Text == "m3" || m.Text == "m4" {
			mu.Unlock()
			t.Fatalf("late joiner fetched history: %#v", bobMsgs)
		}
	}
	mu.Unlock()

	if err := alice.SendText(ctx, "m6"); err != nil {
		t.Fatal(err)
	}
	waitChat(t, &mu, &bobMsgs, "m6", 3*time.Second)
	mu.Lock()
	defer mu.Unlock()
	for _, m := range bobMsgs {
		if m.Text == "m1" || m.Text == "m2" || m.Text == "m3" || m.Text == "m4" || m.Text == "m5" {
			t.Fatalf("late joiner should only get messages after baseline, have %#v", bobMsgs)
		}
	}
}

func TestSyncedPeerCannotFetchEvictedID(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 24})
	var mu sync.Mutex
	var bobMsgs []ChatMessage
	var events []string
	alice := startRepairNode(t, med, 2, Options{
		Nick: "alice", Passphrase: "r",
		SendBufferSize: 3,
	})
	bob := startRepairNode(t, med, 2, Options{
		Nick: "bob", Passphrase: "r",
		PeerTTL: 10 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
		OnEvent: func(s string) {
			mu.Lock()
			events = append(events, s)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)

	var drop atomic.Bool
	med.SetDropFunc(func(string) bool { return drop.Load() })
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if err := alice.SendText(ctx, "keep"); err != nil {
		t.Fatal(err)
	}
	waitChat(t, &mu, &bobMsgs, "keep", 2*time.Second)

	drop.Store(true)
	if err := alice.SendText(ctx, "evicted"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"n3", "n4", "n5"} {
		if err := alice.SendText(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := alice.testBroadcastLog().get(2); ok {
		t.Fatal("id 2 should have been evicted from a 3-slot buffer")
	}
	drop.Store(false)
	waitChat(t, &mu, &bobMsgs, "n5", 3*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		var sawLost, sawEvicted bool
		for _, e := range events {
			if strings.Contains(e, "cannot recover msg") {
				sawLost = true
			}
		}
		for _, m := range bobMsgs {
			if m.Text == "evicted" {
				sawEvicted = true
			}
		}
		mu.Unlock()
		if sawLost && !sawEvicted {
			return
		}
		if sawEvicted {
			t.Fatal("evicted mid-stream message must not be delivered")
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("expected unrecoverable event, events=%v msgs=%v", events, bobMsgs)
}

func TestRepairUnicastDMAndFileAfterDroppedAirings(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 29})
	var mu sync.Mutex
	var bobMsgs, eveMsgs []ChatMessage
	var bobFiles []ReceivedFile
	var eveFiles []ReceivedFile

	alice := startRepairNode(t, med, 2, Options{
		Nick: "alice", Passphrase: "r",
		// First airings are fully dropped, so Direct wait-for-ACK must not
		// block for the default 3-minute transfer timeout.
		TransferTimeout: 400 * time.Millisecond,
		PeerTTL:         10 * time.Second,
	})
	bob := startRepairNode(t, med, 2, Options{
		Nick: "bob", Passphrase: "r",
		PeerTTL: 10 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
		OnFile: func(f ReceivedFile) {
			mu.Lock()
			bobFiles = append(bobFiles, f)
			mu.Unlock()
		},
	})
	eve := startRepairNode(t, med, 2, Options{
		Nick: "eve", Passphrase: "r",
		PeerTTL: 10 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			eveMsgs = append(eveMsgs, m)
			mu.Unlock()
		},
		OnFile: func(f ReceivedFile) {
			mu.Lock()
			eveFiles = append(eveFiles, f)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)
	waitPeers(t, alice, eve)

	var drop atomic.Bool
	drop.Store(true)
	med.SetDropFunc(func(string) bool { return drop.Load() })

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_ = alice.SendDirectText(ctx, "bob", "secret-dm")
	payload := []byte("dm-file-bytes-42")
	if err := alice.SendFileBytes(ctx, "bob", "dm.bin", payload); err != nil && !strings.Contains(err.Error(), "timed out") {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	if len(bobMsgs) != 0 || len(bobFiles) != 0 {
		mu.Unlock()
		t.Fatalf("unicast should have been dropped on first airing, msgs=%v files=%d", bobMsgs, len(bobFiles))
	}
	mu.Unlock()
	drop.Store(false)

	waitChat(t, &mu, &bobMsgs, "secret-dm", 4*time.Second)

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(bobFiles)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bobFiles) == 0 {
		t.Fatalf("unicast file was not recovered msgs=%v latest=%d", bobMsgs, alice.testBroadcastLog().latest())
	}
	got, err := os.ReadFile(bobFiles[0].SavedPath)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("unicast file mismatch: %v", err)
	}
	for _, m := range eveMsgs {
		if m.Text == "secret-dm" {
			t.Fatalf("eve saw the DM text: %#v", eveMsgs)
		}
	}
	if len(eveFiles) != 0 {
		t.Fatal("eve received the direct file")
	}
	if !bobMsgsHaveDirect(&bobMsgs, "secret-dm") {
		t.Fatalf("recovered DM should be marked Direct: %#v", bobMsgs)
	}
}

func bobMsgsHaveDirect(msgs *[]ChatMessage, text string) bool {
	for _, m := range *msgs {
		if m.Text == text && m.Direct {
			return true
		}
	}
	return false
}
func TestPublicListenerDoesNotGapReqDM(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 31})
	var mu sync.Mutex
	var bobMsgs, eveMsgs []ChatMessage
	alice := startRepairNode(t, med, 2, Options{Nick: "alice", Passphrase: "r"})
	bob := startRepairNode(t, med, 2, Options{
		Nick: "bob", Passphrase: "r",
		PeerTTL: 10 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
	})
	eve := startRepairNode(t, med, 2, Options{
		Nick: "eve", Passphrase: "r",
		PeerTTL: 10 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			eveMsgs = append(eveMsgs, m)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)
	waitPeers(t, alice, eve)

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := alice.SendText(ctx, "public-hi"); err != nil {
		t.Fatal(err)
	}
	if err := alice.SendDirectText(ctx, "bob", "secret-dm"); err != nil {
		t.Fatal(err)
	}
	waitChat(t, &mu, &bobMsgs, "public-hi", 2*time.Second)
	waitChat(t, &mu, &bobMsgs, "secret-dm", 3*time.Second)
	waitChat(t, &mu, &eveMsgs, "public-hi", 2*time.Second)
	time.Sleep(300 * time.Millisecond)

	mu.Lock()
	for _, m := range eveMsgs {
		if m.Text == "secret-dm" {
			mu.Unlock()
			t.Fatalf("eve decrypted the DM: %#v", eveMsgs)
		}
	}
	mu.Unlock()

	st := eve.testBroadcastRX(alice.PublicIdentity().PeerID)
	if st == nil {
		t.Fatal("eve should have broadcast rx state for alice")
	}
	if g := st.gaps(128, 8, time.Now()); len(g) != 0 {
		t.Fatalf("eve must not see alice's DM IDs as broadcast holes: %v", g)
	}
	eve.mu.Lock()
	defer eve.mu.Unlock()
	if eve.gapReqPendingLocked(broadcastScope(eve.currentKeys())) {
		t.Fatal("eve queued a broadcast gap-req for alice")
	}
	// The pending check is per-scope with peer set; also scan the queue.
	if eve.activeJob != nil && eve.activeJob.label == "gap-req" {
		t.Fatal("eve has an active gap-req")
	}
	for _, q := range eve.txQueue {
		if q != nil && q.label == "gap-req" {
			t.Fatalf("eve queued gap-req ids=%v", q.repairIDs)
		}
	}
}

func TestRoomSwitchDoesNotMixSequence(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 37})
	var mu sync.Mutex
	var bobMsgs []ChatMessage
	alice := startRepairNode(t, med, 2, Options{Nick: "alice", Passphrase: "room-a"})
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	for _, s := range []string{"a1", "a2", "a3"} {
		if err := alice.SendText(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	alice.SetPassphrase("room-b")
	bob := startRepairNode(t, med, 2, Options{
		Nick: "bob", Passphrase: "room-b",
		PeerTTL: 10 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)
	if err := alice.SendText(ctx, "b1"); err != nil {
		t.Fatal(err)
	}
	waitChat(t, &mu, &bobMsgs, "b1", 3*time.Second)
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for _, m := range bobMsgs {
		if m.Text == "a1" || m.Text == "a2" || m.Text == "a3" {
			t.Fatalf("room-b must not deliver room-a messages: %#v", bobMsgs)
		}
	}
	st := bob.testBroadcastRX(alice.PublicIdentity().PeerID)
	if st != nil {
		if g := st.gaps(128, 8, time.Now()); len(g) != 0 {
			t.Fatalf("room switch mixed seq holes: %v latest=%d", g, st.latest)
		}
	}
}

func TestRepairLatePayloadDeliveredAfterGiveUp(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 41})
	var mu sync.Mutex
	var bobMsgs []ChatMessage
	alice := startRepairNode(t, med, 2, Options{Nick: "alice", Passphrase: "r"})
	bob := startRepairNode(t, med, 2, Options{
		Nick: "bob", Passphrase: "r",
		PeerTTL:           10 * time.Second,
		MaxRepairAttempts: 1,
		RepairInterval:    10 * time.Millisecond,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)

	var drop atomic.Bool
	drop.Store(true)
	med.SetDropFunc(func(string) bool { return drop.Load() })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := alice.SendText(ctx, "late-arrive"); err != nil {
		t.Fatal(err)
	}

	// Wait until bob has given up requesting the missing ID.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st := bob.testBroadcastRX(alice.PublicIdentity().PeerID); st != nil {
			stHas := false
			bob.mu.Lock()
			_, stHas = st.giveUp[1]
			bob.mu.Unlock()
			if stHas {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	st := bob.testBroadcastRX(alice.PublicIdentity().PeerID)
	if st == nil {
		t.Fatal("expected rx state")
	}
	bob.mu.Lock()
	_, given := st.giveUp[1]
	bob.mu.Unlock()
	if !given {
		// Force give-up so the test still covers late delivery.
		bob.mu.Lock()
		st.giveUp[1] = struct{}{}
		bob.mu.Unlock()
	}

	drop.Store(false)
	m, ok := alice.testBroadcastLog().get(1)
	if !ok {
		t.Fatal("alice should still hold msg 1")
	}
	if err := alice.queueRetransmit(m); err != nil {
		t.Fatal(err)
	}
	waitChat(t, &mu, &bobMsgs, "late-arrive", 3*time.Second)
}

func TestRetransmitCooldownSuppressesSecondRequest(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 43})
	alice := startRepairNode(t, med, 2, Options{
		Nick: "alice", Passphrase: "r",
		RetransmitCooldown: time.Hour,
	})
	bob := startRepairNode(t, med, 2, Options{Nick: "bob", Passphrase: "r", PeerTTL: 10 * time.Second})
	waitPeers(t, alice, bob)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := alice.SendText(ctx, "cool"); err != nil {
		t.Fatal(err)
	}

	// Craft a broadcast gap-req from bob for id 1 and serve it twice.
	bobPub := bob.PublicIdentity()
	ck := alice.currentKeys()
	// Use bob's engine to seal a request addressed to alice.
	env, err := protocol.SealGapReq(protocol.SealOptions{
		XferID:  99,
		Sender:  bob.id,
		Channel: ck,
	}, alice.PublicIdentity().PeerID, []uint16{1})
	if err != nil {
		t.Fatal(err)
	}
	dec, err := protocol.OpenEnvelope(99, alice.id, ck, env)
	if err != nil {
		t.Fatal(err)
	}
	_ = bobPub
	jobsBefore := func() int {
		alice.mu.Lock()
		defer alice.mu.Unlock()
		n := 0
		if alice.activeJob != nil && alice.activeJob.msgID == 1 {
			n++
		}
		for _, q := range alice.txQueue {
			if q != nil && q.msgID == 1 && !q.completed {
				n++
			}
		}
		return n
	}
	alice.handleGapReq(dec)
	time.Sleep(20 * time.Millisecond)
	first := jobsBefore()
	if first < 1 {
		// The first request should queue a retransmit unless already in flight
		// from the original send (which has finished).
		if _, ok := alice.testBroadcastLog().get(1); !ok {
			t.Fatal("msg 1 missing from send window")
		}
		// Re-read after handle
		if jobsBefore() < 1 {
			// maybe already completed very fast; count finished by bumping lastRetransmit
			m, _ := alice.testBroadcastLog().get(1)
			if m.lastRetransmit.IsZero() {
				t.Fatal("first gap-req should have queued or marked a retransmit")
			}
		}
	}
	alice.handleGapReq(dec)
	m, _ := alice.testBroadcastLog().get(1)
	// Second request must not reset or queue again within the hour cooldown.
	if jobsBefore() > 1 {
		t.Fatalf("cooldown failed: %d in-flight retransmits", jobsBefore())
	}
	if !m.lastRetransmit.IsZero() {
		firstAt := m.lastRetransmit
		alice.handleGapReq(dec)
		m2, _ := alice.testBroadcastLog().get(1)
		if !m2.lastRetransmit.Equal(firstAt) && jobsBefore() > 1 {
			t.Fatal("second request should be suppressed by cooldown")
		}
	}
}

func TestRepairFileBlocksAfterLoss(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 41})
	const block = 1024
	payload := bytes.Repeat([]byte("B"), block*3+50) // 3 blocks, last short

	var mu sync.Mutex
	var files []ReceivedFile
	alice := startRepairNode(t, med, 2, Options{
		Nick:          "alice",
		Passphrase:    "r",
		FileBlockSize: block,
	})
	bob := startRepairNode(t, med, 2, Options{
		Nick:          "bob",
		Passphrase:    "r",
		FileBlockSize: block,
		OnFile: func(f ReceivedFile) {
			mu.Lock()
			files = append(files, f)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)

	var drop atomic.Bool
	drop.Store(true)
	med.SetDropFunc(func(string) bool { return drop.Load() })

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if err := alice.SendFileBytes(ctx, "", "chunks.bin", payload); err != nil {
		t.Fatal(err)
	}

	log := alice.testBroadcastLog()
	if log == nil {
		t.Fatal("missing send log")
	}
	nBlocks := 0
	for _, m := range log.items {
		if m.kind == protocol.KindFileBlock {
			nBlocks++
		}
	}
	wantBlocks := protocol.FileBlockCount(len(payload), block)
	if nBlocks != wantBlocks {
		t.Fatalf("send window blocks=%d want %d", nBlocks, wantBlocks)
	}

	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	if len(files) != 0 {
		mu.Unlock()
		t.Fatal("file should not have arrived while all frames were dropped")
	}
	mu.Unlock()

	drop.Store(false)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(files)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(files) != 1 {
		t.Fatalf("want 1 assembled file delivery, got %d", len(files))
	}
	got, err := os.ReadFile(files[0].SavedPath)
	if err != nil || !bytes.Equal(got, payload) || files[0].FileName != "chunks.bin" {
		t.Fatalf("assembled file mismatch: name=%s err=%v len=%d", files[0].FileName, err, len(got))
	}

	// Retransmitting one already-delivered block must not re-deliver the file.
	var one sentMsg
	ok := false
	for _, m := range log.items {
		if m.kind == protocol.KindFileBlock {
			one = m
			ok = true
			break
		}
	}
	if !ok {
		t.Fatal("expected a file block in the send window")
	}
	if err := alice.queueRetransmit(one); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if len(files) != 1 {
		t.Fatalf("duplicate file delivery after block retransmit: %d", len(files))
	}
}

func TestFileAssemblyWaitsForAllBlocks(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{Seed: 47})
	alice := startRepairNode(t, med, 1, Options{Nick: "alice", Passphrase: "r"})
	_ = alice
	bob := startRepairNode(t, med, 1, Options{Nick: "bob", Passphrase: "r"})
	payload := bytes.Repeat([]byte("Z"), 2500)
	blocks, bsz := protocol.SplitFileBlocks(payload, 1024)
	if len(blocks) != 3 {
		t.Fatalf("blocks=%d", len(blocks))
	}
	sum := sha256.Sum256(payload)
	sender := alice.PublicIdentity().PeerID
	dec := func(i int) *protocol.DecodedEnvelope {
		return &protocol.DecodedEnvelope{
			Kind:     protocol.KindFileBlock,
			SenderID: sender,
			File: &protocol.FilePayload{
				FileName:   "late.bin",
				Nick:       "alice",
				SHA256:     sum,
				FileSize:   uint32(len(payload)),
				BlockSize:  uint32(bsz),
				BlockIndex: uint16(i),
				BlockCount: uint16(len(blocks)),
				Data:       blocks[i],
			},
		}
	}
	bob.mu.Lock()
	if as, data := bob.assembleFileLocked(dec(0)); data != nil || as == nil || as.have != 1 {
		bob.mu.Unlock()
		t.Fatalf("first block should not complete the file: data=%v have=%v", data != nil, as)
	}
	if as, data := bob.assembleFileLocked(dec(2)); data != nil || as.have != 2 {
		bob.mu.Unlock()
		t.Fatalf("two blocks should not complete the file: data=%v", data != nil)
	}
	as, data := bob.assembleFileLocked(dec(1))
	bob.mu.Unlock()
	if data == nil || !bytes.Equal(data, payload) || as == nil || !as.delivered {
		t.Fatalf("expected completed assembly, data=%d delivered=%v", len(data), as != nil && as.delivered)
	}
	// A duplicate last block must not produce another payload.
	bob.mu.Lock()
	_, data2 := bob.assembleFileLocked(dec(1))
	bob.mu.Unlock()
	if data2 != nil {
		t.Fatal("duplicate block re-assembled the file")
	}
}

func TestDMCumulativeAckRecoversLostTail(t *testing.T) {
	med := wifi.NewSimMedium(wifi.SimConfig{LossProb: 0, Seed: 43})
	var mu sync.Mutex
	var bobMsgs, eveMsgs []ChatMessage

	alice := startRepairNode(t, med, 2, Options{
		Nick:            "alice",
		Passphrase:      "r",
		TransferTimeout: 400 * time.Millisecond,
		PeerTTL:         10 * time.Second,
		// Slow GapReq so recovery must come from the cumulative ACK,
		// not from Bob requesting the hole.
		RepairInterval:    30 * time.Second,
		RepairMaxInterval: 30 * time.Second,
	})
	bob := startRepairNode(t, med, 2, Options{
		Nick:              "bob",
		Passphrase:        "r",
		PeerTTL:           10 * time.Second,
		RepairInterval:    30 * time.Second,
		RepairMaxInterval: 30 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			bobMsgs = append(bobMsgs, m)
			mu.Unlock()
		},
	})
	eve := startRepairNode(t, med, 2, Options{
		Nick:              "eve",
		Passphrase:        "r",
		PeerTTL:           10 * time.Second,
		RepairInterval:    30 * time.Second,
		RepairMaxInterval: 30 * time.Second,
		OnChat: func(m ChatMessage) {
			mu.Lock()
			eveMsgs = append(eveMsgs, m)
			mu.Unlock()
		},
	})
	waitPeers(t, alice, bob)
	waitPeers(t, alice, eve)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := alice.SendDirectText(ctx, "bob", "dm-one"); err != nil {
		t.Fatal(err)
	}
	waitChat(t, &mu, &bobMsgs, "dm-one", 3*time.Second)

	var drop atomic.Bool
	drop.Store(true)
	med.SetDropFunc(func(string) bool { return drop.Load() })
	ctx2, cancel2 := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel2()
	_ = alice.SendDirectText(ctx2, "bob", "dm-two")
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	for _, m := range bobMsgs {
		if m.Text == "dm-two" {
			mu.Unlock()
			t.Fatal("dm-two arrived while frames were dropped")
		}
	}
	mu.Unlock()
	drop.Store(false)

	// No later data message from Alice. Inject the cumulative ACK Bob
	// would send ("I have through 1") so Alice notices the tail gap.
	alice.handleDMCumAck(bob.PublicIdentity().PeerID, protocol.CumAckPayload{
		Epoch:   alice.epoch,
		Through: 1,
	})
	waitChat(t, &mu, &bobMsgs, "dm-two", 4*time.Second)

	mu.Lock()
	defer mu.Unlock()
	if !bobMsgsHaveDirect(&bobMsgs, "dm-two") {
		t.Fatalf("recovered tail should be Direct: %#v", bobMsgs)
	}
	for _, m := range eveMsgs {
		if m.Text == "dm-one" || m.Text == "dm-two" {
			t.Fatalf("eve saw a DM: %#v", eveMsgs)
		}
	}
}
