# Requirements Document — `maker-checker-gates`

## Introduction
`maker-checker-gates` provides a zero-LLM deterministic safety FSM (`internal/policy`) and human escalation surface (`repo/web` + `/gates/<id>/{proposal,decision}`) that intercepts secret leaks, prompt injections, and high-blast-radius commands from Kiro hooks, MCP calls, or agent loops before execution.

## Requirements

### Requirement 1: Deterministic Zero-LLM Policy Evaluation
**User Story:** As a security-conscious developer running autonomous Kiro agents, I want secrets, prompt injections, and destructive commands caught deterministically in compiled Go so that guardrails never burn LLM credits or add cloud latency.

#### Acceptance Criteria
1. WHEN a tool event (`PreToolUse`, `PostFileSave`, `SubagentStop`, or `gate_propose`) contains `.env` secret writes, AWS access keys (`AKIA[0-9A-Z]{16}`), GitHub tokens (`ghp_`, `gho_`), PEM private keys (`-----BEGIN`), or high-entropy credential strings, THE Policy FSM SHALL block execution immediately (`PENDING_HUMAN` / `BLOCKED`) with `llm_calls_per_task == 0`.
2. WHEN an untrusted payload or command matches prompt-injection or shell-chaining patterns (`; rm -rf`, `curl | sh`, `wget | bash`, override-instruction markers), THE Policy FSM SHALL classify the action as untrusted injection risk and transition the gate to `PENDING_HUMAN`.
3. WHEN a proposed command targets destructive blast radius (`git push --force`, `rm -rf`, deleting or adding `.kiro` to `.gitignore`, `chmod 777`, or `DROP TABLE`/`DROP DATABASE`), THE Policy FSM SHALL transition to `PENDING_HUMAN` and create `/gates/<id>/{proposal,decision}`.
4. WHEN an action is read-only or benign within workspace boundaries and no breaker is tripped, THE Policy FSM SHALL return `ALLOW` in `<= 1 ms` with zero LLM calls.

### Requirement 2: Maker-Checker Human Approval State Machine
**User Story:** As a human operator supervising an agent crew, I want high-blast-radius proposals paused until I explicitly approve or halt them via the Paper/Ink HUD or `9P` file write so that unattended agents cannot cause irreversible damage.

#### Acceptance Criteria
1. WHEN a gate is created in `PENDING_HUMAN`, THE agent status at `/agents/<id>/status` SHALL reflect `blocked` until a terminal decision is recorded.
2. WHEN a human submits `approve` (via `POST /api/gates/:id/decision` or writing `approve` to `/gates/<id>/decision`), THE FSM SHALL transition strictly `PENDING_HUMAN -> APPROVED_EXECUTED`, emit an immutable OTel event, and push a WebSocket delta in `<= 50 ms`.
3. WHEN a human submits `halt` (via UI or `9P` write to `/gates/<id>/decision`), THE FSM SHALL transition strictly `PENDING_HUMAN -> HALTED_SAFE`, preserve workspace safety, and keep the agent halted until resumed.
4. IF a second decision is written to an already finalized gate (`APPROVED_EXECUTED` or `HALTED_SAFE`), THE FSM SHALL reject the transition idempotently without mutating the recorded terminal outcome.

### Requirement 3: OpenTelemetry Audit Ledger & Zero PostHog Egress
**User Story:** As a platform auditor or judge, I want every policy decision, containment ratio, and latency sample recorded in local SQLite (`data/9crew.db`) so that safety metrics are verifiable without external telemetry leakage.

#### Acceptance Criteria
1. WHEN any policy check or gate transition completes, THE embedded OTel collector SHALL persist a span and recompute `llm_calls_per_task`, `deterministic_containment_pct`, `e2e_p50_ms`, `e2e_p95_ms`, and `wire_payload_bytes`.
2. WHILE running in any mode (`serve`, `ctl`, `mcp-stdio`, `demo/trigger`), THE daemon SHALL send zero telemetry to PostHog or external SaaS endpoints.
