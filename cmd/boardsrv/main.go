// Command boardsrv is a self-hosted WiFiChat board server.
//
//	boardsrv -listen :7480 -frame-len 255 -max-members 16
//	boardsrv -listen :7480 -tls-cert cert.pem -tls-key key.pem -join-token secret
//
// Clients (the app, the CLI, and the web chat page) connect over TCP or
// WebSocket, join a room, and exchange single-writer boards. Open
// http://<addr>/ (or https:// when TLS is enabled) in a browser for chat
// and a live board view.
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
	joinToken := flag.String("join-token", "", "optional server admission token required on JOIN (not a room key)")
	tlsCert := flag.String("tls-cert", "", "optional TLS certificate PEM (enables TLS on the shared port)")
	tlsKey := flag.String("tls-key", "", "optional TLS private key PEM")
	flag.Parse()

	s := boardsrv.New(boardsrv.Config{
		Listen:      *listen,
		FrameLen:    *frameLen,
		MaxMembers:  *maxMembers,
		JoinToken:   *joinToken,
		TLSCertFile: *tlsCert,
		TLSKeyFile:  *tlsKey,
	})
	if err := s.ListenAndServe(); err != nil {
		log.Printf("boardsrv stopped: %v", err)
		os.Exit(1)
	}
}
