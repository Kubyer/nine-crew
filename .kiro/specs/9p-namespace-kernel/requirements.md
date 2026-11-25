# Requirements Document — `9p-namespace-kernel`

## Introduction
`9Crew` resurrects Bell Labs' **Plan 9 (`9P2000.L`) synthetic filesystem** over an `AF_UNIX` Unix Domain Socket (`/tmp/9crew-9p.sock`, configurable via `NINECREW_9P_SOCK`) so autonomous Kiro agents, hooks, specs, forecasts, OpenTelemetry ledgers, and human approval gates behave as addressable files without requiring `macFUSE` kernel extensions or `L7` HTTP polling.

## Requirements

### Requirement 1: Binary `9P2000.L` Wire Protocol & Framing
**User Story:** As a systems engineer or Kiro agent runtime, I want a real binary `9P2000.L` wire server and client over `AF_UNIX` UDS so that all agent reads, control writes, and gate transitions run one OSI layer below REST with deterministic sub-millisecond tail latency.

#### Acceptance Criteria
1. WHEN a client connects to `NINECREW_9P_SOCK` and sends `Tversion`, THE `9Crew` kernel SHALL negotiate `9P2000.L` (`msize` bounded cleanly) and reply with `Rversion`.
2. WHEN a client sends `Tattach`, `Twalk`, `Topen`, `Tread`, `Twrite`, `Tclunk`, or `Tstat`, THE `9Crew` kernel SHALL decode the little-endian `uint32` length-prefixed frame, execute the namespace operation, and return the matching `R*` response frame (or `Rerror`/`Rlerror` on invalid FID, missing path, or unauthorized write).
3. WHEN a client disconnects or sends `Tclunk`, THE `9Crew` kernel SHALL reclaim the associated FID deterministically without leaking goroutines or file descriptors.
4. WHILE operating on macOS or Linux, THE `9Crew` kernel SHALL execute `9crewd ctl <ls|cat|write> <path> [data]` directly over `AF_UNIX` UDS without requiring `macFUSE` or kernel modules.

### Requirement 2: Synthetic Hierarchical Namespace Layout
**User Story:** As a human operator or Kiro MCP tool, I want every agent, gate, spec, forecast, and OTel ledger exposed at predictable virtual paths so that state inspection and control use uniform file semantics.

#### Acceptance Criteria
1. WHEN a client lists or walks `/`, THE namespace SHALL expose `/agents`, `/gates`, `/specs`, `/forecast`, and `/otel`.
2. WHEN a client reads `/agents/<id>/status`, `/agents/<id>/trace`, or `/agents/<id>/metrics`, THE namespace SHALL return live non-empty state for registered Kiro agents (`idle`, `running`, `blocked`, `halted`, active model/task, rolling velocity, and span tail).
3. WHEN a client writes `halt`, `resume`, `reset`, or `ping` to `/agents/<id>/ctl`, THE namespace SHALL apply the control verb atomically and return `Rerror` for unknown control commands.
4. WHEN a client reads `/gates/<id>/proposal`, `/specs/<name>/status`, `/specs/<name>/pbt`, `/forecast/burn`, or `/otel/summary`, THE namespace SHALL return current structured JSON/text snapshots backed by live daemon state.
5. WHEN a client writes to read-only paths (`/agents/<id>/status`, `/gates/<id>/proposal`, `/forecast/burn`, `/otel/summary`), THE namespace SHALL reject the write with a permission error while leaving stored state unchanged.

### Requirement 3: Zero-Mock UDS Client, CLI & MCP Parity
**User Story:** As a Kiro CLI V3 user or external judge, I want `9crewd ctl`, `9crewd mcp-stdio`, and the `:9090` HTTP `/api/9p/*` routes to read and write through the live binary `9P2000.L` socket so that every surface observes identical namespace state.

#### Acceptance Criteria
1. WHEN `GET /api/9p/tree`, `GET /api/9p/read?path=...`, or `POST /api/9p/write` is invoked, THE server SHALL traverse the live `9P2000.L` UDS client and record real `rtt_us` latency in OpenTelemetry.
2. WHEN `9crewd mcp-stdio` receives `9p_ls`, `9p_read`, or `9p_write` JSON-RPC 2.0 tool calls, THE MCP adapter SHALL translate them 1:1 into `9P2000.L` UDS operations.
3. IF `NINECREW_9P_SOCK` already exists as a stale socket on `9crewd serve` startup (and no live listener answers), THE daemon SHALL safely unlink and rebind the socket cleanly.
