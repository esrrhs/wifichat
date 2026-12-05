package boardsrv

import (
	"bufio"
	"embed"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"time"
)

//go:embed web/*
var webFS embed.FS

func (s *Server) serveHTTP(c net.Conn) {
	srv := &http.Server{
		Handler:           s.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Second,
	}
	srv.SetKeepAlivesEnabled(false)
	ln := newSingleListener(c)
	_ = srv.Serve(ln)
}

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("/api/info", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, jsonInfo(s.cfg.FrameLen, s.cfg.MaxMembers))
	})
	wasmSize := int64(0)
	if info, err := fs.Stat(webFS, "web/wifichat.wasm"); err == nil {
		wasmSize = info.Size()
	}
	labWasmSize := int64(0)
	if info, err := fs.Stat(webFS, "web/lab/lab.wasm"); err == nil {
		labWasmSize = info.Size()
	}
	mux.HandleFunc("/wifichat.wasm.size", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, itoa64(wasmSize))
	})
	mux.HandleFunc("/lab/lab.wasm.size", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, itoa64(labWasmSize))
	})
	mux.HandleFunc("/ws", s.handleWebSocket)
	mux.HandleFunc("/r/", s.handleRoomOrWS)
	static, err := fs.Sub(webFS, "web")
	if err != nil {
		static = webFS
	}
	fileSrv := http.FileServer(http.FS(static))
	mux.Handle("/", fileSrv)
	return mux
}

func jsonInfo(frameLen, maxMembers int) string {
	return `{"frame_len":` + itoa(frameLen) + `,"max_members":` + itoa(maxMembers) + `}`
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [24]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func itoa(n int) string {
	return itoa64(int64(n))
}

func (s *Server) handleRoomOrWS(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/r/")
	if strings.HasSuffix(path, "/ws") || path == "ws" {
		s.handleWebSocket(w, r)
		return
	}
	// Serve the same SPA for /r/<room>
	r2 := r.Clone(r.Context())
	r2.URL.Path = "/"
	fileSrv, err := fs.Sub(webFS, "web")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.FileServer(http.FS(fileSrv)).ServeHTTP(w, r2)
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	wc, err := hijackWebSocket(w, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.handleLine(wc, newLineReader(wc))
}

func newLineReader(r io.Reader) *bufio.Reader {
	return bufio.NewReaderSize(r, maxLineBytes)
}
