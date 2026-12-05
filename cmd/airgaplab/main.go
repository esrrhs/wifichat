//go:build js && wasm

// Command airgaplab compiles the real WiFiChat engine primitives to WebAssembly
// so the Airgap Lab visualizer can drive the exact same code that runs on the
// phone / CLI: FEC (GF(256) Cauchy MDS), SSID ASCII91 codec, DataFrame layout,
// frame MAC-then-mask sealing, ACK frames and authenticated file envelopes.
//
// Nothing here is a new protocol. Every exported JS function below is a thin
// syscall/js shim over wifichat/pkg/{fec,ssid,protocol,crypto}.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"runtime"
	"syscall/js"

	"wifichat/pkg/crypto"
	"wifichat/pkg/fec"
	"wifichat/pkg/protocol"
	"wifichat/pkg/ssid"
)

// kernel holds the single simulated session. The visualizer drives it step by
// step from JS; the air medium (loss, scan interval, slots) lives in app.js and
// mirrors pkg/wifi/sim.go.
type kernel struct {
	id       *crypto.Identity
	ck       *crypto.ChannelKeys
	codec    *ssid.Codec
	bodySize int // 22 = 26 raw bytes - 4-byte frame tag
	chunk    int // 16 = 22 - 6-byte DataFrame header
	encoders map[string]*fec.Encoder
	decoders map[int]*fec.Decoder
	nextDec  int
}

var K *kernel

func jsBytes(b []byte) js.Value {
	a := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(a, b)
	return a
}

func goBytes(v js.Value) []byte {
	b := make([]byte, v.Get("length").Int())
	js.CopyBytesToGo(b, v)
	return b
}

func ret(m map[string]any) js.Value { return js.ValueOf(m) }

func fail(prefix string, err error) js.Value {
	if err != nil {
		return ret(map[string]any{"ok": false, "error": prefix + ": " + err.Error()})
	}
	return ret(map[string]any{"ok": false, "error": prefix})
}

func cachedEncoder(data []byte, chunkSize int) (*fec.Encoder, error) {
	sum := sha256.Sum256(append([]byte{byte(chunkSize >> 8), byte(chunkSize)}, data...))
	key := hex.EncodeToString(sum[:])
	if e := K.encoders[key]; e != nil {
		return e, nil
	}
	e, err := fec.NewEncoder(data, chunkSize)
	if err != nil {
		return nil, err
	}
	K.encoders[key] = e
	return e, nil
}

// init(passphrase) creates the identity, room keys and the 32-char ASCII91 codec.
func apiInit(this js.Value, args []js.Value) any {
	pass := "airgap-lab-demo-key"
	if len(args) > 0 && args[0].Type() == js.TypeString && args[0].String() != "" {
		pass = args[0].String()
	}
	id, err := crypto.NewIdentity("AirgapLab")
	if err != nil {
		return fail("NewIdentity", err)
	}
	ck := crypto.DeriveChannelKeys(pass)
	codec, err := ssid.NewCodecSized(ssid.ModeASCII91, "", ssid.MaxSSIDBytes)
	if err != nil {
		return fail("NewCodecSized", err)
	}
	bodySize := codec.RawBytes() - crypto.FrameTagSize
	K = &kernel{
		id:       id,
		ck:       ck,
		codec:    codec,
		bodySize: bodySize,
		chunk:    protocol.ChunkDataSize(bodySize),
		encoders: make(map[string]*fec.Encoder),
		decoders: make(map[int]*fec.Decoder),
	}
	scope := ck.ScopeID()
	return ret(map[string]any{
		"ok":        true,
		"rawBytes":  codec.RawBytes(),
		"frameTag":  crypto.FrameTagSize,
		"bodySize":  bodySize,
		"dataHeader": protocol.DataHeaderSize,
		"chunkSize": K.chunk,
		"maxK":      fec.MaxK,
		"frameLen":  codec.SSIDLength(),
		"genCap":    fec.MaxK * K.chunk,
		"keyTag":    hex.EncodeToString(scope[:3]),
		"encrypted": true,
		"goVersion": runtime.Version(),
	})
}

// sealFile(name, bytes) -> real authenticated file envelope (ChaCha20-Poly1305 + SHA-256).
func apiSealFile(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	name := args[0].String()
	data := goBytes(args[1])
	xid := uint16(0xA1B2)
	env, err := protocol.SealFile(protocol.SealOptions{
		XferID:  xid,
		Sender:  K.id,
		Channel: K.ck,
		MsgID:   1,
	}, name, data)
	if err != nil {
		return fail("SealFile", err)
	}
	sum := sha256.Sum256(data)
	return ret(map[string]any{
		"ok":      true,
		"env":     jsBytes(env),
		"xferId":  int(xid),
		"size":    len(data),
		"envSize": len(env),
		"sha256":  hex.EncodeToString(sum[:]),
	})
}

// openFile(env, xferId) -> decrypt + verify, returns the original file bytes.
func apiOpenFile(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	dec, err := protocol.OpenEnvelope(uint16(args[1].Int()), K.id, K.ck, goBytes(args[0]))
	if err != nil {
		return fail("OpenEnvelope", err)
	}
	if dec.File == nil {
		return fail("envelope is not a file", nil)
	}
	sum := sha256.Sum256(dec.File.Data)
	if sum != dec.File.SHA256 {
		return fail("SHA-256 integrity mismatch", nil)
	}
	return ret(map[string]any{
		"ok":     true,
		"name":   dec.File.FileName,
		"nick":   dec.File.Nick,
		"size":   len(dec.File.Data),
		"sha256": hex.EncodeToString(sum[:]),
		"data":   jsBytes(dec.File.Data),
	})
}

// fecEncode(genBytes, chunkSize, seq) -> one systematic or Cauchy parity chunk.
func apiFecEncode(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	enc, err := cachedEncoder(goBytes(args[0]), args[1].Int())
	if err != nil {
		return fail("NewEncoder", err)
	}
	return ret(map[string]any{"ok": true, "k": enc.K(), "chunk": jsBytes(enc.Encode(uint8(args[2].Int())))})
}

// cauchyRow(k, seq) exposes the exact coefficient row for the matrix animation.
func apiCauchyRow(this js.Value, args []js.Value) any {
	k, seq := args[0].Int(), args[1].Int()
	row := make([]byte, k)
	if seq < k {
		row[seq] = 1
	} else {
		x := byte(seq - k)
		baseY := 256 - k
		for j := 0; j < k; j++ {
			y := byte(baseY + j)
			// 1 / (x ^ y) in GF(256) with poly 0x11d.
			row[j] = gfInv(x ^ y)
		}
	}
	return ret(map[string]any{"ok": true, "row": jsBytes(row), "systematic": seq < k})
}

func apiDecoderNew(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	d, err := fec.NewDecoder(args[0].Int(), args[1].Int())
	if err != nil {
		return fail("NewDecoder", err)
	}
	K.nextDec++
	id := K.nextDec
	K.decoders[id] = d
	return ret(map[string]any{"ok": true, "id": id, "k": d.K()})
}

func apiDecoderAdd(this js.Value, args []js.Value) any {
	d := K.decoders[args[0].Int()]
	if d == nil {
		return fail("unknown decoder", nil)
	}
	complete, useful, err := d.Add(uint8(args[1].Int()), goBytes(args[2]))
	if err != nil {
		return fail("Decoder.Add", err)
	}
	return ret(map[string]any{
		"ok": true, "complete": complete, "useful": useful,
		"rank": d.Rank(), "needed": d.Needed(), "repairs": d.RepairsUsed(),
	})
}

func apiDecoderBytes(this js.Value, args []js.Value) any {
	d := K.decoders[args[0].Int()]
	if d == nil {
		return fail("unknown decoder", nil)
	}
	b, err := d.Bytes()
	if err != nil {
		return fail("Decoder.Bytes", err)
	}
	return ret(map[string]any{"ok": true, "bytes": jsBytes(b)})
}

func apiDecoderDispose(this js.Value, args []js.Value) any {
	delete(K.decoders, args[0].Int())
	return ret(map[string]any{"ok": true})
}

// encodeData(xferId, gen, finalGen, k, seq, chunk) -> 22-byte DataFrame body.
func apiEncodeData(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	b, err := protocol.EncodeDataBody(protocol.DataFrame{
		XferID:   uint16(args[0].Int()),
		Gen:      uint16(args[1].Int()),
		FinalGen: args[2].Bool(),
		K:        uint8(args[3].Int()),
		Seq:      uint8(args[4].Int()),
		Chunk:    goBytes(args[5]),
	}, K.bodySize)
	if err != nil {
		return fail("EncodeDataBody", err)
	}
	return ret(map[string]any{"ok": true, "body": jsBytes(b)})
}

// decodeData(body) -> parsed DataFrame fields (real DecodeBody).
func apiDecodeData(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	p, err := protocol.DecodeBody(K.ck, goBytes(args[0]))
	if err != nil {
		return fail("DecodeBody", err)
	}
	if p.Data == nil {
		return fail("not a data frame", nil)
	}
	return ret(map[string]any{
		"ok": true, "xferId": int(p.Data.XferID), "gen": int(p.Data.Gen),
		"finalGen": p.Data.FinalGen, "k": int(p.Data.K), "seq": int(p.Data.Seq),
		"chunk": jsBytes(p.Data.Chunk),
	})
}

// sealFrame(body) / openFrame(raw): real 4-byte BLAKE2s MAC-then-mask sealing.
func apiSealFrame(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	b, err := K.ck.SealFrame(goBytes(args[0]))
	if err != nil {
		return fail("SealFrame", err)
	}
	return ret(map[string]any{"ok": true, "raw": jsBytes(b)})
}

func apiOpenFrame(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	b, err := K.ck.OpenFrame(goBytes(args[0]))
	if err != nil {
		return fail("OpenFrame", err)
	}
	return ret(map[string]any{"ok": true, "body": jsBytes(b)})
}

// encodeSSID(raw26) / decodeSSID(ssid32): real fixed-width base91 codec.
func apiEncodeSSID(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	s, err := K.codec.Encode(goBytes(args[0]))
	if err != nil {
		return fail("codec.Encode", err)
	}
	return ret(map[string]any{"ok": true, "ssid": s})
}

func apiDecodeSSID(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	b, err := K.codec.Decode(args[0].String())
	if err != nil {
		return fail("codec.Decode", err)
	}
	return ret(map[string]any{"ok": true, "raw": jsBytes(b)})
}

// encodeAck / decodeAck: real selective-ACK frame (ARQ feedback).
func apiEncodeAck(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	b, err := protocol.EncodeAckBody(protocol.AckFrame{
		XferID:    uint16(args[0].Int()),
		BaseGen:   uint16(args[1].Int()),
		GenBitmap: uint32(args[2].Int()),
		BaseNeed:  uint8(args[3].Int()),
		Complete:  args[4].Bool(),
	}, K.bodySize)
	if err != nil {
		return fail("EncodeAckBody", err)
	}
	return ret(map[string]any{"ok": true, "body": jsBytes(b)})
}

func apiDecodeAck(this js.Value, args []js.Value) any {
	if K == nil {
		return fail("not initialized", nil)
	}
	p, err := protocol.DecodeBody(K.ck, goBytes(args[0]))
	if err != nil {
		return fail("DecodeBody", err)
	}
	if p.Ack == nil {
		return fail("not an ACK frame", nil)
	}
	return ret(map[string]any{
		"ok": true, "xferId": int(p.Ack.XferID), "baseGen": int(p.Ack.BaseGen),
		"bitmap": int(p.Ack.GenBitmap), "baseNeed": int(p.Ack.BaseNeed),
		"complete": p.Ack.Complete,
	})
}

func apiSHA256(this js.Value, args []js.Value) any {
	s := sha256.Sum256(goBytes(args[0]))
	return ret(map[string]any{"ok": true, "hex": hex.EncodeToString(s[:])})
}

// --- tiny GF(256) inverse, identical table construction to pkg/fec/gf256.go ---
var (
	gfExp [512]byte
	gfLog [256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfExp[i+255] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
}

func gfInv(a byte) byte { return gfExp[255-int(gfLog[a])] }

func main() {
	api := map[string]any{
		"init":            js.FuncOf(apiInit),
		"sealFile":        js.FuncOf(apiSealFile),
		"openFile":        js.FuncOf(apiOpenFile),
		"fecEncode":       js.FuncOf(apiFecEncode),
		"cauchyRow":       js.FuncOf(apiCauchyRow),
		"decoderNew":      js.FuncOf(apiDecoderNew),
		"decoderAdd":      js.FuncOf(apiDecoderAdd),
		"decoderBytes":    js.FuncOf(apiDecoderBytes),
		"decoderDispose":  js.FuncOf(apiDecoderDispose),
		"encodeData":      js.FuncOf(apiEncodeData),
		"decodeData":      js.FuncOf(apiDecodeData),
		"sealFrame":       js.FuncOf(apiSealFrame),
		"openFrame":       js.FuncOf(apiOpenFrame),
		"encodeSSID":      js.FuncOf(apiEncodeSSID),
		"decodeSSID":      js.FuncOf(apiDecodeSSID),
		"encodeAck":       js.FuncOf(apiEncodeAck),
		"decodeAck":       js.FuncOf(apiDecodeAck),
		"sha256":          js.FuncOf(apiSHA256),
		"sourcePackages":  js.ValueOf([]any{"pkg/fec", "pkg/ssid", "pkg/protocol", "pkg/crypto", "pkg/wifi/sim.go (JS mirror)"}),
	}
	js.Global().Set("WCLab", js.ValueOf(api))
	if cb := js.Global().Get("WCLabReady"); cb.Type() == js.TypeFunction {
		cb.Invoke()
	}
	<-make(chan struct{})
}
