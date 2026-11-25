import { FormEvent, useEffect, useMemo, useRef, useState } from 'react'
import {
  fetchNinePTree,
  fetchOtelSummary,
  readNinePFile,
  triggerDemoScenario,
  writeNinePFile,
} from '../api'
import {
  DemoScenario,
  DrawerTab,
  NamespaceScope,
  NinePNode,
  NinePReadResult,
  OtelSummary,
  Snapshot,
} from '../types'
import { ForecastSparkline } from './ForecastSparkline'

interface InspectorDrawerProps {
  open: boolean
  activeTab: DrawerTab
  scope: NamespaceScope
  snapshot: Snapshot | null
  onClose: () => void
  onTabChange: (tab: DrawerTab) => void
  onScopeChange: (scope: NamespaceScope) => void
  onSnapshotUpdate: (snapshot: Snapshot) => void
  onRefreshSnapshot: () => Promise<void>
}

const SCOPES: NamespaceScope[] = ['all', '/agents', '/gates', '/specs', '/forecast', '/otel']

export function InspectorDrawer({
  open,
  activeTab,
  scope,
  snapshot,
  onClose,
  onTabChange,
  onScopeChange,
  onSnapshotUpdate,
  onRefreshSnapshot,
}: InspectorDrawerProps) {
  const closeBtnRef = useRef<HTMLButtonElement | null>(null)

  const [treeNodes, setTreeNodes] = useState<NinePNode[]>([])
  const [treeLoading, setTreeLoading] = useState(false)
  const [selectedPath, setSelectedPath] = useState<string>('')
  const [fileRead, setFileRead] = useState<NinePReadResult | null>(null)
  const [readLoading, setReadLoading] = useState(false)
  const [writeInput, setWriteInput] = useState('')
  const [writeStatus, setWriteStatus] = useState<string | null>(null)
  const [otelLive, setOtelLive] = useState<OtelSummary | null>(null)
  const [selectedScenario, setSelectedScenario] = useState<DemoScenario>('destructive_push')
  const [scenarioBusy, setScenarioBusy] = useState(false)
  const [drawerError, setDrawerError] = useState<string | null>(null)

  useEffect(() => {
    if (!open) return
    closeBtnRef.current?.focus()

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault()
        onClose()
      }
    }
    window.addEventListener('keydown', handleKeyDown)
    return () => window.removeEventListener('keydown', handleKeyDown)
  }, [open, onClose])

  useEffect(() => {
    if (!open || activeTab !== 'files') return
    let cancelled = false
    setTreeLoading(true)
    setDrawerError(null)
    fetchNinePTree()
      .then((nodes) => {
        if (cancelled) return
        setTreeNodes(nodes)
        setTreeLoading(false)
      })
      .catch((err: unknown) => {
        if (cancelled) return
        setTreeLoading(false)
        setDrawerError(err instanceof Error ? err.message : 'Failed to load 9P tree')
      })
    return () => {
      cancelled = true
    }
  }, [open, activeTab, snapshot?.paths.length])

  useEffect(() => {
    if (!open || activeTab !== 'otel') return
    let cancelled = false
    setDrawerError(null)
    fetchOtelSummary()
      .then((summary) => {
        if (!cancelled) setOtelLive(summary)
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          setDrawerError(err instanceof Error ? err.message : 'Failed to load OTel ledger')
        }
      })
    return () => {
      cancelled = true
    }
  }, [open, activeTab])

  const effectiveNodes = useMemo<NinePNode[]>(() => {
    if (treeNodes.length > 0) {
      return treeNodes.filter((node) => !node.is_dir)
    }
    const fallbackPaths = snapshot?.paths ?? []
    return fallbackPaths.map((path) => ({
      path,
      name: path.split('/').filter(Boolean).pop() ?? path,
      is_dir: false,
      writable: path.endsWith('/ctl') || path.endsWith('/decision'),
      size: 0,
    }))
  }, [treeNodes, snapshot?.paths])

  const filteredNodes = useMemo(() => {
    if (scope === 'all') return effectiveNodes
    return effectiveNodes.filter((node) => node.path.startsWith(scope))
  }, [effectiveNodes, scope])

  useEffect(() => {
    if (!open || activeTab !== 'files' || filteredNodes.length === 0) return
    const currentStillVisible = filteredNodes.some((n) => n.path === selectedPath)
    if (!currentStillVisible) {
      const firstPath = filteredNodes[0].path
      setSelectedPath(firstPath)
      void loadFile(firstPath)
    }
  }, [open, activeTab, filteredNodes, selectedPath])

  async function loadFile(path: string) {
    setSelectedPath(path)
    setReadLoading(true)
    setWriteStatus(null)
    setDrawerError(null)
    try {
      const result = await readNinePFile(path)
      setFileRead(result)
    } catch (err: unknown) {
      setDrawerError(err instanceof Error ? err.message : `Failed reading ${path}`)
    } finally {
      setReadLoading(false)
    }
  }

  async function submitWrite(path: string, data: string) {
    if (!path || !data.trim()) return
    setDrawerError(null)
    setWriteStatus('Writing over 9P...')
    try {
      const res = await writeNinePFile(path, data.trim())
      setWriteStatus(`Wrote ${res.bytes} B to ${res.path} (${res.rtt_us} us)`)
      setWriteInput('')
      await loadFile(path)
      await onRefreshSnapshot()
    } catch (err: unknown) {
      setWriteStatus(null)
      setDrawerError(err instanceof Error ? err.message : `Failed writing ${path}`)
    }
  }

  function handleWriteSubmit(event: FormEvent) {
    event.preventDefault()
    void submitWrite(selectedPath, writeInput)
  }

  async function handleRunScenario(event: FormEvent) {
    event.preventDefault()
    setScenarioBusy(true)
    setDrawerError(null)
    try {
      const result = await triggerDemoScenario(selectedScenario)
      if (result.snapshot) {
        onSnapshotUpdate(result.snapshot)
      } else {
        await onRefreshSnapshot()
      }
    } catch (err: unknown) {
      setDrawerError(err instanceof Error ? err.message : 'Failed triggering scenario')
    } finally {
      setScenarioBusy(false)
    }
  }

  if (!open) return null

  const activeNode = filteredNodes.find((n) => n.path === selectedPath)
  const isWritable =
    activeNode?.writable === true ||
    selectedPath.endsWith('/ctl') ||
    selectedPath.endsWith('/decision')

  const quickCommands = selectedPath.endsWith('/ctl')
    ? ['ping', 'halt', 'resume', 'reset']
    : selectedPath.endsWith('/decision')
      ? ['approve', 'halt']
      : []

  const otelData = otelLive ?? snapshot?.otel
  const spans = otelData?.spans ?? []
  const maxSpanMs = Math.max(...spans.map((s) => s.duration_ms), 1)
  const forecast = snapshot?.forecast

  return (
    <div
      className="drawer-backdrop"
      onClick={(event) => {
        if (event.target === event.currentTarget) {
          onClose()
        }
      }}
    >
      <aside
        className="drawer-panel"
        role="dialog"
        aria-modal="true"
        aria-labelledby="drawer-title"
      >
        <div className="drawer-header">
          <div>
            <h2 id="drawer-title" className="drawer-title">
              Telemetry &amp; Plan 9 Inspector
            </h2>
            <p className="mono-meta">
              9P2000.L UDS namespace, OpenTelemetry ledger, and burn forecast
            </p>
          </div>
          <button
            ref={closeBtnRef}
            type="button"
            className="btn-subtle"
            onClick={onClose}
            aria-label="Close inspector drawer"
          >
            Close (Esc)
          </button>
        </div>

        <div className="drawer-tabs" role="tablist" aria-label="Inspector sections">
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === 'files'}
            className="drawer-tab"
            onClick={() => onTabChange('files')}
          >
            9P Files
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === 'otel'}
            className="drawer-tab"
            onClick={() => onTabChange('otel')}
          >
            OTel Ledger
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === 'forecast'}
            className="drawer-tab"
            onClick={() => onTabChange('forecast')}
          >
            Forecast &amp; Scenarios
          </button>
        </div>

        <div className="drawer-body">
          {drawerError && (
            <div className="drawer-error" role="alert">
              {drawerError}
            </div>
          )}

          {activeTab === 'files' && (
            <>
              <div className="scope-bar" role="group" aria-label="Filter 9P paths">
                {SCOPES.map((item) => (
                  <button
                    key={item}
                    type="button"
                    className="scope-chip"
                    data-active={scope === item}
                    onClick={() => onScopeChange(item)}
                  >
                    {item === 'all' ? 'All paths' : item}
                  </button>
                ))}
              </div>

              {scope === '/specs' && snapshot && snapshot.specs.length > 0 && (
                <div className="scenario-form">
                  <div className="section-subtitle">Spec &amp; Property-Based Test Status</div>
                  {snapshot.specs.map((spec) => (
                    <div
                      key={spec.name}
                      className="mono-meta"
                      style={{ display: 'flex', justifyContent: 'space-between', gap: '12px' }}
                    >
                      <span>{spec.name}</span>
                      <span>
                        status: {spec.status} · pbt: {spec.pbt_status} · cov: {spec.coverage}
                      </span>
                    </div>
                  ))}
                </div>
              )}

              <div className="ninep-split">
                <div className="file-list" aria-label="9P virtual files">
                  {treeLoading && filteredNodes.length === 0 && (
                    <div className="file-item">Loading 9P tree...</div>
                  )}
                  {!treeLoading && filteredNodes.length === 0 && (
                    <div className="file-item">No mounted files in this scope.</div>
                  )}
                  {filteredNodes.map((node) => (
                    <button
                      key={node.path}
                      type="button"
                      className="file-item"
                      data-selected={node.path === selectedPath}
                      onClick={() => void loadFile(node.path)}
                    >
                      {node.path}
                    </button>
                  ))}
                </div>

                <div className="reader-box">
                  <div className="reader-head">
                    <span className="mono-meta">{selectedPath || 'Select a 9P file'}</span>
                    <span className="mono-meta">
                      {readLoading
                        ? 'Reading...'
                        : fileRead
                          ? `${fileRead.rtt_us} us`
                          : '--'}
                    </span>
                  </div>
                  <pre className="reader-pre">
                    {fileRead ? fileRead.content : 'Select any file on the left to read via 9P.'}
                  </pre>

                  {isWritable && (
                    <form className="write-bar" onSubmit={handleWriteSubmit}>
                      <label htmlFor="ninep-write-input" className="metric-label">
                        Write to {selectedPath}
                      </label>
                      <div className="write-row">
                        <input
                          id="ninep-write-input"
                          type="text"
                          className="text-input"
                          value={writeInput}
                          onChange={(e) => setWriteInput(e.target.value)}
                          placeholder={
                            selectedPath.endsWith('/ctl') ? 'halt | resume | reset | ping' : 'approve | halt'
                          }
                        />
                        <button type="submit" className="btn-primary">
                          Write
                        </button>
                      </div>
                      {quickCommands.length > 0 && (
                        <div className="quick-cmds">
                          {quickCommands.map((cmd) => (
                            <button
                              key={cmd}
                              type="button"
                              className="btn-subtle"
                              onClick={() => void submitWrite(selectedPath, cmd)}
                            >
                              {cmd}
                            </button>
                          ))}
                        </div>
                      )}
                      {writeStatus && <div className="mono-meta">{writeStatus}</div>}
                    </form>
                  )}
                </div>
              </div>
            </>
          )}

          {activeTab === 'otel' && (
            <>
              <div className="otel-grid">
                <div className="otel-cell">
                  <span className="metric-label">Containment</span>
                  <span className="metric-value">
                    {otelData ? `${otelData.deterministic_containment_pct.toFixed(1)}%` : '--'}
                  </span>
                </div>
                <div className="otel-cell">
                  <span className="metric-label">LLM Calls / Task</span>
                  <span className="metric-value">
                    {otelData ? String(otelData.llm_calls_per_task) : '--'}
                  </span>
                </div>
                <div className="otel-cell">
                  <span className="metric-label">9P RTT p50</span>
                  <span className="metric-value">
                    {otelData ? `${Math.round(otelData.ninep_rtt_p50_us)} us` : '--'}
                  </span>
                </div>
                <div className="otel-cell">
                  <span className="metric-label">E2E p50 / p95</span>
                  <span className="metric-value">
                    {otelData
                      ? `${otelData.e2e_p50_ms.toFixed(1)} / ${otelData.e2e_p95_ms.toFixed(1)} ms`
                      : '--'}
                  </span>
                </div>
                <div className="otel-cell">
                  <span className="metric-label">Tokens / Task</span>
                  <span className="metric-value">
                    {otelData ? String(otelData.total_tokens_per_task) : '--'}
                  </span>
                </div>
                <div className="otel-cell">
                  <span className="metric-label">Wire Payload</span>
                  <span className="metric-value">
                    {otelData ? `${otelData.wire_payload_bytes} B` : '--'}
                  </span>
                </div>
              </div>

              <div className="section-subtitle">Span Waterfall ({spans.length})</div>
              <div className="span-list">
                {spans.length === 0 && (
                  <div className="span-row">
                    <span className="mono-meta">No OTel spans recorded yet.</span>
                  </div>
                )}
                {spans.map((span) => {
                  const pct = Math.max(4, Math.min(100, (span.duration_ms / maxSpanMs) * 100))
                  return (
                    <div key={span.id} className="span-row">
                      <div className="span-top">
                        <span className="mono-meta">
                          {span.name} · {span.agent_id}
                        </span>
                        <span className="mono-meta">
                          {span.deterministic ? 'deterministic' : 'llm'} ·{' '}
                          {span.duration_ms.toFixed(2)} ms · {span.rtt_us} us · {span.status}
                        </span>
                      </div>
                      <div className="span-bar-track">
                        <div className="span-bar-fill" style={{ width: `${pct}%` }} />
                      </div>
                    </div>
                  )
                })}
              </div>
            </>
          )}

          {activeTab === 'forecast' && (
            <>
              <div className="forecast-card">
                <div className="action-card-top">
                  <span className="section-subtitle">Token Burn Forecast</span>
                  <span className="mono-meta">
                    Engine: {forecast?.engine || snapshot?.sidecar_engine || 'offline'}
                  </span>
                </div>

                {forecast ? (
                  <>
                    <ForecastSparkline forecast={forecast} />
                    <div className="otel-grid">
                      <div className="otel-cell">
                        <span className="metric-label">15m Prediction</span>
                        <span className="metric-value">
                          {Math.round(forecast.predicted_tokens_15m)} tok
                        </span>
                      </div>
                      <div className="otel-cell">
                        <span className="metric-label">Anomaly Score</span>
                        <span className="metric-value">{forecast.anomaly_score.toFixed(2)}</span>
                      </div>
                      <div className="otel-cell">
                        <span className="metric-label">Circuit Breaker</span>
                        <span className="metric-value">
                          {forecast.circuit_breaker_tripped ? 'TRIPPED' : 'NORMAL'}
                        </span>
                      </div>
                    </div>
                    <div className="mono-meta">
                      Forecast latency: {forecast.forecast_latency_ms.toFixed(2)} ms
                    </div>
                  </>
                ) : (
                  <div className="mono-meta">Forecast telemetry unavailable while daemon is offline.</div>
                )}
              </div>

              <form className="scenario-form" onSubmit={handleRunScenario}>
                <label htmlFor="scenario-select" className="section-subtitle">
                  Run Live Safety Scenario
                </label>
                <div className="write-row">
                  <select
                    id="scenario-select"
                    className="select-input"
                    value={selectedScenario}
                    onChange={(e) => setSelectedScenario(e.target.value as DemoScenario)}
                  >
                    <option value="destructive_push">destructive_push (Blocks git push --force)</option>
                    <option value="runaway_loop">runaway_loop (Trips forecast circuit breaker)</option>
                    <option value="pbt_check">pbt_check (Verifies 9P &amp; policy invariants)</option>
                  </select>
                  <button type="submit" className="btn-primary" disabled={scenarioBusy}>
                    {scenarioBusy ? 'Running...' : 'Trigger Scenario'}
                  </button>
                </div>
              </form>
            </>
          )}
        </div>
      </aside>
    </div>
  )
}
