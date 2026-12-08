# WiFiChat

[![CI](https://github.com/esrrhs/wifichat/actions/workflows/ci.yml/badge.svg)](https://github.com/esrrhs/wifichat/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/github/go-mod/go-version/esrrhs/wifichat)](go.mod)
[![Platform](https://img.shields.io/badge/platform-Linux%20%7C%20Android%20%7C%20Windows%20%7C%20macOS-blue)](#usage)
[![Crypto](https://img.shields.io/badge/crypto-X25519%20%2B%20ChaCha20--Poly1305-008080)](#core-design)
[![Last Commit](https://img.shields.io/github/last-commit/esrrhs/wifichat)](https://github.com/esrrhs/wifichat/commits/master)
[![GitHub Stars](https://img.shields.io/github/stars/esrrhs/wifichat?style=flat)](https://github.com/esrrhs/wifichat/stargazers)

> **Disclaimer.** This project is intended only for network protocol research, wireless/beacon protocol research and offline communication testing, and diagnostics in environments you are authorized to operate. Do not use it in any way that violates local laws or regulations or accesses networks without authorization. The authors accept no liability for misuse.


**WiFiChat** is an anonymous communication tool that transmits **encrypted text messages** and **binary files** over a **single-writer, broadcast-read board**. The default nearby mode modulates **32-byte Wi-Fi hotspot names (SSIDs)** and only scans 802.11 beacons — clients **never associate**, never obtain IP addresses, and need no Internet, SIM, or server.

The same engine also runs over a **self-hosted TCP board server** (open source, anyone can run one). Each client writes only its own board and reads the others in the room. A web page on the server offers the same chat algorithm as the app, plus a live board view.

---

## How It Works

![WiFiChat Mobile SSID Topology](docs/wifichat-topology.jpg)

Normally, Wi-Fi devices must associate with an access point before exchanging IP packets — leaving MAC, DHCP, and connection logs on the AP. However, every Wi-Fi hotspot continuously broadcasts **IEEE 802.11 Beacon** management frames (~10–20 times per second) containing its **SSID (up to 32 bytes)** so nearby phones and laptops can list nearby Wi-Fi names **before connecting**.

WiFiChat turns this unassociated 802.11 Beacon/Scan channel into an encrypted, erasure-coded air-gap data bus:

```mermaid
flowchart TB
    subgraph TX["Sender (Modulates Hotspot SSID)"]
        direction TB
        A["Plaintext Text / Binary File (+ SHA-256)"]
        B{"Short Broadcast Text?\n(<= 11B ASCII91 / <= 17B Raw32)"}
        M["1-SSID MicroFrame\nBLAKE2s Stream + 32b Inner MAC"]
        C["Deflate Compress -> ChaCha20-Poly1305 AEAD\n(Room Key via Argon2id OR Direct E2EE via X25519 ECDH)"]
        D["Split into Generations (K <= 64 chunks)\nSystematic + Cauchy GF(256) MDS Fountain Coding"]
        E["SIV Frame Protection (26B / 32B)\n4B Keyed BLAKE2s Tag + Masked 22B/28B Body"]
        F["SSID Codec (32 Bytes Max)\nascii91 (26B -> 32 safe ASCII) | raw32 (32 raw octets)"]
        A --> B
        B -- "Yes (1-Scan Fast Path)" --> M --> E
        B -- "No (Multi-Chunk / File / DM)" --> C --> D --> E
        E --> F
    end

    subgraph AIR["2.4 GHz 802.11 Air Medium (Zero Association / No IP / No Internet)"]
        direction LR
        AP["Wi-Fi Hotspot Beacons\n1..16 Parallel SSIDs (--slots)\nMixed with ambient routers (CMCC, Starbucks...)"]
    end

    subgraph RX["Receiver (Scans Nearby Wi-Fi List Only)"]
        direction TB
        G["Single-Channel Wi-Fi Scan (--channel 6 -> 2437 MHz)\niw (~80ms) / nmcli / Android / Windows / macOS / sim"]
        H["Codec Decode + 32-bit SIV MAC Filter\nDrops 99.99999998% of non-member & stray Wi-Fi SSIDs"]
        I{"Frame Type"}
        J["Incremental Gauss-Jordan GF(256) Decoder\nAny K distinct SSIDs out of 256 reconstruct generation"]
        K["ChaCha20-Poly1305 Open + Deflate + SHA-256 Verify\nDeliver Chat / Save Safe File (0600)"]
        ACK["32-Gen Bitmap AckFrame\n(Skipped in --rx-only stealth mode)"]
        G --> H --> I
        I -- "FrameMicro" --> K
        I -- "FrameData" --> J --> K
        J -. "Rank deficit / Complete" .-> ACK
    end

    F ==>|"SetSSIDs()"| AP
    AP ==>|"Passive/Active Scan()"| G
    ACK -.->|"Reverse Hotspot SSID"| AP
```

### 32-Byte SSID Wire Frame Layout (`ascii91` Default Mode)

```text
 802.11 Beacon SSID (32 safe printable ASCII chars, no spaces/quotes/backslashes)
 ┌──────────────────────────────────────────────────────────────────────────────┐
 │                Base91 Encoded String (91^32 > 256^26 = 208 bits)             │
 └──────────────────────────────────────┬───────────────────────────────────────┘
                                        ▼
 Raw Decoded Frame (26 Bytes)
 ┌────────────────────┬─────────────────────────────────────────────────────────┐
 │  Frame Tag (4 B)   │           SIV-Masked Frame Body (22 Bytes)              │
 │ BLAKE2s(K_mac,body)│       body XOR BLAKE2s(K_mask, Frame Tag)[0:22]         │
 └────────────────────┴─────────────────────────┬───────────────────────────────┘
                                                ▼ Unmasked Body Variants (22 Bytes)
 [00] FrameData (Multi-Chunk Text / File):
 ┌──────────┬───────────┬───────────────┬─────────┬─────────────────────────────┐
 │00│ K-1(6b)│XferID(2B) │Final(1b)Gen15b│ Seq(1B) │   FEC Chunk Data (16 Bytes) │
 └──┴───────┴───────────┴───────────────┴─────────┴─────────────────────────────┘
   1 Byte      2 Bytes       2 Bytes       1 Byte     seq < K: Systematic
                                                      seq >= K: Cauchy GF(256) Parity
 [11] FrameMicro (1-SSID Instant Short Chat):
 ┌──────────┬───────────┬───────────────┬─────────┬─────────────────────────────┐
 │11│C│Len5b│PeerShort2B│  Nonce (4B)   │MAC2 (4B)│  Encrypted UTF-8 (<= 11 B)  │
 └──┴─┴─────┴───────────┴───────────────┴─────────┴─────────────────────────────┘

 [01] FrameAck (Sliding-Window Feedback):
 ┌──────────┬───────────┬───────────────┬─────────┬──────────────┬──────┬───────┐
 │01│Flags6b│XferID(2B) │ AckPeerID(4B) │BaseGen2B│GenBitmap(4B) │Need1B│Pad(8B)│
 └──────────┴───────────┴───────────────┴─────────┴──────────────┴──────┴───────┘
```

### Fountain Streaming & Loss Recovery Sequence

Because OS Wi-Fi scans run asynchronously and are not phase-locked with the sender's SSID rotation, traditional stop-and-wait ARQ would stall for seconds on every 16-byte chunk. Instead, WiFiChat streams systematic + Cauchy $\text{GF}(256)$ MDS repair SSIDs continuously across a sliding generation window:

```mermaid
sequenceDiagram
    participant A as Alice Hotspot (TX)
    participant Air as 802.11 Beacons (<=32B SSID)
    participant B as Bob Scanner (RX)

    Note over A,B: Generation 0 (Suppose K = 4 chunks: seq 0, 1, 2, 3)
    A->>Air: SSID = Enc(Gen 0, seq=0 [Systematic])
    Air->>B: Scan catches seq=0 (Rank 1/4)
    A->>Air: SSID = Enc(Gen 0, seq=1 [Systematic])
    Note right of Air: Wireless scan misses seq=1!
    A->>Air: SSID = Enc(Gen 0, seq=2 [Systematic])
    Air->>B: Scan catches seq=2 (Rank 2/4)
    A->>Air: SSID = Enc(Gen 0, seq=3 [Systematic])
    Air->>B: Scan catches seq=3 (Rank 3/4)
    A->>Air: SSID = Enc(Gen 0, seq=4 [Cauchy GF(256) Parity])
    Note over A: Pipelines Gen 1 immediately without stalling!
    Air->>B: Scan catches seq=4 -> Rank 4/4! Gauss-Jordan recovers missing seq=1!
    B-->>Air: Reverse SSID = Enc(FrameAck: BaseGen=1, Bitmap=0)
    Air-->>A: Alice sees Gen 0 ACKed, continues Gen 1..N
```

### Peer Discovery & Addressing Over Broadcast Wi-Fi

Although 802.11 beacons are physically broadcast to everyone nearby, WiFiChat separates rooms, identities, and private conversations across three layers:

1. **Channel Isolation (`-k <passphrase>`):** Passphrases derive outer SIV-MAC and room AEAD keys via `Argon2id` (32 MiB). Non-members fail the 4-byte outer MAC check immediately and see only random router names.
2. **Automatic Ephemeral Discovery (`KindHello`):** Each client generates a RAM-only `X25519` keypair on startup, derives a 4-byte `PeerID` (`BLAKE2s(X25519Pub)[:4]`, default alias `anon-xxxx`), and announces its `X25519` public key in a compact `Hello` envelope. Already-online nodes automatically reply with a reactive `Hello` when a new peer appears, populating `/peers` within sub-second latency.
3. **Broadcast vs. Direct E2EE (`@<peer>` / `/sendfile <peer>`):**
   * **Broadcast messages** carry `SenderID` + `Nick` and are readable by all members of the active channel.
   * **Direct E2EE transfers** carry `RecipientID` (non-recipients immediately ignore the envelope and suppress ACKs) and encrypt the payload under `HKDF(X25519(senderPriv, recipientPub))`, verifying `DerivePeerID(senderPub) == SenderID` to prevent sender spoofing. Nearby users can compare 6-hex **SAS** codes (`/peers`, e.g. `7F2-C19`) to rule out active MITM.

---

## Core Design

### 1. Anonymity
* **Zero Association & Passive Reception:** Receivers only scan nearby 802.11 SSIDs. With `--rx-only` (or `wifichat recv`), a receiver never transmits a single Wi-Fi frame or hotspot beacon.
* **RAM-Only Ephemeral Identity:** No account files or long-term keys are written to disk. Run `/rotate` at any time to rotate ephemeral `X25519` keys, `PeerID`, alias, and SoftAP MAC address (`02:xx:xx:xx:xx:xx`).
* **Traffic & SSID Camouflage:** Frame headers are masked via Synthetic-IV (`BLAKE2s`), leaving zero plaintext magic bytes or sequence numbers on the air. Optional `--prefix "CMCC-"` / `--decoy "TP-LINK_8A2F"` / `--stealth` blend SSIDs into ordinary consumer Wi-Fi routers.

### 2. Security
* **Per-SSID SIV Protection:** 32-bit keyed `BLAKE2s` MAC + stream masking filters out 99.99999998% ($1 - 2^{-32}$) of stray or forged Wi-Fi SSIDs before erasure decoding.
* **Message & File AEAD:** Reassembled envelopes are authenticated and decrypted with **`ChaCha20-Poly1305`** (256-bit key, 128-bit Poly1305 tag, header-bound Associated Data), replay timestamp window checks, `SHA-256` file integrity verification, and traversal-safe `0600` file storage.

### 3. Speed Optimizations
* **High-Density Codecs:** `ascii91` packs **26 raw bytes (81.25% density)** into 32 safe printable ASCII chars; `raw32` packs **all 32 raw bytes** into the 802.11 SSID IE (`hostapd` `ssid2` hex + `iw` `\xHH` scan).
* **1-SSID Micro Fast-Path (`FrameMicro`):** Short broadcast messages ($\le 11$ bytes in `ascii91`, $\le 17$ bytes in `raw32`) fit inside a **single 32-byte SSID** with 64-bit authentication.
* **Pre-AEAD Deflate Compression:** Text and structured files are compressed (`flate.BestCompression`) prior to encryption whenever smaller.
* **Cauchy $\text{GF}(256)$ MDS Fountain + Multi-BSSID Striping (`--slots 1..16`):** Any $K$ distinct SSIDs out of 256 reconstruct a 64-chunk generation via incremental Gauss-Jordan elimination; `hostapd_cli UPDATE_BEACON` (<10ms) + single-channel `iw` scan (`2437 MHz`, ~80ms) scale throughput linearly across virtual AP slots.

---

## Simulated Throughput Benchmarks

Run `./bin/wifichat bench` to measure end-to-end effective rates (including `ChaCha20-Poly1305` / `X25519` overhead, SIV framing, asynchronous scan jitter, and wireless scan packet loss):

| Hardware Profile | Payload | Dwell / Scan | Scan Loss | Sim Time | Effective Rate | SSIDs Sent |
| :--- | :--- | ---: | ---: | ---: | ---: | ---: |
| Mobile Hotspot (`1 slot`, `ascii91`) | Short chat (`9 B`, 1-SSID) | `850ms / 550ms` | `15%` | `0.78 s` | `12 B/s` | `4` |
| Mobile Hotspot (`1 slot`, `ascii91`) | Multi-line UTF-8 text (`1.2 KB`) | `850ms / 550ms` | `15%` | `18.7 s` | `75 B/s` | `33` |
| Mobile Hotspot (`1 slot`, `ascii91`) | Random binary (`2 KB`) | `850ms / 550ms` | `15%` | `2m 10s` | `16 B/s` | `155` |
| Linux `nmcli + iw` (`1 slot`, `ascii91`) | Random binary (`4 KB`) | `650ms / 350ms` | `15%` | `3m 05s` | `22 B/s` | `287` |
| Linux `hostapd` (`1 slot`, `raw32`) | Random binary (`8 KB`) | `160ms / 120ms` | `15%` | `1m 23s` | `98 B/s` | `523` |
| Linux `hostapd` (`4 slots`, `raw32`) | Random binary (`16 KB`) | `160ms / 120ms` | `15%` | `40.5 s` | `405 B/s` | `1012` |
| Dual-NIC `hostapd` (`8 slots`, `raw32`) | Random binary (`32 KB`) | `120ms / 80ms` | `10%` | `35.5 s` | `923 B/s` | `2304` |
| Dual-NIC `hostapd` (`8 slots`, `raw32`) | Random binary (`32 KB`, heavy loss) | `120ms / 80ms` | `30%` | `38.4 s` | `854 B/s` | `2536` |
| Dual-NIC `hostapd` (`8 slots`, `raw32`) | Structured JSON/log (`32 KB`) | `120ms / 80ms` | `10%` | `4.92 s` | `6.51 KB/s` | `328` |
| Stealth `RX-Only` (`8 slots`, `raw32`) | Blind passive RX binary (`16 KB`) | `120ms / 80ms` | `15%` | `17.8 s` | `920 B/s` | `1170` |

---

## TCP Board Server

The official server is a dumb board relay: it does not decrypt chat and does not hold the room passphrase. It announces the frame length at handshake time. Writers occupy a per-room member cap; the board-display page joins as a **viewer** and does **not** take a slot. Web chat and the Android/CLI clients join as **writers** and use the **same** Go engine, crypto, and framing (the browser loads it as WebAssembly).

Both the web UI and the Android app are **encrypted by default**, with no unencrypted public channel:

* **Web:** on first load it generates a 128-bit random room key, stores it per room in the browser, and places it in the URL fragment (`#key=...`) so the server never receives it. Click **Copy invite** to share that link.
* **Android:** the Go mobile bridge (`mobile.Session`) sets `RequirePassphrase` and generates a 128-bit random room key via `crypto/rand` when none is saved; the key is persisted in the app's private DataStore. The **Room** tab shows the key fingerprint, **Copy invite** shares a `wifichat://join…#key=…` link (TCP invites also carry server/room), **New key** rotates it, and pasting a link or bare key joins that room. There is no Public tab and `SetKey("")` cannot switch back to the fixed public "open nearby" key.
* **CLI:** supply `-k <passphrase>`; an empty key still selects the legacy open channel for lab/benchmark use only.

Peers must use the **same key** (web invite link / Android Room key / CLI `-k`). The server only ever relays ciphertext; it never holds the room key.

```bash
# Build the server (also compiles the web WASM engine)
make boardsrv
./bin/boardsrv -listen :7480 -frame-len 32 -max-members 16

# Optional TLS (shared port: TLS first, then HTTP vs JOIN multiplex) and JOIN token
./bin/boardsrv -listen :7480 -tls-cert cert.pem -tls-key key.pem -join-token admit-me

# Or:
./bin/wifichat serve --listen :7480 --frame-len 32 --max-members 16 \
  --join-token admit-me --tls-cert cert.pem --tls-key key.pem
```

Then:

* Open `http://<host>:7480/` (or `https://` when TLS is enabled, or `/r/lobby`) in a browser. Chat and the live board grid are side by side; use **Attach** to send a file (same encrypted engine as text). A random room key is generated automatically and appears in the URL fragment; click **Copy invite** to let others join the same encrypted room. If the server was started with `-join-token`, put that admission token in Settings (it is not the room key).
* CLI: `./bin/wifichat -d tcp --server 127.0.0.1:7480 --room lobby -k "my-room-secret"`  
  With TLS/token: add `--tls --tls-insecure --join-token admit-me`.
* Android: Settings → **Communication** → **TCP server**, enter `host:port`, room, optional JOIN token / TLS, then restart the link. **Copy invite** builds a `wifichat://join?…#key=…` link; opening or pasting it joins the encrypted room (bare keys still work). The **Boards** tab lists every current board and refreshes about once a second.

TCP / TLS clients automatically re-JOIN with bounded exponential backoff after a drop and republish their last board frame.

The line protocol is documented in `pkg/boardsrv`: `JOIN <room> <id> writer|viewer [token]`, then `SET <base64>` to overwrite your board; the server pushes `BOARD` / `GONE` / `INFO`. TCP and WebSocket share the same port (after optional TLS, HTTP is detected from the first bytes). The optional JOIN token is a server admission secret only — room encryption keys never leave the clients.

Developers can plug in any other single-writer broadcast-read medium by implementing `pkg/board.Board` (Wi-Fi drivers and the TCP client both do). Hardware or a shared folder can sit behind the same interface; the engine never talks to TCP or Wi-Fi directly.

## Build & Test

Requires Go 1.26+:

```bash
make build    # builds bin/wifichat
make test     # runs unit & integration tests with -race
make boardsrv-e2e
# Dual CLI chat over boardsrv, then a CLI client ↔ the web WASM UI in headless
# Chrome. Needs Node.js and Chrome/Chromium (or set CHROME_PATH). First run
# installs playwright-core into scripts/e2e/node_modules.
# Shortcuts: SKIP_WEB=1 bash scripts/ci_boardsrv_e2e.sh   # CLI pair only
#            LISTEN=127.0.0.1:17480 ROOM=e2e KEY=secret bash scripts/ci_boardsrv_e2e.sh
```

CI (`.github/workflows/ci.yml`) runs, on every push and pull request:

* `go vet`, `go test -race`, and the sim-driver smoke test
* `scripts/ci_boardsrv_e2e.sh` — two CLI clients plus CLI ↔ web WASM chat over boardsrv
* Android unit tests and a debug APK build
* two Android emulators chatting over boardsrv TCP, then one emulator ↔ the web WASM UI

A separate workflow (`.github/workflows/emulator-pair.yml`) still boots two emulators for the **shared-folder mock radio** (not boardsrv).

To run the boardsrv emulator checks locally after `make android-apk` (JDK 17, Android SDK/NDK):

```bash
bash android/scripts/ci_boardsrv_emulator_pair.sh
# Reuse already-running AVDs (do not boot or kill them):
BOOT_EMULATORS=0 KEEP_EMULATORS=1 EMU_ACCEL=off bash android/scripts/ci_boardsrv_emulator_pair.sh
# CLI/web only, no emulators:
make boardsrv-e2e
```

The app reaches the host boardsrv through `adb reverse` at `127.0.0.1:<port>` (default 17480). Do not rely on `10.0.2.2` alone: some AVDs have `eth0`/`wlan0` down and no default route. Reverse is re-applied after every `adb root` (restarting adbd drops forwards).

Message delivery is checked first by a host CLI observer (`bin/wifichat chat -d tcp`) in the same room, using the same engine as the app and the web WASM UI. Emulator uiautomator dumps are best-effort only: two TCG guests can surface a “Process system isn't responding” dialog that hides the chat UI. The script dismisses that dialog and throttles UI dumps.

The emulator script uses KVM when `KVM_CREATE_VCPU` actually works (the default on GitHub-hosted `ubuntu-latest` runners). Some nested-KVM hosts report `/dev/kvm` as usable but hang creating a vCPU; in that case it falls back to TCG (`ANDROID_I_WANT_MY_TCG=yes -accel off`, slower to boot). Override with `EMU_ACCEL=on` or `EMU_ACCEL=off`. After install it AOT-compiles the APK (`cmd package compile -m speed`) so a cold Compose start does not ANR the TCP service. Already-running AVDs can be reused with `BOOT_EMULATORS=0`. When the script creates AVDs it pins `ANDROID_AVD_HOME` (default `$HOME/.android/avd`) so `avdmanager` and the emulator look in the same place; otherwise a CI `ANDROID_SDK_HOME` that points at the SDK root can produce an immediate "Unknown AVD name".

### Android App

A Jetpack Compose client lives in [`android/`](android/). It embeds the same Go engine via `gomobile` and an **in-app ADB wireless-debugging runtime** for SoftAP SSID TX (no separate Shizuku install). WifiManager is used for RX-only when not activated.

All chats in the app are encrypted: the **Room** tab uses a mandatory 128-bit random room key (Argon2id → ChaCha20-Poly1305), and **DM** uses X25519 E2EE. On first launch the app generates the room key and shows its short fingerprint; use **Copy invite** to let someone else join (they paste the key into the Room bar or Settings → Room key), or **New key** to rotate it. Direct messages are independently end-to-end encrypted even when both peers are in the same room. The board server, if used, sees only ciphertext.

```bash
# Needs Android SDK/NDK, JDK 17, and: go install golang.org/x/mobile/cmd/gomobile@latest && gomobile init
make android-apk
# APK: android/app/build/outputs/apk/debug/app-debug.apk
```

On the phone: enable **Wireless debugging**, pair once inside the app (Settings → Activate SoftAP TX), grant location / nearby-Wi-Fi permissions, set a room passphrase, then tap the Wi-Fi button. Without activation the app still starts in **RX-only** mode.

Details: [`android/README.md`](android/README.md).

---

## Usage

```bash
# Check detected Wi-Fi hotspot/scanner backends on this machine
./bin/wifichat drivers

# Run end-to-end throughput simulation across hardware profiles
./bin/wifichat bench

# Interactive anonymous nearby chat & file console (auto-selects driver)
./bin/wifichat -k "my-room-secret"

# High-speed Linux SoftAP mode (8 parallel SSIDs + Raw32 + dedicated scan radio)
sudo ./bin/wifichat -d hostapd --iface wlan0 --scan-iface wlan1 --slots 8 --encoding raw32 -k "my-room-secret"

# Mobile hotspot / custom script mode (Android ADB/Termux/OpenWrt)
./bin/wifichat -d android -k "my-room-secret"

# Pure passive stealth receiver (zero hotspot transmission; saves incoming files)
./bin/wifichat -k "my-room-secret" --download-dir ./inbox recv

# One-shot text or binary file send
./bin/wifichat -k "my-room-secret" send "Meet at exit B2"
./bin/wifichat -k "my-room-secret" --to anon-a47f sendfile ./map.png

# Local multi-terminal test without Wi-Fi hardware (virtual 802.11 air directory)
./bin/wifichat -d sim -k "demo"        # Terminal 1
./bin/wifichat -d sim -k "demo"        # Terminal 2
```

### Interactive Console Commands

| Command | Description |
| :--- | :--- |
| `<message>` | Broadcast encrypted text to nearby channel (1-SSID fast path if short) |
| `@<peer> <message>` | Send `X25519` E2EE private message to `<peer>` (alias or ID prefix) |
| `/sendfile <path>` | Broadcast compressed & AEAD-encrypted binary file |
| `/sendfile <peer> <path>` | Send `X25519` E2EE binary file directly to `<peer>` |
| `/peers` / `/who` | List discovered anonymous peers, ephemeral IDs, and SAS codes |
| `/rotate` | Rotate ephemeral `X25519` keypair, `PeerID`, alias, and AP MAC |
| `/key [passphrase]` | Switch `Argon2id` room passphrase at runtime |
| `/stealth [on\|off]` | Toggle quiet decoy-SSID idle mode |
| `/status` | Display current driver, active SSIDs on air, and frame counters |
| `q` / `/quit` | Exit, clean up hotspot SSID, and wipe RAM keys |

---

## Project Layout

```text
cmd/wifichat/   CLI entry point & subcommands (chat, send, sendfile, recv, scan, bench, drivers, serve)
cmd/boardsrv/   Self-hosted TCP+HTTP board server (web chat + board view)
cmd/webwasm/    Browser build of the same Go engine (embedded by boardsrv)
pkg/board/      Single-writer, broadcast-read carrier interface
pkg/boardsrv/   Official board server, TCP/WebSocket client, and embedded web UI
pkg/ssid/       Base91 (26B/32-char ASCII) & Raw32 SSID codecs, prefix & decoy helpers
pkg/fec/        GF(256) arithmetic & systematic Cauchy MDS fountain encoder/decoder
pkg/crypto/     RAM-only X25519 identity, Argon2id+HKDF keys, SIV frame MAC, ChaCha20-Poly1305
pkg/protocol/   Compact Data/Ack/Micro wire frames & compressed Text/File/Hello envelopes
pkg/wifi/       Drivers: Linux hostapd/iw, nmcli, Android, macOS, Windows, custom cmd, sim (also board.Board)
pkg/engine/     Multi-slot fountain scheduler, sliding-window ARQ, deduplication, file writer
pkg/cli/        Interactive console, one-shot CLI handlers & throughput simulator
mobile/         gomobile bind API (Session + Host bridge for Android)
android/        Jetpack Compose phone app (Wi-Fi or TCP server, plus a Boards tab)
```

---

## Physical & Practical Notes

* **Throughput vs. Hardware:** IEEE 802.11 limits each SSID to 32 bytes. Single mobile hotspots achieve sub-second short chat and ~16–75 B/s sustained transfer; Linux `hostapd` with `--slots 8 --encoding raw32` and single-channel `iw` scan reaches ~0.9 KB/s on raw random binary and >6 KB/s on compressible logs/documents — suited for chat, coordinates, keys, patches, and compact files rather than large media streams.
* **Radio Range & Dual-NIC Tip:** Range follows physical 2.4 GHz beacon propagation (~30–150 m). Some single-radio drivers restrict scanning while in AP mode unless `ap-force` is supported; pairing a cheap USB Wi-Fi adapter (`--iface wlan0 --scan-iface wlan1`) provides full-duplex TX + continuous 80 ms scanning.
