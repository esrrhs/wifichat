# WiFiChat Android

Phone client for [WiFiChat](../README.md): anonymous nearby chat & file transfer by modulating Wi-Fi SoftAP SSIDs (no association, no IP, no servers).

## Architecture

```text
Compose UI  →  WifiChatService (FGS)
                    │
                    ▼
              mobile.Session (gomobile / Go engine)
                    │
                    ▼
              AndroidWifiHost → PrivilegeShell
                 ├─ TX/RX preferred: embedded ADB runtime (wireless debugging pair)
                 ├─ TX/RX fallback: external Shizuku user service
                 └─ RX-only fallback: WifiManager scan
```

Stock Android apps cannot change SoftAP SSIDs. WiFiChat embeds an **ADB wireless-debugging runtime** (derived from [android-wireless-debug](https://github.com/xswl369/android-wireless-debug), Apache-2.0): pair once with the system 6-digit code, then the app runs `cmd wifi start-softap` / `list-scan-results` as shell. **No separate Shizuku install is required.** External Shizuku remains an optional fallback.

Without activation the app still runs in **RX-only** mode.

## Activate SoftAP TX (first time)

1. Enable **Developer options → Wireless debugging**.
2. In WiFiChat: Settings → **Activate SoftAP TX**.
3. On the phone open “Pair device with pairing code”, enter the **port + 6-digit code** into WiFiChat.
4. Keep Wireless debugging ON while chatting (reboot usually needs reconnect / re-pair).

## Build

```bash
# From repo root
make android-apk
```

Or:

```bash
bash android/scripts/build_mobile.sh   # → app/libs/wifichat.aar
cd android && ./gradlew :app:assembleDebug
```

Requirements: JDK 17, Android SDK + NDK, Go 1.26+, `gomobile`.

## Modules

| Path | Role |
|------|------|
| `app/` | Compose UI, FGS, privilege orchestration |
| `adb-runtime/` | SPAKE2 pair + STLS ADB shell (vendored / adapted) |
| `../mobile/` | gomobile bind API around the Go engine |

## Notes

* Phone SoftAP is single-slot (`ascii91`); throughput matches the “mobile hotspot” rows in the main README bench table.
* Incoming files land under the app private `files/downloads/` directory.
* `adb-runtime` generates an independent ADB client identity on first launch and stores it in the app-private directory; no private ADB key is packaged in the APK.

## Mock radio (two emulators)

Emulators have no Wi-Fi Aware, so they cannot exercise the real radio. The
two-emulator path uses a **shared folder** as the air: each app still runs
the real engine and UI, but
[FolderLinkHost](app/src/main/java/com/esrrhs/wifichat/wifi/FolderLinkHost.kt)
writes a 255-byte ISO-8859-1 frame into *its own* file and reads everyone
else's. An empty / deleted file means the peer stopped transmitting.

The official emulator QEMU exposes virtio-9p but the guest kernel does not
(and the inverse is true for virtiofs), so both AVDs FUSE-mount the same
host directory via `cmd/mockairfs`:

```text
/workspace/wifichat-mock-air/          # host
  alice                                # raw frame bytes (alice writes only this)
  bob                                  # raw frame bytes (bob writes only this)

# mounted in each emulator at:
/data/local/tmp/wifichat-air/
```

```bash
# Terminal 1 — share the host folder
make mockairfs
mkdir -p /workspace/wifichat-mock-air
./bin/mockairfs serve -dir /workspace/wifichat-mock-air -listen 0.0.0.0:17832

# For each emulator (as root): push the client and FUSE-mount the share.
# Reach the host via 10.0.2.2 (QEMU alias). Do not use `adb reverse` here:
# FUSE writes over a reversed port can deadlock the adb session.
adb -s emulator-5554 root
adb -s emulator-5554 push bin/mockairfs /data/local/tmp/mockairfs
adb -s emulator-5554 shell "setenforce 0; mkdir -p /data/local/tmp/wifichat-air; chmod 777 /data/local/tmp/wifichat-air; /data/local/tmp/mockairfs mount -addr 10.0.2.2:17832 /data/local/tmp/wifichat-air"

# Launch the debug APK in mock mode (not --ez demo true)
adb -s emulator-5554 shell am start -n com.esrrhs.wifichat.debug/com.esrrhs.wifichat.MainActivity \
  --ez mock true --es nick alice --es mock_id alice --es mock_dir /data/local/tmp/wifichat-air
adb -s emulator-5556 shell am start -n com.esrrhs.wifichat.debug/com.esrrhs.wifichat.MainActivity \
  --ez mock true --es nick bob --es mock_id bob --es mock_dir /data/local/tmp/wifichat-air
```

Or run the helper which starts the folder server, two AVDs, mounts the
share, installs the APK, launches both apps, sends a test message, and
writes screenshots:

```bash
bash android/scripts/run_mock_pair.sh
```

The TCP broker (`make mockair`, `--es mock_broker 127.0.0.1:17831`, no
`mock_dir`) remains as an optional fallback for loopback / JVM tests.

Automated coverage that does not need emulators:

```bash
go test ./pkg/mockair/ ./pkg/mockairfs/ ./mobile/
cd android && ./gradlew :app:testDebugUnitTest
```

CI boots two emulators and runs the same shared-folder checks (mutual
heartbeat discovery, public chat both ways, a same-passphrase room
message, a different-passphrase message that must not leak, and a DM that
must not appear on Public or Room). The job is
[`.github/workflows/emulator-pair.yml`](../.github/workflows/emulator-pair.yml)
(`Dual Emulator Mock Radio`), triggered on push and pull request to
`master` or `main`. It runs on `ubuntu-latest` and needs `/dev/kvm`
(usually available on GitHub-hosted Ubuntu runners); without KVM the
AVDs are very slow or fail. Timeout is 60 minutes. It does not wait for
the 60s PeerTTL leave path (covered by `pkg/engine` tests and local
screenshots). Locally, with two AVDs already up:

```bash
BOOT_EMULATORS=0 bash android/scripts/ci_emulator_pair.sh
```


## TCP board server

In **Settings → Communication** choose **TCP server**, enter the board server `host:port` and room name (default `lobby`), then restart the link. The app uses the same encrypted engine as Wi-Fi mode. A **Boards** tab lists every current board and refreshes about once a second. Chatters count toward the room member cap; the Boards tab is only a view of the same writer connection.

See the root README for how to start `boardsrv`.
