// Command mockair is the shared mock radio broker for two Android emulators
// (or any Host/Client processes) to exchange WiFiChat frames.
//
//	go run ./cmd/mockair -listen 127.0.0.1:17831
//	adb reverse tcp:17831 tcp:17831   # once per emulator
package main

import (
	"flag"
	"log"
	"os"

	"wifichat/pkg/mockair"
)

func main() {
	addr := flag.String("listen", mockair.DefaultAddr, "TCP listen address (use 127.0.0.1 so adb reverse can reach it)")
	flag.Parse()

	s, err := mockair.Listen(*addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("mockair listening on %s (max frame %d bytes)", s.Addr(), mockair.MaxFrameLen)
	if err := s.Serve(); err != nil {
		log.Printf("mockair stopped: %v", err)
		os.Exit(1)
	}
}
