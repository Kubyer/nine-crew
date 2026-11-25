#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

ADDR="${NINECREW_ADDR:-127.0.0.1:9090}"
SOCK_9P="${NINECREW_9P_SOCK:-/tmp/9crew-9p.sock}"
SOCK_FC="${NINECREW_FORECAST_SOCK:-/tmp/9crew-forecast.sock}"
DB_PATH="${NINECREW_DB:-$ROOT_DIR/data/9crew.db}"
BIN="$ROOT_DIR/bin/9crewd"
ITERS="${OTEL_BENCH_ITERS:-20}"

if [[ ! -x "$BIN" ]]; then
  echo "[otel_bench] building bin/9crewd..." >&2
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
  echo "[otel_bench] starting temporary 9crewd serve on ${ADDR} (${SOCK_9P})..." >&2
  NINECREW_ADDR="$ADDR" NINECREW_9P_SOCK="$SOCK_9P" NINECREW_FORECAST_SOCK="$SOCK_FC" NINECREW_DB="$DB_PATH" \
    "$BIN" serve >/tmp/9crewd-bench.log 2>&1 &
  DAEMON_PID=$!
  STARTED_DAEMON=1
  for _ in $(seq 1 50); do
    if curl -sf "http://${ADDR}/api/snapshot" >/dev/null 2>&1; then
      break
    fi
    sleep 0.1
  done
fi

echo "[otel_bench] running ${ITERS} real 9P UDS reads and deterministic hook evaluations..." >&2
for i in $(seq 1 "$ITERS"); do
  NINECREW_9P_SOCK="$SOCK_9P" "$BIN" ctl cat /forecast/burn >/dev/null
  curl -sf -X POST "http://${ADDR}/api/hooks/event" \
    -H 'Content-Type: application/json' \
    -d "{\"hook\":\"PreToolUse\",\"agent_id\":\"kiro-worker-1\",\"tool\":\"go_test\",\"target\":\"internal/pbt\",\"command\":\"go test ./internal/pbt\",\"tokens\":0}" >/dev/null
done

# Exercise 1 blocked secret + 1 blocked destructive command and resolve cleanly
for cmd in "cat .env" "git push --force origin main"; do
  RESP="$(curl -sf -X POST "http://${ADDR}/api/hooks/event" \
    -H 'Content-Type: application/json' \
    -d "{\"hook\":\"PreToolUse\",\"agent_id\":\"kiro-worker-1\",\"tool\":\"shell\",\"target\":\"repo\",\"command\":\"${cmd}\",\"tokens\":0}")"
  GID="$(printf '%s' "$RESP" | python3 -c 'import sys,json; g=json.load(sys.stdin).get("gate"); print(g["id"] if g else "")')"
  if [[ -n "$GID" ]]; then
    curl -sf -X POST "http://${ADDR}/api/gates/${GID}/decision" \
      -H 'Content-Type: application/json' \
      -d '{"decision":"halt","actor":"otel-bench","reason":"Benchmark verified containment"}' >/dev/null
  fi
done

NINECREW_9P_SOCK="$SOCK_9P" "$BIN" ctl write /agents/kiro-worker-1/ctl reset >/dev/null
curl -sf -X POST "http://${ADDR}/api/demo/trigger" \
  -H 'Content-Type: application/json' \
  -d '{"scenario":"pbt_check"}' >/dev/null

SUMMARY_JSON="$(curl -sf "http://${ADDR}/api/otel/summary")"
printf '%s' "$SUMMARY_JSON" | python3 -c '
import sys, json
d = json.load(sys.stdin)
assert d["llm_calls_per_task"] == 0, f"expected llm_calls_per_task == 0, got {d}"
assert d["deterministic_containment_pct"] >= 85.0, f"expected containment >= 85, got {d}"
print(json.dumps(d, indent=2, sort_keys=True))
'
