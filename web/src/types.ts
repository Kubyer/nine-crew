export interface AgentState {
  id: string
  status: string
  model: string
  task: string
  tokens: number
  tool_calls_per_min: number
  latency_ms: number
}

export interface GateRecord {
  id: string
  agent_id: string
  status: string
  action: string
  target: string
  command: string
  risk_reason: string
  policy_rule: string
  blast_radius: string
  created_at: string
  decision?: string
  decided_at?: string
}

export interface SpecState {
  name: string
  status: string
  coverage: string
  pbt_status: string
  last_counterexample?: string
}

export interface ForecastState {
  engine: string
  series: number[]
  predicted: number[]
  upper_95: number[]
  predicted_tokens_15m: number
  anomaly_score: number
  circuit_breaker_tripped: boolean
  forecast_latency_ms: number
}

export interface OtelSpan {
  id: string
  name: string
  agent_id: string
  duration_ms: number
  rtt_us: number
  deterministic: boolean
  tokens: number
  status: string
  timestamp: string
}

export interface OtelSummary {
  llm_calls_per_task: number
  deterministic_containment_pct: number
  e2e_p50_ms: number
  e2e_p95_ms: number
  ninep_rtt_p50_us: number
  total_tokens_per_task: number
  wire_payload_bytes: number
  spans: OtelSpan[]
}

export interface Snapshot {
  agents: AgentState[]
  gates: GateRecord[]
  specs: SpecState[]
  forecast: ForecastState
  otel: OtelSummary
  paths: string[]
  sidecar_engine: string
}

export interface NinePNode {
  path: string
  name: string
  is_dir: boolean
  writable: boolean
  size: number
}

export interface NinePReadResult {
  path: string
  content: string
  rtt_us: number
}

export interface NinePWriteResult {
  ok: boolean
  path: string
  bytes: number
  rtt_us: number
}

export type DemoScenario = 'destructive_push' | 'runaway_loop' | 'pbt_check'

export type DrawerTab = 'files' | 'otel' | 'forecast'

export type NamespaceScope = 'all' | '/agents' | '/gates' | '/specs' | '/forecast' | '/otel'

export interface WsEnvelope {
  type?: string
  snapshot?: unknown
  gate?: unknown
  otel?: unknown
  forecast?: unknown
  agent?: unknown
}

function asRecord(value: unknown): Record<string, unknown> | null {
  if (value !== null && typeof value === 'object' && !Array.isArray(value)) {
    return value as Record<string, unknown>
  }
  return null
}

function asString(value: unknown, fallback = ''): string {
  return typeof value === 'string' ? value : fallback
}

function asNumber(value: unknown, fallback = 0): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : fallback
}

function asBoolean(value: unknown, fallback = false): boolean {
  return typeof value === 'boolean' ? value : fallback
}

function asNumberArray(value: unknown): number[] {
  if (!Array.isArray(value)) return []
  return value.filter((item): item is number => typeof item === 'number' && Number.isFinite(item))
}

function asList<T>(value: unknown, mapItem: (raw: Record<string, unknown>, key?: string) => T): T[] {
  if (Array.isArray(value)) {
    const out: T[] = []
    for (const entry of value) {
      const rec = asRecord(entry)
      if (rec) out.push(mapItem(rec))
    }
    return out
  }
  const mapObj = asRecord(value)
  if (mapObj) {
    const out: T[] = []
    for (const [key, entry] of Object.entries(mapObj)) {
      const rec = asRecord(entry)
      if (rec) out.push(mapItem(rec, key))
    }
    return out
  }
  return []
}

export function normalizeGate(raw: Record<string, unknown>, fallbackId = ''): GateRecord {
  return {
    id: asString(raw.id, fallbackId),
    agent_id: asString(raw.agent_id, 'kiro-worker-1'),
    status: asString(raw.status, 'ALLOW'),
    action: asString(raw.action),
    target: asString(raw.target),
    command: asString(raw.command),
    risk_reason: asString(raw.risk_reason),
    policy_rule: asString(raw.policy_rule),
    blast_radius: asString(raw.blast_radius, 'medium'),
    created_at: asString(raw.created_at),
    decision: asString(raw.decision) || undefined,
    decided_at: asString(raw.decided_at) || undefined,
  }
}

export function normalizeOtel(rawInput: unknown): OtelSummary {
  const raw = asRecord(rawInput) ?? {}
  return {
    llm_calls_per_task: asNumber(raw.llm_calls_per_task, 0),
    deterministic_containment_pct: asNumber(raw.deterministic_containment_pct, 100),
    e2e_p50_ms: asNumber(raw.e2e_p50_ms, 0),
    e2e_p95_ms: asNumber(raw.e2e_p95_ms, 0),
    ninep_rtt_p50_us: asNumber(raw.ninep_rtt_p50_us, 0),
    total_tokens_per_task: asNumber(raw.total_tokens_per_task, 0),
    wire_payload_bytes: asNumber(raw.wire_payload_bytes, 0),
    spans: asList(raw.spans, (span, key) => ({
      id: asString(span.id, key ?? ''),
      name: asString(span.name, 'span'),
      agent_id: asString(span.agent_id, 'kernel'),
      duration_ms: asNumber(span.duration_ms, 0),
      rtt_us: asNumber(span.rtt_us, 0),
      deterministic: asBoolean(span.deterministic, true),
      tokens: asNumber(span.tokens, 0),
      status: asString(span.status, 'ok'),
      timestamp: asString(span.timestamp),
    })),
  }
}

export function normalizeForecast(rawInput: unknown, fallbackEngine = ''): ForecastState {
  const raw = asRecord(rawInput) ?? {}
  return {
    engine: asString(raw.engine, fallbackEngine),
    series: asNumberArray(raw.series),
    predicted: asNumberArray(raw.predicted),
    upper_95: asNumberArray(raw.upper_95),
    predicted_tokens_15m: asNumber(raw.predicted_tokens_15m, 0),
    anomaly_score: asNumber(raw.anomaly_score, 0),
    circuit_breaker_tripped: asBoolean(raw.circuit_breaker_tripped, false),
    forecast_latency_ms: asNumber(raw.forecast_latency_ms, 0),
  }
}

export function normalizeSnapshot(rawInput: unknown): Snapshot {
  const raw = asRecord(rawInput) ?? {}
  const sidecarEngine = asString(raw.sidecar_engine)
  const paths = Array.isArray(raw.paths)
    ? raw.paths.filter((p): p is string => typeof p === 'string')
    : []

  return {
    agents: asList(raw.agents, (agent, key) => ({
      id: asString(agent.id, key ?? 'agent'),
      status: asString(agent.status, 'idle'),
      model: asString(agent.model, 'local'),
      task: asString(agent.task),
      tokens: asNumber(agent.tokens, 0),
      tool_calls_per_min: asNumber(agent.tool_calls_per_min, 0),
      latency_ms: asNumber(agent.latency_ms, 0),
    })),
    gates: asList(raw.gates, (gate, key) => normalizeGate(gate, key ?? '')),
    specs: asList(raw.specs, (spec, key) => ({
      name: asString(spec.name, key ?? 'spec'),
      status: asString(spec.status, 'pending'),
      coverage: asString(spec.coverage, '0%'),
      pbt_status: asString(spec.pbt_status, 'pending'),
      last_counterexample: asString(spec.last_counterexample) || undefined,
    })),
    forecast: normalizeForecast(raw.forecast, sidecarEngine),
    otel: normalizeOtel(raw.otel),
    paths,
    sidecar_engine: sidecarEngine,
  }
}

export function normalizeTree(rawInput: unknown): NinePNode[] {
  const out: NinePNode[] = []

  function pushNode(rec: Record<string, unknown>) {
    const path = asString(rec.path)
    if (!path) return
    const name = asString(rec.name, path.split('/').filter(Boolean).pop() ?? path)
    const isDir = asBoolean(rec.is_dir, false)
    const defaultWritable = path.endsWith('/ctl') || path.endsWith('/decision')
    const writable = asBoolean(rec.writable, defaultWritable)
    out.push({
      path,
      name,
      is_dir: isDir,
      writable,
      size: asNumber(rec.size, 0),
    })
    if (Array.isArray(rec.children)) {
      for (const child of rec.children) {
        const childRec = asRecord(child)
        if (childRec) pushNode(childRec)
      }
    }
  }

  if (Array.isArray(rawInput)) {
    for (const item of rawInput) {
      if (typeof item === 'string') {
        out.push({
          path: item,
          name: item.split('/').filter(Boolean).pop() ?? item,
          is_dir: false,
          writable: item.endsWith('/ctl') || item.endsWith('/decision'),
          size: 0,
        })
      } else {
        const rec = asRecord(item)
        if (rec) pushNode(rec)
      }
    }
    return out
  }

  const root = asRecord(rawInput)
  if (!root) return out

  const list = root.nodes ?? root.tree ?? root.entries ?? root.paths
  if (Array.isArray(list)) {
    return normalizeTree(list)
  }
  if (typeof root.path === 'string') {
    pushNode(root)
  }
  return out
}

export function isGateBlocked(gate: GateRecord): boolean {
  const status = gate.status.toUpperCase()
  return status === 'PENDING_HUMAN' || status === 'BLOCKED' || status === 'PENDING'
}
