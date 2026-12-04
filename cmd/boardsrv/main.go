// Command boardsrv is a self-hosted WiFiChat board server.
//
//	boardsrv -listen :7480 -frame-len 255 -max-members 16
//
// Clients (the app, the CLI, and the web chat page) connect over TCP or
// WebSocket, join a room, and exchange single-writer boards. Open
// http://<addr>/ in a browser for chat and a live board view.
package main

import (
	"flag"
	"log"
	"os"

	"wifichat/pkg/boardsrv"
)

func main() {
	listen := flag.String("listen", boardsrv.DefaultAddr, "TCP+HTTP listen address")
	frameLen := flag.Int("frame-len", boardsrv.DefaultFrameLen, "board frame length in bytes (announced at handshake)")
	maxMembers := flag.Int("max-members", boardsrv.DefaultMaxMembers, "maximum writers per room (viewers do not count)")
	flag.Parse()

	s := boardsrv.New(boardsrv.Config{
		Listen:     *listen,
		FrameLen:   *frameLen,
		MaxMembers: *maxMembers,
	})
	if err := s.ListenAndServe(); err != nil {
		log.Printf("boardsrv stopped: %v", err)
		os.Exit(1)
	}
}
