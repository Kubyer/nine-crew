---
inclusion: always
---

# `9Crew` Repository Structure & Boundaries

## Main Repository (`05-kiroween-2026/repo/`)
```text
repo/
├── .gitignore                 # Ignores bin/, data/, *.db, *.sock, dist/; NEVER ignores .kiro/
├── LICENSE                    # MIT License (Kubyer)
├── README.md                  # Architecture, quickstart, 8-part Kiro submission & Step 0 runbook
├── go.mod / go.sum            # module github.com/Kubyer/nine-crew (Go 1.26.1)
├── .kiro/
│   ├── steering/              # product.md, tech.md, structure.md (inclusion: always)
│   ├── specs/                 # 9p-namespace-kernel, maker-checker-gates, forecast-circuit-breaker
│   ├── hooks/                 # *.kiro.hook + nine-crew-v1.json (PostFileSave, PreToolUse, SubagentStop)
│   ├── agents/                # pbt-verifier.json, gate-auditor.json
│   └── settings/mcp.json      # Registers nine-crew -> 9crewd mcp-stdio
├── cmd/9crewd/                # CLI entrypoint (serve, ctl, mcp-stdio)
├── internal/
│   ├── ninep/                 # Binary 9P2000.L wire framing, UDS server/client, virtual namespace FS
│   ├── policy/                # Zero-LLM secret/entropy guard, prompt-injection & blast-radius FSM
│   ├── otel/                  # Embedded OTel collector + SQLite ledger (data/9crew.db)
│   ├── forecast/              # AF_UNIX NDJSON client + go-holt-winters-fallback
│   ├── mcp/                   # JSON-RPC 2.0 stdio MCP server backed by live 9P namespace
│   ├── server/                # HTTP + WebSocket API & static web/dist host
│   └── pbt/                   # Property-Based Test invariants across 9P, policy, and forecast
├── sidecar/
│   ├── forecaster.py          # Isolated M5 Pro Timestral / TimesFM-3 / MLX / python-local-quantile UDS server
│   ├── test_forecaster.py     # Sidecar unit & contract tests
│   └── requirements.txt       # Stdlib core + optional local ML dependencies
├── web/                       # Vite + React + TypeScript Paper/Ink Human Control Surface
└── scripts/                   # demo_scenario.sh, otel_bench.sh
```

## Companion Repository (`05-kiroween-2026/kiro-crew-app/`)
Separate public GitHub repository under `Kubyer` targeting `Best Kiro Crew App`:
- `app.json`, `LICENSE` (MIT), `assets/icon.png` (512x512 monochrome Paper/Ink), `agents/nine-crew-guardian.json`, `skills/nine-crew-9p/SKILL.md`, and `ui/` compiling to `ui/dist/index.mjs`.

## Coding & Boundary Conventions
- Never commit `bin/`, `data/`, `*.db`, `*.sock`, `.env`, or secrets.
- Every new policy rule or `9P` node change must include a matching Property-Based Test in `internal/pbt/` and remain traceable to `.kiro/specs/`.
- Do not route telemetry to external analytics SaaS; keep spans inside local SQLite (`data/9crew.db`).
