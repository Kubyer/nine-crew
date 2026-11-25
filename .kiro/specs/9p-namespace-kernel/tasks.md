# Implementation Plan — `9p-namespace-kernel`

- [ ] 1. Implement binary `9P2000.L` wire protocol encoder/decoder (`internal/ninep/wire.go`)
  - Encode/decode little-endian `Tversion`, `Tattach`, `Twalk`, `Topen`, `Tread`, `Twrite`, `Tclunk`, `Tstat`, and `R*`/`Rlerror` frames with strict `msize` bounds.
  - _Requirements: 1.1, 1.2_
- [ ]* 1.1 Write PBT property test for binary `9P2000.L` wire frame roundtrip and malformed-frame panic safety (**Property 1**, **Property 2**)
  - Generate randomized tags, FIDs, offsets, paths, and binary payloads in `internal/pbt/` and `internal/ninep/ninep_test.go`.
  - _Validates: Requirements 1.1, 1.2, 1.3_
- [ ] 2. Implement synthetic hierarchical VFS & `AF_UNIX` UDS server (`internal/ninep/fs.go`)
  - Mount `/agents/<id>/{status,ctl,trace,metrics}`, `/gates/<id>/{proposal,decision}`, `/specs/<name>/{status,pbt}`, `/forecast/burn`, and `/otel/summary`.
  - Enforce permission bits (`0444` read-only vs `0644` writable control/decision files) and deterministic FID cleanup on `Tclunk` / EOF.
  - _Requirements: 1.3, 2.1, 2.2, 2.3, 2.4, 2.5_
- [ ]* 2.1 Write PBT property test for read-only immutability and concurrent FID isolation (**Property 3**, **Property 4**)
  - Run concurrent `go test -race` walks/reads/writes across read-only and writable synthetic paths.
  - _Validates: Requirements 1.3, 2.3, 2.5_
- [ ] 3. Implement `9P2000.L` UDS client, `9crewd ctl` CLI, `9crewd mcp-stdio` tools, and HTTP `/api/9p/*` routes
  - Expose `9crewd ctl <ls|cat|write> <path> [data]`, MCP `9p_ls`/`9p_read`/`9p_write`, and `:9090` `/api/9p/{tree,read,write}` backed by live UDS calls with `rtt_us` OTel timing.
  - _Requirements: 1.4, 3.1, 3.2, 3.3_
- [ ] 4. Checkpoint — Verify all `9p-namespace-kernel` tests and live CLI/UDS RTT benchmarks pass
  - Run `go test -race ./internal/ninep/... ./internal/pbt/...` and `./scripts/otel_bench.sh`.
