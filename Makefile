.PHONY: all build test clean run android android-apk android-aab mockair mockairfs boardsrv web boardsrv-e2e airgap-lab

BINARY=bin/wifichat

all: build

build:
	@mkdir -p bin
	go build -o $(BINARY) ./cmd/wifichat
	go build -o bin/boardsrv ./cmd/boardsrv

test:
	go test -v -race ./...

clean:
	rm -rf bin/ downloads/ android/app/libs/*.aar android/app/libs/*.jar

run: build
	./$(BINARY)

# Cross-compile Go engine AAR (requires Android NDK + gomobile).
android:
	bash android/scripts/build_mobile.sh

# Build debug APK (runs gomobile bind first).
android-apk: android
	cd android && ./gradlew :app:assembleDebug

# Build signed release AAB for Google Play (runs gomobile bind first).
android-aab: android
	cd android && ./gradlew :app:bundleRelease

# Shared mock radio broker for two-emulator / loopback engine tests.
mockair:
	@mkdir -p bin
	go build -o bin/mockair ./cmd/mockair

# Shared-folder server + FUSE client used by the two-emulator mock radio.
# Built as a static Linux binary so the same file can be pushed into the AVDs.
mockairfs:
	@mkdir -p bin
	CGO_ENABLED=0 go build -o bin/mockairfs ./cmd/mockairfs

# Browser chat engine (same Go engine/crypto) + wasm_exec for boardsrv's web UI.
web:
	@mkdir -p pkg/boardsrv/web
	cp "$(shell go env GOROOT)/lib/wasm/wasm_exec.js" pkg/boardsrv/web/wasm_exec.js
	GOOS=js GOARCH=wasm go build -o pkg/boardsrv/web/wifichat.wasm ./cmd/webwasm

# Self-hosted TCP+HTTP board server (embeds the web UI).
boardsrv: web
	@mkdir -p bin
	go build -o bin/boardsrv ./cmd/boardsrv

# Dual CLI clients + CLI↔web WASM chat over boardsrv (needs Chrome/Chromium).
boardsrv-e2e: boardsrv build
	bash scripts/ci_boardsrv_e2e.sh

# Airgap Lab: pure-browser visualizer. The WASM kernel is compiled from the
# real pkg/fec, pkg/ssid, pkg/protocol and pkg/crypto code (no new protocol).
# The page is also copied into the embedded web UI so boardsrv serves it at
# /lab/ (the chat page stays the root and links to it as "原理").
# Standalone: serve the folder over HTTP (file:// cannot fetch the .wasm).
airgap-lab:
	@mkdir -p airgap-lab pkg/boardsrv/web/lab
	cp "$(shell go env GOROOT)/lib/wasm/wasm_exec.js" airgap-lab/wasm_exec.js
	GOOS=js GOARCH=wasm go build -o airgap-lab/lab.wasm ./cmd/airgaplab
	cp airgap-lab/index.html airgap-lab/style.css airgap-lab/app.js \
		airgap-lab/wasm_exec.js airgap-lab/lab.wasm pkg/boardsrv/web/lab/
	@echo "integrated:  bin/boardsrv -listen 127.0.0.1:7490  →  chat at /, lab at /lab/"
	@echo "standalone:  python -m http.server 7491 --directory airgap-lab  (demo-only site)"
