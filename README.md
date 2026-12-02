# `9Crew` — Plan 9 `9P2000.L` Synthetic Control Plane & Maker-Checker Safety OS for Kiro

> **Kiroween 2026 Category:** `Resurrection` (Bell Labs Plan 9 `9P2000.L` + Rob Pike's `acme`)  
> **Live Demo:** [`https://nine-crew-834287843746.europe-west1.run.app`](https://nine-crew-834287843746.europe-west1.run.app)  
> **Companion Kiro Crew App Repo:** [`Kubyer/nine-crew-kiro-app`](https://github.com/Kubyer/nine-crew-kiro-app) (`kiro-crew-app/`, targeting **Best Kiro Crew App**)  
> **License:** MIT ([`LICENSE`](LICENSE))

---

## 1. The Resurrection Thesis: Plan 9 `9P` + `acme` Meets 2026 Agentic Coding

Modern autonomous coding agents fail in production for two reasons:
1. **Control-plane bloat (`L7` tax + LLM-on-LLM guardrails):** Frameworks poll JSON-over-HTTP endpoints and invoke secondary LLM safety prompts on every tool call—burning credits and adding cloud latency.
2. **Unbounded blast radius & silent credit burn:** Multi-hour CLI and Crew agents can loop exponentially, leak `.env` / API tokens, or run `git push --force` / `rm -rf` while unattended.

**`9Crew` resurrects two Bell Labs Plan 9 ideas to solve both problems deterministically:**
- **Plan 9 `9P2000.L` Synthetic Namespace (1992):** Every live Kiro agent, `.kiro/specs/` Property-Based Test ledger, local time-series burn forecast, OpenTelemetry trace stream, and human approval gate is mounted as a real virtual file over an `AF_UNIX` Unix Domain Socket (`/tmp/9crew-9p.sock`)—no `macFUSE` kernel extension required.
- **Rob Pike's `acme` Monochrome Workspace (1994) × Dieter Rams:** A crisp Paper (`#FAFAFA`) / Carbon Ink (`#0A0A0A`) / Neutral Grey (`#525252`) human control surface where semantic crimson (`#B91C1C`) appears **only** on an active `BLOCKED` maker-checker gate.

---

## 2. Architecture & OSI / SOTA / Compute Delta

```mermaid
flowchart LR
  Kiro["Kiro IDE / CLI V3 / Kiro Crew"] -->|JSON-RPC 2.0 stdio| MCP["9crewd mcp-stdio"]
  Hooks[".kiro/hooks (PreToolUse / PostFileSave / SubagentStop)"] -->|stdin JSON + HTTP| Server["9crewd serve (:9090)"]
  CLI["9crewd ctl ls|cat|write"] -->|Binary 9P2000.L UDS| Kernel["internal/ninep (/tmp/9crew-9p.sock)"]
  MCP -->|Binary 9P2000.L UDS| Kernel
  Server -->|Binary 9P2000.L UDS| Kernel
  Kernel --> Policy["internal/policy (Zero-LLM FSM)"]
  Kernel --> OTel["internal/otel (WAL SQLite data/9crew.db)"]
  Policy -->|AF_UNIX NDJSON <=120ms| Sidecar["sidecar/forecaster.py (/tmp/9crew-forecast.sock)"]
  Policy -.->|Offline/Timeout Fallback| GoHW["go-holt-winters-fallback"]
  Server -->|REST + /ws Delta <=50ms| HUD["web/ Paper/Ink Control Surface"]
```

### Why One OSI Layer Lower Wins
| Dimension | Typical Agent Wrapper | `9Crew` (`9P2000.L` + Go + M5 Pro Crucible) |
|---|---|---|
| **Control Transport (OSI)** | `L7` HTTP/REST JSON polling (`5–40 ms`) | **`AF_UNIX` binary `9P2000.L` UDS** (`sub-ms` local RTT, zero TCP/HTTP header overhead) |
| **Guardrail Intelligence** | Cloud LLM review per tool call (`1+` LLM call, `400+ ms`) | **Compiled Go deterministic FSM** (regex + Shannon entropy + blast-radius + CUSUM, `0` LLM calls) |
| **Runaway Loop Detection** | Reactive hard cap after credits burn | **Isolated local time-series forecaster** (`Timestral` 209M / `TimesFM-3` / `MLX` / `python-local-quantile` over UDS, honest `go-holt-winters-fallback` when offline) |
| **Human Inspection Surface** | Dense neon dashboard / raw terminal logs | **`acme`-inspired Paper/Ink HUD** (`<= 120` OCR words, `>= 82%` whitespace, progressive-disclosure inspector drawer) |
| **Telemetry Sovereignty** | External SaaS analytics | **Embedded OTel + local SQLite (`data/9crew.db`)** with zero external egress |

### Synthetic `9P2000.L` Namespace Layout
- `/agents/<id>/status` — read-only JSON/text status (`idle`, `running`, `blocked`, `halted`), model, active task
- `/agents/<id>/ctl` — writable control file (`halt`, `resume`, `reset`, `ping`)
- `/agents/<id>/trace` — structured OTel span tail for that agent
- `/agents/<id>/metrics` — rolling token velocity, tool calls/min, cumulative tokens, latency
- `/gates/<id>/proposal` — read-only pending dangerous action (`action`, `target`, `risk_reason`, `policy_rule`, `blast_radius`, `created_at`)
- `/gates/<id>/decision` — writable maker-checker decision (`approve` or `halt` or JSON payload)
- `/specs/<name>/status` — `.kiro/specs/<name>` verification state (`pass`, `fail`, `pending`)
- `/specs/<name>/pbt` — Property-Based Test ledger & shrink/counterexample status
- `/forecast/burn` — latest forecast telemetry (`engine`, `predicted_tokens_15m`, `upper_95`, `anomaly_score`, `circuit_breaker_tripped`, `forecast_latency_ms`)
- `/otel/summary` — aggregate telemetry ledger (`llm_calls_per_task`, `deterministic_containment_pct`, `e2e_p50_ms`, `e2e_p95_ms`, `ninep_rtt_p50_us`, `total_tokens_per_task`, `wire_payload_bytes`)

---

## 3. Quickstart (Go Kernel + Forecaster Sidecar + Paper/Ink HUD + MCP)

### Prerequisites
- **Go** `1.26+`
- **Python** `3.10+` (stdlib-only core; optional `mlx` / `timestral` / `timesfm` on Apple Silicon)
- **Node.js** `20+` & `npm` (only needed to rebuild `web/`)

### 1. Build the Go Daemon & Web HUD
```bash
# Build static Paper/Ink frontend (served automatically by 9crewd from web/dist)
npm --prefix web install
npm --prefix web run build

# Build the Go binary (supports serve, ctl, mcp-stdio)
go build -o bin/9crewd ./cmd/9crewd
ln -sf "$PWD/bin/9crewd" /opt/homebrew/bin/9crewd   # or ensure ./bin is on PATH for Kiro MCP
```

### 2. Start the Isolated Local Forecaster Sidecar (Optional — Go Fallback Runs Automatically If Offline)
```bash
python3 sidecar/forecaster.py
# Listens on NINECREW_FORECAST_SOCK (default /tmp/9crew-forecast.sock)
```

### 3. Start `9crewd` & Inspect via `9P` CLI or Browser HUD
```bash
./bin/9crewd serve
# 9P2000.L UDS: NINECREW_9P_SOCK=/tmp/9crew-9p.sock
# Human HUD:    http://127.0.0.1:9090
```

Drive the live `9P2000.L` filesystem directly from any terminal (zero `macFUSE` needed):
```bash
./bin/9crewd ctl ls /
./bin/9crewd ctl ls /agents
./bin/9crewd ctl cat /forecast/burn
./bin/9crewd ctl cat /otel/summary
./bin/9crewd ctl write /agents/kiro-worker-1/ctl ping
```

### 4. Run Tests & Benchmarks
```bash
# Go unit, race, and Property-Based Tests
go test -race ./...

# Python forecaster sidecar tests
python3 -m unittest discover -s sidecar -p "test_*.py"

# End-to-end demo scenarios & OTel benchmark ledger
./scripts/demo_scenario.sh
./scripts/otel_bench.sh
```

### 5. Companion Kiro Crew App (`kiro-crew-app/`)
For the **Best Kiro Crew App** companion submission (`Kubyer/nine-crew-kiro-app`), see [`https://github.com/Kubyer/nine-crew-kiro-app`](https://github.com/Kubyer/nine-crew-kiro-app), which ships the official `app.json` manifest, `nine-crew-guardian` agent, `nine-crew-9p` skill, and `/apps/nine-crew` UI page compiled to `ui/dist/index.mjs`.

---

## 4. Step 0 — Mandatory Native Kiro Execution & Compliance Runbook

> **CRITICAL KIROWEEN 2026 RULES:**
> - **4,000 Free Credits Request Cutoff:** **Tue Dec 1, 2026 @ 12:00 PM PT (`2026-12-01T20:00:00Z` / `21:00 CET`)**. Review + Didit ID verification + credit email can take up to 5 business days — submit immediately!
> - **Final Submission Deadline:** **Fri Dec 4, 2026 @ 2:00 PM PST (`2026-12-04T22:00:00Z` / `23:00 CET`)**.
> - **Authentic Kiro Requirement:** Judges disqualify entries developed solely through external agent harnesses. You **MUST** install and run genuine **Kiro CLI V3**, **Kiro IDE (`>= 1.5.11`)**, and **Kiro Crew** on this workspace before submission.
> - **Single-Account & ID Trap:** Sign into `app.kiro.dev` using your chosen personal login (GitHub or Google — **not** AWS IAM Identity Center, because logins create separate non-transferable credit balances). Ensure your Devpost profile name matches your government photo ID verbatim before starting Didit (max 3 attempts).

### Exact Commands to Run Locally
1. **Install Kiro CLI V3 & Kiro IDE (`>= 1.5.11`) & Kiro Crew:**
   ```bash
   curl -fsSL https://cli.kiro.dev/install | bash
   kiro-cli --version        # Verify V3 (>= 3.0.0)
   kiro-cli login            # Sign in with the exact GitHub/Google account tied to your hackathon credits
   kirocrew doctor           # Verify Kiro Crew + ACP binary resolution (if testing companion app)
   ```
2. **Verify `.kiro/` Is Tracked and Never Gitignored:**
   ```bash
   git check-ignore .kiro    # MUST exit non-zero (prints nothing)
   ls -la .kiro/{steering,specs,hooks,agents,settings}
   ```
3. **Start `9crewd` + Sidecar & Run Genuine Kiro V3 Verification Inside `repo/`:**
   ```bash
   python3 sidecar/forecaster.py &
   ./bin/9crewd serve &
   kiro-cli
   ```
   Inside your interactive `kiro-cli` V3 session (and Kiro IDE):
   - Verify steering context loads from `.kiro/steering/{product,tech,structure}.md`.
   - Switch to custom agents (`@pbt-verifier` and `@gate-auditor`) and execute spec tasks from `.kiro/specs/9p-namespace-kernel/tasks.md`, `.kiro/specs/maker-checker-gates/tasks.md`, and `.kiro/specs/forecast-circuit-breaker/tasks.md`.
   - Save a Go file (e.g., touch/format a test) to exercise `.kiro/hooks/nine-crew-v1.json` (`PostFileSave` -> `go test ./internal/pbt/...`) and test `.kiro/hooks/` `PreToolUse` / `SubagentStop` forwarding into `http://127.0.0.1:9090/api/hooks/event`.
   - Invoke the `nine-crew` MCP tools (`9p_ls`, `9p_read`, `gate_propose`, `forecast_check`, `otel_ledger`) via `.kiro/settings/mcp.json`.

---

## 5. Eight-Part Kiroween 2026 Submission Write-Up Scaffold

Use these 8 grounded sections when filling out the Devpost submission form (strictly citing only measured numbers observed from `audit/otel_summary.json` and `audit/visual_audit.json`):

1. **Inspiration (Why Plan 9 `9P` + `acme` Now):** Autonomous Kiro sessions now run for hours or days, and naive LLM-based tool reviewers burn credits while still leaving `PreToolUse` blind spots. Resurrecting Plan 9's everything-is-a-file `9P2000.L` protocol and `acme`'s distraction-free Paper/Ink ergonomics turns agent governance into fast, deterministic Unix file I/O.
2. **What It Does:** Mounts Kiro agents, maker-checker gates, `.kiro/specs/` PBT invariants, local burn-rate forecasts, and OTel ledgers over `/tmp/9crew-9p.sock`, pairing zero-LLM Go policy checks with a `127.0.0.1:9090` Paper/Ink control HUD and a companion Kiro Crew App (`kiro-crew-app/`).
3. **How We Used Kiro Specs & Property-Based Testing (vs. Vibe Coding):** Every core subsystem (`9p-namespace-kernel`, `maker-checker-gates`, `forecast-circuit-breaker`) starts with EARS requirements (`requirements.md`), formal numbered **Correctness Properties** (`design.md`), and task graphs (`tasks.md`) executed in Go `internal/pbt/`.
4. **How We Used Steering Docs & Custom Agents:** `.kiro/steering/{product,tech,structure}.md` (`inclusion: always`) enforce zero-LLM containment, Paper/Ink design tokens, and `.kiro/` compliance across sessions, while `.kiro/agents/{pbt-verifier,gate-auditor}.json` scope least-privilege permissions for verification and governance audits.
5. **How We Used Agent Hooks (`PostFileSave`, `PreToolUse`, `SubagentStop`):** Automated hooks in `.kiro/hooks/` re-run Go PBTs on `.go` saves, deterministically block `.env` / `AKIA` / `ghp_` / PEM secrets and `git push --force` / `rm -rf` / `.kiro` tampering before tool execution (exit code `2`), and stream `SubagentStop` telemetry into local SQLite (`data/9crew.db`).
6. **How We Used MCP & Multi-Surface Kiro (`CLI V3`, `IDE`, `Kiro Crew`):** `.kiro/settings/mcp.json` exposes `9crewd mcp-stdio` (`9p_ls`, `9p_read`, `9p_write`, `gate_propose`, `forecast_check`, `otel_ledger`) identically across Kiro IDE, CLI V3, and the companion Kiro Crew app (`app.json`, `/apps/nine-crew`).
7. **Challenges & Architecture Decisions:** Solving cross-platform `9P2000.L` inspection without fragile `macFUSE` kernel extensions via `AF_UNIX` + `9crewd ctl`; maintaining honest offline fallback (`go-holt-winters-fallback`) when the isolated Apple Silicon Python forecaster sidecar is offline; keeping primary UI density strictly minimal (`<= 120` OCR words, `<= 2%` crimson chromatic pixels).
8. **What We Learned & What's Next:** Deterministic state machines + local time-series predictors keep `llm_calls_per_task == 0` on routine safety checks while preserving instant human maker-checker control. Next: packaging `9Crew` as an installable Kiro Power alongside multi-host `9P`-over-TLS remote crew mounts.
