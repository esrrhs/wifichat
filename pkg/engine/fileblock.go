package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"wifichat/pkg/crypto"
	"wifichat/pkg/protocol"
)

type fileKey struct {
	sender crypto.PeerID
	direct bool
	sha    [32]byte
	size   uint32
}

type fileAssembly struct {
	key        fileKey
	fileName   string
	nick       string
	blockSize  uint32
	blockCount uint16
	blocks     map[uint16][]byte
	have       int
	startedAt  time.Time
	updatedAt  time.Time
	delivered  bool
}

func (e *Engine) fileBlockSize() int {
	if e.opts.FileBlockSize > 0 {
		return e.opts.FileBlockSize
	}
	return protocol.FileBlockSize
}

func (e *Engine) assembleFileLocked(dec *protocol.DecodedEnvelope) (done *fileAssembly, data []byte) {
	if dec == nil || dec.File == nil {
		return nil, nil
	}
	f := dec.File
	key := fileKey{sender: dec.SenderID, direct: dec.Direct, sha: f.SHA256, size: f.FileSize}
	as := e.fileParts[key]
	if as == nil {
		as = &fileAssembly{
			key:        key,
			fileName:   f.FileName,
			nick:       f.Nick,
			blockSize:  f.BlockSize,
			blockCount: f.BlockCount,
			blocks:     make(map[uint16][]byte),
			startedAt:  time.Now(),
		}
		e.fileParts[key] = as
	}
	as.updatedAt = time.Now()
	if as.delivered {
		return as, nil
	}
	if _, ok := as.blocks[f.BlockIndex]; !ok {
		as.blocks[f.BlockIndex] = append([]byte(nil), f.Data...)
		as.have++
	}
	if as.have < int(as.blockCount) {
		return as, nil
	}
	out := make([]byte, 0, int(as.key.size))
	for i := uint16(0); i < as.blockCount; i++ {
		blk, ok := as.blocks[i]
		if !ok {
			return as, nil
		}
		out = append(out, blk...)
	}
	if sha256.Sum256(out) != as.key.sha {
		e.emitEvent("file %q failed SHA-256 after block assembly", as.fileName)
		delete(e.fileParts, key)
		return nil, nil
	}
	as.delivered = true
	as.blocks = nil
	return as, out
}

func (e *Engine) evictStaleFilesLocked() {
	now := time.Now()
	for k, as := range e.fileParts {
		if as == nil || now.Sub(as.updatedAt) > rxStaleTTL || as.delivered {
			delete(e.fileParts, k)
		}
	}
}

func (e *Engine) deliverAssembledFile(as *fileAssembly, data []byte, xferID uint16, startedAt time.Time) {
	if as == nil || data == nil {
		return
	}
	saved, err := e.saveIncomingFile(as.fileName, data)
	if err != nil {
		e.emitEvent("failed saving incoming file %q: %v", as.fileName, err)
		return
	}
	elapsed := time.Since(startedAt)
	if startedAt.IsZero() {
		elapsed = time.Since(as.startedAt)
	}
	if e.opts.OnProgress != nil {
		secs := elapsed.Seconds()
		bps := 0.0
		if secs > 0.0001 {
			bps = float64(len(data)) / secs
		}
		e.opts.OnProgress(Progress{
			Direction:   "rx",
			Label:       "file:" + as.fileName,
			XferID:      xferID,
			DoneGens:    int(as.blockCount),
			TotalGens:   int(as.blockCount),
			Bytes:       len(data),
			TotalBytes:  len(data),
			BytesPerSec: bps,
			Complete:    true,
		})
	}
	if e.opts.OnFile != nil {
		e.opts.OnFile(ReceivedFile{
			SenderID:  as.key.sender,
			Nick:      as.nick,
			FileName:  as.fileName,
			SavedPath: saved,
			Size:      len(data),
			SHA256Hex: hex.EncodeToString(as.key.sha[:]),
			Direct:    as.key.direct,
			Elapsed:   elapsed,
		})
	}
}

type fileTxTrack struct {
	total     int
	confirmed int
	startedAt time.Time
}

func (e *Engine) accountFileJobLocked(j *txJob) {
	if j == nil || !j.completed || j.fileAccounted || j.filePlain <= 0 {
		return
	}
	j.fileAccounted = true
	if tr := e.fileTx[j.label]; tr != nil {
		tr.confirmed += j.filePlain
	}
}

// decorateFileTxProgressLocked rewrites a single-block job's progress so the
// UI sees whole-file bytes, rate, and completion across all 32KiB blocks.
func (e *Engine) decorateFileTxProgressLocked(p *Progress, j *txJob) {
	if p == nil || j == nil || j.fileTotal <= 0 {
		return
	}
	confirmed := 0
	started := j.startedAt
	if tr := e.fileTx[j.label]; tr != nil {
		confirmed = tr.confirmed
		if !tr.startedAt.IsZero() {
			started = tr.startedAt
		}
	}
	current := 0
	if !j.fileAccounted {
		if j.completed {
			current = j.filePlain
		} else if p.TotalChunks > 0 {
			current = int(float64(j.filePlain) * float64(p.DoneChunks) / float64(p.TotalChunks))
			if current > j.filePlain {
				current = j.filePlain
			}
		}
	}
	done := confirmed + current
	if done > j.fileTotal {
		done = j.fileTotal
	}
	p.Bytes = done
	p.TotalBytes = j.fileTotal
	elapsed := time.Since(started).Seconds()
	if elapsed > 0.001 {
		p.BytesPerSec = float64(done) / elapsed
	}
	// Payload has been fully accounted even if this job is still airing extra fountain ticks.
	p.Complete = done >= j.fileTotal
}

func fileAssemblyProgress(as *fileAssembly, complete bool, xferID uint16) *Progress {
	if as == nil {
		return nil
	}
	done := 0
	for _, b := range as.blocks {
		done += len(b)
	}
	total := int(as.key.size)
	if complete {
		done = total
	}
	elapsed := time.Since(as.startedAt).Seconds()
	bps := 0.0
	if elapsed > 0.001 {
		bps = float64(done) / elapsed
	}
	return &Progress{
		Direction:   "rx",
		Label:       "file:" + as.fileName,
		XferID:      xferID,
		DoneGens:    as.have,
		TotalGens:   int(as.blockCount),
		Bytes:       done,
		TotalBytes:  total,
		BytesPerSec: bps,
		Complete:    complete,
	}
}
