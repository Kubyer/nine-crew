---
inclusion: always
---

# `9Crew` Product & Domain Steering (`Kiroween 2026 — Resurrection`)

## Core Thesis
`9Crew` resurrects Bell Labs' **Plan 9 from Bell Labs (`9P2000.L`) synthetic filesystem** and Rob Pike's **`acme` monochrome Paper/Ink workspace** as a deterministic control plane and maker-checker safety OS for autonomous Kiro agents (`IDE`, `CLI V3`, `Web`, `Kiro Crew`).

Instead of polling JSON-over-HTTP endpoints (`L7`) and burning frontier LLM tokens on repetitive safety reviews, `9Crew` mounts live agent status, control channels, `.kiro/specs/` PBT status, local time-series burn forecasts, OpenTelemetry ledgers, and human approval gates as virtual files over a binary `9P2000.L` Unix Domain Socket (`/tmp/9crew-9p.sock`).

## Non-Negotiable Product Invariants
1. **Zero-LLM Deterministic Hot Path:** Secret scanning, prompt-injection boundary checks, destructive blast-radius classification, and circuit-breaker gating execute in compiled Go (`< 1 ms`, `0` LLM calls).
2. **Maker-Checker Escalation:** High-blast-radius actions (`git push --force`, `rm -rf`, deleting or gitignoring `.kiro/`, `chmod 777`, `DROP TABLE`, secret leaks, or runaway burn anomalies) transition immediately to `PENDING_HUMAN` / `BLOCKED`, halting execution until an explicit human `approve` or `halt` decision.
3. **Zero-Mock Honesty:** Never fake telemetry, timers, or ML engines. If the Python M5 Pro forecaster sidecar (`/tmp/9crew-forecast.sock`) is offline or times out (`120 ms`), surface `"engine": "go-holt-winters-fallback"` transparently and show the degraded status banner in the UI.
4. **Dieter Rams Paper/Ink/Grey Discipline:**
   - Paper `#FAFAFA`, Surface `#FFFFFF`, Carbon Ink `#0A0A0A`, Secondary Grey `#525252`, Hairlines `#E5E5E5`.
   - Semantic crimson `#B91C1C` ONLY on active `BLOCKED` gate badges (`chromatic_pixel_pct <= 2.0%`, `p95_saturation <= 0.08`).
   - Primary `1440x900` viewport: `<= 120` OCR words, `<= 18.0%` text coverage, `<= 4` text height buckets, `<= 1` visually dominant primary CTA, and `<= 50 ms` perceived response via WebSocket delta push.
5. **Kiroween Compliance:** `.kiro/` MUST remain committed at repository root (`git check-ignore .kiro` must always return non-zero). Telemetry stays local in SQLite (`data/9crew.db`); zero PostHog egress.
