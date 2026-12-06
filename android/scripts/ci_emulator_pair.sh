#!/usr/bin/env bash
# Dual-emulator shared-folder mock verification for local use and GitHub Actions.
# Asserts: mutual Hello discovery under a shared encrypted room key, bidirectional
# room chat, a same-key room message with a different-key isolation check, a DM
# that does not leak into Room, and a small file sent through an adb/service hook
# (no UI file picker). The Android app no longer has an unencrypted Public tab —
# every session requires a non-empty room key — so this script never clears the key.
# Does not wait for the 60s PeerTTL leave (too long for CI); that path is
# covered by pkg/engine tests and local screenshots.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

SDK="${ANDROID_SDK_ROOT:-${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Android/Sdk}}}"
export ANDROID_SDK_ROOT="$SDK"
export ANDROID_HOME="$SDK"
ADB="${ADB:-$SDK/platform-tools/adb}"
EMULATOR="${EMULATOR:-$SDK/emulator/emulator}"
AVDMANAGER="$(ls -d "$SDK"/cmdline-tools/*/bin/avdmanager 2>/dev/null | tail -n1 || true)"
SDKMANAGER="$(ls -d "$SDK"/cmdline-tools/*/bin/sdkmanager 2>/dev/null | tail -n1 || true)"

PKG="com.esrrhs.wifichat.debug"
ACTIVITY="$PKG/com.esrrhs.wifichat.MainActivity"
SERVICE="$PKG/com.esrrhs.wifichat.service.WifiChatService"
HOST_DIR="${HOST_DIR:-$ROOT/.wifichat-mock-air}"
GUEST_DIR="${GUEST_DIR:-/data/local/tmp/wifichat-air}"
FS_PORT="${FS_PORT:-17832}"
FS_ADDR="10.0.2.2:${FS_PORT}"
AVD_A="${AVD_A:-wifichat_ci_a}"
AVD_B="${AVD_B:-wifichat_ci_b}"
SYS_IMAGE="${SYS_IMAGE:-system-images;android-34;google_apis;x86_64}"
DEVICE="${DEVICE:-pixel_6}"
APK="${APK:-$ROOT/android/app/build/outputs/apk/debug/app-debug.apk}"
SERIAL_A="${SERIAL_A:-emulator-5554}"
SERIAL_B="${SERIAL_B:-emulator-5556}"
BOOT_EMULATORS="${BOOT_EMULATORS:-1}"
MEM="${EMULATOR_MEMORY:-1536}"
# Both emulators must share the same room key: the app auto-generates a random
# 128-bit key when none is supplied, and Hello/chat frames are sealed with it.
SHARED_KEY="${SHARED_KEY:-ci-mock-shared-room}"

log() { printf '>> %s\n' "$*" >&2; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

need_kvm() {
  if [[ -e /dev/kvm ]]; then
    if [[ ! -r /dev/kvm || ! -w /dev/kvm ]]; then
      if command -v sudo >/dev/null; then
        sudo chmod 666 /dev/kvm 2>/dev/null || true
      fi
    fi
  fi
  [[ -r /dev/kvm && -w /dev/kvm ]]
}

# Keep avdmanager and the emulator on one AVD directory. See
# android/scripts/ci_boardsrv_emulator_pair.sh (pin_avd_home) for why.
pin_avd_home() {
  export ANDROID_AVD_HOME="${ANDROID_AVD_HOME:-$HOME/.android/avd}"
  mkdir -p "$ANDROID_AVD_HOME"
}

ensure_avd() {
  local name="$1"
  local ini
  pin_avd_home
  ini="$ANDROID_AVD_HOME/${name}.ini"
  if [[ -f "$ini" ]] && "$EMULATOR" -list-avds 2>/dev/null | grep -qx "$name"; then
    log "reusing AVD $name ($ini)"
    return 0
  fi
  [[ -n "$AVDMANAGER" && -x "$AVDMANAGER" ]] || die "avdmanager not found; cannot create $name (SDK=$SDK)"
  if [[ -n "$SDKMANAGER" ]] && ! "$SDKMANAGER" --list_installed 2>/dev/null | grep -q "system-images;android-34;google_apis;x86_64"; then
    yes | "$SDKMANAGER" --install "$SYS_IMAGE" || true
  fi
  log "creating AVD $name image=$SYS_IMAGE device=$DEVICE in $ANDROID_AVD_HOME"
  if ! echo no | "$AVDMANAGER" create avd -n "$name" -k "$SYS_IMAGE" -d "$DEVICE" --force; then
    log "device $DEVICE failed, retrying without a hardware profile"
    echo no | "$AVDMANAGER" create avd -n "$name" -k "$SYS_IMAGE" --force \
      || die "avdmanager failed to create $name"
  fi
  if [[ ! -f "$ini" ]]; then
    log "AVD ini missing at $ini; searching"
    find "$HOME/.android" "${ANDROID_SDK_HOME:-/nonexistent}" "${ANDROID_SDK_ROOT:-/nonexistent}" \
      -name "${name}.ini" 2>/dev/null || true
    die "AVD $name was not created at $ini (ANDROID_AVD_HOME=$ANDROID_AVD_HOME)"
  fi
  if ! "$EMULATOR" -list-avds 2>/dev/null | grep -qx "$name"; then
    die "emulator does not list AVD $name after create (ANDROID_AVD_HOME=$ANDROID_AVD_HOME)"
  fi
}

boot_emulator() {
  local name="$1" port="$2"
  local serial="emulator-$port"
  if "$ADB" devices | grep -q "^${serial}[[:space:]]"; then
    log "reusing $serial"
    echo "$serial"
    return 0
  fi
  command -v "$EMULATOR" >/dev/null || die "emulator binary not found: $EMULATOR"
  rm -f "$HOME/.android/avd/${name}.avd/"*.lock
  log "booting $name on port $port (accel=${ACCEL:-on} gpu=swiftshader)"
  if [[ "${ACCEL:-on}" == "off" ]]; then
    export ANDROID_I_WANT_MY_TCG=yes
  fi
  # Same flags as ci_boardsrv_emulator_pair.sh: swiftshader, optional KVM,
  # and -feature -Vulkan. Bare wait-for-device can hang forever if the
  # guest never appears, so wrap it in timeout(1).
  "$EMULATOR" -avd "$name" -port "$port" -no-window -no-audio -no-boot-anim \
    -gpu swiftshader -accel "${ACCEL:-on}" \
    -no-snapshot-load -no-snapshot-save \
    -memory "$MEM" -cores 2 \
    -camera-back none -camera-front none \
    -feature -Vulkan \
    >/tmp/emulator-"$name".log 2>&1 &
  echo $! > /tmp/emulator-"$name".pid
  local i=0 boot
  while (( i < 120 )); do
    if [[ -f /tmp/emulator-"$name".pid ]] && ! kill -0 "$(cat /tmp/emulator-"$name".pid)" 2>/dev/null; then
      die "emulator $name exited early (see /tmp/emulator-$name.log)"
    fi
    timeout 5 "$ADB" -s "$serial" wait-for-device >/dev/null 2>&1 || true
    boot="$("$ADB" -s "$serial" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r')"
    if [[ "$boot" == "1" ]]; then
      log "$serial booted"
      echo "$serial"
      return 0
    fi
    sleep 2
    i=$((i + 1))
  done
  die "emulator $name did not boot in time (see /tmp/emulator-$name.log)"
}

wake() {
  "$ADB" -s "$1" shell "input keyevent 82; wm dismiss-keyguard" >/dev/null 2>&1 || true
}

ui_texts() {
  local serial="$1"
  local dest="/tmp/ui-${serial}.xml"
  timeout 25 "$ADB" -s "$serial" shell uiautomator dump /sdcard/ui.xml >/dev/null 2>&1 || true
  timeout 15 "$ADB" -s "$serial" pull /sdcard/ui.xml "$dest" >/dev/null 2>&1 || true
  python3 - "$dest" << 'PY'
import re,sys
p=sys.argv[1]
try:
    t=open(p,errors="replace").read()
except FileNotFoundError:
    sys.exit(0)
for x in re.findall(r'text="([^"]*)"', t):
    if x:
        print(x)
PY
}

has_text() {
  local serial="$1" needle="$2"
  ui_texts "$serial" | grep -F -q -- "$needle"
}

wait_text() {
  local serial="$1" needle="$2" secs="${3:-30}"
  local i=0
  while (( i < secs )); do
    if has_text "$serial" "$needle"; then
      return 0
    fi
    sleep 1
    i=$((i + 1))
  done
  log "UI dump for $serial:"
  ui_texts "$serial" || true
  die "$serial did not show: $needle"
}

tap_label() {
  local serial="$1" label="$2"
  "$ADB" -s "$serial" shell uiautomator dump /sdcard/ui.xml >/dev/null 2>&1 || true
  "$ADB" -s "$serial" pull /sdcard/ui.xml /tmp/tap.xml >/dev/null 2>&1 || true
  local xy
  xy="$(python3 - "$label" << 'PY'
import re,sys
label=sys.argv[1]
t=open("/tmp/tap.xml",errors="replace").read()
for m in re.finditer(r"<node[^>]+>", t):
    s=m.group(0)
    def attr(k):
        mm=re.search(k+r'="([^"]*)"', s)
        return mm.group(1) if mm else ""
    if attr("text")==label or attr("content-desc")==label:
        mm=re.search(r"\[(\d+),(\d+)\]\[(\d+),(\d+)\]", attr("bounds"))
        if mm:
            x1,y1,x2,y2=map(int,mm.groups())
            print((x1+x2)//2, (y1+y2)//2)
            break
PY
)"
  [[ -n "$xy" ]] || die "cannot tap $label on $serial"
  # shellcheck disable=SC2086
  "$ADB" -s "$serial" shell input tap $xy
}

mount_share() {
  local serial="$1"
  "$ADB" -s "$serial" root >/dev/null 2>&1 || true
  # adb root restarts adbd; a bare wait-for-device hangs forever on a bad serial.
  timeout 20 "$ADB" -s "$serial" wait-for-device >/dev/null 2>&1 \
    || die "adb wait-for-device timed out after root on $serial"
  sleep 1
  timeout 20 "$ADB" -s "$serial" wait-for-device >/dev/null 2>&1 \
    || die "adb wait-for-device timed out after root on $serial"
  "$ADB" -s "$serial" push "$ROOT/bin/mockairfs" /data/local/tmp/mockairfs >/dev/null
  "$ADB" -s "$serial" shell "su 0 sh -c '
    setenforce 0 >/dev/null 2>&1 || true
    killall -9 mockairfs >/dev/null 2>&1 || true
    umount -l $GUEST_DIR >/dev/null 2>&1 || true
    mkdir -p $GUEST_DIR
    chmod 777 $GUEST_DIR
    chmod 666 /dev/fuse 2>/dev/null || true
    chmod 755 /data/local/tmp/mockairfs
    nohup /data/local/tmp/mockairfs mount -addr $FS_ADDR $GUEST_DIR >/data/local/tmp/mockairfs.log 2>&1 &
  '"
  local i=0
  while (( i < 25 )); do
    if "$ADB" -s "$serial" shell "su 0 sh -c 'echo probe > $GUEST_DIR/.probe && rm -f $GUEST_DIR/.probe'" >/dev/null 2>&1; then
      log "mounted $GUEST_DIR on $serial"
      return 0
    fi
    sleep 0.4
    i=$((i + 1))
  done
  "$ADB" -s "$serial" shell "cat /data/local/tmp/mockairfs.log; mount | grep fuse || true" || true
  die "failed to mount shared folder on $serial"
}

grant_perms() {
  local serial="$1"
  for perm in \
    android.permission.ACCESS_FINE_LOCATION \
    android.permission.ACCESS_COARSE_LOCATION \
    android.permission.NEARBY_WIFI_DEVICES \
    android.permission.POST_NOTIFICATIONS; do
    "$ADB" -s "$serial" shell pm grant "$PKG" "$perm" >/dev/null 2>&1 || true
  done
}

launch_mock() {
  local serial="$1" nick="$2" key="${3:-$SHARED_KEY}"
  wake "$serial"
  "$ADB" -s "$serial" install -r -t "$APK" >/dev/null
  "$ADB" -s "$serial" shell pm clear "$PKG" >/dev/null 2>&1 || true
  grant_perms "$serial"
  "$ADB" -s "$serial" logcat -c || true
  # Quote the entire device command so extras survive the remote shell.
  # Always pass a shared room key: without it each app invents its own and
  # mutual discovery / chat stay at peers 0 / rx 0.
  "$ADB" -s "$serial" shell "am start -n $ACTIVITY --ez mock true --es nick '$nick' --es key '$key' --es mock_id '$nick' --es mock_dir '$GUEST_DIR'"
}

start_link() {
  local serial="$1" nick="$2" key="${3:-}"
  # Use start-service, not start-foreground-service: the latter can crash
  # the app on the emulator (startForeground timeout) and background the UI.
  "$ADB" -s "$serial" shell "am start-service -n $SERVICE -a com.esrrhs.wifichat.START --es nick '$nick' --es key '$key' --ez mock true --es mock_dir '$GUEST_DIR' --es mock_id '$nick'" >/dev/null
}

mock_send() {
  local serial="$1" text="$2"
  # Text is wrapped in single quotes; callers must not put quotes in messages.
  "$ADB" -s "$serial" shell "am start-service -n $SERVICE -a com.esrrhs.wifichat.MOCK_SEND --es text '$text'" >/dev/null
}

mock_send_file() {
  local serial="$1" path="$2" peer="${3:-}"
  "$ADB" -s "$serial" shell "am start-service -n $SERVICE -a com.esrrhs.wifichat.MOCK_SEND_FILE --es file '$path' --es peer '$peer'" >/dev/null
}

screencap() {
  local serial="$1" dest="$2"
  mkdir -p "$(dirname "$dest")"
  "$ADB" -s "$serial" shell screencap -p /sdcard/wifichat-shot.png >/dev/null || return 0
  "$ADB" -s "$serial" pull /sdcard/wifichat-shot.png "$dest" >/dev/null || {
    log "screenshot $dest skipped (pull failed)"
    return 0
  }
  log "screenshot $dest"
}

# ---- build ---------------------------------------------------------------
if [[ ! -x "$ROOT/bin/mockairfs" ]]; then
  log "building mockairfs"
  make mockairfs
fi
if [[ ! -f "$APK" || "${REBUILD:-0}" == "1" ]]; then
  log "building debug APK"
  if [[ ! -f "$ROOT/android/app/libs/wifichat.aar" ]]; then
    bash android/scripts/build_mobile.sh
  fi
  (cd android && ./gradlew :app:assembleDebug)
fi
[[ -f "$APK" ]] || die "APK missing: $APK"

# ---- folder server -------------------------------------------------------
mkdir -p "$HOST_DIR"
chmod 777 "$HOST_DIR" 2>/dev/null || true
find "$HOST_DIR" -maxdepth 1 -type f -delete 2>/dev/null || true
if command -v lsof >/dev/null && lsof -iTCP:"$FS_PORT" -sTCP:LISTEN >/dev/null 2>&1; then
  log "reusing mockairfs on $FS_PORT"
else
  log "starting mockairfs serve dir=$HOST_DIR"
  "$ROOT/bin/mockairfs" serve -dir "$HOST_DIR" -listen "0.0.0.0:${FS_PORT}" >/tmp/mockairfs.log 2>&1 &
  echo $! > /tmp/mockairfs.pid
  sleep 0.3
fi

# ---- emulators -----------------------------------------------------------
if [[ "$BOOT_EMULATORS" == "1" ]]; then
  if [[ -n "${EMU_ACCEL:-}" ]]; then
    ACCEL="$EMU_ACCEL"
  elif need_kvm; then
    ACCEL=on
  else
    ACCEL=off
    log "WARNING: /dev/kvm not usable; falling back to TCG"
  fi
  export ACCEL
  if [[ "$ACCEL" == "off" ]]; then
    export ANDROID_I_WANT_MY_TCG=yes
  fi
  pin_avd_home
  log "ANDROID_AVD_HOME=$ANDROID_AVD_HOME avdmanager=${AVDMANAGER:-missing} accel=$ACCEL"
  ensure_avd "$AVD_A"
  ensure_avd "$AVD_B"
  SERIAL_A="$(boot_emulator "$AVD_A" 5554)"
  SERIAL_B="$(boot_emulator "$AVD_B" 5556)"
  case "$SERIAL_A$SERIAL_B" in
    emulator-[0-9]*emulator-[0-9]*) ;;
    *) die "unexpected emulator serials: A='$SERIAL_A' B='$SERIAL_B'" ;;
  esac
fi
log "devices: $SERIAL_A $SERIAL_B"

mount_share "$SERIAL_A"
mount_share "$SERIAL_B"

launch_mock "$SERIAL_A" "alice" "$SHARED_KEY"
launch_mock "$SERIAL_B" "bob" "$SHARED_KEY"
sleep 4

log "waiting for mutual discovery (shared encrypted room)"
wait_text "$SERIAL_A" "peers 1" 40
wait_text "$SERIAL_B" "peers 1" 40
log "PASS: mutual heartbeat discovery"

ROOM_A="room from alice $(date +%s)"
ROOM_B="room from bob $(date +%s)"
mock_send "$SERIAL_A" "$ROOM_A"
sleep 6
wait_text "$SERIAL_B" "$ROOM_A" 25
mock_send "$SERIAL_B" "$ROOM_B"
sleep 6
wait_text "$SERIAL_A" "$ROOM_B" 25
log "PASS: encrypted room chat both directions"

ALT_KEY="room-sun"
ROOM_MSG="room hello from alice $(date +%s)"
WRONG_MSG="room moon from bob $(date +%s)"
start_link "$SERIAL_A" "alice" "$ALT_KEY"
start_link "$SERIAL_B" "bob" "$ALT_KEY"
sleep 5
wait_text "$SERIAL_A" "peers 1" 30
wait_text "$SERIAL_B" "peers 1" 30
mock_send "$SERIAL_A" "$ROOM_MSG"
sleep 8
wake "$SERIAL_A"; wake "$SERIAL_B"
tap_label "$SERIAL_A" "Room" || true
tap_label "$SERIAL_B" "Room" || true
sleep 1
wait_text "$SERIAL_B" "$ROOM_MSG" 20
# Bob leaves the room (different passphrase) and must not see a new sun message.
start_link "$SERIAL_B" "bob" "room-moon"
sleep 4
mock_send "$SERIAL_B" "$WRONG_MSG"
sleep 8
tap_label "$SERIAL_A" "Room" || true
if has_text "$SERIAL_A" "$WRONG_MSG"; then
  die "room-moon message leaked into alice's room-sun UI"
fi
log "PASS: room message with same passphrase; different passphrase did not leak"

# Rejoin the shared encrypted room (empty key is refused by the app) so DMs
# can be sent after rediscovery.
start_link "$SERIAL_A" "alice" "$SHARED_KEY"
start_link "$SERIAL_B" "bob" "$SHARED_KEY"
sleep 5
wait_text "$SERIAL_A" "peers 1" 30
wait_text "$SERIAL_B" "peers 1" 30
DM_MSG="dm only from alice $(date +%s)"
mock_send "$SERIAL_A" "@bob $DM_MSG"
sleep 8
wake "$SERIAL_B"
tap_label "$SERIAL_B" "Room" || true
sleep 1
if has_text "$SERIAL_B" "$DM_MSG"; then
  die "DM leaked into bob's Room tab"
fi
tap_label "$SERIAL_B" "DM" || true
sleep 1
# DM tab may require selecting the peer; also accept the message anywhere in the
# dump after opening DM, or in logcat.
if has_text "$SERIAL_B" "$DM_MSG"; then
  log "PASS: DM arrived and did not leak to Room"
else
  if "$ADB" -s "$SERIAL_B" logcat -d | grep -F -q "$DM_MSG"; then
    log "PASS: DM arrived in logcat and did not leak to Room"
  else
    ui_texts "$SERIAL_B" || true
    die "DM did not arrive on bob"
  fi
fi

# Small room file via the service hook (file picker is too heavy here).
# Stay on the shared encrypted room so the broadcast is sealed with SHARED_KEY.
start_link "$SERIAL_A" "alice" "$SHARED_KEY"
start_link "$SERIAL_B" "bob" "$SHARED_KEY"
sleep 5
wait_text "$SERIAL_A" "peers 1" 30
wait_text "$SERIAL_B" "peers 1" 30
FILE_NAME="mock-block-$(date +%s).bin"
FILE_PATH="/data/local/tmp/$FILE_NAME"
"$ADB" -s "$SERIAL_A" shell "dd if=/dev/urandom of=$FILE_PATH bs=1024 count=4 && chmod 644 $FILE_PATH && ls -l $FILE_PATH"
mock_send_file "$SERIAL_A" "$FILE_PATH"
# 4 KiB over 255-byte mock frames plus handshake/repair is often 20–40s.
# A single 10s sleep failed CI with the transfer still at 90% (ETA 2s).
FILE_WAIT="${FILE_WAIT:-60}"
wake "$SERIAL_A"; wake "$SERIAL_B"
tap_label "$SERIAL_B" "Room" || true
file_arrived=0
file_via=""
i=0
while (( i < FILE_WAIT )); do
  if "$ADB" -s "$SERIAL_B" logcat -d 2>/dev/null | grep -F -q "$FILE_NAME"; then
    file_arrived=1
    file_via="logcat"
    break
  fi
  # UI dumps are slower and can ANR; check every few seconds only.
  if (( i % 6 == 0 )) && has_text "$SERIAL_B" "$FILE_NAME"; then
    file_arrived=1
    file_via="UI"
    break
  fi
  sleep 2
  i=$((i + 2))
done
if [[ "$file_arrived" == "1" ]]; then
  log "PASS: room file arrived in bob's $file_via"
else
  ui_texts "$SERIAL_B" || true
  die "file $FILE_NAME did not arrive on bob after ${FILE_WAIT}s"
fi
# GitHub runners have no /workspace; keep local default but fall back to /tmp.
SHOT_DIR="${SHOT_DIR:-${RUNNER_TEMP:-/tmp}}"
screencap "$SERIAL_A" "$SHOT_DIR/wifichat-emu-alice-file.png"
screencap "$SERIAL_B" "$SHOT_DIR/wifichat-emu-bob-file.png"

log "SUCCESS: dual-emulator shared-folder checks passed"
