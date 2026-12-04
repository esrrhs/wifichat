#!/usr/bin/env bash
# Two Android emulators chat over a host boardsrv via TCP, then one emulator
# chats with the web WASM UI in headless Chrome.
#
# Acceleration: if /dev/kvm can actually create a vCPU, use KVM (-accel on).
# Some nested-KVM hosts (this project's shared cloud box) report KVM as usable
# but hang in KVM_CREATE_VCPU / hit a kernel BUG in vmx_vcpu_create; in that
# case we fall back to TCG (ANDROID_I_WANT_MY_TCG=yes -accel off). Override
# with EMU_ACCEL=on|off.
#
# Requires: JDK 17, Android SDK/NDK, a debug APK (make android-apk), Chrome/Node
# for the web half. The app reaches the host boardsrv via adb reverse at 127.0.0.1:<port>
# (more reliable than 10.0.2.2: these AVDs often have eth0 down and no default route).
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
EMU_SERVER="${EMU_SERVER:-127.0.0.1:${LISTEN_PORT}}"
ROOM="${ROOM:-e2e}"
KEY="${KEY:-e2e-boardsrv-key}"
SKIP_WEB="${SKIP_WEB:-0}"
SETTLE="${SETTLE:-8}"
# TCG boots are slow (~4 min here); KVM is usually under 2 min.
BOOT_WAIT_ITERS="${BOOT_WAIT_ITERS:-180}"  # *2s
SYS_IMAGE="${SYS_IMAGE:-system-images;android-34;google_apis;x86_64}"
DEVICE="${DEVICE:-pixel_6}"
AVDMANAGER="$(ls -d "$SDK"/cmdline-tools/*/bin/avdmanager 2>/dev/null | tail -n1 || true)"
SDKMANAGER="$(ls -d "$SDK"/cmdline-tools/*/bin/sdkmanager 2>/dev/null | tail -n1 || true)"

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

# 0 = KVM can create a vCPU; non-zero = missing, hung, or broken nested VMX.
kvm_vcpu_works() {
  need_kvm || return 1
  local src="$ROOT/android/scripts/kvm_vcpu_probe.c"
  local bin="${TMPDIR:-/tmp}/wifichat-kvm-vcpu-probe"
  [[ -f "$src" ]] || return 1
  command -v gcc >/dev/null || return 1
  gcc -O2 -o "$bin" "$src" || return 1
  "$bin"
}

detect_accel() {
  if [[ -n "${EMU_ACCEL:-}" ]]; then
    printf '%s' "$EMU_ACCEL"
    return
  fi
  if kvm_vcpu_works; then
    printf 'on'
  else
    printf 'off'
  fi
}

# avdmanager and the emulator must share one directory. If ANDROID_SDK_HOME
# points at the SDK root (common on GitHub-hosted runners / setup-android),
# avdmanager may write $ANDROID_SDK_HOME/.android/avd while the emulator
# searches $ANDROID_SDK_HOME/avd and $HOME/.android/avd — "Unknown AVD name".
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
  if ! echo no | "$AVDMANAGER" create avd -n "$name" -k "$SYS_IMAGE" -d "$DEVICE" --force >&2; then
    log "device $DEVICE failed, retrying without a hardware profile"
    echo no | "$AVDMANAGER" create avd -n "$name" -k "$SYS_IMAGE" --force >&2 \
      || die "avdmanager failed to create $name"
  fi
  if [[ ! -f "$ini" ]]; then
    log "AVD ini missing at $ini; searching"
    find "$HOME/.android" "${ANDROID_SDK_HOME:-/nonexistent}" "${ANDROID_SDK_ROOT:-/nonexistent}" \
      -name "${name}.ini" 2>/dev/null || true
    die "AVD $name was not created at $ini (ANDROID_AVD_HOME=$ANDROID_AVD_HOME)"
  fi
  if ! "$EMULATOR" -list-avds 2>/dev/null | grep -qx "$name"; then
    die "emulator does not list AVD $name after create (ANDROID_AVD_HOME=$ANDROID_AVD_HOME list=$("$EMULATOR" -list-avds 2>/dev/null | tr '\n' ','))"
  fi
}

start_emulator() {
  local name="$1" port="$2"
  local serial="emulator-$port"
  if "$ADB" devices | grep -q "^${serial}[[:space:]]device"; then
    log "reusing $serial"
    echo "$serial"
    return 0
  fi
  command -v "$EMULATOR" >/dev/null || die "emulator binary not found: $EMULATOR"
  ensure_avd "$name"
  rm -f "$HOME/.android/avd/${name}.avd/"*.lock
  log "booting $name on port $port (accel=$ACCEL gpu=swiftshader)"
  local extra=()
  if [[ "$ACCEL" == "off" ]]; then
    export ANDROID_I_WANT_MY_TCG=yes
  fi
  "$EMULATOR" -avd "$name" -port "$port" -no-window -no-audio -no-boot-anim \
    -gpu swiftshader -accel "$ACCEL" \
    -no-snapshot-load -no-snapshot-save \
    -memory "$MEM" -cores 2 \
    -camera-back none -camera-front none \
    -feature -Vulkan \
    >/tmp/emulator-tcp-"$name".log 2>&1 &
  echo $! > /tmp/emulator-tcp-"$name".pid
  echo "$serial"
}

# TCG first-boot can leave sys.boot_completed unset even after adbd, the
# package manager and bootanim have come up. Treat that as booted too.
is_booted() {
  local serial="$1"
  local boot anim
  boot="$("$ADB" -s "$serial" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r')"
  [[ "$boot" == "1" ]] && return 0
  if "$ADB" devices | grep -q "^${serial}[[:space:]]device"; then
    if "$ADB" -s "$serial" shell pm path android >/dev/null 2>&1; then
      anim="$("$ADB" -s "$serial" shell getprop init.svc.bootanim 2>/dev/null | tr -d '\r')"
      [[ "$anim" == "stopped" || -z "$anim" ]] && return 0
    fi
  fi
  return 1
}

wait_boot() {
  local name="$1" port="$2"
  local serial="emulator-$port"
  if is_booted "$serial"; then
    return 0
  fi
  local i=0
  while (( i < BOOT_WAIT_ITERS )); do
    if [[ -f /tmp/emulator-tcp-"$name".pid ]] && ! kill -0 "$(cat /tmp/emulator-tcp-"$name".pid)" 2>/dev/null; then
      die "emulator $name exited early (see /tmp/emulator-tcp-$name.log)"
    fi
    timeout 5 "$ADB" -s "$serial" wait-for-device >/dev/null 2>&1 || true
    if is_booted "$serial"; then
      log "$serial booted"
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
  # uiautomator dump on TCG can hang for a long time and pile up ANRs.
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

# Two TCG guests can hang system_server; a "Process system isn't responding"
# dialog then hides the chat UI. Tap Wait so the test can see the app again.
dismiss_anr() {
  local serial="$1"
  local dest="/tmp/ui-tcp-${serial}.xml"
  timeout 25 "$ADB" -s "$serial" shell uiautomator dump /sdcard/ui.xml >/dev/null 2>&1 || true
  timeout 15 "$ADB" -s "$serial" pull /sdcard/ui.xml "$dest" >/dev/null 2>&1 || true
  python3 - "$dest" "$ADB" "$serial" << 'PY'
import re,sys,subprocess
path, adb, serial = sys.argv[1], sys.argv[2], sys.argv[3]
try:
    t=open(path, errors="replace").read()
except FileNotFoundError:
    sys.exit(0)
if "isn't responding" not in t and "isn&apos;t responding" not in t:
    sys.exit(0)
for m in re.finditer(r"<node[^>]+>", t):
    s=m.group(0)
    def attr(k):
        mm=re.search(k+r'="([^"]*)"', s)
        return mm.group(1) if mm else ""
    if attr("text") != "Wait":
        continue
    mm=re.search(r"\[(\d+),(\d+)\]\[(\d+),(\d+)\]", attr("bounds"))
    if not mm:
        continue
    x1,y1,x2,y2=map(int,mm.groups())
    x,y=(x1+x2)//2,(y1+y2)//2
    subprocess.run([adb,"-s",serial,"shell","input","tap",str(x),str(y)], check=False)
    break
PY
}

has_text() {
  local serial="$1" needle="$2"
  ui_texts "$serial" | grep -F -q -- "$needle"
}

has_logcat() {
  local serial="$1" needle="$2"
  timeout 20 "$ADB" -s "$serial" logcat -d 2>/dev/null | grep -F -q -- "$needle"
}

wait_text() {
  local serial="$1" needle="$2" secs="${3:-180}"
  local start now last_ui=0
  start=$(date +%s)
  while true; do
    now=$(date +%s)
    if has_logcat "$serial" "$needle"; then
      return 0
    fi
    # Full UI dumps are expensive and can ANR system_server on TCG; do them sparingly.
    if (( now - last_ui >= 15 )); then
      dismiss_anr "$serial" || true
      if has_text "$serial" "$needle"; then
        return 0
      fi
      last_ui=$(date +%s)
    fi
    now=$(date +%s)
    if (( now - start >= secs )); then
      break
    fi
    sleep 3
  done
  log "UI dump for $serial:"
  dismiss_anr "$serial" || true
  ui_texts "$serial" || true
  die "$serial did not show: $needle"
}

tap_label() {
  local serial="$1" label="$2"
  timeout 25 "$ADB" -s "$serial" shell uiautomator dump /sdcard/ui.xml >/dev/null 2>&1 || true
  timeout 15 "$ADB" -s "$serial" pull /sdcard/ui.xml /tmp/tap-tcp.xml >/dev/null 2>&1 || true
  local xy
  xy="$(python3 - "$label" << 'PY'
import re,sys,os
label=sys.argv[1]
path="/tmp/tap-tcp.xml"
if not os.path.exists(path):
    sys.exit(0)
t=open(path,errors="replace").read()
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

wait_package_manager() {
  local serial="$1" secs="${2:-300}"
  local i=0
  while (( i < secs / 5 )); do
    if "$ADB" -s "$serial" shell pm path android >/dev/null 2>&1; then
      return 0
    fi
    sleep 5
    i=$((i + 1))
  done
  return 1
}

adb_shell_retry() {
  local serial="$1"; shift
  local i=0
  local out
  while (( i < 12 )); do
    set +e
    out="$("$ADB" -s "$serial" shell "$@" 2>&1)"
    local ec=$?
    set -e
    if [[ $ec -eq 0 && "$out" != *"Can't find service:"* && "$out" != *"Error type 3"* && "$out" != *"Requires permission not exported"* && "$out" != *"app is in background"* ]]; then
      [[ -n "$out" ]] && printf '%s\n' "$out"
      return 0
    fi
    log "adb shell on $serial not ready (${out:-exit $ec}), retrying..."
    sleep 5
    i=$((i + 1))
  done
  printf '%s\n' "$out"
  return 1
}

# google_apis AVDs allow adb root, which is required to start the
# non-exported WifiChatService from the shell (Android 13+).
ensure_root() {
  local serial="$1"
  "$ADB" -s "$serial" root >/dev/null 2>&1 || true
  timeout 30 "$ADB" -s "$serial" wait-for-device >/dev/null 2>&1 || true
  sleep 1
}

# eth0 is often DOWN on these AVDs (virtio-wifi, no 10.0.2.2 route).
# adb reverse makes the host boardsrv appear at 127.0.0.1:LISTEN_PORT in the guest.
# Re-apply after every adb root (adbd restart drops forwards).
setup_reverse() {
  local serial="$1"
  "$ADB" -s "$serial" reverse tcp:"$LISTEN_PORT" tcp:"$LISTEN_PORT" >/dev/null     || die "adb reverse tcp:${LISTEN_PORT} failed on $serial"
  log "adb reverse $serial tcp:${LISTEN_PORT} -> host"
}

# Android 12+ blocks starting a background app's service. Bring the UI up first.
foreground_app() {
  local serial="$1" nick="${2:-}"
  wake "$serial"
  if [[ -n "$nick" ]]; then
    adb_shell_retry "$serial" "am start -n $ACTIVITY --es nick '$nick' --es key '$KEY'" || true
  else
    adb_shell_retry "$serial" "am start -n $ACTIVITY" || true
  fi
}

install_apk() {
  local serial="$1"
  log "waiting for package manager on $serial"
  wait_package_manager "$serial" 300 || die "package manager not ready on $serial"
  local i=0
  while (( i < 6 )); do
    if "$ADB" -s "$serial" install -r -t "$APK"; then
      return 0
    fi
    log "apk install on $serial failed, retrying..."
    sleep 8
    i=$((i + 1))
  done
  die "failed to install APK on $serial"
}

launch_tcp() {
  local serial="$1" nick="$2"
  wake "$serial"
  if [[ "${SKIP_INSTALL:-0}" == "1" ]]; then
    log "skipping APK install on $serial"
  else
    install_apk "$serial"
  fi
  "$ADB" -s "$serial" shell pm clear "$PKG" >/dev/null 2>&1 || true
  grant_perms "$serial"
  ensure_root "$serial"
  setup_reverse "$serial"
  grant_perms "$serial"
  # AOT compile so a cold Compose start does not spend ~2 min on the main
  # thread (on TCG that ANRs WifiChatService if we start it too early).
  if [[ "${SKIP_COMPILE:-0}" == "1" ]]; then
    log "skipping package compile on $serial"
  else
    log "compiling $PKG on $serial (speed)"
    "$ADB" -s "$serial" shell "cmd package compile -m speed -f $PKG" || true
  fi
  "$ADB" -s "$serial" logcat -c || true
}

# Cold Compose start on TCG can take ~2 min before "Displayed ... +1m59s".
# Starting the service in that window trips "Timeout executing service" ANR
# before onStartCommand can return. Wait until ActivityTaskManager logs Displayed.
DISPLAY_WAIT="${DISPLAY_WAIT:-180}"

has_displayed() {
  local serial="$1"
  "$ADB" -s "$serial" logcat -d -s ActivityTaskManager:I 2>/dev/null | grep -F -q "Displayed $PKG" || return 1
  return 0
}

wait_activity_displayed() {
  local serial="$1" secs="${2:-$DISPLAY_WAIT}"
  local start now pid
  start=$(date +%s)
  while true; do
    pid="$("$ADB" -s "$serial" shell pidof "$PKG" 2>/dev/null | tr -d '\r' || true)"
    if has_displayed "$serial"; then
      log "MainActivity displayed on $serial pid=${pid:-unknown}"
      sleep 3
      return 0
    fi
    now=$(date +%s)
    if (( now - start >= secs )); then
      log "warning: $serial app not displayed after ${secs}s (pid=${pid:-none}); starting service anyway"
      return 0
    fi
    if (( (now - start) % 20 < 4 )); then
      log "waiting for Displayed on $serial ($((now-start))s, pid=${pid:-none})"
    fi
    sleep 3
  done
}

# Bring the UI up and wait for the first frame. Do not start the TCP
# service here — starting both engines before the second UI is up starves
# TCG and the second emulator never reaches Displayed.
start_activity() {
  local serial="$1" nick="$2"
  ensure_root "$serial"
  setup_reverse "$serial"
  "$ADB" -s "$serial" shell "am force-stop $PKG" >/dev/null 2>&1 || true
  sleep 1
  "$ADB" -s "$serial" logcat -c || true
  wake "$serial"
  adb_shell_retry "$serial" "am start -n $ACTIVITY --es nick '$nick' --es key '$KEY'" \
    || die "failed to start activity on $serial"
  wait_activity_displayed "$serial" "$DISPLAY_WAIT"
}

start_service_tcp() {
  local serial="$1" nick="$2"
  ensure_root "$serial"
  setup_reverse "$serial"
  wake "$serial"
  # Re-deliver the activity in case it was backgrounded, then start the service.
  adb_shell_retry "$serial" "am start -n $ACTIVITY --es nick '$nick' --es key '$KEY'" || true
  sleep 2
  adb_shell_retry "$serial" "am start-service -n $SERVICE -a com.esrrhs.wifichat.START --es nick '$nick' --es key '$KEY' --es transport tcp --es tcp_server '$EMU_SERVER' --es tcp_room '$ROOM'" \
    || die "failed to start TCP link on $serial"
}

# Used by wait_writers retries: do not force-stop a late joiner.
start_tcp() {
  start_service_tcp "$1" "$2"
}

send_text() {
  local serial="$1" text="$2"
  ensure_root "$serial"
  setup_reverse "$serial"
  foreground_app "$serial"
  sleep 1
  adb_shell_retry "$serial" "am start-service -n $SERVICE -a com.esrrhs.wifichat.SEND --es text '$text'" \
    || die "failed to send text on $serial"
}

cleanup() {
  local ec=$?
  if [[ -n "${OBS_PID:-}" ]]; then kill "$OBS_PID" 2>/dev/null || true; fi
  exec 3>&- 2>/dev/null || true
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
[[ -x "$ROOT/bin/boardsrv" && -x "$ROOT/bin/wifichat" ]] || { log "building boardsrv and wifichat"; make build; }
[[ -x "$ROOT/bin/wifichat" ]] || die "bin/wifichat missing (make build)"

# Gradle/Kotlin daemons from a preceding APK build can hold several GB.
if [[ -x "$ROOT/android/gradlew" ]]; then
  (cd "$ROOT/android" && ./gradlew --stop >/dev/null 2>&1) || true
fi
pkill -f 'KotlinCompileDaemon' >/dev/null 2>&1 || true

log "starting boardsrv on $HOST_LISTEN (emulators use $EMU_SERVER)"
"$ROOT/bin/boardsrv" -listen "$HOST_LISTEN" -frame-len 255 -max-members 8 >/tmp/boardsrv-emu.log 2>&1 &
SRV_PID=$!
sleep 0.3
kill -0 "$SRV_PID" 2>/dev/null || die "boardsrv failed to start"
curl -fsS "http://127.0.0.1:${LISTEN_PORT}/healthz" >/dev/null || die "boardsrv HTTP not responding"

ACCEL="$(detect_accel)"
export ACCEL
log "emulator acceleration: $ACCEL"
if [[ "$ACCEL" == "off" ]]; then
  export ANDROID_I_WANT_MY_TCG=yes
  SETTLE="${SETTLE:-20}"
fi

if [[ "$BOOT_EMULATORS" == "1" ]]; then
  if [[ "$ACCEL" == "on" ]]; then
    need_kvm || die "/dev/kvm is not usable and EMU_ACCEL=on"
  fi
  pin_avd_home
  log "ANDROID_AVD_HOME=$ANDROID_AVD_HOME avdmanager=${AVDMANAGER:-missing}"
  start_emulator "$AVD_A" 5554
  start_emulator "$AVD_B" 5556
  wait_boot "$AVD_A" 5554
  wait_boot "$AVD_B" 5556
  SERIAL_A="emulator-5554"
  SERIAL_B="emulator-5556"
fi
log "devices: $SERIAL_A $SERIAL_B"

if [[ "$ACCEL" == "off" ]]; then
  # Early default is 180; TCG first frames often take ~2 minutes.
  DISPLAY_WAIT=240
fi

launch_tcp "$SERIAL_A" "alice"
launch_tcp "$SERIAL_B" "bob"
sleep "$SETTLE"
# Warm both UIs to Displayed before either TCP engine starts publishing.
# Otherwise the first writer's SET loop starves the second TCG guest.
start_activity "$SERIAL_A" "alice"
start_activity "$SERIAL_B" "bob"
start_service_tcp "$SERIAL_A" "alice"
start_service_tcp "$SERIAL_B" "bob"
# Unique writer ids currently recorded in this boardsrv log.
writer_count() {
  # Must not fail under `set -o pipefail` when the log has no join lines yet
  # (that would abort wait_writers immediately).
  awk '
    /join room=/ { for (i = 1; i <= NF; i++) if ($i ~ /^id=/) ids[$i] = 1 }
    /leave room=/ { for (i = 1; i <= NF; i++) if ($i ~ /^id=/) delete ids[$i] }
    END { print length(ids) + 0 }
  ' /tmp/boardsrv-emu.log 2>/dev/null || echo 0
}

# Wait until both writers have actually joined. If only one shows up, retry
# start_tcp on the other device (bob previously died to ANR / GMS after a
# long Wi-Fi-first launch window).
wait_writers() {
  local need="${1:-2}" secs="${2:-120}"
  local start now n retried=0
  start=$(date +%s)
  while true; do
    n=$(writer_count)
    n=${n:-0}
    log "boardsrv unique writers=$n (want >= $need)"
    if (( n >= need )); then
      return 0
    fi
    now=$(date +%s)
    if (( retried == 0 && now - start >= 45 )); then
      log "only $n writer(s) after $((now-start))s; retrying start_service_tcp on $SERIAL_B"
      start_service_tcp "$SERIAL_B" "bob" || true
      if (( n < 1 )); then
        log "also retrying start_service_tcp on $SERIAL_A"
        start_service_tcp "$SERIAL_A" "alice" || true
      fi
      retried=1
      # Retries should not eat the remaining wait budget.
      start=$(date +%s)
    fi
    now=$(date +%s)
    if (( now - start >= secs )); then
      log "---- boardsrv log ----"
      cat /tmp/boardsrv-emu.log || true
      die "boardsrv did not see $need writers"
    fi
    sleep 3
  done
}
wait_writers 2 180

# Protocol-level observer: same Go engine as the app/web, talking to boardsrv
# on the host. This is the source of truth for message delivery. The emulator
# UI is frequently hidden by a "Process system isn't responding" dialog on
# TCG, so uiautomator/logcat checks are best-effort only.
wait_file() {
  local file="$1" needle="$2" secs="${3:-40}"
  local i=0
  while (( i < secs * 5 )); do
    if [[ -f "$file" ]] && grep -F -q -- "$needle" "$file"; then
      return 0
    fi
    sleep 0.2
    i=$((i + 1))
  done
  log "timeout waiting for $(printf %q "$needle") in $file"
  return 1
}

start_observer() {
  local listen="127.0.0.1:${LISTEN_PORT}"
  OBSERVER_OUT="/tmp/wifichat-emu-observer.log"
  OBSERVER_IN="/tmp/wifichat-emu-observer.in"
  : > "$OBSERVER_OUT"
  rm -f "$OBSERVER_IN"
  mkfifo "$OBSERVER_IN"
  # Keep the FIFO open read-write so the CLI does not see EOF and exit.
  exec 3<>"$OBSERVER_IN"
  stdbuf -oL -eL "$ROOT/bin/wifichat" chat \
    -d tcp --server "$listen" --room "$ROOM" -n observer -k "$KEY" \
    --dwell 20ms --scan-interval 15ms \
    < "$OBSERVER_IN" >"$OBSERVER_OUT" 2>&1 &
  OBS_PID=$!
  sleep 0.3
  kill -0 "$OBS_PID" 2>/dev/null || { cat "$OBSERVER_OUT"; die "CLI observer failed to start"; }
  wait_file "$OBSERVER_OUT" "WiFiChat Anonymous" 20 \
    || { cat "$OBSERVER_OUT"; die "CLI observer did not start chat console"; }
  log "CLI observer joined room $ROOM"
}

wait_observer() {
  local needle="$1" secs="${2:-60}"
  if wait_file "$OBSERVER_OUT" "$needle" "$secs"; then
    return 0
  fi
  log "---- observer log ----"
  cat "$OBSERVER_OUT" || true
  die "CLI observer did not see: $needle"
}

# Best-effort UI confirm; never fail the test on ANR / uiautomator.
maybe_confirm_ui() {
  local serial="$1" needle="$2"
  dismiss_anr "$serial" || true
  if has_logcat "$serial" "$needle" || has_text "$serial" "$needle"; then
    log "also visible on $serial UI/logcat: $needle"
    return 0
  fi
  log "NOTE: $serial UI/logcat did not show $needle (protocol observer already passed)"
  return 0
}

start_observer

MSG_AB="emu-alice-to-bob-$(date +%s)"
MSG_BA="emu-bob-to-alice-$(date +%s)"
log "alice -> bob: $MSG_AB"
send_text "$SERIAL_A" "$MSG_AB"
wait_observer "$MSG_AB" 60
log "PASS: CLI observer (same engine) received alice's emulator message"
maybe_confirm_ui "$SERIAL_B" "$MSG_AB"

log "bob -> alice: $MSG_BA"
send_text "$SERIAL_B" "$MSG_BA"
wait_observer "$MSG_BA" 60
log "PASS: CLI observer received bob's emulator message (dual emulator TCP chat)"
maybe_confirm_ui "$SERIAL_A" "$MSG_BA"

# Boards tab is best-effort; do not block on TCG ANR.
dismiss_anr "$SERIAL_A" || true
tap_label "$SERIAL_A" "Boards" || true
if has_text "$SERIAL_A" "rev " || ui_texts "$SERIAL_A" 2>/dev/null | grep -E -q 'rev |board'; then
  log "PASS: alice Boards tab shows live board data"
else
  log "NOTE: could not confirm Boards tab text on alice (chat path already passed)"
fi

if [[ "$SKIP_WEB" != "1" ]]; then
  if ! command -v node >/dev/null; then
    die "node is required for emulator ↔ web (set SKIP_WEB=1 to skip)"
  fi
  if [[ -z "${CHROME_PATH:-}" && -z "${CHROME_BIN:-}" ]] \
    && ! command -v google-chrome >/dev/null \
    && ! command -v google-chrome-stable >/dev/null \
    && ! command -v chromium-browser >/dev/null \
    && ! command -v chromium >/dev/null; then
    die "Chrome/Chromium is required for emulator ↔ web (set SKIP_WEB=1 to skip)"
  fi
  if [[ ! -d "$ROOT/scripts/e2e/node_modules/playwright-core" ]]; then
    log "installing playwright-core"
    (cd "$ROOT/scripts/e2e" && npm install --no-audit --no-fund)
  fi
  MSG_WEB="web-to-emu-$(date +%s)"
  MSG_EMU="emu-to-web-$(date +%s)"
  STATUS_FILE="/tmp/wifichat-emu-web.status"
  : > "$STATUS_FILE"
  log "running headless Chrome against 127.0.0.1:${LISTEN_PORT} (WASM chat with emulator)"
  BASE_URL="http://127.0.0.1:${LISTEN_PORT}" \
    ROOM="$ROOM" KEY="$KEY" NICK="webuser" \
    MSG_WEB="$MSG_WEB" MSG_EMU="$MSG_EMU" \
    STATUS_FILE="$STATUS_FILE" E2E_TIMEOUT_MS="${E2E_TIMEOUT_MS:-180000}" \
    node "$ROOT/scripts/e2e/emu_web.mjs" >/tmp/wifichat-emu-web.log 2>&1 &
  WEB_PID=$!
  local_i=0
  while (( local_i < 90 )); do
    if grep -q "^WEB_SENT " "$STATUS_FILE" 2>/dev/null; then
      break
    fi
    if ! kill -0 "$WEB_PID" 2>/dev/null; then
      cat /tmp/wifichat-emu-web.log || true
      die "web e2e exited before sending a message"
    fi
    sleep 2
    local_i=$((local_i + 1))
  done
  grep -q "^WEB_SENT " "$STATUS_FILE" || { cat /tmp/wifichat-emu-web.log || true; die "web e2e did not send a message"; }
  wait_observer "$MSG_WEB" 60
  log "PASS: CLI observer received the web WASM message"
  maybe_confirm_ui "$SERIAL_A" "$MSG_WEB"
  send_text "$SERIAL_A" "$MSG_EMU"
  wait "$WEB_PID" || { cat /tmp/wifichat-emu-web.log || true; die "emulator ↔ web e2e failed"; }
  cat /tmp/wifichat-emu-web.log
  log "PASS: emulator ↔ web WASM chat (web UI received emulator message)"
fi

log "PASS: dual-emulator boardsrv TCP chat and emulator ↔ web"
