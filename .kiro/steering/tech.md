---
inclusion: always
---

# `9Crew` Technical Stack & Protocol Steering

## Systems Stack
- **Core Daemon (`cmd/9crewd`, Go `1.26.1`):**
  - `9crewd serve` (default): starts binary `9P2000.L` UDS listener (`NINECREW_9P_SOCK`, default `/tmp/9crew-9p.sock`), embedded OTel + WAL SQLite store (`data/9crew.db` via `modernc.org/sqlite`), forecast UDS client (`NINECREW_FORECAST_SOCK`, default `/tmp/9crew-forecast.sock`), and HTTP/WebSocket API (`NINECREW_ADDR`, default `127.0.0.1:9090`) serving `web/dist`.
  - `9crewd ctl <ls|cat|write> <path> [data]`: direct binary `9P2000.L` CLI client over `AF_UNIX` UDS (zero macFUSE kernel extension required).
  - `9crewd mcp-stdio`: Model Context Protocol JSON-RPC 2.0 stdio server exposing `9p_ls`, `9p_read`, `9p_write`, `gate_propose`, `forecast_check`, `otel_ledger`.
- **Forecaster Sidecar (`sidecar/forecaster.py`, Python 3):**
  - Isolated `AF_UNIX` NDJSON listener on `/tmp/9crew-forecast.sock`.
  - Probes local Apple Silicon `Timestral` / `TimesFM-3` / `MLX` packages; falls back cleanly to `"python-local-quantile"` (double-exponential Holt + empirical quantile anomaly detector) with zero external network calls.
- **Human Control Surface (`web/`, Vite + React + TypeScript):**
  - Connects to `127.0.0.1:9090` REST + `/ws` delta stream.
  - Strict 1:1 spec-to-element traceability (Header Telemetry Strip, Compact 9P Namespace Index, Single Dominant Human Action Card, progressive-disclosure Inspector Drawer closed by default).

## Locked `9P2000.L` Namespace
- `/agents/<id>/{status,ctl,trace,metrics}` (`ctl` accepts `halt`, `resume`, `reset`, `ping`)
- `/gates/<id>/{proposal,decision}` (`decision` accepts `approve` or `halt` or JSON `{"decision":"approve|halt","actor":"human","reason":"..."}`)
- `/specs/<name>/{status,pbt}`
- `/forecast/burn`
- `/otel/summary`

## Locked HTTP & WebSocket API (`127.0.0.1:9090`)
- `GET /api/snapshot`
- `GET /api/9p/tree`
- `GET /api/9p/read?path=...`
- `POST /api/9p/write` (`{"path":"...","data":"..."}`)
- `POST /api/gates/:id/decision` (`{"decision":"approve"|"halt","actor":"human","reason":"..."}`)
- `POST /api/hooks/event` (`{"hook":"PreToolUse"|"PostFileSave"|"SubagentStop",...}`)
- `POST /api/demo/trigger` (`{"scenario":"runaway_loop"|"destructive_push"|"pbt_check"}`)
- `GET /api/otel/summary`
- `GET /ws` (`snapshot` on connect, `delta` on state/gate/9P change)

## Testing & Verification Commands
- Go unit + race + property-based tests: `go test -race ./...`
- Go binary build: `go build -o bin/9crewd ./cmd/9crewd`
- Python sidecar tests: `python3 -m unittest discover -s sidecar -p "test_*.py"`
- Web UI build: `npm --prefix web run build`
