# Design Document — `9p-namespace-kernel`

## Overview
`internal/ninep` implements a self-contained binary `9P2000.L` server, synthetic in-memory/callback-backed VFS (`fs.go`), binary wire codec (`wire.go`), and UDS client (`client.go`). All higher-level surfaces—`9crewd ctl`, `9crewd mcp-stdio`, `internal/server` HTTP/WS routes, and Kiro hooks—communicate through this single UDS namespace kernel.

```mermaid
flowchart LR
  Kiro["Kiro IDE / CLI V3 / Crew"] -->|JSON-RPC 2.0 stdio| MCP["internal/mcp (9crewd mcp-stdio)"]
  CLI["9crewd ctl ls/cat/write"] -->|Binary 9P2000.L| UDS["AF_UNIX /tmp/9crew-9p.sock"]
  MCP -->|Binary 9P2000.L| UDS
  HTTP["internal/server :9090"] -->|Binary 9P2000.L| UDS
  UDS --> VFS["internal/ninep Virtual Namespace"]
  VFS -->|/agents/*/ctl| Policy["internal/policy FSM"]
  VFS -->|/gates/*/decision| Policy
  VFS -->|/forecast/burn| Forecast["internal/forecast"]
  VFS -->|/otel/summary| OTel["internal/otel SQLite"]
```

## Components & Interfaces
1. **Binary Codec (`internal/ninep/wire.go`)**
   - Little-endian frame format: `[size:uint32][type:uint8][tag:uint16][payload...]`.
   - Supports `Tversion`/`Rversion` (`9P2000.L`), `Tauth`/`Rerror`, `Tattach`/`Rattach`, `Twalk`/`Rwalk`, `Topen`/`Ropen`, `Tread`/`Rread`, `Twrite`/`Rwrite`, `Tclunk`/`Rclunk`, `Tstat`/`Rstat`, and `Rlerror`.
2. **Virtual Namespace (`internal/ninep/fs.go`)**
   - Deterministic tree rooted at `/` with QID generation (`TypeDir`/`TypeFile`, unique `Path` uint64, monotonic `Vers` uint32 on mutation).
   - Read-only vs. writable permission bits (`0444` / `0644` / `0555`) enforced before mutating state.
3. **UDS Client (`internal/ninep/client.go`)**
   - Connection pool or per-call session with `Tversion` -> `Tattach` -> `Twalk` -> `Topen` -> `Tread`/`Twrite` -> `Tclunk` lifecycle and explicit microsecond RTT measurement.

## Correctness Properties (PBT Invariants)

*A property is a universal invariant verified across randomized inputs in `internal/pbt/` and `internal/ninep/ninep_test.go`, never a hand-picked example alone.*

### Property 1: Wire Frame Encode/Decode Roundtrip
*For any* valid `9P2000.L` message type, `uint16` tag, FID, offset, and arbitrary byte payload up to `msize - header`, encoding the frame to wire bytes and decoding it back MUST yield an identical struct (`Decode(Encode(m)) == m`) and exact `uint32(len(wire))` prefix.
**Validates: Requirements 1.1, 1.2**

### Property 2: Malformed Frame & Unknown FID Safety
*For any* truncated byte slice, oversized length header, or unattached/clunked FID, the `9P2000.L` decoder and session dispatcher MUST return a structured protocol error (`Rerror`/`Rlerror`) without panicking or corrupting sibling sessions.
**Validates: Requirements 1.2, 1.3**

### Property 3: Write-Read Consistency & Read-Only Enforcement
*For any* valid writable control path (`/agents/<id>/ctl`, `/gates/<id>/decision`) and valid command, writing over `9P2000.L` MUST increment QID version/state deterministically and reflect in subsequent reads of `/agents/<id>/status` or `/gates/<id>/proposal`; *for any* read-only path (`/otel/summary`, `/forecast/burn`, `/gates/<id>/proposal`), `Twrite` MUST return an error and preserve byte-for-byte prior read contents.
**Validates: Requirements 2.2, 2.3, 2.5**

### Property 4: Concurrent Walk/Read/Clunk Isolation
*For any* concurrent interleaving of `N` goroutines walking, opening, reading, and clunking arbitrary paths over `AF_UNIX`, zero data races (`go test -race`) and zero leaked open FIDs after client disconnect SHALL occur.
**Validates: Requirements 1.3, 3.1**

## Testing & Audit Strategy
- Unit + race + property-based tests via `go test -race ./internal/ninep/... ./internal/pbt/...`.
- Live `9crewd ctl ls /`, `9crewd ctl cat /otel/summary`, and `scripts/otel_bench.sh` verifying sub-millisecond `ninep_rtt_p50_us`.
