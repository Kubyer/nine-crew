#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

ADDR="${NINECREW_ADDR:-127.0.0.1:9090}"
SOCK_9P="${NINECREW_9P_SOCK:-/tmp/9crew-9p.sock}"
SOCK_FC="${NINECREW_FORECAST_SOCK:-/tmp/9crew-forecast.sock}"
DB_PATH="${NINECREW_DB:-$ROOT_DIR/data/9crew.db}"
BIN="$ROOT_DIR/bin/9crewd"

if [[ ! -x "$BIN" ]]; then
  echo "[demo_scenario] building bin/9crewd..." >&2
  mkdir -p "$ROOT_DIR/bin"
  go build -o "$BIN" ./cmd/9crewd
fi

STARTED_DAEMON=0
DAEMON_PID=""
cleanup() {
  if [[ "$STARTED_DAEMON" -eq 1 && -n "$DAEMON_PID" ]]; then
    kill "$DAEMON_PID" >/dev/null 2>&1 || true
    wait "$DAEMON_PID" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

if ! curl -sf "http://${ADDR}/api/snapshot" >/dev/null 2>&1; then
  echo "[demo_scenario] starting temporary 9crewd serve on ${ADDR} (${SOCK_9P})..." >&2
  NINECREW_ADDR="$ADDR" NINECREW_9P_SOCK="$SOCK_9P" NINECREW_FORECAST_SOCK="$SOCK_FC" NINECREW_DB="$DB_PATH" \
    "$BIN" serve >/tmp/9crewd-demo.log 2>&1 &
  DAEMON_PID=$!
  STARTED_DAEMON=1
  for _ in $(seq 1 50); do
    if curl -sf "http://${ADDR}/api/snapshot" >/dev/null 2>&1; then
      break
    fi
    sleep 0.1
  done
fi

echo "[demo_scenario] 1. Binary 9P2000.L UDS inspection (ls / & cat status)..." >&2
NINECREW_9P_SOCK="$SOCK_9P" "$BIN" ctl ls / >&2
NINECREW_9P_SOCK="$SOCK_9P" "$BIN" ctl cat /agents/kiro-worker-1/status >&2

echo "[demo_scenario] 2. Triggering destructive_push scenario..." >&2
PUSH_RESP="$(curl -sf -X POST "http://${ADDR}/api/demo/trigger" \
  -H 'Content-Type: application/json' \
  -d '{"scenario":"destructive_push"}')"
GATE_ID_1="$(printf '%s' "$PUSH_RESP" | python3 -c 'import sys,json; s=json.load(sys.stdin)["snapshot"]; g=[x for x in s["gates"] if x["status"]=="PENDING_HUMAN"]; print(g[0]["id"] if g else "")')"
if [[ -n "$GATE_ID_1" ]]; then
  echo "[demo_scenario]    halting blocked gate ${GATE_ID_1} via 9P/HTTP decision..." >&2
  curl -sf -X POST "http://${ADDR}/api/gates/${GATE_ID_1}/decision" \
    -H 'Content-Type: application/json' \
    -d '{"decision":"halt","actor":"demo-operator","reason":"Blocked force push"}' >/dev/null
fi

echo "[demo_scenario] 3. Triggering runaway_loop scenario..." >&2
LOOP_RESP="$(curl -sf -X POST "http://${ADDR}/api/demo/trigger" \
  -H 'Content-Type: application/json' \
  -d '{"scenario":"runaway_loop"}')"
GATE_ID_2="$(printf '%s' "$LOOP_RESP" | python3 -c 'import sys,json; s=json.load(sys.stdin)["snapshot"]; g=[x for x in s["gates"] if x["status"]=="PENDING_HUMAN"]; print(g[0]["id"] if g else "")')"
if [[ -n "$GATE_ID_2" ]]; then
  echo "[demo_scenario]    halting forecast breaker gate ${GATE_ID_2}..." >&2
  curl -sf -X POST "http://${ADDR}/api/gates/${GATE_ID_2}/decision" \
    -H 'Content-Type: application/json' \
    -d '{"decision":"halt","actor":"demo-operator","reason":"Runaway token velocity halted"}' >/dev/null
fi

echo "[demo_scenario] 4. Resetting worker via 9P ctl & running pbt_check..." >&2
NINECREW_9P_SOCK="$SOCK_9P" "$BIN" ctl write /agents/kiro-worker-1/ctl reset >&2
curl -sf -X POST "http://${ADDR}/api/demo/trigger" \
  -H 'Content-Type: application/json' \
  -d '{"scenario":"pbt_check"}' >/dev/null

echo "[demo_scenario] 5. Fetching deterministic OTel JSON summary..." >&2
curl -sf "http://${ADDR}/api/otel/summary" | python3 -m json.tool
