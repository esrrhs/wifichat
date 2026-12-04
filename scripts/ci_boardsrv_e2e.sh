#!/usr/bin/env bash
# Integration checks for the self-hosted TCP board server:
#   1. Two real CLI clients (same engine as the app) chat both ways via boardsrv.
#   2. A CLI client chats both ways with the web UI (real WASM engine in headless Chrome),
#      and the Boards tab shows at least two live boards.
# Used locally and by GitHub Actions. Does not start Android emulators.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

LISTEN="${LISTEN:-127.0.0.1:17480}"
HOST="${LISTEN%:*}"
PORT="${LISTEN##*:}"
ROOM="${ROOM:-e2e}"
KEY="${KEY:-e2e-boardsrv-key}"
WORKDIR="${WORKDIR:-$(mktemp -d /tmp/wifichat-boardsrv-e2e.XXXXXX)}"
SKIP_WEB="${SKIP_WEB:-0}"
BUILD="${BUILD:-1}"

log() { printf '>> %s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

cleanup() {
  local ec=$?
  if [[ -n "${ALICE_PID:-}" ]]; then kill "$ALICE_PID" 2>/dev/null || true; fi
  if [[ -n "${BOB_PID:-}" ]]; then kill "$BOB_PID" 2>/dev/null || true; fi
  if [[ -n "${SRV_PID:-}" ]]; then kill "$SRV_PID" 2>/dev/null || true; fi
  exec 3>&- 2>/dev/null || true
  exec 4>&- 2>/dev/null || true
  if [[ $ec -ne 0 ]]; then
    log "---- alice log ----"
    cat "$WORKDIR/alice.out" 2>/dev/null || true
    log "---- bob log ----"
    cat "$WORKDIR/bob.out" 2>/dev/null || true
    log "---- boardsrv log ----"
    cat "$WORKDIR/boardsrv.out" 2>/dev/null || true
  fi
  exit $ec
}
trap cleanup EXIT INT TERM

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

if [[ "$BUILD" == "1" ]]; then
  log "building wifichat and boardsrv"
  make build
  if [[ ! -f "$ROOT/pkg/boardsrv/web/wifichat.wasm" ]]; then
    log "building web WASM"
    make boardsrv
  fi
fi
[[ -x "$ROOT/bin/wifichat" ]] || die "bin/wifichat missing"
[[ -x "$ROOT/bin/boardsrv" ]] || die "bin/boardsrv missing"
[[ -f "$ROOT/pkg/boardsrv/web/wifichat.wasm" ]] || die "pkg/boardsrv/web/wifichat.wasm missing; run: make web"

mkdir -p "$WORKDIR"
# Use regular files as stdin (kept open by the exec FDs below) so we can append lines.
mkfifo "$WORKDIR/alice.in" "$WORKDIR/bob.in"
: > "$WORKDIR/alice.out"
: > "$WORKDIR/bob.out"
# Open FIFOs read-write so the writer does not block before the CLI starts,
# and so the CLI does not see EOF between appended lines.
exec 3<>"$WORKDIR/alice.in"
exec 4<>"$WORKDIR/bob.in"

log "starting boardsrv on $LISTEN room=$ROOM"
"$ROOT/bin/boardsrv" -listen "$LISTEN" -frame-len 255 -max-members 8 \
  >"$WORKDIR/boardsrv.out" 2>&1 &
SRV_PID=$!
sleep 0.2
kill -0 "$SRV_PID" 2>/dev/null || die "boardsrv failed to start"
# Health check (HTTP shares the TCP port)
ok=0
for i in 1 2 3 4 5 6 7 8 9 10; do
  if curl -fsS "http://$LISTEN/healthz" >/dev/null 2>&1; then
    ok=1
    break
  fi
  # /healthz may not exist; the index page is enough
  if curl -fsS -o /dev/null -w "%{http_code}" "http://$LISTEN/" 2>/dev/null | grep -q '^200$'; then
    ok=1
    break
  fi
  sleep 0.2
done
[[ $ok -eq 1 ]] || die "boardsrv HTTP not responding on $LISTEN"

start_cli() {
  local name="$1" nick="$2"
  # Keep the stdin file open for the lifetime of the client.
  # shellcheck disable=SC2094
  stdbuf -oL -eL "$ROOT/bin/wifichat" chat \
    -d tcp --server "$LISTEN" --room "$ROOM" -n "$nick" -k "$KEY" \
    --dwell 20ms --scan-interval 15ms \
    < "$WORKDIR/$name.in" > "$WORKDIR/$name.out" 2>&1 &
  echo $!
}

log "starting CLI alice + bob"
ALICE_PID="$(start_cli alice alice)"
BOB_PID="$(start_cli bob bob)"
sleep 0.3
kill -0 "$ALICE_PID" 2>/dev/null || die "alice CLI failed to start"
kill -0 "$BOB_PID" 2>/dev/null || die "bob CLI failed to start"

wait_file "$WORKDIR/alice.out" "WiFiChat Anonymous" 15 || die "alice did not start chat console"
wait_file "$WORKDIR/bob.out" "WiFiChat Anonymous" 15 || die "bob did not start chat console"

MSG_AB="cli-alice-to-bob-$(date +%s%N)"
MSG_BA="cli-bob-to-alice-$(date +%s%N)"
log "alice -> bob: $MSG_AB"
printf '%s\n' "$MSG_AB" >&3
wait_file "$WORKDIR/bob.out" "$MSG_AB" 40 || die "bob did not receive alice's message"
log "PASS: bob received alice's message"

log "bob -> alice: $MSG_BA"
printf '%s\n' "$MSG_BA" >&4
wait_file "$WORKDIR/alice.out" "$MSG_BA" 40 || die "alice did not receive bob's message"
log "PASS: alice received bob's message (dual CLI chat)"

# Stop bob so the web test only needs alice + the browser (room cap still has room).
kill "$BOB_PID" 2>/dev/null || true
wait "$BOB_PID" 2>/dev/null || true
BOB_PID=""
exec 4>&- 2>/dev/null || true

if [[ "$SKIP_WEB" == "1" ]]; then
  log "SKIP_WEB=1, not running CLI ↔ web check"
  log "PASS: boardsrv dual-CLI e2e"
  exit 0
fi

if ! command -v node >/dev/null 2>&1; then
  die "node is required for the CLI ↔ web check (set SKIP_WEB=1 to skip)"
fi
if ! command -v google-chrome >/dev/null 2>&1 \
  && ! command -v google-chrome-stable >/dev/null 2>&1 \
  && ! command -v chromium-browser >/dev/null 2>&1 \
  && ! command -v chromium >/dev/null 2>&1 \
  && [[ -z "${CHROME_PATH:-}" && -z "${CHROME_BIN:-}" ]]; then
  die "Chrome/Chromium is required for the CLI ↔ web check (set CHROME_PATH or SKIP_WEB=1)"
fi

if [[ ! -d "$ROOT/scripts/e2e/node_modules/playwright-core" ]]; then
  log "installing playwright-core"
  (cd "$ROOT/scripts/e2e" && npm install --no-audit --no-fund)
fi

MSG_WEB="web-to-cli-$(date +%s%N)"
MSG_CLI="cli-to-web-$(date +%s%N)"
log "running headless Chrome against $LISTEN (WASM chat)"
BASE_URL="http://$LISTEN" \
  ROOM="$ROOM" KEY="$KEY" NICK="webuser" \
  CLI_IN="$WORKDIR/alice.in" CLI_OUT="$WORKDIR/alice.out" \
  MSG_WEB="$MSG_WEB" MSG_CLI="$MSG_CLI" \
  node "$ROOT/scripts/e2e/web_chat.mjs"

log "PASS: boardsrv dual-CLI and CLI ↔ web e2e"
