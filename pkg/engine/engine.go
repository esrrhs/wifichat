package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"wifichat/pkg/board"
	"wifichat/pkg/crypto"
	"wifichat/pkg/protocol"
	"wifichat/pkg/ssid"
	"wifichat/pkg/wifi"
)

const (
	maxActiveRxTransfers = 32
	rxStaleTTL           = 2 * time.Minute
	dedupCacheLimit      = 2048
)

// PeerInfo describes a nearby anonymous client discovered via Wi-Fi SSID beacons.
type PeerInfo struct {
	PeerID    crypto.PeerID
	Nick      string
	X25519Pub [32]byte
	HasPubKey bool
	SAS       string
	Slots     uint8
	Signal    int
	LastSeen  time.Time
}

// ChatMessage represents a received text message (1-SSID Micro, Room Broadcast, or X25519 E2EE Direct).
type ChatMessage struct {
	SenderID crypto.PeerID
	Nick     string
	Text     string
	Direct   bool
	Micro    bool
	Time     time.Time
}

// ReceivedFile represents a verified binary file saved to DownloadDir.
type ReceivedFile struct {
	SenderID  crypto.PeerID
	Nick      string
	FileName  string
	SavedPath string
	Size      int
	SHA256Hex string
	Direct    bool
	Elapsed   time.Duration
}

// Progress reports live TX/RX throughput and GF(256) erasure recovery stats.
type Progress struct {
	Direction   string // "tx" or "rx"
	Label       string
	XferID      uint16
	DoneGens    int
	TotalGens   int
	DoneChunks  int
	TotalChunks int
	RepairsUsed int
	// Bytes is how many payload bytes have been sent or received so far.
	// For a split file this is across all blocks, not just the current one.
	Bytes int
	// TotalBytes is the expected payload size (0 if not yet known).
	TotalBytes  int
	BytesPerSec float64
	Complete    bool
}

type Options struct {
	// Board is the single-writer carrier. If nil, Driver is wrapped.
	Board board.Board
	// Driver is accepted for compatibility; it is wrapped as a Board.
	Driver     wifi.Driver
	Nick       string
	Passphrase string
	// RequirePassphrase rejects empty passphrases, preventing the fixed
	// public "open nearby" key from being used by this client.
	RequirePassphrase bool
	Encoding          ssid.Mode
	Prefix            string
	// FrameLen is the carrier frame length in bytes/chars (0 = 32, an 802.11 SSID).
	// Set it to 255 on carriers that can relay a longer payload (Wi-Fi Aware).
	// Every participant must use the same value.
	FrameLen int
	// NoDecoy stops broadcasting a camouflage SSID while idle. Appropriate for
	// carriers whose payload is not visible in a scan list (Wi-Fi Aware).
	NoDecoy      bool
	DecoySSID    string
	Stealth      bool
	RXOnly       bool
	DownloadDir  string
	Dwell        time.Duration
	ScanInterval time.Duration
	// HelloInterval is how often a KindHello presence beacon is queued (0 = 20s).
	// The tick still fires during a long transfer so neighbors keep seeing us.
	HelloInterval time.Duration
	// PeerTTL is how long a neighbor stays in the roster without a fresh
	// hello/text/file/micro frame (0 = 3× HelloInterval).
	PeerTTL         time.Duration
	TransferTimeout time.Duration
	BlindRedundancy float64
	MicroHoldTicks  int
	// SendBufferSize is the reliability-layer send-window entry cap
	// (text, file) per scope. Zero means protocol.DefaultSendWindow (128).
	SendBufferSize int
	// SendBufferBytes is the byte budget of one send window. Zero means
	// protocol.DefaultSendBufferBytes (2 MiB). Oldest entries are evicted
	// until the window is at or under both caps (the newest entry is kept
	// even if it alone exceeds the byte budget).
	SendBufferBytes int
	// RepairInterval is the base backoff between gap-request frames to the
	// same sender, after a request has actually gone on the air. Zero means
	// 2s. Tests may lower this.
	RepairInterval time.Duration
	// RepairMaxInterval caps exponential backoff. Zero means 20s.
	RepairMaxInterval time.Duration
	// MaxRepairAttempts is how many aired GapReqs to send for a missing ID
	// before we stop asking (a late payload is still delivered). Zero means 8.
	MaxRepairAttempts int
	// RetransmitCooldown is how long a sender ignores another request for a
	// payload it just retransmitted. Zero means 3s.
	RetransmitCooldown time.Duration
	// FileBlockSize is the reliability-layer file block size in bytes.
	// Zero means protocol.FileBlockSize (32 KiB). Each block gets its own
	// MsgID and is stored, evicted, and repaired independently.
	FileBlockSize int
	// Stealth, when set, stays quiet: no Hello, no gap-requests, and the
	// send buffer is not served. A request would reveal presence on the air.

	OnChat func(ChatMessage)
	OnFile func(ReceivedFile)
	OnPeer func(PeerInfo)
	// OnPeerLost is called after a neighbor is dropped because their LastSeen
	// is older than PeerTTL. ListPeers will no longer return them.
	OnPeerLost func(PeerInfo)
	OnProgress func(Progress)
	OnEvent    func(string)
}

type pendingAck struct {
	ack       protocol.AckFrame
	ticksLeft int
}

// Engine coordinates anonymous SSID modulation, multi-slot fountain coding,
// passive/active Wi-Fi scanning, and E2EE decryption.
type Engine struct {
	opts  Options
	board board.Board
	drv   wifi.Driver
	codec *ssid.Codec
	id    *crypto.Identity
	ckMu  sync.RWMutex
	ck    *crypto.ChannelKeys
	decoy string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu             sync.Mutex
	txQueue        []*txJob
	activeJob      *txJob
	ackQueue       map[uint16]*pendingAck
	rxTransfers    map[uint16]*rxTransfer
	peers          map[crypto.PeerID]*PeerInfo
	shortPeers     map[[2]byte]crypto.PeerID
	seenOrder      []string
	seenSet        map[string]struct{}
	ownSSIDs       map[string]time.Time
	seenBoards     map[string]BoardView
	lastSSIDs      []string
	lastHelloResp  time.Time
	lastHelloOnAir time.Time
	txFramesTotal  uint64
	rxFramesTotal  uint64

	epoch     uint16
	sendLogs  map[relScope]*sendLog
	rxSeq     map[relScope]*peerRX
	fileParts map[fileKey]*fileAssembly
	fileTx    map[string]*fileTxTrack

	// ctrlSkipTicks lets a long data job air at least one tick after a
	// compact control preemption so GapReq/Hello cannot starve a file.
	ctrlSkipTicks int
}

func New(opts Options) (*Engine, error) {
	if opts.Board == nil {
		if opts.Driver == nil {
			return nil, errors.New("engine: Board (or wifi Driver) is required")
		}
		opts.Board = wifi.AsBoard(opts.Driver, opts.FrameLen)
	}
	if opts.Driver == nil {
		// Board-only transports (TCP server, hardware) have no wifi.Driver.
	}
	if opts.FrameLen <= 0 {
		opts.FrameLen = opts.Board.FrameLen()
	}
	mode := opts.Encoding
	if mode == "" {
		mode = ssid.ModeASCII91
	}
	codec, err := ssid.NewCodecSized(mode, opts.Prefix, opts.FrameLen)
	if err != nil {
		return nil, err
	}
	id, err := crypto.NewIdentity(opts.Nick)
	if err != nil {
		return nil, err
	}
	if opts.RequirePassphrase && opts.Passphrase == "" {
		return nil, errors.New("engine: a non-empty room passphrase is required")
	}
	ck := crypto.DeriveChannelKeys(opts.Passphrase)

	if opts.Dwell <= 0 {
		opts.Dwell = opts.Board.RecommendedDwell()
	}
	if opts.ScanInterval <= 0 {
		opts.ScanInterval = opts.Board.RecommendedScanInterval()
	}
	if opts.HelloInterval <= 0 {
		opts.HelloInterval = 20 * time.Second
	}
	if opts.PeerTTL <= 0 {
		opts.PeerTTL = 3 * opts.HelloInterval
	}
	if opts.TransferTimeout <= 0 {
		opts.TransferTimeout = 3 * time.Minute
	}
	if opts.DownloadDir == "" {
		opts.DownloadDir = "./downloads"
	}
	if opts.MicroHoldTicks <= 0 {
		opts.MicroHoldTicks = 5
	}
	if opts.SendBufferSize <= 0 {
		opts.SendBufferSize = protocol.DefaultSendWindow
	}
	if opts.SendBufferBytes <= 0 {
		opts.SendBufferBytes = protocol.DefaultSendBufferBytes
	}
	if opts.RepairInterval <= 0 {
		opts.RepairInterval = defaultRepairBase
	}
	if opts.RepairMaxInterval <= 0 {
		opts.RepairMaxInterval = defaultRepairMax
	}
	if opts.MaxRepairAttempts <= 0 {
		opts.MaxRepairAttempts = defaultMaxRepairAttempts
	}
	if opts.RetransmitCooldown <= 0 {
		opts.RetransmitCooldown = defaultRetransmitCool
	}
	decoy := opts.DecoySSID
	if decoy == "" {
		decoy = ssid.RandomDecoySSID()
	}

	return &Engine{
		opts:        opts,
		board:       opts.Board,
		drv:         opts.Driver,
		seenBoards:  make(map[string]BoardView),
		codec:       codec,
		id:          id,
		ck:          ck,
		decoy:       decoy,
		ackQueue:    make(map[uint16]*pendingAck),
		rxTransfers: make(map[uint16]*rxTransfer),
		peers:       make(map[crypto.PeerID]*PeerInfo),
		shortPeers:  make(map[[2]byte]crypto.PeerID),
		seenSet:     make(map[string]struct{}),
		ownSSIDs:    make(map[string]time.Time),
		epoch:       newEpoch(),
		sendLogs:    make(map[relScope]*sendLog),
		rxSeq:       make(map[relScope]*peerRX),
		fileParts:   make(map[fileKey]*fileAssembly),
		fileTx:      make(map[string]*fileTxTrack),
	}, nil
}

func (e *Engine) Start() error {
	if e.cancel != nil {
		return errors.New("engine already started")
	}
	e.ctx, e.cancel = context.WithCancel(context.Background())

	if !e.opts.RXOnly && !e.opts.Stealth {
		_ = e.QueueHello()
	} else if !e.opts.RXOnly && e.opts.Stealth && !e.opts.NoDecoy {
		_ = e.applySSIDs([]string{e.decoy})
	}

	e.wg.Add(1)
	go e.scanLoop()
	e.wg.Add(1)
	go e.peerWatchLoop()
	// RX-only nodes still run the TX loop so they can emit compact
	// gap-requests; stepTx will not serve the send buffer or Hello.
	e.wg.Add(1)
	go e.txLoop()
	return nil
}

func (e *Engine) Stop() {
	if e.cancel == nil {
		return
	}
	e.cancel()
	e.wg.Wait()
	_ = e.board.Close()
	e.cancel = nil
}

func (e *Engine) PublicIdentity() crypto.IdentityPublic { return e.id.Public() }
func (e *Engine) DriverName() string                    { return e.board.Name() }
func (e *Engine) Codec() *ssid.Codec                    { return e.codec }
func (e *Engine) IsOpenChannel() bool {
	e.ckMu.RLock()
	defer e.ckMu.RUnlock()
	return e.ck.IsOpen()
}

func (e *Engine) SetPassphrase(pass string) {
	if e.opts.RequirePassphrase && pass == "" {
		e.emitEvent("refusing empty passphrase: encrypted channel required")
		return
	}
	ck := crypto.DeriveChannelKeys(pass)
	e.ckMu.Lock()
	e.ck = ck
	e.ckMu.Unlock()
	e.emitEvent("switched channel key (open=%v)", ck.IsOpen())
	if !e.opts.RXOnly && !e.opts.Stealth {
		_ = e.QueueHello()
	}
}

// SetNick updates the local display nickname and re-announces Hello if transmitting.
func (e *Engine) SetNick(nick string) crypto.IdentityPublic {
	e.id.SetNick(nick)
	pub := e.id.Public()
	e.emitEvent("nickname set to %s", pub.Nick)
	if !e.opts.RXOnly && !e.opts.Stealth {
		_ = e.QueueHello()
	}
	return pub
}

func (e *Engine) SetStealth(stealth bool) {
	e.mu.Lock()
	e.opts.Stealth = stealth
	e.mu.Unlock()
	if stealth && !e.opts.RXOnly {
		// Stealth must not keep a Hello on the air. On SoftAP we swap in a
		// decoy SSID; on NoDecoy carriers (Wi-Fi Aware / mock radio) we
		// unpublish the last frame entirely.
		if e.opts.NoDecoy {
			_ = e.applySSIDs(nil)
		} else {
			_ = e.applySSIDs([]string{e.decoy})
		}
	} else if !stealth && !e.opts.RXOnly {
		_ = e.QueueHello()
	}
}

// RotateIdentity generates a fresh ephemeral X25519 keypair, PeerID, alias, and rotates AP MAC.
func (e *Engine) RotateIdentity() (crypto.IdentityPublic, error) {
	if err := e.id.Rotate(); err != nil {
		return crypto.IdentityPublic{}, err
	}
	e.mu.Lock()
	e.epoch = newEpoch()
	e.sendLogs = make(map[relScope]*sendLog)
	e.mu.Unlock()
	if !e.opts.RXOnly {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = e.board.RotateIdentity(ctx)
		cancel()
		if !e.opts.Stealth {
			_ = e.QueueHello()
		}
	}
	pub := e.id.Public()
	e.emitEvent("rotated anonymous identity -> %s (%s)", pub.Nick, pub.PeerID.Hex())
	return pub, nil
}

func (e *Engine) currentKeys() *crypto.ChannelKeys {
	e.ckMu.RLock()
	defer e.ckMu.RUnlock()
	return e.ck
}

func (e *Engine) frameBodySize() int {
	return e.codec.RawBytes() - crypto.FrameTagSize
}

func (e *Engine) chunkSize() int {
	return protocol.ChunkDataSize(e.frameBodySize())
}

func (e *Engine) randomXferID() uint16 {
	var b [2]byte
	_, _ = rand.Read(b[:])
	v := binary.BigEndian.Uint16(b[:])
	if v == 0 {
		v = 1
	}
	return v
}

// QueueHello broadcasts an anonymous ephemeral presence + X25519 public key announcement.
func (e *Engine) QueueHello() error {
	if e.opts.RXOnly {
		return nil
	}
	xid := e.randomXferID()
	ck := e.currentKeys()
	e.mu.Lock()
	log := e.sendLogLocked(broadcastScope(ck))
	latest, oldest, epoch := log.latest(), log.oldest(), e.epoch
	receipts := e.collectBroadcastReceiptsLocked()
	e.mu.Unlock()
	pub := e.id.Public()
	hello := &protocol.HelloPayload{
		Timestamp: time.Now().Unix(),
		Slots:     uint8(e.board.MaxSlots()),
		X25519Pub: pub.X25519Pub,
		Nick:      pub.Nick,
		LatestSeq: latest,
		OldestSeq: oldest,
		Epoch:     epoch,
		Receipts:  receipts,
	}
	if body, ok := protocol.TryEncodeCtrlBody(ck, protocol.CtrlEncodeOpts{
		Sender: pub.PeerID,
		Salt:   e.id.NextSalt(),
		Hello:  hello,
	}, e.frameBodySize()); ok {
		e.enqueueJob(newCtrlJob("hello", body, e.ctrlHoldTicks(), crypto.PeerID{}))
		return nil
	}
	// SoftAP 32-byte bodies cannot hold the 32-byte X25519 public key;
	// fall back to a fountain envelope (documented in protocol.FrameCtrl).
	env, err := protocol.SealHello(protocol.SealOptions{
		XferID:    xid,
		Sender:    e.id,
		Channel:   ck,
		LatestSeq: latest,
		OldestSeq: oldest,
		Epoch:     epoch,
		Receipts:  receipts,
	}, uint8(e.board.MaxSlots()))
	if err != nil {
		return err
	}
	job, err := newEnvelopeJob("hello", xid, env, e.chunkSize(), false, crypto.PeerID{}, 0.5)
	if err != nil {
		return err
	}
	e.enqueueJob(job)
	return nil
}

// SendText broadcasts an encrypted chat message (using 1-SSID MicroFrame if short,
// or compressed Cauchy GF(256) MDS frames if longer) and waits for air transmission.
func (e *Engine) SendText(ctx context.Context, text string) error {
	if e.opts.RXOnly {
		return errors.New("engine is in rx-only passive mode")
	}
	if text == "" {
		return nil
	}
	ck := e.currentKeys()
	pub := e.id.Public()
	msgID := e.rememberOutgoing(sentMsg{
		micro: true,
		kind:  protocol.KindText,
		text:  text,
		ck:    ck,
	})

	// Fast path: 1-SSID MicroFrame when message fits in a single 32-byte SSID!
	if body, mid, ok := protocol.TryEncodeMicroBody(ck, pub.PeerID, e.id.NextSalt(), text, e.frameBodySize(), msgID, e.epoch); ok {
		job := newMicroJob(mid, body, e.opts.MicroHoldTicks)
		job.msgID = msgID
		job.msgScope = broadcastScope(ck)
		e.enqueueJob(job)
		return e.waitJob(ctx, job)
	}

	xid := e.randomXferID()
	env, err := protocol.SealText(protocol.SealOptions{
		XferID:  xid,
		Sender:  e.id,
		Channel: ck,
		MsgID:   msgID,
		Epoch:   e.epoch,
	}, text)
	if err != nil {
		return err
	}
	job, err := newEnvelopeJob("text", xid, env, e.chunkSize(), false, crypto.PeerID{}, e.opts.BlindRedundancy)
	if err != nil {
		return err
	}
	job.msgID = msgID
	job.msgScope = broadcastScope(ck)
	e.enqueueJob(job)
	return e.waitJob(ctx, job)
}

// SendDirectText sends an X25519 E2EE private text message to a discovered peer.
func (e *Engine) SendDirectText(ctx context.Context, targetQuery string, text string) error {
	if e.opts.RXOnly {
		return errors.New("engine is in rx-only passive mode")
	}
	peer, err := e.ResolvePeer(targetQuery)
	if err != nil {
		return err
	}
	ck := e.currentKeys()
	msgID := e.rememberOutgoing(sentMsg{
		kind:      protocol.KindText,
		direct:    true,
		recipient: peer.PeerID,
		recipXPub: peer.X25519Pub,
		text:      text,
		ck:        ck,
	})
	xid := e.randomXferID()
	env, err := protocol.SealText(protocol.SealOptions{
		XferID:        xid,
		Sender:        e.id,
		Channel:       ck,
		Direct:        true,
		RecipientID:   peer.PeerID,
		RecipientXPub: peer.X25519Pub,
		MsgID:         msgID,
		Epoch:         e.epoch,
	}, text)
	if err != nil {
		return err
	}
	job, err := newEnvelopeJob("dm:"+peer.Nick, xid, env, e.chunkSize(), true, peer.PeerID, e.opts.BlindRedundancy)
	if err != nil {
		return err
	}
	job.msgID = msgID
	job.msgScope = dmScope(ck, peer.PeerID)
	e.enqueueJob(job)
	return e.waitJob(ctx, job)
}

// SendFile sends a binary file either as a room broadcast (targetQuery == "")
// or as an X25519 E2EE direct transfer to targetQuery.
func (e *Engine) SendFile(ctx context.Context, targetQuery string, filePath string) error {
	if e.opts.RXOnly {
		return errors.New("engine is in rx-only passive mode")
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	return e.SendFileBytes(ctx, targetQuery, filepath.Base(filePath), data)
}

// SendFileBytes transmits arbitrary binary file bytes with SHA-256 verification,
// compression, AEAD encryption, and multi-generation Cauchy GF(256) MDS coding.
func (e *Engine) SendFileBytes(ctx context.Context, targetQuery string, fileName string, data []byte) error {
	if e.opts.RXOnly {
		return errors.New("engine is in rx-only passive mode")
	}
	if int64(len(data)) > int64(protocol.MaxEnvelopePlaintext-256) {
		return fmt.Errorf("file size %d exceeds limit (%d bytes)", len(data), protocol.MaxEnvelopePlaintext-256)
	}
	ck := e.currentKeys()
	var targetID crypto.PeerID
	var recipXPub [32]byte
	direct := strings.TrimSpace(targetQuery) != ""
	if direct {
		peer, err := e.ResolvePeer(targetQuery)
		if err != nil {
			return err
		}
		targetID = peer.PeerID
		recipXPub = peer.X25519Pub
	}
	blocks, bsz := protocol.SplitFileBlocks(data, e.fileBlockSize())
	sum := sha256.Sum256(data)
	clean := protocol.SanitizeFileName(fileName)
	label := "file:" + clean
	scope := broadcastScope(ck)
	if direct {
		scope = dmScope(ck, targetID)
	}
	started := time.Now()
	e.mu.Lock()
	e.fileTx[label] = &fileTxTrack{total: len(data), startedAt: started}
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.fileTx, label)
		e.mu.Unlock()
	}()
	jobs := make([]*txJob, 0, len(blocks))
	for i, blk := range blocks {
		msgID := e.rememberOutgoing(sentMsg{
			kind:       protocol.KindFileBlock,
			direct:     direct,
			recipient:  targetID,
			recipXPub:  recipXPub,
			fileName:   clean,
			fileData:   append([]byte(nil), blk...),
			fileSHA:    sum,
			fileSize:   uint32(len(data)),
			blockSize:  uint32(bsz),
			blockIndex: uint16(i),
			blockCount: uint16(len(blocks)),
			ck:         ck,
		})
		xid := e.randomXferID()
		sopts := protocol.SealOptions{
			XferID:  xid,
			Sender:  e.id,
			Channel: ck,
			MsgID:   msgID,
			Epoch:   e.epoch,
		}
		if direct {
			sopts.Direct = true
			sopts.RecipientID = targetID
			sopts.RecipientXPub = recipXPub
		}
		env, err := protocol.SealFileBlock(sopts, clean, sum, uint32(len(data)), uint32(bsz), uint16(i), uint16(len(blocks)), blk)
		if err != nil {
			return err
		}
		job, err := newEnvelopeJob(label, xid, env, e.chunkSize(), direct, targetID, e.opts.BlindRedundancy)
		if err != nil {
			return err
		}
		job.msgID = msgID
		job.msgScope = scope
		job.fileTotal = len(data)
		job.filePlain = len(blk)
		job.fileIndex = i
		job.fileCount = len(blocks)
		e.enqueueJob(job)
		jobs = append(jobs, job)
	}
	return e.waitJobs(ctx, jobs)
}

func (e *Engine) enqueueJob(job *txJob) {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Replace any older queued "hello" job so presence beacons never pile up.
	if job.label == "hello" {
		filtered := e.txQueue[:0]
		for _, q := range e.txQueue {
			if q.label != "hello" {
				filtered = append(filtered, q)
			} else {
				q.finish(nil)
			}
		}
		e.txQueue = filtered
	} else if job.label == "seq-adv" || job.label == "cum-ack" {
		filtered := e.txQueue[:0]
		for _, q := range e.txQueue {
			if q.label == job.label && q.targetPeer == job.targetPeer {
				q.finish(nil)
				continue
			}
			filtered = append(filtered, q)
		}
		e.txQueue = filtered
	}
	if isCompactCtrl(job) {
		// Compact controls go to the front so they can preempt a long file.
		e.txQueue = append([]*txJob{job}, e.txQueue...)
		return
	}
	e.txQueue = append(e.txQueue, job)
}

func (e *Engine) waitJob(ctx context.Context, job *txJob) error {
	timeout := e.opts.TransferTimeout
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case err := <-job.doneCh:
		return err
	case <-ctx.Done():
		e.cancelJob(job, ctx.Err())
		return ctx.Err()
	case <-e.ctx.Done():
		return e.ctx.Err()
	case <-timer.C:
		err := errors.New("transfer timed out waiting for peer ACK")
		e.cancelJob(job, err)
		return err
	}
}

func (e *Engine) waitJobs(ctx context.Context, jobs []*txJob) error {
	if len(jobs) == 0 {
		return nil
	}
	errCh := make(chan error, len(jobs))
	for _, job := range jobs {
		job := job
		go func() { errCh <- e.waitJob(ctx, job) }()
	}
	var first error
	for range jobs {
		if err := <-errCh; err != nil && first == nil {
			first = err
		}
	}
	if first != nil {
		for _, job := range jobs {
			if !job.completed {
				e.cancelJob(job, first)
			}
		}
	}
	return first
}

func (e *Engine) cancelJob(job *txJob, reason error) {
	e.mu.Lock()
	job.finish(reason)
	e.accountFileJobLocked(job)
	if e.activeJob == job {
		e.activeJob = nil
	}
	e.mu.Unlock()
}

// ResolvePeer finds a nearby discovered peer with an X25519 public key by nick or hex ID prefix.
func (e *Engine) ResolvePeer(query string) (PeerInfo, error) {
	e.notifyPeerLost(e.pruneExpiredPeers())
	q := strings.TrimPrefix(strings.TrimSpace(query), "@")
	qLower := strings.ToLower(q)

	e.mu.Lock()
	defer e.mu.Unlock()
	for _, p := range e.peers {
		if strings.EqualFold(p.Nick, q) || strings.HasPrefix(p.PeerID.Hex(), qLower) {
			if !p.HasPubKey {
				return PeerInfo{}, fmt.Errorf("peer %q seen via 1-SSID micro frame only; wait for their Hello key beacon before sending E2EE DM", p.Nick)
			}
			return *p, nil
		}
	}
	return PeerInfo{}, fmt.Errorf("nearby peer %q not found (use /peers to list discovered anonymous peers)", q)
}

func (e *Engine) ListPeers() []PeerInfo {
	e.notifyPeerLost(e.pruneExpiredPeers())
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]PeerInfo, 0, len(e.peers))
	for _, p := range e.peers {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].LastSeen.After(out[j].LastSeen)
	})
	return out
}

func (e *Engine) CurrentSSIDs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.lastSSIDs...)
}

// BoardView is one currently visible carrier board for the UI.
type BoardView struct {
	ID        string    `json:"id"`
	BSSID     string    `json:"bssid"`
	Payload   string    `json:"ssid"`
	Hex       string    `json:"hex"`
	Signal    int       `json:"signal"`
	Channel   int       `json:"channel"`
	Rev       uint64    `json:"rev"`
	Own       bool      `json:"own"`
	Decoded   bool      `json:"decoded"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ListBoards returns every recently seen board (including this client's own).
func (e *Engine) ListBoards() []BoardView {
	now := time.Now()
	if snap, ok := e.board.(board.Snapshotter); ok {
		for _, f := range snap.Snapshot() {
			e.noteBoard(f, f.Own, now)
		}
	}
	e.pruneBoards(now)
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]BoardView, 0, len(e.seenBoards))
	for _, v := range e.seenBoards {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Own != out[j].Own {
			return out[i].Own
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (e *Engine) noteOwnBoards(ssids []string) {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, s := range ssids {
		id := fmt.Sprintf("self:%d", i)
		e.seenBoards[id] = BoardView{
			ID:        id,
			Payload:   s,
			Hex:       fmt.Sprintf("%x", []byte(s)),
			Own:       true,
			UpdatedAt: now,
		}
	}
}

func (e *Engine) noteBoard(f board.Frame, own bool, now time.Time) {
	id := f.ID
	if id == "" {
		id = f.BSSID
	}
	if id == "" {
		id = fmt.Sprintf("anon:%x", []byte(f.SSID))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	prev := e.seenBoards[id]
	if f.Rev == 0 {
		f.Rev = prev.Rev
		if f.SSID != prev.Payload {
			f.Rev++
		}
	}
	e.seenBoards[id] = BoardView{
		ID:        id,
		BSSID:     f.BSSID,
		Payload:   f.SSID,
		Hex:       fmt.Sprintf("%x", []byte(f.SSID)),
		Signal:    f.Signal,
		Channel:   f.Channel,
		Rev:       f.Rev,
		Own:       own || f.Own,
		Decoded:   prev.Decoded,
		UpdatedAt: now,
	}
}

func (e *Engine) pruneBoards(now time.Time) {
	ttl := e.opts.PeerTTL
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, v := range e.seenBoards {
		if v.Own {
			continue
		}
		if now.Sub(v.UpdatedAt) > ttl {
			delete(e.seenBoards, id)
		}
	}
}

func (e *Engine) FrameCounters() (tx, rx uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.txFramesTotal, e.rxFramesTotal
}

func (e *Engine) txLoop() {
	defer e.wg.Done()
	dwellT := time.NewTicker(e.opts.Dwell)
	defer dwellT.Stop()
	helloT := time.NewTicker(e.opts.HelloInterval)
	defer helloT.Stop()

	for {
		select {
		case <-e.ctx.Done():
			return
		case <-helloT.C:
			e.mu.Lock()
			stealth := e.opts.Stealth
			e.mu.Unlock()
			// Presence still goes out during a long transfer; QueueHello
			// collapses any older unused hello still sitting in the queue.
			if !stealth && !e.opts.RXOnly {
				_ = e.QueueHello()
				e.queueDMSeqAdvs()
			}
			e.maybeQueueDMCumAcks()
			e.tickRepairs()
		case <-dwellT.C:
			e.tickRepairs()
			e.maybeQueueDMCumAcks()
			ssids, prog := e.stepTx()
			if len(ssids) > 0 {
				_ = e.applySSIDs(ssids)
			}
			if prog != nil && e.opts.OnProgress != nil {
				e.opts.OnProgress(*prog)
			}
		}
	}
}

func (e *Engine) stepTx() ([]string, *Progress) {
	maxSlots := e.board.MaxSlots()
	if maxSlots < 1 {
		maxSlots = 1
	}
	bodySize := e.frameBodySize()
	ck := e.currentKeys()

	e.mu.Lock()
	defer e.mu.Unlock()

	var bodies [][]byte

	// Priority 1: Emit pending ACKs (uses 1 slot when multi-slot, or preempts briefly when 1-slot).
	for xid, pa := range e.ackQueue {
		if pa.ticksLeft <= 0 {
			delete(e.ackQueue, xid)
			continue
		}
		if b, err := protocol.EncodeAckBody(pa.ack, bodySize); err == nil {
			bodies = append(bodies, b)
		}
		pa.ticksLeft--
		if pa.ticksLeft <= 0 {
			delete(e.ackQueue, xid)
		}
		// At most 1 ACK per tick on 1-slot AP; up to half of slots on multi-slot AP.
		if maxSlots == 1 || len(bodies) >= maxSlots/2 {
			break
		}
	}

	// RX-only may emit compact gap-requests and cumulative acks but never
	// Hello, chat, or a served send-window retransmit.
	if e.opts.RXOnly {
		allow := func(j *txJob) bool {
			return j != nil && !j.completed && (j.label == "gap-req" || j.label == "cum-ack")
		}
		if e.activeJob != nil && !allow(e.activeJob) {
			e.activeJob = nil
		}
		filtered := e.txQueue[:0]
		for _, q := range e.txQueue {
			if allow(q) {
				filtered = append(filtered, q)
			}
		}
		e.txQueue = filtered
	}

	// Compact controls (Hello, GapReq, SeqAdv, CumAck) interleave with a
	// long file job instead of waiting for it to finish. A stale Hello
	// always preempts; other controls yield one data tick after airing
	// so the file still makes progress. Fountain Hello (the SoftAP
	// fallback) is not compact and uses the same stale-Hello preemption.
	if e.activeJob != nil && e.activeJob.label != "hello" && !isCompactCtrl(e.activeJob) && !e.activeJob.completed {
		i := indexQueuedCompactCtrl(e.txQueue)
		if i < 0 && e.helloStaleLocked() {
			i = indexQueuedHello(e.txQueue)
		}
		if i >= 0 {
			h := e.txQueue[i]
			staleHello := h.label == "hello" && e.helloStaleLocked()
			if staleHello || isCompactCtrl(h) && e.ctrlSkipTicks <= 0 {
				e.txQueue = append(append([]*txJob{}, e.txQueue[:i]...), e.txQueue[i+1:]...)
				e.txQueue = append([]*txJob{e.activeJob}, e.txQueue...)
				e.activeJob = h
			}
		}
	}
	if e.ctrlSkipTicks > 0 && e.activeJob != nil && !isCompactCtrl(e.activeJob) {
		e.ctrlSkipTicks--
	}

	// Priority 2: Fill remaining SSID slots from active/queued txJob.
	var prog *Progress
	airedHello := false
	remSlots := maxSlots - len(bodies)
	for remSlots > 0 {
		if e.activeJob == nil {
			if len(e.txQueue) == 0 {
				break
			}
			e.activeJob = e.txQueue[0]
			e.txQueue = e.txQueue[1:]
		}
		// Once this Hello's payload is on the air, yield remaining hold
		// ticks so a queued chat/file is not delayed.
		if e.activeJob.label == "hello" && queueHasNonHello(e.txQueue) && helloPayloadAired(e.activeJob) {
			e.activeJob.finish(nil)
			e.activeJob = nil
			continue
		}

		jb, done := e.activeJob.nextFrameBodies(bodySize, remSlots)
		if e.activeJob.label == "hello" && len(jb) > 0 {
			airedHello = true
		}
		if len(jb) > 0 {
			e.markGapReqAiredLocked(e.activeJob)
		}
		bodies = append(bodies, jb...)
		remSlots = maxSlots - len(bodies)

		if e.activeJob.kind == txKindEnvelope && e.activeJob.label != "hello" {
			p := buildTxProgress(e.activeJob)
			e.decorateFileTxProgressLocked(&p, e.activeJob)
			prog = &p
		}
		if done {
			e.accountFileJobLocked(e.activeJob)
			if isCompactCtrl(e.activeJob) {
				e.ctrlSkipTicks = 1
			}
			e.activeJob = nil
		} else {
			break
		}
	}

	if len(bodies) == 0 {
		if e.opts.RXOnly {
			return nil, prog
		}
		// NoDecoy carriers (Wi-Fi Aware / mock radio) keep the last frame
		// published instead of swapping in a decoy SSID. Returning nil would
		// make applySSIDs unpublish (same path as stealth), taking us off air.
		if e.opts.NoDecoy {
			return append([]string(nil), e.lastSSIDs...), prog
		}
		return []string{e.decoy}, prog
	}

	ssids := make([]string, 0, len(bodies))
	now := time.Now()
	// Prune expired ownSSIDs entries
	for k, exp := range e.ownSSIDs {
		if now.After(exp) {
			delete(e.ownSSIDs, k)
		}
	}
	for _, b := range bodies {
		sealed, err := ck.SealFrame(b)
		if err != nil {
			continue
		}
		s, err := e.codec.Encode(sealed)
		if err != nil {
			continue
		}
		ssids = append(ssids, s)
		e.ownSSIDs[s] = now.Add(10 * time.Second)
		e.txFramesTotal++
	}
	if airedHello && len(ssids) > 0 {
		e.lastHelloOnAir = now
	}
	return ssids, prog
}

func buildTxProgress(j *txJob) Progress {
	doneGens := 0
	totalChunks := 0
	doneChunks := 0
	for _, g := range j.gens {
		totalChunks += g.enc.K()
		if g.acked {
			doneGens++
			doneChunks += g.enc.K()
		} else {
			em := g.emitted
			if em > g.enc.K() {
				em = g.enc.K()
			}
			doneChunks += em
		}
	}
	totalBytes := j.rawBytes
	doneBytes := 0
	if j.completed {
		doneBytes = totalBytes
	} else if totalChunks > 0 {
		doneBytes = int(float64(totalBytes) * float64(doneChunks) / float64(totalChunks))
	}
	elapsed := time.Since(j.startedAt).Seconds()
	bps := 0.0
	if elapsed > 0.001 {
		bps = float64(doneBytes) / elapsed
	}
	return Progress{
		Direction:   "tx",
		Label:       j.label,
		XferID:      j.xferID,
		DoneGens:    doneGens,
		TotalGens:   len(j.gens),
		DoneChunks:  doneChunks,
		TotalChunks: totalChunks,
		Bytes:       doneBytes,
		TotalBytes:  totalBytes,
		BytesPerSec: bps,
		Complete:    j.completed,
	}
}

func (e *Engine) applySSIDs(ssids []string) error {
	e.mu.Lock()
	same := len(ssids) == len(e.lastSSIDs)
	if same {
		for i := range ssids {
			if ssids[i] != e.lastSSIDs[i] {
				same = false
				break
			}
		}
	}
	if same {
		e.mu.Unlock()
		return nil
	}
	e.lastSSIDs = append([]string(nil), ssids...)
	e.mu.Unlock()

	ctx, cancel := context.WithTimeout(e.ctx, 3*time.Second)
	defer cancel()
	if err := e.board.Write(ctx, board.BytesSlots(ssids)); err != nil {
		e.emitEvent("board write error: %v", err)
		return err
	}
	e.noteOwnBoards(ssids)
	return nil
}

func (e *Engine) scanLoop() {
	defer e.wg.Done()
	t := time.NewTicker(e.opts.ScanInterval)
	defer t.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-t.C:
			_ = e.ScanOnce(e.ctx)
		}
	}
}

// ScanOnce triggers one Wi-Fi scan and processes any valid encrypted wifichat SSIDs.
func (e *Engine) ScanOnce(ctx context.Context) error {
	sctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	frames, err := e.board.Read(sctx)
	cancel()
	if err != nil {
		return err
	}
	now := time.Now()
	for _, f := range frames {
		e.noteBoard(f, false, now)
		e.processBeacon(wifi.Beacon{
			SSID:    f.SSID,
			BSSID:   f.BSSID,
			Signal:  f.Signal,
			Channel: f.Channel,
		})
	}
	e.pruneBoards(now)
	return nil
}

func (e *Engine) processBeacon(b wifi.Beacon) {
	e.mu.Lock()
	_, isOwn := e.ownSSIDs[b.SSID]
	e.mu.Unlock()
	if isOwn {
		return
	}

	raw, err := e.codec.Decode(b.SSID)
	if err != nil {
		return
	}
	ck := e.currentKeys()
	body, err := ck.OpenFrame(raw)
	if err != nil {
		return
	}
	pf, err := protocol.DecodeBody(ck, body)
	if err != nil {
		return
	}

	e.mu.Lock()
	e.rxFramesTotal++
	if id := b.BSSID; id != "" {
		if v, ok := e.seenBoards[id]; ok {
			v.Decoded = true
			e.seenBoards[id] = v
		}
	}
	e.mu.Unlock()

	switch pf.Type {
	case protocol.FrameAck:
		e.handleAck(pf.Ack)
	case protocol.FrameMicro:
		e.handleMicro(pf.Micro, b.Signal)
	case protocol.FrameCtrl:
		e.handleCtrl(pf.Ctrl, b.Signal)
	case protocol.FrameData:
		e.handleData(pf.Data, b.Signal)
	}
}

func (e *Engine) handleAck(ack *protocol.AckFrame) {
	myID := e.id.Public().PeerID
	if ack.PeerID == myID {
		return
	}
	var doneProg *Progress
	e.mu.Lock()
	if e.activeJob != nil && e.activeJob.xferID == ack.XferID {
		wasDone := e.activeJob.completed
		if e.activeJob.applyAck(ack) && !wasDone && e.activeJob.kind == txKindEnvelope && e.activeJob.label != "hello" {
			e.accountFileJobLocked(e.activeJob)
			p := buildTxProgress(e.activeJob)
			e.decorateFileTxProgressLocked(&p, e.activeJob)
			doneProg = &p
		}
	}
	for _, q := range e.txQueue {
		if q.xferID == ack.XferID {
			q.applyAck(ack)
		}
	}
	e.mu.Unlock()
	if doneProg != nil && e.opts.OnProgress != nil {
		e.opts.OnProgress(*doneProg)
	}
}

func (e *Engine) handleMicro(m *protocol.MicroFrame, signal int) {
	myPub := e.id.Public()
	if m.SenderShort == myPub.PeerID.Short2() {
		// Guard against rare 16-bit self-short collision only if text isn't ours?
		// ownSSIDs already filters our own transmissions; still check dedup.
	}
	dedupKey := fmt.Sprintf("micro:%x:%x", m.SenderShort, m.Nonce)

	e.mu.Lock()
	if !e.opts.RXOnly {
		e.ackQueue[m.MicroID] = &pendingAck{
			ack: protocol.AckFrame{
				XferID:   m.MicroID,
				PeerID:   myPub.PeerID,
				Complete: true,
				IsMicro:  true,
			},
			ticksLeft: 2,
		}
	}
	var senderID crypto.PeerID
	nick := fmt.Sprintf("anon-%02x%02x", m.SenderShort[0], m.SenderShort[1])
	if pid, ok := e.shortPeers[m.SenderShort]; ok {
		senderID = pid
		if p := e.peers[pid]; p != nil {
			p.LastSeen = time.Now()
			p.Signal = signal
			nick = p.Nick
		}
	} else {
		senderID[0], senderID[1] = m.SenderShort[0], m.SenderShort[1]
	}
	if m.MsgID != 0 && !senderID.IsZero() && e.shortPeers[m.SenderShort] != (crypto.PeerID{}) {
		scope := broadcastScope(e.currentKeys())
		scope.peer = senderID
		st := e.peerRXLocked(scope)
		st.applyEpoch(m.Epoch)
		if st.noteRecv(m.MsgID, e.sendBufferSize()) {
			e.mu.Unlock()
			return
		}
		if len(st.gaps(e.sendBufferSize(), 1, time.Now())) > 0 {
			st.scheduleFirst(time.Now(), e.repairBase())
		}
		e.markSeenLocked(dedupKey)
		e.mu.Unlock()
	} else {
		if e.isSeenLocked(dedupKey) {
			e.mu.Unlock()
			return
		}
		e.markSeenLocked(dedupKey)
		e.mu.Unlock()
	}

	if e.opts.OnChat != nil {
		e.opts.OnChat(ChatMessage{
			SenderID: senderID,
			Nick:     nick,
			Text:     m.Text,
			Micro:    true,
			Time:     time.Now(),
		})
	}
}

func (e *Engine) handleData(df *protocol.DataFrame, signal int) {
	myID := e.id.Public().PeerID
	var (
		completedBytes []byte
		startedAt      time.Time
		rxProg         *Progress
	)

	e.mu.Lock()
	e.evictStaleRxLocked()
	rx, ok := e.rxTransfers[df.XferID]
	if !ok {
		if len(e.rxTransfers) >= maxActiveRxTransfers {
			e.evictOldestRxLocked()
		}
		rx = newRxTransfer(df.XferID, e.chunkSize())
		e.rxTransfers[df.XferID] = rx
	}
	wasComplete := rx.completed
	useful, allDone, err := rx.addFrame(df)
	if err != nil {
		e.mu.Unlock()
		return
	}

	// Only ACK a new useful symbol or the first time a transfer completes.
	// Re-queueing ACKs on every subsequent scan of a completed Hello would
	// fill a 1-slot carrier (Wi-Fi Aware / mock radio) and starve our own
	// presence beacon, so the other side never discovers us.
	if !e.opts.RXOnly && (useful || (allDone && !wasComplete)) {
		ack := rx.buildAck(myID)
		ticks := 1
		if allDone {
			ticks = 3
		}
		e.ackQueue[df.XferID] = &pendingAck{ack: ack, ticksLeft: ticks}
	}

	// Report mid-transfer progress on every useful symbol, including
	// single-generation (one file block) transfers, so the UI does not sit
	// at 0% until the block or file finishes.
	if useful && !allDone {
		dc, tc, rep := rx.stats()
		doneBytes := dc * rx.chunkSize
		totalBytes := tc * rx.chunkSize
		if rx.totalGens > 0 && len(rx.gens) > 0 && tc > 0 {
			avgK := tc / len(rx.gens)
			if avgK < 1 {
				avgK = 1
			}
			totalBytes = avgK * rx.chunkSize * rx.totalGens
		}
		elapsed := time.Since(rx.startedAt).Seconds()
		bps := 0.0
		if elapsed > 0.001 {
			bps = float64(doneBytes) / elapsed
		}
		doneGens := 0
		for _, d := range rx.gens {
			if d != nil && d.Complete() {
				doneGens++
			}
		}
		p := Progress{
			Direction:   "rx",
			Label:       fmt.Sprintf("xfer:%04x", df.XferID),
			XferID:      df.XferID,
			DoneGens:    doneGens,
			TotalGens:   rx.totalGens,
			DoneChunks:  dc,
			TotalChunks: tc,
			RepairsUsed: rep,
			Bytes:       doneBytes,
			TotalBytes:  totalBytes,
			BytesPerSec: bps,
		}
		rxProg = &p
	}

	if allDone && !wasComplete {
		completedBytes = rx.completedBytes
		startedAt = rx.startedAt
	}
	e.mu.Unlock()

	if rxProg != nil && e.opts.OnProgress != nil {
		e.opts.OnProgress(*rxProg)
	}
	if completedBytes != nil {
		e.deliverCompletedEnvelope(df.XferID, completedBytes, startedAt, signal)
	}
}

func (e *Engine) deliverCompletedEnvelope(xferID uint16, raw []byte, startedAt time.Time, signal int) {
	ck := e.currentKeys()
	dec, err := protocol.OpenEnvelope(xferID, e.id, ck, raw)
	if err != nil {
		if errors.Is(err, protocol.ErrNotForUs) {
			// Direct E2EE transfer between two other peers; cancel our ACK so only
			// the true recipient ACKs it!
			e.mu.Lock()
			delete(e.ackQueue, xferID)
			e.mu.Unlock()
		}
		return
	}
	if dec.SenderID == e.id.Public().PeerID {
		return
	}

	dedupKey := fmt.Sprintf("env:%x:%04x:%x", dec.SenderID, xferID, dec.Salt)
	e.mu.Lock()
	if e.isSeenLocked(dedupKey) {
		e.mu.Unlock()
		return
	}
	e.markSeenLocked(dedupKey)
	if dec.Kind != protocol.KindHello && dec.Kind != protocol.KindGapReq && dec.Kind != protocol.KindSeqAdv && dec.MsgID != 0 {
		scope := broadcastScope(e.currentKeys())
		if dec.Direct {
			scope = dmScope(e.currentKeys(), dec.SenderID)
		} else {
			scope.peer = dec.SenderID
		}
		st := e.peerRXLocked(scope)
		st.applyEpoch(dec.Epoch)
		if st.noteRecv(dec.MsgID, e.sendBufferSize()) {
			e.mu.Unlock()
			return
		}
		if len(st.gaps(e.sendBufferSize(), 1, time.Now())) > 0 {
			st.scheduleFirst(time.Now(), e.repairBase())
		}
	}
	wasKnown := e.peers[dec.SenderID] != nil && e.peers[dec.SenderID].HasPubKey
	peerSnap := e.recordPeerLocked(dec, signal)
	shouldReplyHello := !wasKnown && !e.opts.RXOnly && !e.opts.Stealth && time.Since(e.lastHelloResp) > 250*time.Millisecond
	if shouldReplyHello {
		e.lastHelloResp = time.Now()
	}
	helloLatest, helloOldest, helloEpoch := uint16(0), uint16(0), uint16(0)
	if dec.Kind == protocol.KindHello && dec.Hello != nil {
		helloLatest, helloOldest, helloEpoch = dec.Hello.LatestSeq, dec.Hello.OldestSeq, dec.Hello.Epoch
	}
	seqLatest, seqOldest, seqEpoch := uint16(0), uint16(0), uint16(0)
	if dec.Kind == protocol.KindSeqAdv && dec.SeqAdv != nil && dec.Direct {
		seqLatest, seqOldest, seqEpoch = dec.SeqAdv.LatestSeq, dec.SeqAdv.OldestSeq, dec.SeqAdv.Epoch
	}
	e.mu.Unlock()

	var helloReceipts []protocol.SeqReceipt
	if dec.Kind == protocol.KindHello && dec.Hello != nil {
		helloReceipts = dec.Hello.Receipts
	}
	if dec.Kind == protocol.KindHello {
		e.observeHelloSeq(dec.SenderID, helloLatest, helloOldest, helloEpoch)
		e.applyHelloReceipts(dec.SenderID, helloReceipts)
	}
	if dec.Kind == protocol.KindSeqAdv && dec.Direct {
		e.observeDMSeq(dec.SenderID, seqLatest, seqOldest, seqEpoch)
	}

	if shouldReplyHello {
		_ = e.QueueHello()
	}

	switch dec.Kind {
	case protocol.KindGapReq:
		e.handleGapReq(dec)
	case protocol.KindHello:
		if peerSnap != nil && e.opts.OnPeer != nil {
			e.opts.OnPeer(*peerSnap)
		}
	case protocol.KindText:
		if e.opts.OnChat != nil {
			e.opts.OnChat(ChatMessage{
				SenderID: dec.SenderID,
				Nick:     dec.Text.Nick,
				Text:     dec.Text.Text,
				Direct:   dec.Direct,
				Time:     time.Unix(dec.Text.Timestamp, 0),
			})
		}
	case protocol.KindFile, protocol.KindFileBlock:
		e.mu.Lock()
		as, data := e.assembleFileLocked(dec)
		var mid *Progress
		if data == nil && as != nil && !as.delivered {
			mid = fileAssemblyProgress(as, false, xferID)
		}
		e.mu.Unlock()
		if mid != nil && e.opts.OnProgress != nil {
			e.opts.OnProgress(*mid)
		}
		if data != nil {
			e.deliverAssembledFile(as, data, xferID, startedAt)
		}
	}
}

func (e *Engine) recordPeerLocked(dec *protocol.DecodedEnvelope, signal int) *PeerInfo {
	p := e.peers[dec.SenderID]
	isNew := false
	if p == nil {
		p = &PeerInfo{PeerID: dec.SenderID, Slots: 1}
		e.peers[dec.SenderID] = p
		isNew = true
	}
	p.LastSeen = time.Now()
	p.Signal = signal
	e.shortPeers[dec.SenderID.Short2()] = dec.SenderID

	switch dec.Kind {
	case protocol.KindHello:
		p.Nick = dec.Hello.Nick
		p.Slots = dec.Hello.Slots
		p.X25519Pub = dec.Hello.X25519Pub
		p.HasPubKey = true
		p.SAS = crypto.SAS(e.id.Public().X25519Pub, dec.Hello.X25519Pub)
	case protocol.KindText:
		if dec.Text.Nick != "" {
			p.Nick = dec.Text.Nick
		}
	case protocol.KindFile, protocol.KindFileBlock:
		if dec.File != nil && dec.File.Nick != "" {
			p.Nick = dec.File.Nick
		}
	}
	if dec.Direct && dec.SenderPub != ([32]byte{}) {
		p.X25519Pub = dec.SenderPub
		p.HasPubKey = true
		p.SAS = crypto.SAS(e.id.Public().X25519Pub, dec.SenderPub)
	}
	if p.Nick == "" {
		p.Nick = "anon-" + dec.SenderID.Short()
	}
	if isNew || dec.Kind == protocol.KindHello {
		cp := *p
		return &cp
	}
	return nil
}

func (e *Engine) helloStaleLocked() bool {
	if e.opts.HelloInterval <= 0 {
		return false
	}
	return e.lastHelloOnAir.IsZero() || time.Since(e.lastHelloOnAir) >= e.opts.HelloInterval
}

func indexQueuedHello(q []*txJob) int {
	for i, j := range q {
		if j != nil && j.label == "hello" {
			return i
		}
	}
	return -1
}

func queueHasNonHello(q []*txJob) bool {
	for _, j := range q {
		if j != nil && j.label != "hello" {
			return true
		}
	}
	return false
}

// helloPayloadAired reports that every generation has put at least its
// systematic chunks on the air, so a receiver can reconstruct the Hello.
func helloPayloadAired(j *txJob) bool {
	if j == nil || j.label != "hello" {
		return false
	}
	if j.kind == txKindCtrl || j.kind == txKindMicro {
		return j.ticksActive > 0
	}
	if len(j.gens) == 0 {
		return j.ticksActive > 0
	}
	for _, g := range j.gens {
		if g == nil {
			continue
		}
		need := 1
		if g.enc != nil {
			need = g.enc.K()
		}
		if g.emitted < need {
			return false
		}
	}
	return true
}

func (e *Engine) peerWatchLoop() {
	defer e.wg.Done()
	iv := e.opts.PeerTTL / 3
	if iv <= 0 || (e.opts.HelloInterval > 0 && iv > e.opts.HelloInterval) {
		iv = e.opts.HelloInterval
	}
	if iv < 50*time.Millisecond {
		iv = 50 * time.Millisecond
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-t.C:
			e.notifyPeerLost(e.pruneExpiredPeers())
		}
	}
}

func (e *Engine) pruneExpiredPeers() []PeerInfo {
	if e.opts.PeerTTL <= 0 {
		return nil
	}
	cutoff := time.Now().Add(-e.opts.PeerTTL)
	e.mu.Lock()
	defer e.mu.Unlock()
	var lost []PeerInfo
	for id, p := range e.peers {
		if p == nil || !p.LastSeen.Before(cutoff) {
			continue
		}
		lost = append(lost, *p)
		delete(e.peers, id)
		if cur, ok := e.shortPeers[id.Short2()]; ok && cur == id {
			delete(e.shortPeers, id.Short2())
		}
	}
	return lost
}

func (e *Engine) notifyPeerLost(lost []PeerInfo) {
	for _, p := range lost {
		if e.opts.OnPeerLost != nil {
			e.opts.OnPeerLost(p)
		}
	}
}

func (e *Engine) saveIncomingFile(cleanName string, data []byte) (string, error) {
	if err := os.MkdirAll(e.opts.DownloadDir, 0o700); err != nil {
		return "", err
	}
	base := protocol.SanitizeFileName(cleanName)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	for i := 0; i < 10000; i++ {
		cand := base
		if i > 0 {
			cand = fmt.Sprintf("%s_%d%s", stem, i, ext)
		}
		full := filepath.Join(e.opts.DownloadDir, cand)
		f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			if os.IsExist(err) {
				continue
			}
			return "", err
		}
		_, werr := f.Write(data)
		cerr := f.Close()
		if werr != nil {
			return "", werr
		}
		if cerr != nil {
			return "", cerr
		}
		return full, nil
	}
	return "", errors.New("too many colliding filenames in download directory")
}

func (e *Engine) isSeenLocked(key string) bool {
	_, ok := e.seenSet[key]
	return ok
}

func (e *Engine) markSeenLocked(key string) {
	if _, ok := e.seenSet[key]; ok {
		return
	}
	if len(e.seenOrder) >= dedupCacheLimit {
		evict := e.seenOrder[0]
		e.seenOrder = e.seenOrder[1:]
		delete(e.seenSet, evict)
	}
	e.seenSet[key] = struct{}{}
	e.seenOrder = append(e.seenOrder, key)
}

func (e *Engine) evictStaleRxLocked() {
	now := time.Now()
	for id, rx := range e.rxTransfers {
		if now.Sub(rx.updatedAt) > rxStaleTTL {
			delete(e.rxTransfers, id)
		}
	}
	e.evictStaleFilesLocked()
}

func (e *Engine) evictOldestRxLocked() {
	var oldestID uint16
	var oldestTime time.Time
	first := true
	for id, rx := range e.rxTransfers {
		if first || rx.updatedAt.Before(oldestTime) {
			oldestID = id
			oldestTime = rx.updatedAt
			first = false
		}
	}
	if !first {
		delete(e.rxTransfers, oldestID)
	}
}

func (e *Engine) emitEvent(format string, args ...any) {
	if e.opts.OnEvent != nil {
		e.opts.OnEvent(fmt.Sprintf(format, args...))
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
