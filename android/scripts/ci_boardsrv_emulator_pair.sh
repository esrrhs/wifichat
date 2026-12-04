#!/usr/bin/env bash
# Optional local check: two Android emulators chat over a host boardsrv via TCP.
# Not run by default in GitHub Actions (heavy, needs KVM, overlaps the CLI/web
# boardsrv e2e that already covers the same engine and protocol).
#
# Requires: JDK 17, Android SDK/NDK, /dev/kvm, a debug APK (make android-apk).
# The emulators reach the host server at 10.0.2.2:<port>.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

SDK="${ANDROID_SDK_ROOT:-${ANDROID_HOME:-$HOME/Android/Sdk}}"
export ANDROID_SDK_ROOT="$SDK"
export ANDROID_HOME="$SDK"
ADB="${ADB:-$SDK/platform-tools/adb}"
EMULATOR="${EMULATOR:-$SDK/emulator/emulator}"

PKG="com.esrrhs.wifichat.debug"
ACTIVITY="$PKG/com.esrrhs.wifichat.MainActivity"
SERVICE="$PKG/com.esrrhs.wifichat.service.WifiChatService"
APK="${APK:-$ROOT/android/app/build/outputs/apk/debug/app-debug.apk}"
AVD_A="${AVD_A:-wifichat_api34}"
AVD_B="${AVD_B:-wifichat_api34_b}"
SERIAL_A="${SERIAL_A:-emulator-5554}"
SERIAL_B="${SERIAL_B:-emulator-5556}"
BOOT_EMULATORS="${BOOT_EMULATORS:-1}"
KEEP_EMULATORS="${KEEP_EMULATORS:-0}"
MEM="${EMULATOR_MEMORY:-1536}"
LISTEN_PORT="${LISTEN_PORT:-17480}"
HOST_LISTEN="${HOST_LISTEN:-0.0.0.0:${LISTEN_PORT}}"
EMU_SERVER="${EMU_SERVER:-10.0.2.2:${LISTEN_PORT}}"
ROOM="${ROOM:-e2e}"
KEY="${KEY:-e2e-boardsrv-key}"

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

boot_emulator() {
  local name="$1" port="$2"
  local serial="emulator-$port"
  if "$ADB" devices | grep -q "^${serial}[[:space:]]device"; then
    log "reusing $serial"
    echo "$serial"
    return 0
  fi
  command -v "$EMULATOR" >/dev/null || die "emulator binary not found: $EMULATOR"
  "$EMULATOR" -list-avds 2>/dev/null | grep -qx "$name" || die "AVD $name not found; create it or set AVD_A/AVD_B"
  log "booting $name on port $port"
  "$EMULATOR" -avd "$name" -port "$port" -no-window -no-audio -no-boot-anim \
    -gpu swiftshader_indirect -no-snapshot -memory "$MEM" \
    -cores 2 >/tmp/emulator-tcp-"$name".log 2>&1 &
  echo $! > /tmp/emulator-tcp-"$name".pid
  local i=0
  while (( i < 120 )); do
    if ! kill -0 "$(cat /tmp/emulator-tcp-"$name".pid 2>/dev/null)" 2>/dev/null; then
      die "emulator $name exited early (see /tmp/emulator-tcp-$name.log)"
    fi
    # timeout: wait-for-device has no built-in deadline and can hang if adb never comes online.
    timeout 5 "$ADB" -s "$serial" wait-for-device >/dev/null 2>&1 || true
    local boot
    boot="$("$ADB" -s "$serial" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r')"
    if [[ "$boot" == "1" ]]; then
      echo "$serial"
      return 0
    fi
    sleep 2
    i=$((i + 1))
  done
  die "emulator $name did not boot in time (see /tmp/emulator-tcp-$name.log)"
}

wake() {
  "$ADB" -s "$1" shell "input keyevent 82; wm dismiss-keyguard" >/dev/null 2>&1 || true
}

ui_texts() {
  local serial="$1"
  local dest="/tmp/ui-tcp-${serial}.xml"
  "$ADB" -s "$serial" shell uiautomator dump /sdcard/ui.xml >/dev/null 2>&1 || true
  "$ADB" -s "$serial" pull /sdcard/ui.xml "$dest" >/dev/null 2>&1 || true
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
  local serial="$1" needle="$2" secs="${3:-40}"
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
  "$ADB" -s "$serial" pull /sdcard/ui.xml /tmp/tap-tcp.xml >/dev/null 2>&1 || true
  local xy
  xy="$(python3 - "$label" << 'PY'
import re,sys
label=sys.argv[1]
t=open("/tmp/tap-tcp.xml",errors="replace").read()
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
  [[ -n "$xy" ]] || return 1
  # shellcheck disable=SC2086
  "$ADB" -s "$serial" shell input tap $xy
}

grant_perms() {
  local serial="$1"
  for perm in \
    android.permission.ACCESS_FINE_LOCATION \
    android.permission.ACCESS_COARSE_LOCATION \
    android.permission.NEARBY_WIFI_DEVICES \
    android.permission.POST_NOTIFICATIONS \
    android.permission.INTERNET; do
    "$ADB" -s "$serial" shell pm grant "$PKG" "$perm" >/dev/null 2>&1 || true
  done
}

launch_tcp() {
  local serial="$1" nick="$2"
  wake "$serial"
  "$ADB" -s "$serial" install -r -t "$APK" >/dev/null
  "$ADB" -s "$serial" shell pm clear "$PKG" >/dev/null 2>&1 || true
  grant_perms "$serial"
  "$ADB" -s "$serial" logcat -c || true
  "$ADB" -s "$serial" shell "am start -n $ACTIVITY --es nick '$nick' --es key '$KEY'"
}

start_tcp() {
  local serial="$1" nick="$2"
  "$ADB" -s "$serial" shell "am start-service -n $SERVICE -a com.esrrhs.wifichat.START --es nick '$nick' --es key '$KEY' --es transport tcp --es tcp_server '$EMU_SERVER' --es tcp_room '$ROOM'" >/dev/null
}

send_text() {
  local serial="$1" text="$2"
  "$ADB" -s "$serial" shell "am start-service -n $SERVICE -a com.esrrhs.wifichat.SEND --es text '$text'" >/dev/null
}

cleanup() {
  local ec=$?
  if [[ -n "${SRV_PID:-}" ]]; then kill "$SRV_PID" 2>/dev/null || true; fi
  if [[ "$KEEP_EMULATORS" != "1" && "$BOOT_EMULATORS" == "1" ]]; then
    if [[ -f /tmp/emulator-tcp-${AVD_A}.pid ]]; then kill "$(cat /tmp/emulator-tcp-${AVD_A}.pid)" 2>/dev/null || true; fi
    if [[ -f /tmp/emulator-tcp-${AVD_B}.pid ]]; then kill "$(cat /tmp/emulator-tcp-${AVD_B}.pid)" 2>/dev/null || true; fi
  fi
  if [[ $ec -ne 0 ]]; then
    log "---- boardsrv log ----"
    cat /tmp/boardsrv-emu.log 2>/dev/null || true
  fi
  exit $ec
}
trap cleanup EXIT INT TERM

[[ -f "$APK" ]] || die "APK missing: $APK (run make android-apk, and set JAVA_HOME to JDK 17)"
[[ -x "$ROOT/bin/boardsrv" ]] || { log "building boardsrv"; make build; }

log "starting boardsrv on $HOST_LISTEN (emulators use $EMU_SERVER)"
"$ROOT/bin/boardsrv" -listen "$HOST_LISTEN" -frame-len 255 -max-members 8 >/tmp/boardsrv-emu.log 2>&1 &
SRV_PID=$!
sleep 0.3
kill -0 "$SRV_PID" 2>/dev/null || die "boardsrv failed to start"
curl -fsS "http://127.0.0.1:${LISTEN_PORT}/healthz" >/dev/null || die "boardsrv HTTP not responding"

if [[ "$BOOT_EMULATORS" == "1" ]]; then
  need_kvm || die "/dev/kvm is not usable; cannot boot emulators on this host"
  SERIAL_A="$(boot_emulator "$AVD_A" 5554)"
  SERIAL_B="$(boot_emulator "$AVD_B" 5556)"
fi
log "devices: $SERIAL_A $SERIAL_B"

launch_tcp "$SERIAL_A" "alice"
launch_tcp "$SERIAL_B" "bob"
sleep 3
start_tcp "$SERIAL_A" "alice"
start_tcp "$SERIAL_B" "bob"
sleep 4
wake "$SERIAL_A"; wake "$SERIAL_B"
tap_label "$SERIAL_A" "Room" || true
tap_label "$SERIAL_B" "Room" || true

MSG_AB="emu-alice-to-bob-$(date +%s)"
MSG_BA="emu-bob-to-alice-$(date +%s)"
log "alice -> bob: $MSG_AB"
send_text "$SERIAL_A" "$MSG_AB"
sleep 3
wake "$SERIAL_B"
tap_label "$SERIAL_B" "Room" || true
wait_text "$SERIAL_B" "$MSG_AB" 40
log "PASS: bob's emulator received alice's message"

log "bob -> alice: $MSG_BA"
send_text "$SERIAL_B" "$MSG_BA"
sleep 3
wake "$SERIAL_A"
tap_label "$SERIAL_A" "Room" || true
wait_text "$SERIAL_A" "$MSG_BA" 40
log "PASS: alice's emulator received bob's message (dual emulator TCP chat)"

# Boards tab should list both writers once frames are published.
tap_label "$SERIAL_A" "Boards" || true
sleep 2
if has_text "$SERIAL_A" "rev " || has_text "$SERIAL_A" "B  hex" || ui_texts "$SERIAL_A" | grep -E -q 'rev |board'; then
  log "PASS: alice Boards tab shows live board data"
else
  log "NOTE: could not confirm Boards tab text on alice (chat path already passed)"
  ui_texts "$SERIAL_A" || true
fi

log "PASS: dual-emulator boardsrv TCP chat"
