# Implementation Plan — `forecast-circuit-breaker`

- [ ] 1. Implement isolated Python M5 Pro UDS NDJSON forecaster sidecar (`sidecar/forecaster.py`)
  - Probe local `Timestral` / `TimesFM-3` / `MLX` backends cleanly and default to honest `"python-local-quantile"` double-exponential Holt + empirical quantile anomaly detector over `/tmp/9crew-forecast.sock`.
  - _Requirements: 1.1, 1.2, 1.3_
- [ ]* 1.1 Write unit & property tests for sidecar quantile ordering and finite outputs (`sidecar/test_forecaster.py`) (**Property 1**, **Property 3**)
  - Test constant, linear, zero-length, single-element, and exponential runaway spike series across variable horizons.
  - _Validates: Requirements 1.2, 3.1, 3.2_
- [ ] 2. Implement Go UDS forecast client and pure-Go Holt-Winters + CUSUM fallback (`internal/forecast`)
  - Enforce `120 ms` UDS timeout and return `"engine": "go-holt-winters-fallback"` whenever the sidecar is offline or unreachable.
  - _Requirements: 1.1, 2.1, 2.2_
- [ ]* 2.1 Write PBT property tests in Go for finite bounds, `upper_95 >= predicted`, fallback under outage, and runaway breaker tripping (**Property 1**, **Property 2**, **Property 3**)
  - Verify `internal/pbt/` exercises randomized non-negative series and exponential spike tails under `-race`.
  - _Validates: Requirements 2.1, 3.1, 3.2_
- [ ] 3. Wire circuit breaker into `internal/policy`, `/forecast/burn`, `forecast_check` MCP tool, and `runaway_loop` demo trigger
  - Surface degraded fallback engine banner cleanly in `/api/snapshot` and Paper/Ink HUD.
  - _Requirements: 2.2, 3.1, 3.3_
- [ ] 4. Checkpoint — Verify sidecar online & offline E2E runs (`go test -race ./...` + `unittest`)
  - Confirm `runaway_loop` trips `/gates/<id>/proposal` with `llm_calls_per_task == 0` under both `python-local-quantile` and `go-holt-winters-fallback`.
