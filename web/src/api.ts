import {
  DemoScenario,
  GateRecord,
  NinePNode,
  NinePReadResult,
  NinePWriteResult,
  OtelSummary,
  Snapshot,
  normalizeGate,
  normalizeOtel,
  normalizeSnapshot,
  normalizeTree,
} from './types'

async function parseErrorMessage(response: Response): Promise<string> {
  const fallback =
    response.status >= 500
      ? 'Daemon unreachable on 127.0.0.1:9090'
      : `HTTP ${response.status} ${response.statusText}`.trim()
  try {
    const text = await response.text()
    if (!text) return fallback
    try {
      const parsed = JSON.parse(text) as Record<string, unknown>
      if (typeof parsed.error === 'string' && parsed.error.length > 0) {
        return parsed.error
      }
      if (typeof parsed.message === 'string' && parsed.message.length > 0) {
        return parsed.message
      }
    } catch (parseErr) {
      if (parseErr instanceof Error) {
        return text
      }
    }
    return text
  } catch (readErr) {
    return readErr instanceof Error ? readErr.message : fallback
  }
}

async function requestJson<T>(url: string, init?: RequestInit): Promise<T> {
  const response = await fetch(url, init)
  if (!response.ok) {
    throw new Error(await parseErrorMessage(response))
  }
  return (await response.json()) as T
}

export async function fetchSnapshot(): Promise<Snapshot> {
  const data = await requestJson<unknown>('/api/snapshot')
  return normalizeSnapshot(data)
}

export async function fetchNinePTree(): Promise<NinePNode[]> {
  const data = await requestJson<unknown>('/api/9p/tree')
  return normalizeTree(data)
}

export async function readNinePFile(path: string): Promise<NinePReadResult> {
  const encoded = encodeURIComponent(path)
  const response = await fetch(`/api/9p/read?path=${encoded}`)
  if (!response.ok) {
    throw new Error(await parseErrorMessage(response))
  }
  const contentType = response.headers.get('content-type') ?? ''
  if (contentType.includes('application/json')) {
    const raw = (await response.json()) as Record<string, unknown>
    const content =
      typeof raw.content === 'string'
        ? raw.content
        : typeof raw.data === 'string'
          ? raw.data
          : JSON.stringify(raw, null, 2)
    return {
      path: typeof raw.path === 'string' ? raw.path : path,
      content,
      rtt_us: typeof raw.rtt_us === 'number' ? raw.rtt_us : 0,
    }
  }
  return {
    path,
    content: await response.text(),
    rtt_us: 0,
  }
}

export async function writeNinePFile(path: string, data: string): Promise<NinePWriteResult> {
  const raw = await requestJson<Record<string, unknown>>('/api/9p/write', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ path, data }),
  })
  return {
    ok: typeof raw.ok === 'boolean' ? raw.ok : true,
    path: typeof raw.path === 'string' ? raw.path : path,
    bytes: typeof raw.bytes === 'number' ? raw.bytes : data.length,
    rtt_us: typeof raw.rtt_us === 'number' ? raw.rtt_us : 0,
  }
}

export async function decideGate(
  gateId: string,
  decision: 'approve' | 'halt',
  reason: string,
): Promise<{ ok: boolean; gate: GateRecord | null }> {
  const raw = await requestJson<Record<string, unknown>>(
    `/api/gates/${encodeURIComponent(gateId)}/decision`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ decision, actor: 'human', reason }),
    },
  )
  const gateObj =
    raw.gate !== null && typeof raw.gate === 'object' && !Array.isArray(raw.gate)
      ? normalizeGate(raw.gate as Record<string, unknown>, gateId)
      : null
  return {
    ok: typeof raw.ok === 'boolean' ? raw.ok : true,
    gate: gateObj,
  }
}

export async function triggerDemoScenario(
  scenario: DemoScenario,
): Promise<{ ok: boolean; scenario: string; snapshot: Snapshot | null }> {
  const raw = await requestJson<Record<string, unknown>>('/api/demo/trigger', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ scenario }),
  })
  const snap =
    raw.snapshot !== null && typeof raw.snapshot === 'object'
      ? normalizeSnapshot(raw.snapshot)
      : null
  return {
    ok: typeof raw.ok === 'boolean' ? raw.ok : true,
    scenario: typeof raw.scenario === 'string' ? raw.scenario : scenario,
    snapshot: snap,
  }
}

export async function fetchOtelSummary(): Promise<OtelSummary> {
  const raw = await requestJson<unknown>('/api/otel/summary')
  return normalizeOtel(raw)
}

export function buildWsUrl(): string {
  const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  return `${protocol}//${window.location.host}/ws`
}
