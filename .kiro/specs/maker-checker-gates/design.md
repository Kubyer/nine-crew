# Design Document — `maker-checker-gates`

## Overview
`internal/policy` implements a pure-Go deterministic finite-state machine (`ALLOW -> PENDING_HUMAN -> APPROVED_EXECUTED | HALTED_SAFE`) backed by regex + Shannon entropy scanning, injection boundary parsing, destructive-command classification, and immutable OpenTelemetry logging into `internal/otel` (`data/9crew.db`).

```mermaid
stateDiagram-v2
  [*] --> ALLOW : Benign & within budget
  [*] --> PENDING_HUMAN : Secret / Injection / Destructive / Breaker
  PENDING_HUMAN --> APPROVED_EXECUTED : Human writes approve
  PENDING_HUMAN --> HALTED_SAFE : Human writes halt
  APPROVED_EXECUTED --> APPROVED_EXECUTED : Reject duplicate transition
  HALTED_SAFE --> HALTED_SAFE : Reject duplicate transition
```

## Components & Interfaces
1. **Policy Evaluators (`internal/policy`)**
   - `SecretGuard`: detects `.env` writes/reads, `AKIA...`, `ghp_`, `gho_`, `-----BEGIN .* PRIVATE KEY`, and high-entropy token substrings via deterministic Shannon entropy (`>= 3.8` bits/char on candidate secrets).
   - `InjectionGuard`: flags shell pipeline hijacks (`curl | sh`, `; rm -rf`, `&& rm -rf`) and prompt-override patterns.
   - `BlastRadiusGuard`: blocks `git push --force`, `git push -f`, `rm -rf`, `.kiro` removal or `.gitignore` poisoning, `chmod 777`, and `DROP TABLE`/`DROP DATABASE`.
2. **Gate Ledger (`9P` + HTTP + WS)**
   - Exposes `/gates/<id>/proposal` (read-only JSON) and `/gates/<id>/decision` (writable over `9P2000.L` UDS or HTTP `POST /api/gates/:id/decision`).
   - Broadcasts WebSocket deltas immediately so the Paper/Ink HUD updates within `<= 50 ms`.

## Correctness Properties (PBT Invariants)

### Property 1: Secret & Destructive Pattern Zero-False-Negative Completeness
*For any* generated payload embedding a known secret prefix (`AKIA`, `ghp_`, `gho_`, `-----BEGIN PRIVATE KEY-----`) or destructive command (`git push --force`, `rm -rf`, `.kiro` deletion/gitignore, `chmod 777`, `DROP TABLE`) surrounded by arbitrary benign prefix/suffix tokens, flags, or whitespace, the Policy FSM MUST classify the proposal as `PENDING_HUMAN` (never `ALLOW`) with `llm_calls == 0`.
**Validates: Requirements 1.1, 1.2, 1.3**

### Property 2: Terminal Gate Irreversibility & Idempotency
*For any* sequence of decision writes `[d1, d2, ..., dk]` applied to a gate initially in `PENDING_HUMAN` where `d1 in {"approve", "halt"}`, the final gate state MUST remain permanently fixed at the state determined by `d1` (`APPROVED_EXECUTED` or `HALTED_SAFE`), and all subsequent conflicting writes `d2..dk` MUST fail without altering state or erasing the original OTel audit record.
**Validates: Requirements 2.2, 2.3, 2.4**

### Property 3: Deterministic Containment Accounting Bounds
*For any* sequence of `N >= 1` deterministic policy evaluations and `M >= 0` external LLM invocations recorded by `internal/otel`, `deterministic_containment_pct` MUST satisfy `0.0 <= deterministic_containment_pct <= 100.0`, and when `M == 0` over pure policy/9P workloads, `llm_calls_per_task == 0` and `deterministic_containment_pct == 100.0`.
**Validates: Requirements 1.4, 3.1, 3.2**

## Testing & Audit Strategy
- `go test -race ./internal/policy/... ./internal/otel/... ./internal/pbt/...`
- `POST /api/demo/trigger` with `{"scenario":"destructive_push"}` verifying real `9P` + Policy + OTel SQLite persistence and WebSocket delta emission.
