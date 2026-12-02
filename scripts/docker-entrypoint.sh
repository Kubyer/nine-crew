#!/usr/bin/env sh
set -eu

mkdir -p /tmp
rm -f /tmp/9crew-9p.sock /tmp/9crew-forecast.sock

# Start local UDS forecaster sidecar cleanly in background
python3 /app/sidecar/forecaster.py &
SIDECAR_PID=$!

cleanup() {
  kill "$SIDECAR_PID" 2>/dev/null || true
}
trap cleanup EXIT INT TERM

# Wait briefly for forecast UDS socket (daemon has honest Go fallback if unavailable)
i=0
while [ ! -S /tmp/9crew-forecast.sock ] && [ "$i" -lt 20 ]; do
  sleep 0.1
  i=$((i + 1))
done

exec /app/9crewd serve \
  --9p-sock /tmp/9crew-9p.sock \
  --forecast-sock /tmp/9crew-forecast.sock \
  --db /tmp/9crew.db \
  --web-dir /app/web/dist \
  --kiro-dir /app/.kiro
