# Design Document — `forecast-circuit-breaker`

## Overview
The forecast subsystem separates statistical/neural time-series inference (`sidecar/forecaster.py`, Python) from deterministic circuit-breaker enforcement (`internal/forecast` + `internal/policy`, Go) across a clean `AF_UNIX` NDJSON boundary (`/tmp/9crew-forecast.sock`).

```mermaid
sequenceDiagram
  participant Agent as Kiro Agent / Demo Trigger
  participant Go as internal/forecast (120ms timeout)
  participant Py as sidecar/forecaster.py (UDS)
  participant FSM as internal/policy Breaker
  participant NineP as /forecast/burn & /gates/id

  Agent->>Go: rolling series [120,145,190,410,890]
  Go->>Py: NDJSON over /tmp/9crew-forecast.sock
  alt Sidecar Online (<=120ms)
    Py-->>Go: engine + predicted + upper_95 + anomaly_score + breaker_trip
  else Sidecar Offline / Timeout
    Go->>Go: Pure-Go Holt-Winters + CUSUM ("go-holt-winters-fallback")
  end
  Go->>FSM: evaluate threshold (anomaly_score >= 0.72 or breaker_trip)
  FSM->>NineP: update /forecast/burn + open PENDING_HUMAN gate if tripped
```

## Components & Interfaces
1. **Python M5 Pro Sidecar (`sidecar/forecaster.py`)**
   - Probes locally installed `Timestral`, `TimesFM-3`, or `MLX` packages on startup; otherwise runs pure-Python double-exponential Holt + empirical quantile residual detector (`"python-local-quantile"`).
   - Never simulates ML weights or sleeps artificially; returns actual wall-clock `latency_ms`.
2. **Go Forecast Client & Fallback (`internal/forecast`)**
   - `120 ms` bounded `AF_UNIX` NDJSON call.
   - Pure-Go double-exponential Holt-Winters + CUSUM fallback reporting `"engine": "go-holt-winters-fallback"`.
3. **9P & MCP Exposure**
   - `/forecast/burn` exposes latest JSON telemetry over `9P2000.L`.
   - MCP tool `forecast_check(agent_id, series)` exposes live forecast evaluation directly to Kiro agents.

## Correctness Properties (PBT Invariants)

### Property 1: Forecast Output Shape, Non-Negativity & Upper Quantile Ordering
*For any* non-empty non-negative token/latency input series `s` (`len(s) >= 1`) and `1 <= horizon <= 64`, both the Python sidecar (`sidecar/forecaster.py`) and the Go Holt-Winters fallback (`internal/forecast`) MUST return `len(predicted) == len(upper_95) == horizon`, finite floats (`!NaN && !Inf`), non-negative predictions (`predicted[k] >= 0`), `upper_95[k] >= predicted[k]` for all `0 <= k < horizon`, and `0.0 <= anomaly_score <= 1.0`.
**Validates: Requirements 1.2, 2.1, 3.2**

### Property 2: Honest Fallback Equivalence Under Socket Outage
*For any* input series when `NINECREW_FORECAST_SOCK` points to a non-existent or closed socket path, `internal/forecast` MUST complete within `<= 120 ms`, return `"engine": "go-holt-winters-fallback"`, satisfy Property 1 bounds, and never panic or block the `9P` daemon.
**Validates: Requirements 1.1, 2.1, 2.2**

### Property 3: Exponential Runaway Detection & Monotonic Breaker Triggering
*For any* baseline stable series appended with an exponential runaway tail (`x_{t} >= 2.0 * x_{t-1}` over `>= 3` steps exceeding noise floor), `anomaly_score` MUST exceed the breaker threshold (`>= 0.72`) and set `breaker_trip == true`, transitioning the policy FSM to `PENDING_HUMAN` / `BLOCKED` in `<= 1 ms` with `llm_calls == 0`.
**Validates: Requirements 3.1, 3.3**

## Testing & Audit Strategy
- Python unit + property tests: `python3 -m unittest discover -s sidecar -p "test_*.py"`.
- Go race + PBT tests: `go test -race ./internal/forecast/... ./internal/pbt/...`.
- Live E2E check via `POST /api/demo/trigger` (`{"scenario":"runaway_loop"}`) with sidecar both online (`python-local-quantile`) and offline (`go-holt-winters-fallback`).
