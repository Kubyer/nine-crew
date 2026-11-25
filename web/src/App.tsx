import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  buildWsUrl,
  decideGate,
  fetchSnapshot,
  triggerDemoScenario,
} from './api'
import { InspectorDrawer } from './components/InspectorDrawer'
import {
  DrawerTab,
  GateRecord,
  NamespaceScope,
  Snapshot,
  WsEnvelope,
  isGateBlocked,
  normalizeForecast,
  normalizeGate,
  normalizeOtel,
  normalizeSnapshot,
} from './types'

type WsConnectionState = 'connecting' | 'connected' | 'offline'

interface OptimisticGateDecision {
  gateId: string
  decision: 'approve' | 'halt'
}

export function App() {
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null)
  const [daemonError, setDaemonError] = useState<string | null>(null)
  const [wsState, setWsState] = useState<WsConnectionState>('connecting')
  const [wsGeneration, setWsGeneration] = useState(0)

  const [optimisticDecision, setOptimisticDecision] = useState<OptimisticGateDecision | null>(null)
  const [triggerBusy, setTriggerBusy] = useState(false)
  const [decisionBusy, setDecisionBusy] = useState(false)

  const [drawerOpen, setDrawerOpen] = useState(false)
  const [drawerTab, setDrawerTab] = useState<DrawerTab>('otel')
  const [drawerScope, setDrawerScope] = useState<NamespaceScope>('all')

  const lastTriggerRef = useRef<HTMLElement | null>(null)

  const refreshSnapshot = useCallback(async () => {
    try {
      const next = await fetchSnapshot()
      setSnapshot(next)
      setDaemonError(null)
    } catch (err: unknown) {
      setDaemonError(err instanceof Error ? err.message : 'Unable to reach 9Crew daemon')
    }
  }, [])

  useEffect(() => {
    void refreshSnapshot()
  }, [refreshSnapshot])

  useEffect(() => {
    let active = true
    setWsState('connecting')
    const socket = new WebSocket(buildWsUrl())

    socket.onopen = () => {
      if (!active) return
      setWsState('connected')
    }

    socket.onmessage = (event) => {
      if (!active || typeof event.data !== 'string') return
      try {
        const envelope = JSON.parse(event.data) as WsEnvelope & Record<string, unknown>
        if (envelope.snapshot && typeof envelope.snapshot === 'object') {
          setSnapshot(normalizeSnapshot(envelope.snapshot))
          setDaemonError(null)
          setOptimisticDecision(null)
          return
        }
        if (Array.isArray(envelope.agents) || Array.isArray(envelope.gates)) {
          setSnapshot(normalizeSnapshot(envelope))
          setDaemonError(null)
          setOptimisticDecision(null)
          return
        }

        setSnapshot((prev) => {
          if (!prev) return prev
          let nextGates = prev.gates
          if (envelope.gate && typeof envelope.gate === 'object' && !Array.isArray(envelope.gate)) {
            const incomingGate = normalizeGate(envelope.gate as Record<string, unknown>)
            const idx = prev.gates.findIndex((g) => g.id === incomingGate.id)
            nextGates =
              idx >= 0
                ? prev.gates.map((g, i) => (i === idx ? incomingGate : g))
                : [incomingGate, ...prev.gates]
          }
          const nextOtel =
            envelope.otel && typeof envelope.otel === 'object'
              ? normalizeOtel(envelope.otel)
              : prev.otel
          const nextForecast =
            envelope.forecast && typeof envelope.forecast === 'object'
              ? normalizeForecast(envelope.forecast, prev.sidecar_engine)
              : prev.forecast
          return {
            ...prev,
            gates: nextGates,
            otel: nextOtel,
            forecast: nextForecast,
          }
        })
        setOptimisticDecision(null)
      } catch (parseErr: unknown) {
        setDaemonError(
          parseErr instanceof Error ? `Stream frame error: ${parseErr.message}` : 'Stream frame error',
        )
      }
    }

    socket.onerror = () => {
      if (!active) return
      setWsState('offline')
    }

    socket.onclose = () => {
      if (!active) return
      setWsState('offline')
    }

    const handleVisibilityOrFocus = () => {
      if (document.visibilityState === 'visible') {
        void refreshSnapshot()
      }
    }
    window.addEventListener('online', handleVisibilityOrFocus)
    document.addEventListener('visibilitychange', handleVisibilityOrFocus)

    return () => {
      active = false
      window.removeEventListener('online', handleVisibilityOrFocus)
      document.removeEventListener('visibilitychange', handleVisibilityOrFocus)
      socket.close()
    }
  }, [wsGeneration, refreshSnapshot])

  const effectiveSnapshot = useMemo<Snapshot | null>(() => {
    if (!snapshot) return null
    if (!optimisticDecision) return snapshot

    const nextStatus = optimisticDecision.decision === 'approve' ? 'APPROVED_EXECUTED' : 'HALTED_SAFE'
    const targetGate = snapshot.gates.find((g) => g.id === optimisticDecision.gateId)
    return {
      ...snapshot,
      gates: snapshot.gates.map((gate) =>
        gate.id === optimisticDecision.gateId
          ? { ...gate, status: nextStatus, decision: optimisticDecision.decision }
          : gate,
      ),
      agents:
        optimisticDecision.decision === 'halt' && targetGate
          ? snapshot.agents.map((agent) =>
              agent.id === targetGate.agent_id ? { ...agent, status: 'halted' } : agent,
            )
          : snapshot.agents,
    }
  }, [snapshot, optimisticDecision])

  const blockedGate = useMemo<GateRecord | null>(() => {
    if (!effectiveSnapshot) return null
    return effectiveSnapshot.gates.find((gate) => isGateBlocked(gate)) ?? null
  }, [effectiveSnapshot])

  function openDrawer(tab: DrawerTab, scope: NamespaceScope) {
    lastTriggerRef.current = document.activeElement as HTMLElement | null
    setDrawerTab(tab)
    setDrawerScope(scope)
    setDrawerOpen(true)
  }

  function closeDrawer() {
    setDrawerOpen(false)
    lastTriggerRef.current?.focus()
  }

  async function handleGateDecision(decision: 'approve' | 'halt') {
    if (!blockedGate || decisionBusy) return
    const gateId = blockedGate.id
    setOptimisticDecision({ gateId, decision })
    setDecisionBusy(true)
    setDaemonError(null)
    try {
      const result = await decideGate(
        gateId,
        decision,
        decision === 'approve' ? 'Approved in 9Crew control surface' : 'Halted by human operator',
      )
      if (result.gate) {
        setSnapshot((prev) => {
          if (!prev) return prev
          return {
            ...prev,
            gates: prev.gates.map((g) => (g.id === gateId ? result.gate! : g)),
          }
        })
      }
      await refreshSnapshot()
      setOptimisticDecision(null)
    } catch (err: unknown) {
      setOptimisticDecision(null)
      setDaemonError(err instanceof Error ? err.message : `Failed to ${decision} gate ${gateId}`)
    } finally {
      setDecisionBusy(false)
    }
  }

  async function handleRunSafetyCheck() {
    if (triggerBusy) return
    setTriggerBusy(true)
    setDaemonError(null)
    try {
      const result = await triggerDemoScenario('destructive_push')
      if (result.snapshot) {
        setSnapshot(result.snapshot)
      } else {
        await refreshSnapshot()
      }
    } catch (err: unknown) {
      setDaemonError(err instanceof Error ? err.message : 'Safety check failed: daemon unreachable')
    } finally {
      setTriggerBusy(false)
    }
  }

  function handleReconnect() {
    setDaemonError(null)
    setWsGeneration((prev) => prev + 1)
    void refreshSnapshot()
  }

  const agents = effectiveSnapshot?.agents ?? []
  const gates = effectiveSnapshot?.gates ?? []
  const specs = effectiveSnapshot?.specs ?? []
  const forecast = effectiveSnapshot?.forecast
  const otel = effectiveSnapshot?.otel

  const pendingGatesCount = gates.filter((g) => isGateBlocked(g)).length
  const passingSpecsCount = specs.filter((s) => s.status.toLowerCase() === 'pass').length
  const activeAgentsCount = agents.length
  const activeBlockedAgent = agents.some((a) => a.status.toLowerCase() === 'blocked')

  const engineLabel = forecast?.engine || effectiveSnapshot?.sidecar_engine || 'offline'
  const engineIsFallback = engineLabel.includes('fallback')

  const containmentText = otel ? `${Math.round(otel.deterministic_containment_pct)}%` : 'n/a'
  const llmCallsText = otel
    ? `${otel.llm_calls_per_task} ${otel.llm_calls_per_task === 1 ? 'call' : 'calls'}`
    : 'n/a'
  const rttText = otel ? `${Math.round(otel.ninep_rtt_p50_us)} us` : 'n/a'

  const showOfflineBanner = daemonError !== null || (snapshot !== null && wsState === 'offline')

  const wsLabel =
    wsState === 'connected'
      ? 'Live stream connected'
      : wsState === 'connecting'
        ? 'Connecting stream'
        : 'Stream disconnected'

  return (
    <div className="page-shell">
      <main className="hud-frame">
        <header className="header-strip">
          <div className="brand-block">
            <h1 className="brand-title">9Crew</h1>
            <p className="brand-purpose">
              File-based safety gates and live token limits for Kiro coding agents.
            </p>
          </div>

          <div className="telemetry-strip" aria-label="Live telemetry metrics">
            <div className="metric-cell">
              <span className="metric-label">Rule Containment</span>
              <span className="metric-value">{containmentText}</span>
            </div>
            <div className="metric-cell">
              <span className="metric-label">LLM Calls</span>
              <span className="metric-value">{llmCallsText}</span>
            </div>
            <div className="metric-cell">
              <span className="metric-label">9P RTT</span>
              <span className="metric-value">{rttText}</span>
            </div>
          </div>
        </header>

        {showOfflineBanner && (
          <div className="status-banner" role="alert">
            <span className="status-banner-text">
              {daemonError
                ? `Offline (127.0.0.1:9090): ${daemonError}`
                : 'Live stream disconnected from 9Crew daemon.'}
            </span>
            <button type="button" className="btn-subtle" onClick={handleReconnect}>
              Reconnect
            </button>
          </div>
        )}

        <section className="namespace-panel" aria-label="Plan 9 filesystem index">
          <div className="panel-header">
            <span className="panel-title">Plan 9 Filesystem — click any row to inspect</span>
          </div>
          <div className="namespace-list">
            <button
              type="button"
              className="namespace-row"
              onClick={() => openDrawer('files', '/agents')}
            >
              <span className="namespace-path">/agents</span>
              <span className="namespace-desc">Agent sessions</span>
              <span className="namespace-count">
                {effectiveSnapshot
                  ? activeBlockedAgent
                    ? `${activeAgentsCount} blocked`
                    : `${activeAgentsCount} ready`
                  : 'n/a'}
              </span>
              <svg
                className="namespace-chevron"
                width="12"
                height="12"
                viewBox="0 0 12 12"
                aria-hidden="true"
              >
                <path d="M4.5 2.5L8 6L4.5 9.5" stroke="#525252" strokeWidth="1.5" fill="none" />
              </svg>
            </button>

            <button
              type="button"
              className="namespace-row"
              onClick={() => openDrawer('files', '/gates')}
            >
              <span className="namespace-path">/gates</span>
              <span className="namespace-desc">Approval gates</span>
              <span className="namespace-count">
                {effectiveSnapshot ? `${pendingGatesCount} pending` : 'n/a'}
              </span>
              <svg
                className="namespace-chevron"
                width="12"
                height="12"
                viewBox="0 0 12 12"
                aria-hidden="true"
              >
                <path d="M4.5 2.5L8 6L4.5 9.5" stroke="#525252" strokeWidth="1.5" fill="none" />
              </svg>
            </button>

            <button
              type="button"
              className="namespace-row"
              onClick={() => openDrawer('files', '/specs')}
            >
              <span className="namespace-path">/specs</span>
              <span className="namespace-desc">Spec checks</span>
              <span className="namespace-count">
                {effectiveSnapshot ? `${passingSpecsCount}/${specs.length} passing` : 'n/a'}
              </span>
              <svg
                className="namespace-chevron"
                width="12"
                height="12"
                viewBox="0 0 12 12"
                aria-hidden="true"
              >
                <path d="M4.5 2.5L8 6L4.5 9.5" stroke="#525252" strokeWidth="1.5" fill="none" />
              </svg>
            </button>

            <button
              type="button"
              className="namespace-row"
              onClick={() => openDrawer('forecast', '/forecast')}
            >
              <span className="namespace-path">/forecast</span>
              <span className="namespace-desc">Token forecast</span>
              <span className="namespace-count">
                {forecast
                  ? forecast.circuit_breaker_tripped
                    ? 'Breaker tripped'
                    : 'Normal'
                  : 'n/a'}
              </span>
              <svg
                className="namespace-chevron"
                width="12"
                height="12"
                viewBox="0 0 12 12"
                aria-hidden="true"
              >
                <path d="M4.5 2.5L8 6L4.5 9.5" stroke="#525252" strokeWidth="1.5" fill="none" />
              </svg>
            </button>
          </div>
        </section>

        <section className="action-card" aria-label="Human safety decision">
          {blockedGate ? (
            <>
              <div className="action-card-top">
                <span className="status-pill-blocked">BLOCKED</span>
                <span className="mono-meta">
                  {blockedGate.id} · {blockedGate.agent_id}
                </span>
              </div>

              <h2 className="action-heading">Human approval required before execution</h2>

              <div className="command-box">
                {blockedGate.command || `${blockedGate.action} ${blockedGate.target}`.trim()}
              </div>

              <p className="action-summary">
                {blockedGate.risk_reason || 'Destructive action paused before execution.'}
              </p>

              <div className="mono-meta">
                Rule: {blockedGate.policy_rule || 'policy-gate'} · Blast:{' '}
                {blockedGate.blast_radius} · Anomaly:{' '}
                {forecast ? forecast.anomaly_score.toFixed(2) : '0.00'}
              </div>

              <div className="action-buttons">
                <button
                  type="button"
                  className="btn-primary"
                  disabled={decisionBusy}
                  onClick={() => void handleGateDecision('approve')}
                >
                  Approve Action
                </button>
                <button
                  type="button"
                  className="btn-secondary"
                  disabled={decisionBusy}
                  onClick={() => void handleGateDecision('halt')}
                >
                  Halt Agent
                </button>
              </div>
            </>
          ) : forecast?.circuit_breaker_tripped ? (
            <>
              <div className="action-card-top">
                <span className="status-pill-tripped">BREAKER TRIPPED</span>
                <span className="mono-meta">
                  {engineIsFallback
                    ? `Forecast engine: ${engineLabel} (sidecar offline)`
                    : `Forecast engine: ${engineLabel}`}
                </span>
              </div>

              <h2 className="action-heading">Token usage limit tripped</h2>

              <p className="action-summary">
                Predicted burn ({Math.round(forecast.predicted_tokens_15m)} tokens) exceeded safe
                limits (anomaly {forecast.anomaly_score.toFixed(2)}). Inspect the forecast or reset
                the flagged agent before running new checks.
              </p>

              <div className="action-buttons">
                <button
                  type="button"
                  className="btn-primary"
                  onClick={() => openDrawer('forecast', '/forecast')}
                >
                  Inspect Forecast
                </button>
                <button
                  type="button"
                  className="btn-secondary"
                  disabled={triggerBusy}
                  onClick={() => void handleRunSafetyCheck()}
                >
                  {triggerBusy ? 'Running Check...' : 'Run Safety Check'}
                </button>
              </div>
            </>
          ) : (
            <>
              <div className="action-card-top">
                <span className="status-pill-ready">
                  {effectiveSnapshot ? 'READY' : 'OFFLINE'}
                </span>
                <span className="mono-meta">
                  {engineIsFallback
                    ? `Forecast engine: ${engineLabel} (sidecar offline)`
                    : `Forecast engine: ${engineLabel}`}
                </span>
              </div>

              <h2 className="action-heading">
                {!effectiveSnapshot
                  ? 'Waiting for 9Crew daemon'
                  : triggerBusy
                    ? 'Running deterministic safety check'
                    : 'No blocked actions'}
              </h2>

              <p className="action-summary">
                {!effectiveSnapshot
                  ? 'Start 9crewd serve on 127.0.0.1:9090 to inspect live Plan 9 files and safety gates.'
                  : triggerBusy
                    ? 'Evaluating 9P file guards, destructive command rules, and token burn limits.'
                    : 'No blocked commands. Run a harmless simulated check to test human approval (Approve or Halt).'}
              </p>

              <div className="action-buttons">
                <button
                  type="button"
                  className="btn-primary"
                  disabled={triggerBusy || !effectiveSnapshot}
                  onClick={() => void handleRunSafetyCheck()}
                >
                  {triggerBusy ? 'Running Check...' : 'Run Safety Check'}
                </button>
              </div>
            </>
          )}
        </section>

        <footer className="footer-bar">
          <span className="mono-meta">{wsLabel}</span>
          <button
            type="button"
            className="btn-subtle"
            aria-expanded={drawerOpen}
            onClick={() => openDrawer('otel', 'all')}
          >
            Inspect Telemetry
          </button>
        </footer>
      </main>

      <InspectorDrawer
        open={drawerOpen}
        activeTab={drawerTab}
        scope={drawerScope}
        snapshot={effectiveSnapshot}
        onClose={closeDrawer}
        onTabChange={setDrawerTab}
        onScopeChange={setDrawerScope}
        onSnapshotUpdate={setSnapshot}
        onRefreshSnapshot={refreshSnapshot}
      />
    </div>
  )
}
