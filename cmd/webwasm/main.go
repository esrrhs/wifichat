//go:build js && wasm

// Command webwasm is the browser chat engine. It is the same Go engine and
// crypto the Android app and CLI use, bound to JavaScript and carried over
// a boardsrv WebSocket.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"syscall/js"
	"time"

	"wifichat/pkg/boardsrv"
	"wifichat/pkg/engine"
	"wifichat/pkg/ssid"
)

func main() {
	api := js.ValueOf(map[string]any{})
	var mu sync.Mutex
	var sess *session

	api.Set("connect", js.FuncOf(func(this js.Value, args []js.Value) any {
		opts := args[0]
		prom, resolve, reject := newPromise()
		go func() {
			mu.Lock()
			if sess != nil {
				sess.close()
			}
			s, err := startSession(opts)
			if err != nil {
				mu.Unlock()
				reject(err.Error())
				return
			}
			sess = s
			mu.Unlock()
			resolve(js.Null())
		}()
		return prom
	}))
	api.Set("send", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		s := sess
		mu.Unlock()
		if s == nil {
			return nil
		}
		text := args[0].String()
		go func() { _ = s.eng.SendText(context.Background(), text) }()
		return nil
	}))
	api.Set("sendFile", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		s := sess
		mu.Unlock()
		prom, resolve, reject := newPromise()
		if s == nil {
			reject("not connected")
			return prom
		}
		if len(args) < 2 {
			reject("sendFile(name, uint8Array) required")
			return prom
		}
		name := args[0].String()
		u8 := args[1]
		n := u8.Get("byteLength").Int()
		if n <= 0 {
			n = u8.Get("length").Int()
		}
		data := make([]byte, n)
		js.CopyBytesToGo(data, u8)
		go func() {
			if err := s.eng.SendFileBytes(context.Background(), "", name, data); err != nil {
				reject(err.Error())
				return
			}
			resolve(js.Null())
		}()
		return prom
	}))
	api.Set("setKey", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		s := sess
		mu.Unlock()
		if s == nil {
			return nil
		}
		s.eng.SetPassphrase(args[0].String())
		return nil
	}))
	api.Set("disconnect", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		s := sess
		sess = nil
		mu.Unlock()
		if s != nil {
			s.close()
		}
		return nil
	}))
	api.Set("frameLen", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		s := sess
		mu.Unlock()
		if s == nil || s.cli == nil {
			return 0
		}
		return s.cli.FrameLen()
	}))
	api.Set("hello", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		s := sess
		mu.Unlock()
		if s == nil || s.cli == nil {
			return js.Null()
		}
		h := s.cli.Hello()
		return js.ValueOf(map[string]any{
			"frame_len":   h.FrameLen,
			"max_members": h.MaxMembers,
			"members":     h.Members,
			"you":         h.You,
			"room":        h.Room,
		})
	}))
	api.Set("boards", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		s := sess
		mu.Unlock()
		if s == nil {
			return js.ValueOf([]any{})
		}
		return js.Global().Get("JSON").Call("parse", boardsJSON(s.eng.ListBoards()))
	}))
	api.Set("onChat", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		if sess != nil {
			sess.onChat = args[0]
		}
		mu.Unlock()
		return nil
	}))
	api.Set("onEvent", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		if sess != nil {
			sess.onEvent = args[0]
		}
		mu.Unlock()
		return nil
	}))
	api.Set("onFile", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		if sess != nil {
			sess.onFile = args[0]
		}
		mu.Unlock()
		return nil
	}))
	api.Set("onBoards", js.FuncOf(func(this js.Value, args []js.Value) any {
		mu.Lock()
		if sess != nil {
			sess.onBoards = args[0]
			if sess.eng != nil {
				cb := args[0]
				go func() { callBoards(cb, sess.eng.ListBoards()) }()
			}
		}
		mu.Unlock()
		return nil
	}))

	js.Global().Set("wifichat", api)
	select {}
}

type session struct {
	cli      *boardsrv.Client
	eng      *engine.Engine
	onChat   js.Value
	onEvent  js.Value
	onFile   js.Value
	onBoards js.Value
	cancel   context.CancelFunc
}

func startSession(opts js.Value) (*session, error) {
	url := opts.Get("url").String()
	room := opts.Get("room").String()
	nick := jsString(opts.Get("nick"))
	key := jsString(opts.Get("key"))
	id := jsString(opts.Get("id"))
	token := jsString(opts.Get("token"))
	if url == "" || room == "" {
		return nil, errors.New("url and room are required")
	}
	s := &session{}
	cli, err := boardsrv.DialOpts(context.Background(), boardsrv.DialOptions{
		Addr:       url,
		Room:       room,
		ID:         id,
		Role:       boardsrv.RoleWriter,
		Token:      token,
		Dial:       dialWS,
		MinBackoff: 500 * time.Millisecond,
		MaxBackoff: 15 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	s.cli = cli
	eng, err := engine.New(engine.Options{
		Board:             cli,
		Nick:              nick,
		Passphrase:        key,
		RequirePassphrase: true,
		Encoding:          ssid.ModeASCII91,
		FrameLen:          cli.FrameLen(),
		NoDecoy:           true,
		DownloadDir:       "/tmp/wifichat-web",
		HelloInterval:     8 * time.Second,
		OnChat: func(m engine.ChatMessage) {
			if s.onChat.Truthy() {
				s.onChat.Invoke(js.ValueOf(map[string]any{
					"nick":   m.Nick,
					"peerId": m.SenderID.Hex(),
					"text":   m.Text,
					"direct": m.Direct,
					"mine":   false,
				}))
			}
		},
		OnFile: func(rf engine.ReceivedFile) {
			if !s.onFile.Truthy() {
				return
			}
			raw, err := os.ReadFile(rf.SavedPath)
			b64 := ""
			if err == nil {
				b64 = base64.StdEncoding.EncodeToString(raw)
			}
			s.onFile.Invoke(js.ValueOf(map[string]any{
				"nick":      rf.Nick,
				"peerId":    rf.SenderID.Hex(),
				"name":      rf.FileName,
				"size":      rf.Size,
				"sha256":    rf.SHA256Hex,
				"direct":    rf.Direct,
				"dataB64":   b64,
				"savedPath": rf.SavedPath,
			}))
		},
		OnEvent: func(msg string) {
			if s.onEvent.Truthy() {
				s.onEvent.Invoke(msg)
			}
		},
	})
	if err != nil {
		_ = cli.Close()
		return nil, err
	}
	if err := eng.Start(); err != nil {
		_ = cli.Close()
		return nil, err
	}
	s.eng = eng
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go func() {
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if s.onBoards.Truthy() {
					callBoards(s.onBoards, eng.ListBoards())
				}
			}
		}
	}()
	return s, nil
}

func (s *session) close() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.eng != nil {
		s.eng.Stop()
	}
	if s.cli != nil {
		_ = s.cli.Close()
	}
}

func callBoards(cb js.Value, list []engine.BoardView) {
	cb.Invoke(js.Global().Get("JSON").Call("parse", boardsJSON(list)))
}

func boardsJSON(list []engine.BoardView) string {
	type row struct {
		ID   string `json:"id"`
		Hex  string `json:"hex"`
		Rev  uint64 `json:"rev"`
		Own  bool   `json:"own"`
		SSID string `json:"ssid"`
	}
	rows := make([]row, 0, len(list))
	for _, b := range list {
		rows = append(rows, row{ID: b.ID, Hex: b.Hex, Rev: b.Rev, Own: b.Own, SSID: b.Payload})
	}
	raw, _ := json.Marshal(rows)
	return string(raw)
}

func jsString(v js.Value) string {
	if v.IsUndefined() || v.IsNull() {
		return ""
	}
	return v.String()
}

func newPromise() (p js.Value, resolve, reject func(any)) {
	var res, rej js.Value
	p = js.Global().Get("Promise").New(js.FuncOf(func(this js.Value, args []js.Value) any {
		res, rej = args[0], args[1]
		return nil
	}))
	resolve = func(v any) { res.Invoke(v) }
	reject = func(v any) { rej.Invoke(v) }
	return
}
