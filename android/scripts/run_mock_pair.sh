#!/usr/bin/env bash
# Share a host folder into two headless emulators, install the debug APK,
# launch both apps in shared-folder mock mode, send a public chat from A,
# and capture screenshots.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

# shellcheck disable=SC1090
[[ -f "$HOME/.bashrc" ]] && source "$HOME/.bashrc" >/dev/null 2>&1 || true

SDK="${ANDROID_SDK_ROOT:-${ANDROID_HOME:-$HOME/Android/Sdk}}"
export ANDROID_SDK_ROOT="$SDK"
export ANDROID_HOME="$SDK"
ADB="$SDK/platform-tools/adb"
EMULATOR="$SDK/emulator/emulator"
AVDMANAGER="$(ls -d "$SDK"/cmdline-tools/*/bin/avdmanager 2>/dev/null | tail -n1 || true)"
SDKMANAGER="$(ls -d "$SDK"/cmdline-tools/*/bin/sdkmanager 2>/dev/null | tail -n1 || true)"
PKG="com.esrrhs.wifichat.debug"
ACTIVITY="$PKG/com.esrrhs.wifichat.MainActivity"
# TCP broker remains available as a fallback (MOCK_TRANSPORT=tcp).
BROKER_PORT="${BROKER_PORT:-17831}"
BROKER_ADDR="127.0.0.1:${BROKER_PORT}"
# Shared-folder mock (the default two-emulator path).
HOST_DIR="${HOST_DIR:-/workspace/wifichat-mock-air}"
GUEST_DIR="${GUEST_DIR:-/data/local/tmp/wifichat-air}"
FS_PORT="${FS_PORT:-17832}"
FS_ADDR="10.0.2.2:${FS_PORT}"
MOCK_TRANSPORT="${MOCK_TRANSPORT:-folder}"
AVD_A="${AVD_A:-wifichat_mock_a}"
AVD_B="${AVD_B:-wifichat_mock_b}"
SYS_IMAGE="${SYS_IMAGE:-system-images;android-34;google_apis;x86_64}"
DEVICE="${DEVICE:-pixel_6}"
SHOT_A="${SHOT_A:-/workspace/wifichat-mock-a.png}"
SHOT_B="${SHOT_B:-/workspace/wifichat-mock-b.png}"
APK="${APK:-$ROOT/android/app/build/outputs/apk/debug/app-debug.apk}"
MSG="${MSG:-hello from alice}"

log() { printf '>> %s\n' "$*"; }

need_kvm() {
  if [[ -e /dev/kvm ]]; then
    if [[ ! -r /dev/kvm || ! -w /dev/kvm ]]; then
      if command -v sudo >/dev/null; then
        sudo setfacl -m u:"$(id -un)":rw /dev/kvm 2>/dev/null || \
          sudo chmod 666 /dev/kvm 2>/dev/null || true
      fi
    fi
  fi
  [[ -r /dev/kvm && -w /dev/kvm ]]
}

ensure_avd() {
  local name="$1"
  if "$EMULATOR" -list-avds 2>/dev/null | grep -qx "$name"; then
    return 0
  fi
  if [[ -z "$AVDMANAGER" ]]; then
    echo "avdmanager not found; create AVD $name manually" >&2
    return 1
  fi
  if [[ -n "$SDKMANAGER" ]] && ! "$SDKMANAGER" --list_installed 2>/dev/null | grep -q "system-images;android-34;google_apis;x86_64"; then
    yes | "$SDKMANAGER" --install "$SYS_IMAGE" || true
  fi
  echo no | "$AVDMANAGER" create avd -n "$name" -k "$SYS_IMAGE" -d "$DEVICE" --force
}

boot_emulator() {
  local name="$1" port="$2"
  local serial="emulator-$port"
  if "$ADB" devices | grep -q "^${serial}[[:space:]]"; then
    log "reusing $serial"
    echo "$serial"
    return 0
  fi
  log "booting $name on port $port"
  "$EMULATOR" -avd "$name" -port "$port" -no-window -no-audio -no-boot-anim \
    -gpu swiftshader_indirect -no-snapshot -memory 1536 \
    -cores 2 >/tmp/emulator-"$name".log 2>&1 &
  echo $! > /tmp/emulator-"$name".pid
  local i=0
  while (( i < 90 )); do
    if "$ADB" -s "$serial" wait-for-device >/dev/null 2>&1; then
      local boot
      boot="$("$ADB" -s "$serial" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r')"
      if [[ "$boot" == "1" ]]; then
        echo "$serial"
        return 0
      fi
    fi
    sleep 2
    i=$((i + 1))
  done
  echo "emulator $name did not boot in time" >&2
  return 1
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

start_folder_server() {
  mkdir -p "$HOST_DIR"
  chmod 777 "$HOST_DIR" 2>/dev/null || true
  # Drop leftover peer files so a stale beacon cannot greet a late joiner.
  find "$HOST_DIR" -maxdepth 1 -type f -delete 2>/dev/null || true
  if ! command -v lsof >/dev/null || ! lsof -iTCP:"$FS_PORT" -sTCP:LISTEN >/dev/null 2>&1; then
    log "starting mockairfs serve on $FS_ADDR dir=$HOST_DIR"
    "$ROOT/bin/mockairfs" serve -dir "$HOST_DIR" -listen "0.0.0.0:${FS_PORT}" >/tmp/mockairfs.log 2>&1 &
    echo $! > /tmp/mockairfs.pid
    sleep 0.3
  else
    log "reusing mockairfs already listening on $FS_PORT"
  fi
}

# Mount the host folder into one emulator at $GUEST_DIR (world-accessible).
mount_guest_share() {
  local serial="$1"
  "$ADB" -s "$serial" root >/dev/null 2>&1 || true
  "$ADB" -s "$serial" wait-for-device >/dev/null
  # root may restart adbd
  sleep 1
  "$ADB" -s "$serial" wait-for-device >/dev/null
  # Reach the host via 10.0.2.2. adb reverse can deadlock FUSE writes.
  "$ADB" -s "$serial" push "$ROOT/bin/mockairfs" /data/local/tmp/mockairfs >/dev/null
  "$ADB" -s "$serial" shell "chmod 755 /data/local/tmp/mockairfs"
  # Unmount a leftover share, then remount. setenforce 0 so the app uid can
  # read/write /data/local/tmp even though it is not app_data_file.
  "$ADB" -s "$serial" shell "su 0 sh -c '
    setenforce 0 >/dev/null 2>&1 || true
    umount $GUEST_DIR >/dev/null 2>&1 || true
    killall mockairfs >/dev/null 2>&1 || true
    mkdir -p $GUEST_DIR
    chmod 777 $GUEST_DIR
    chmod 666 /dev/fuse 2>/dev/null || true
    nohup /data/local/tmp/mockairfs mount -addr $FS_ADDR $GUEST_DIR >/data/local/tmp/mockairfs.log 2>&1 &
    exit 0
  '"
  local i=0
  while (( i < 25 )); do
    if "$ADB" -s "$serial" shell "su 0 sh -c 'echo probe > $GUEST_DIR/.probe.$serial && rm -f $GUEST_DIR/.probe.$serial'" >/dev/null 2>&1; then
      log "mounted $GUEST_DIR on $serial"
      return 0
    fi
    sleep 0.4
    i=$((i + 1))
  done
  log "WARNING: $serial did not accept writes at $GUEST_DIR"
  "$ADB" -s "$serial" shell "cat /data/local/tmp/mockairfs.log; mount | grep fuse || true" || true
  return 1
}

install_and_launch() {
  local serial="$1" nick="$2"
  "$ADB" -s "$serial" install -r -t "$APK" >/dev/null
  "$ADB" -s "$serial" shell pm clear "$PKG" >/dev/null 2>&1 || true
  grant_perms "$serial"
  "$ADB" -s "$serial" logcat -c || true
  if [[ "$MOCK_TRANSPORT" == "tcp" ]]; then
    "$ADB" -s "$serial" reverse --remove-all >/dev/null 2>&1 || true
    "$ADB" -s "$serial" reverse "tcp:${BROKER_PORT}" "tcp:${BROKER_PORT}"
    "$ADB" -s "$serial" shell am start -n "$ACTIVITY" \
      --ez mock true --es nick "$nick" --es mock_broker "$BROKER_ADDR"
  else
    "$ADB" -s "$serial" shell am start -n "$ACTIVITY" \
      --ez mock true --es nick "$nick" --es mock_id "$nick" --es mock_dir "$GUEST_DIR"
  fi
}

screenshot() {
  local serial="$1" dest="$2"
  "$ADB" -s "$serial" exec-out screencap -p > "$dest"
  log "wrote $dest ($(wc -c < "$dest") bytes)"
}

# ---- build ---------------------------------------------------------------
log "building mockair and debug APK"
mkdir -p "$ROOT/bin"
go build -o "$ROOT/bin/mockair" "$ROOT/cmd/mockair"
if [[ ! -f "$APK" || "${REBUILD:-0}" == "1" ]]; then
  make android-apk
fi
[[ -f "$APK" ]] || { echo "APK missing: $APK" >&2; exit 1; }

# ---- shared folder (default) or TCP broker fallback ----------------------
if [[ "$MOCK_TRANSPORT" == "tcp" ]]; then
  if [[ ! -x "$ROOT/bin/mockair" ]]; then
    make mockair
  fi
  if ! command -v lsof >/dev/null || ! lsof -iTCP:"$BROKER_PORT" -sTCP:LISTEN >/dev/null 2>&1; then
    log "starting mockair on $BROKER_ADDR"
    "$ROOT/bin/mockair" -listen "$BROKER_ADDR" >/tmp/mockair.log 2>&1 &
    echo $! > /tmp/mockair.pid
    sleep 0.3
  else
    log "reusing mockair already listening on $BROKER_PORT"
  fi
else
  if [[ ! -x "$ROOT/bin/mockairfs" ]]; then
    make mockairfs
  fi
  start_folder_server
fi

# ---- emulators -----------------------------------------------------------
need_kvm || log "WARNING: /dev/kvm not usable; emulators may be very slow or fail"
ensure_avd "$AVD_A"
ensure_avd "$AVD_B"

SERIAL_A="$(boot_emulator "$AVD_A" 5554)"
SERIAL_B="$(boot_emulator "$AVD_B" 5556)"
log "devices: $SERIAL_A $SERIAL_B"

if [[ "$MOCK_TRANSPORT" != "tcp" ]]; then
  mount_guest_share "$SERIAL_A"
  mount_guest_share "$SERIAL_B"
fi

install_and_launch "$SERIAL_A" "alice"
install_and_launch "$SERIAL_B" "bob"

log "waiting for both apps to come on air"
sleep 8

log "sending test message from alice: $MSG"
# Quote the whole am command so spaces in MSG survive adb shell tokenization.
if [[ "$MOCK_TRANSPORT" == "tcp" ]]; then
  "$ADB" -s "$SERIAL_A" shell "am start -n $ACTIVITY --ez mock true --es nick alice --es mock_broker $BROKER_ADDR --es mock_send '$MSG'"
else
  "$ADB" -s "$SERIAL_A" shell "am start -n $ACTIVITY --ez mock true --es nick alice --es mock_id alice --es mock_dir $GUEST_DIR --es mock_send '$MSG'"
fi

sleep 8

screenshot "$SERIAL_A" "$SHOT_A"
screenshot "$SERIAL_B" "$SHOT_B"

mkdir -p /tmp/wifichat-mock
"$ADB" -s "$SERIAL_A" logcat -d -t 200 > /tmp/wifichat-mock/logcat-a.txt || true
"$ADB" -s "$SERIAL_B" logcat -d -t 200 > /tmp/wifichat-mock/logcat-b.txt || true
"$ADB" -s "$SERIAL_B" shell uiautomator dump /sdcard/mock-ui.xml >/dev/null 2>&1 || true
"$ADB" -s "$SERIAL_B" pull /sdcard/mock-ui.xml /tmp/wifichat-mock/ui-b.xml >/dev/null 2>&1 || true

if grep -F -q "$MSG" /tmp/wifichat-mock/ui-b.xml /tmp/wifichat-mock/logcat-b.txt 2>/dev/null; then
  log "SUCCESS: message appeared on bob"
  exit 0
fi
log "WARNING: could not find the test message in bob's UI dump / logcat"
log "inspect $SHOT_A $SHOT_B and /tmp/wifichat-mock/"
exit 2
