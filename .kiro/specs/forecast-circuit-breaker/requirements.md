# Requirements Document — `forecast-circuit-breaker`

## Introduction
`forecast-circuit-breaker` predicts runaway token loops, retry explosions, and latency spikes across Kiro agents (`kiro-cli`, `Kiro Crew`, `IDE`) **before** they exhaust credits (such as Kiroween's 4,000-credit budget). It pairs an isolated Python `AF_UNIX` NDJSON sidecar (`sidecar/forecaster.py` on `/tmp/9crew-forecast.sock` supporting local `Timestral` 209M / `TimesFM-3` / `MLX` or honest `"python-local-quantile"`) with a pure-Go double-exponential Holt-Winters + CUSUM fallback (`"go-holt-winters-fallback"`) and deterministic `< 1 ms` circuit-breaker gating.

## Requirements

### Requirement 1: Isolated `AF_UNIX` NDJSON Forecast Wire Contract
**User Story:** As the Go control daemon, I want to query a local time-series forecaster over `/tmp/9crew-forecast.sock` with a bounded `120 ms` timeout so that ML inference never blocks the `9P` kernel or leaks cloud tokens.

#### Acceptance Criteria
1. WHEN `internal/forecast` evaluates an agent's rolling token/tool series, THE client SHALL send single-line NDJSON (`{"agent_id":...,"series":[...],"horizon":5,"timestamp":...}`) to `NINECREW_FORECAST_SOCK` with a `120 ms` hard deadline.
2. WHEN the Python sidecar responds, THE response SHALL carry non-empty `"engine"` (`"timestral-209m"`, `"timesfm-3"`, `"mlx-local"`, or `"python-local-quantile"`), `predicted` array of length `horizon`, `upper_95` array of length `horizon`, normalized `anomaly_score` in `[0.0, 1.0]`, boolean `breaker_trip`, and positive measured `latency_ms`.
3. WHILE executing locally on Apple Silicon M5 Pro, THE Python sidecar SHALL make zero external network calls and report the genuinely active local backend honestly.

### Requirement 2: Honest Pure-Go Fallback & Degraded Surface Transparency
**User Story:** As an operator or judge running only the static `9crewd` Go binary, I want seamless local forecasting without fake responses or silent errors so that circuit-breaker protection works offline and clearly displays the active fallback engine.

#### Acceptance Criteria
1. IF `NINECREW_FORECAST_SOCK` is missing, refused, or exceeds the `120 ms` timeout, THEN `internal/forecast` SHALL execute pure-Go double-exponential Holt-Winters + CUSUM anomaly detection and report `"engine": "go-holt-winters-fallback"`.
2. WHEN `"engine": "go-holt-winters-fallback"` is active, THE `/forecast/burn` `9P` file, `GET /api/snapshot`, and the Paper/Ink HUD SHALL surface the fallback state explicitly without masking degraded sidecar connectivity.

### Requirement 3: Deterministic Runaway Circuit Breaker
**User Story:** As a user running multi-hour autonomous agent sessions, I want steep exponential token-burn spikes to trip an automatic `BLOCKED` gate before credits are wasted.

#### Acceptance Criteria
1. WHEN `anomaly_score >= 0.72` (or `breaker_trip == true`) or rolling velocity breaches the configured ceiling, THE Policy FSM SHALL trip the circuit breaker in `<= 1 ms`, transition `/agents/<id>/status` to `blocked`, and create a `PENDING_HUMAN` gate at `/gates/<id>/proposal`.
2. WHEN a series is constant or linearly bounded within baseline variance, THE forecaster SHALL maintain `upper_95[k] >= predicted[k]` for every step `k` and avoid false breaker trips.
3. WHEN `POST /api/demo/trigger` receives `{"scenario":"runaway_loop"}`, THE daemon SHALL execute a real forecast check over UDS (or honest Go fallback), trip the breaker, write `/forecast/burn`, persist OTel spans, and emit a `/ws` delta.
