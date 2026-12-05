//go:build !js || !wasm

// Stub so `go build ./...` / `go test ./...` stay clean on native platforms.
// The real kernel is compiled with GOOS=js GOARCH=wasm (see Makefile target).
package main

func main() {}
