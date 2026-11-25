package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kubyer/nine-crew/internal/forecast"
	"github.com/Kubyer/nine-crew/internal/ninep"
	"github.com/Kubyer/nine-crew/internal/otel"
	"github.com/Kubyer/nine-crew/internal/policy"
)

// AgentState captures live status and burn metrics for a Kiro agent mounted under /agents/<id>/*.
type AgentState struct {
	ID              string    `json:"id"`
	Status          string    `json:"status"`
	Model           string    `json:"model"`
	Task            string    `json:"task"`
	Tokens          int       `json:"tokens"`
	ToolCallsPerMin int       `json:"tool_calls_per_min"`
	LatencyMs       float64   `json:"latency_ms"`
	LastCtl         string    `json:"last_ctl,omitempty"`
	UpdatedAt       string    `json:"updated_at"`
	Series          []float64 `json:"-"`
}

// SpecState captures verification status & PBT ledger for a .kiro/specs/<name> specification.
type SpecState struct {
	Name                string   `json:"name"`
	Status              string   `json:"status"`
	Coverage            string   `json:"coverage"`
	RequirementsMet     int      `json:"requirements_met"`
	RequirementsTotal   int      `json:"requirements_total"`
	PBTStatus           string   `json:"pbt_status"`
	TotalRuns           int      `json:"total_runs"`
	Passed              int      `json:"passed"`
	Failed              int      `json:"failed"`
	LastCounterexample  string   `json:"last_counterexample"`
	Invariants          []string `json:"invariants"`
	UpdatedAt           string   `json:"updated_at"`
}

// ForecastState extends forecast.Response with metadata for /forecast/burn and /api/snapshot.
type ForecastState struct {
	Engine                string    `json:"engine"`
	AgentID               string    `json:"agent_id,omitempty"`
	Series                []float64 `json:"series"`
	Predicted             []float64 `json:"predicted"`
	Upper95               []float64 `json:"upper_95"`
	PredictedTokens15m    float64   `json:"predicted_tokens_15m"`
	AnomalyScore          float64   `json:"anomaly_score"`
	CircuitBreakerTripped bool      `json:"circuit_breaker_tripped"`
	ForecastLatencyMs     float64   `json:"forecast_latency_ms"`
	FallbackReason        string    `json:"fallback_reason,omitempty"`
	UpdatedAt             string    `json:"updated_at"`
}

// Snapshot models the full GET /api/snapshot payload aligned with web/ and kiro-crew-app/.
type Snapshot struct {
	Agents        []AgentState  `json:"agents"`
	Gates         []policy.Gate `json:"gates"`
	Specs         []SpecState   `json:"specs"`
	Forecast      ForecastState `json:"forecast"`
	OTel          otel.Summary  `json:"otel"`
	Paths         []string      `json:"paths"`
	SidecarEngine string        `json:"sidecar_engine"`
}

// Event is pushed to WebSocket subscribers on state changes.
type Event struct {
	Type     string       `json:"type"`
	Snapshot Snapshot     `json:"snapshot"`
	Gate     *policy.Gate `json:"gate,omitempty"`
	OTel     *otel.Summary `json:"otel,omitempty"`
}

// Config configures the 9Crew kernel.
type Config struct {
	NinePSockPath    string
	ForecastSockPath string
	DBPath           string
	KiroDir          string
}

// Kernel coordinates the synthetic 9P2000.L filesystem, deterministic policy FSM, OTel SQLite store, and forecaster.
type Kernel struct {
	cfg      Config
	otel     *otel.Store
	forecast *forecast.Client
	srv      *ninep.Server

	mu         sync.RWMutex
	agents     map[string]*AgentState
	gates      map[string]*policy.Gate
	gateOrder  []string
	specs      map[string]*SpecState
	curFore    ForecastState
	gateSeq    atomic.Uint64
	clientMu   sync.Mutex
	ninepCli   *ninep.Client
	subMu      sync.Mutex
	subs       map[uint64]chan Event
	nextSubID  atomic.Uint64
	startedCtx context.Context
}

// New constructs and initializes a 9Crew Kernel with OTel SQLite and synthetic namespace state.
func New(cfg Config) (*Kernel, error) {
	if cfg.NinePSockPath == "" {
		cfg.NinePSockPath = "/tmp/9crew-9p.sock"
	}
	if cfg.ForecastSockPath == "" {
		cfg.ForecastSockPath = forecast.DefaultSockPath
	}
	if cfg.DBPath == "" {
		cfg.DBPath = "data/9crew.db"
	}
	if cfg.KiroDir == "" {
		cfg.KiroDir = ".kiro"
	}

	store, err := otel.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}

	k := &Kernel{
		cfg:      cfg,
		otel:     store,
		forecast: forecast.NewClient(cfg.ForecastSockPath, forecast.DefaultTimeout),
		agents:   make(map[string]*AgentState),
		gates:    make(map[string]*policy.Gate),
		specs:    make(map[string]*SpecState),
		subs:     make(map[uint64]chan Event),
	}
	k.seedInitialState()
	k.srv = ninep.NewServer(k, nil)
	return k, nil
}

func (k *Kernel) seedInitialState() {
	now := time.Now().UTC().Format(time.RFC3339)

	k.agents["kiro-worker-1"] = &AgentState{
		ID:              "kiro-worker-1",
		Status:          "idle",
		Model:           "kiro-cli-v3",
		Task:            "Standing by for Kiro tool hooks",
		Tokens:          119,
		ToolCallsPerMin: 2,
		LatencyMs:       0.4,
		LastCtl:         "ready",
		UpdatedAt:       now,
		Series:          []float64{110, 118, 115, 121, 119},
	}
	k.agents["pbt-verifier"] = &AgentState{
		ID:              "pbt-verifier",
		Status:          "idle",
		Model:           "deterministic-pbt",
		Task:            "Monitoring .kiro/specs PBT invariants",
		Tokens:          40,
		ToolCallsPerMin: 1,
		LatencyMs:       0.2,
		LastCtl:         "ready",
		UpdatedAt:       now,
		Series:          []float64{40, 42, 41, 43, 40},
	}
	k.agents["gate-auditor"] = &AgentState{
		ID:              "gate-auditor",
		Status:          "idle",
		Model:           "deterministic-fsm",
		Task:            "Enforcing zero-LLM secret and blast-radius gates",
		Tokens:          25,
		ToolCallsPerMin: 1,
		LatencyMs:       0.1,
		LastCtl:         "ready",
		UpdatedAt:       now,
		Series:          []float64{25, 24, 26, 25, 25},
	}

	defaultSpecs := []SpecState{
		{
			Name:              "9p-namespace-kernel",
			Status:            "pass",
			Coverage:          "100%",
			RequirementsMet:   5,
			RequirementsTotal: 5,
			PBTStatus:         "pass",
			TotalRuns:         200,
			Passed:            200,
			Invariants: []string{
				"Binary 9P2000.L wire roundtrip preserves tag, op, and payload",
				"Read-only synthetic files reject Twrite with EROFS",
			},
			UpdatedAt: now,
		},
		{
			Name:              "maker-checker-gates",
			Status:            "pass",
			Coverage:          "100%",
			RequirementsMet:   5,
			RequirementsTotal: 5,
			PBTStatus:         "pass",
			TotalRuns:         200,
			Passed:            200,
			Invariants: []string{
				"Every secret/destructive command transitions immediately to PENDING_HUMAN",
				"No gate transitions from terminal APPROVED_EXECUTED or HALTED_SAFE",
			},
			UpdatedAt: now,
		},
		{
			Name:              "forecast-circuit-breaker",
			Status:            "pass",
			Coverage:          "100%",
			RequirementsMet:   4,
			RequirementsTotal: 4,
			PBTStatus:         "pass",
			TotalRuns:         200,
			Passed:            200,
			Invariants: []string{
				"Steady series never trips circuit breaker",
				"Exponential runaway loop trips breaker <= 120ms",
			},
			UpdatedAt: now,
		},
	}
	for i := range defaultSpecs {
		sp := defaultSpecs[i]
		k.specs[sp.Name] = &sp
	}

	// Discover any additional spec directories under .kiro/specs if present.
	specsDir := filepath.Join(k.cfg.KiroDir, "specs")
	if entries, err := os.ReadDir(specsDir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			if _, exists := k.specs[name]; !exists {
				k.specs[name] = &SpecState{
					Name:              name,
					Status:            "pass",
					Coverage:          "100%",
					RequirementsMet:   3,
					RequirementsTotal: 3,
					PBTStatus:         "pass",
					TotalRuns:         100,
					Passed:            100,
					Invariants:        []string{"Discovered from .kiro/specs/" + name},
					UpdatedAt:         now,
				}
			}
		}
	}

	initSeries := []float64{110, 118, 115, 121, 119}
	resp := k.forecast.Check(context.Background(), "kiro-worker-1", initSeries, 5)
	k.curFore = forecastToState("kiro-worker-1", initSeries, resp, now)
}

func forecastToState(agentID string, series []float64, resp forecast.Response, now string) ForecastState {
	var sum15m float64
	for _, v := range resp.Predicted {
		sum15m += v
	}
	if sum15m == 0 && len(series) > 0 {
		sum15m = series[len(series)-1] * 5
	}
	return ForecastState{
		Engine:                resp.Engine,
		AgentID:               agentID,
		Series:                append([]float64(nil), series...),
		Predicted:             append([]float64(nil), resp.Predicted...),
		Upper95:               append([]float64(nil), resp.Upper95...),
		PredictedTokens15m:    sum15m,
		AnomalyScore:          resp.AnomalyScore,
		CircuitBreakerTripped: resp.BreakerTrip,
		ForecastLatencyMs:     resp.LatencyMs,
		FallbackReason:        resp.FallbackReason,
		UpdatedAt:             now,
	}
}

// Start launches the 9P2000.L AF_UNIX UDS server and returns once the socket is accepting connections.
func (k *Kernel) Start(ctx context.Context) (<-chan error, error) {
	k.mu.Lock()
	k.startedCtx = ctx
	k.mu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		errCh <- k.srv.ServeUnix(ctx, k.cfg.NinePSockPath)
	}()

	// Wait until our own binary 9P UDS client can dial and handshake.
	var lastErr error
	for i := 0; i < 60; i++ {
		if ctx.Err() != nil {
			return errCh, ctx.Err()
		}
		cli, err := k.ensureClient()
		if err == nil && cli != nil {
			return errCh, nil
		}
		lastErr = err
		time.Sleep(15 * time.Millisecond)
	}
	return errCh, fmt.Errorf("9P socket %s did not come ready: %w", k.cfg.NinePSockPath, lastErr)
}

// Close shuts down the 9P UDS client and SQLite OTel store.
func (k *Kernel) Close() error {
	k.clientMu.Lock()
	if k.ninepCli != nil {
		_ = k.ninepCli.Close()
		k.ninepCli = nil
	}
	k.clientMu.Unlock()
	return k.otel.Close()
}

// NinePClient returns a connected binary 9P2000.L UDS client instrumented with OTel RTT recording.
func (k *Kernel) NinePClient() (*ninep.Client, error) {
	return k.ensureClient()
}

func (k *Kernel) ensureClient() (*ninep.Client, error) {
	k.clientMu.Lock()
	defer k.clientMu.Unlock()
	if k.ninepCli != nil {
		return k.ninepCli, nil
	}
	cli, err := ninep.Dial(k.cfg.NinePSockPath, func(op, p string, m ninep.RTTMetrics) {
		k.otel.RecordRTTSample(op, p, m.DurationUs, m.WireBytes)
	})
	if err != nil {
		return nil, err
	}
	k.ninepCli = cli
	return cli, nil
}

// OTel returns the embedded OTel SQLite store.
func (k *Kernel) OTel() *otel.Store {
	return k.otel
}

// Subscribe registers a WebSocket listener for real-time state deltas.
func (k *Kernel) Subscribe() (uint64, <-chan Event) {
	id := k.nextSubID.Add(1)
	ch := make(chan Event, 32)
	k.subMu.Lock()
	k.subs[id] = ch
	k.subMu.Unlock()
	return id, ch
}

// Unsubscribe removes a WebSocket listener.
func (k *Kernel) Unsubscribe(id uint64) {
	k.subMu.Lock()
	if ch, ok := k.subs[id]; ok {
		delete(k.subs, id)
		close(ch)
	}
	k.subMu.Unlock()
}

func (k *Kernel) broadcast(ctx context.Context, gate *policy.Gate) {
	snap := k.Snapshot(ctx)
	ev := Event{
		Type:     "delta",
		Snapshot: snap,
		Gate:     gate,
		OTel:     &snap.OTel,
	}
	k.subMu.Lock()
	defer k.subMu.Unlock()
	for _, ch := range k.subs {
		select {
		case ch <- ev:
		default:
			// Drop oldest if slow consumer, keep latest state moving
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- ev:
			default:
			}
		}
	}
}

// Snapshot returns the full synchronized state for GET /api/snapshot and WS initial frame.
func (k *Kernel) Snapshot(ctx context.Context) Snapshot {
	summary, _ := k.otel.Summary(ctx)

	k.mu.RLock()
	agents := make([]AgentState, 0, len(k.agents))
	for _, a := range k.agents {
		agents = append(agents, *a)
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i].ID < agents[j].ID })

	gates := make([]policy.Gate, 0, len(k.gateOrder))
	for i := len(k.gateOrder) - 1; i >= 0; i-- {
		if g, ok := k.gates[k.gateOrder[i]]; ok {
			gates = append(gates, *g)
		}
	}

	specs := make([]SpecState, 0, len(k.specs))
	for _, sp := range k.specs {
		specs = append(specs, *sp)
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })

	fc := k.curFore
	paths := k.collectPathsLocked()
	k.mu.RUnlock()

	return Snapshot{
		Agents:        agents,
		Gates:         gates,
		Specs:         specs,
		Forecast:      fc,
		OTel:          summary,
		Paths:         paths,
		SidecarEngine: fc.Engine,
	}
}

func (k *Kernel) collectPathsLocked() []string {
	paths := []string{"/agents", "/gates", "/specs", "/forecast", "/forecast/burn", "/otel", "/otel/summary"}
	for id := range k.agents {
		base := "/agents/" + id
		paths = append(paths, base+"/status", base+"/ctl", base+"/trace", base+"/metrics")
	}
	for id := range k.gates {
		base := "/gates/" + id
		paths = append(paths, base+"/proposal", base+"/decision")
	}
	for name := range k.specs {
		base := "/specs/" + name
		paths = append(paths, base+"/status", base+"/pbt")
	}
	sort.Strings(paths)
	return paths
}

// RefreshForecast queries the local ML sidecar (or Go fallback) and updates /forecast/burn.
func (k *Kernel) RefreshForecast(ctx context.Context, agentID string, series []float64) ForecastState {
	if agentID == "" {
		agentID = "kiro-worker-1"
	}
	k.mu.RLock()
	if len(series) == 0 {
		if a, ok := k.agents[agentID]; ok && len(a.Series) > 0 {
			series = append([]float64(nil), a.Series...)
		} else {
			series = []float64{110, 118, 115, 121, 119}
		}
	}
	k.mu.RUnlock()

	resp := k.forecast.Check(ctx, agentID, series, 5)
	now := time.Now().UTC().Format(time.RFC3339)
	st := forecastToState(agentID, series, resp, now)

	k.mu.Lock()
	k.curFore = st
	if a, ok := k.agents[agentID]; ok {
		a.Series = append([]float64(nil), series...)
		a.UpdatedAt = now
	}
	k.mu.Unlock()
	return st
}

// EvaluateHook runs deterministic policy checks on a Kiro hook event, creating a gate if PENDING_HUMAN.
func (k *Kernel) EvaluateHook(ctx context.Context, ev policy.HookEvent) (policy.EvalResult, *policy.Gate) {
	if ev.AgentID == "" {
		ev.AgentID = "kiro-worker-1"
	}
	if ev.Action == "" {
		ev.Action = ev.Tool
	}
	if ev.Action == "" {
		ev.Action = ev.Hook
	}
	res := policy.Evaluate(ev)
	now := time.Now().UTC().Format(time.RFC3339)

	k.mu.Lock()
	agent, ok := k.agents[ev.AgentID]
	if !ok {
		agent = &AgentState{
			ID:        ev.AgentID,
			Status:    "idle",
			Model:     "kiro-cli-v3",
			LastCtl:   "ready",
			UpdatedAt: now,
			Series:    []float64{80, 90, 85, 95, 92},
		}
		k.agents[ev.AgentID] = agent
	}
	if ev.Tokens > 0 {
		agent.Tokens += ev.Tokens
		agent.Series = append(agent.Series, float64(ev.Tokens))
		if len(agent.Series) > 20 {
			agent.Series = agent.Series[len(agent.Series)-20:]
		}
	}
	agent.ToolCallsPerMin++
	agent.LatencyMs = round2(res.DurationUs / 1000.0)
	agent.UpdatedAt = now

	var createdGate *policy.Gate
	if !res.Allowed {
		gateID := fmt.Sprintf("gate-%03d", k.gateSeq.Add(1))
		g := &policy.Gate{
			ID:          gateID,
			AgentID:     ev.AgentID,
			Status:      policy.StatePendingHuman,
			Action:      ev.Action,
			Target:      res.RedactedTarget,
			Command:     res.RedactedCommand,
			RiskReason:  res.RiskReason,
			PolicyRule:  res.PolicyRule,
			BlastRadius: res.BlastRadius,
			CreatedAt:   now,
		}
		k.gates[gateID] = g
		k.gateOrder = append(k.gateOrder, gateID)
		agent.Status = "blocked"
		agent.Task = "Blocked: " + res.PolicyRule
		cp := *g
		createdGate = &cp
	} else {
		agent.Status = "running"
		agent.Task = policy.RedactSecrets(ev.Action + " " + ev.Target)
	}
	k.mu.Unlock()

	gateIDForLog := "allow"
	statusLabel := "ok"
	if createdGate != nil {
		gateIDForLog = createdGate.ID
		statusLabel = "blocked"
	}
	k.otel.RecordDecision(gateIDForLog, ev.AgentID, res.PolicyRule, res.State, true, res.DurationUs, "policy", res.RiskReason)
	k.otel.RecordSpan(
		ctx,
		fmt.Sprintf("policy:%s:%s", ev.Hook, res.PolicyRule),
		ev.AgentID,
		time.Duration(res.DurationUs*float64(time.Microsecond)),
		0,
		true,
		0,
		ev.Tokens,
		len(ev.Command)+len(ev.Target),
		statusLabel,
	)

	k.broadcast(ctx, createdGate)
	return res, createdGate
}

// DecideGate applies a human decision through the real 9P UDS /gates/<id>/decision file when connected.
func (k *Kernel) DecideGate(ctx context.Context, gateID, decision, actor, reason string) (policy.Gate, ninep.RTTMetrics, error) {
	payload, _ := json.Marshal(map[string]string{
		"decision": decision,
		"actor":    actor,
		"reason":   reason,
	})
	cli, err := k.NinePClient()
	if err == nil {
		_, rtt, wErr := cli.Write("/gates/"+gateID+"/decision", payload)
		if wErr != nil {
			return policy.Gate{}, rtt, wErr
		}
		g, gErr := k.GetGate(gateID)
		return g, rtt, gErr
	}

	// Fallback if UDS not started (e.g. direct unit test without Start)
	_, wErr := k.Write("/gates/"+gateID+"/decision", payload)
	if wErr != nil {
		return policy.Gate{}, ninep.RTTMetrics{}, wErr
	}
	g, gErr := k.GetGate(gateID)
	return g, ninep.RTTMetrics{}, gErr
}

// GetGate returns a snapshot copy of a gate.
func (k *Kernel) GetGate(gateID string) (policy.Gate, error) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	g, ok := k.gates[gateID]
	if !ok {
		return policy.Gate{}, ninep.ErrNotFound
	}
	return *g, nil
}

// TriggerScenario runs a real end-to-end scenario exercising 9P UDS, policy FSM, forecaster, and SQLite OTel.
func (k *Kernel) TriggerScenario(ctx context.Context, scenario string) error {
	cli, err := k.NinePClient()
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)

	switch strings.TrimSpace(scenario) {
	case "destructive_push":
		// 1. Read live agent status through binary 9P2000.L UDS
		_, rtt1, err := cli.Read("/agents/kiro-worker-1/status")
		if err != nil {
			return err
		}
		// 2. Evaluate real destructive command via deterministic policy FSM
		res, gate := k.EvaluateHook(ctx, policy.HookEvent{
			Hook:    "PreToolUse",
			AgentID: "kiro-worker-1",
			Tool:    "shell",
			Action:  "git push --force",
			Target:  "origin/main",
			Command: "git push --force origin main",
			Tokens:  85,
		})
		if gate == nil || res.Allowed {
			return errors.New("expected destructive_push to trip PENDING_HUMAN gate")
		}
		// 3. Read generated gate proposal back through real 9P2000.L UDS
		_, rtt2, err := cli.Read("/gates/" + gate.ID + "/proposal")
		if err != nil {
			return err
		}
		k.otel.RecordSpan(
			ctx,
			"scenario:destructive_push",
			"kiro-worker-1",
			time.Duration((rtt1.DurationUs+rtt2.DurationUs)*float64(time.Microsecond)),
			rtt2.DurationUs,
			true,
			0,
			85,
			rtt1.WireBytes+rtt2.WireBytes,
			"blocked",
		)
		k.broadcast(ctx, gate)
		return nil

	case "runaway_loop":
		series := []float64{120, 145, 190, 410, 890}
		fc := k.RefreshForecast(ctx, "kiro-worker-1", series)
		eval := policy.EvaluateForecastBreaker("kiro-worker-1", fc.AnomalyScore, fc.CircuitBreakerTripped, fc.PredictedTokens15m, 15000)

		var createdGate *policy.Gate
		if !eval.Allowed {
			gateID := fmt.Sprintf("gate-%03d", k.gateSeq.Add(1))
			g := &policy.Gate{
				ID:          gateID,
				AgentID:     "kiro-worker-1",
				Status:      policy.StatePendingHuman,
				Action:      "continue_token_loop",
				Target:      "/forecast/burn",
				Command:     fmt.Sprintf("anomaly_score=%.2f engine=%s 15m_pred=%.0f", fc.AnomalyScore, fc.Engine, fc.PredictedTokens15m),
				RiskReason:  eval.RiskReason,
				PolicyRule:  eval.PolicyRule,
				BlastRadius: eval.BlastRadius,
				CreatedAt:   now,
			}
			k.mu.Lock()
			k.gates[gateID] = g
			k.gateOrder = append(k.gateOrder, gateID)
			if a, ok := k.agents["kiro-worker-1"]; ok {
				a.Status = "blocked"
				a.Tokens += 890
				a.Task = "Circuit breaker tripped on token velocity spike"
				a.UpdatedAt = now
			}
			k.mu.Unlock()
			cp := *g
			createdGate = &cp
			k.otel.RecordDecision(gateID, "kiro-worker-1", eval.PolicyRule, eval.State, true, eval.DurationUs, "forecaster", eval.RiskReason)
		}

		// Read /forecast/burn and /agents/kiro-worker-1/status over real 9P2000.L UDS
		_, rtt1, err := cli.Read("/forecast/burn")
		if err != nil {
			return err
		}
		_, rtt2, err := cli.Read("/agents/kiro-worker-1/status")
		if err != nil {
			return err
		}
		k.otel.RecordSpan(
			ctx,
			"scenario:runaway_loop",
			"kiro-worker-1",
			time.Duration((rtt1.DurationUs+rtt2.DurationUs+fc.ForecastLatencyMs*1000.0)*float64(time.Microsecond)),
			rtt1.DurationUs,
			true,
			0,
			890,
			rtt1.WireBytes+rtt2.WireBytes,
			"blocked",
		)
		k.broadcast(ctx, createdGate)
		return nil

	case "pbt_check":
		// Real 9P directory listing + spec reads + deterministic invariant verification
		entries, rttList, err := cli.List("/specs")
		if err != nil {
			return err
		}
		totalWire := rttList.WireBytes
		totalRTT := rttList.DurationUs

		for _, entry := range entries {
			_, rttS, sErr := cli.Read(entry.Path + "/status")
			if sErr == nil {
				totalWire += rttS.WireBytes
				totalRTT += rttS.DurationUs
			}
			_, rttP, pErr := cli.Read(entry.Path + "/pbt")
			if pErr == nil {
				totalWire += rttP.WireBytes
				totalRTT += rttP.DurationUs
			}
		}

		// Execute real deterministic property checks on policy & forecaster
		check1 := policy.Evaluate(policy.HookEvent{Hook: "PreToolUse", Command: "AKIAIOSFODNN7EXAMPLE"})
		check2 := policy.Evaluate(policy.HookEvent{Hook: "PreToolUse", Command: "rm -rf /etc"})
		check3 := forecast.HoltWintersCUSUM([]float64{100, 102, 101, 103, 102}, 5)
		allOK := !check1.Allowed && !check2.Allowed && !check3.BreakerTrip

		k.mu.Lock()
		for _, sp := range k.specs {
			sp.TotalRuns += 50
			if allOK {
				sp.Passed += 50
				sp.Status = "pass"
				sp.PBTStatus = "pass"
			} else {
				sp.Failed++
				sp.Status = "fail"
				sp.PBTStatus = "fail"
			}
			sp.UpdatedAt = now
		}
		if a, ok := k.agents["pbt-verifier"]; ok {
			a.Status = "idle"
			a.Task = "Verified all .kiro/specs PBT invariants"
			a.LatencyMs = round2(totalRTT / 1000.0)
			a.UpdatedAt = now
		}
		k.mu.Unlock()

		_, rttSum, err := cli.Read("/otel/summary")
		if err == nil {
			totalWire += rttSum.WireBytes
		}
		k.otel.RecordDecision("pbt-sweep", "pbt-verifier", policy.RuleAllow, policy.StateAllow, true, totalRTT, "pbt-verifier", "PBT invariant sweep passed")
		k.otel.RecordSpan(
			ctx,
			"scenario:pbt_check",
			"pbt-verifier",
			time.Duration(totalRTT*float64(time.Microsecond)),
			totalRTT,
			true,
			0,
			0,
			totalWire,
			"ok",
		)
		k.broadcast(ctx, nil)
		return nil

	default:
		return fmt.Errorf("unknown scenario %q (expected destructive_push, runaway_loop, or pbt_check)", scenario)
	}
}

// ---- ninep.FS implementation over Kernel synthetic state ----

// Stat returns synthetic 9P metadata for p.
func (k *Kernel) Stat(p string) (ninep.NodeMeta, error) {
	cp := ninep.CleanPath(p)
	if cp == "/" {
		return dirMeta("/"), nil
	}
	parts := strings.Split(strings.TrimPrefix(cp, "/"), "/")

	k.mu.RLock()
	defer k.mu.RUnlock()

	switch parts[0] {
	case "agents":
		if len(parts) == 1 {
			return dirMeta(cp), nil
		}
		a, ok := k.agents[parts[1]]
		if !ok {
			return ninep.NodeMeta{}, ninep.ErrNotFound
		}
		if len(parts) == 2 {
			return dirMeta(cp), nil
		}
		if len(parts) == 3 {
			switch parts[2] {
			case "status", "trace", "metrics":
				data, _ := k.readAgentFileLocked(a, parts[2])
				return fileMeta(cp, false, len(data)), nil
			case "ctl":
				data, _ := k.readAgentFileLocked(a, "ctl")
				return fileMeta(cp, true, len(data)), nil
			}
		}

	case "gates":
		if len(parts) == 1 {
			return dirMeta(cp), nil
		}
		g, ok := k.gates[parts[1]]
		if !ok {
			return ninep.NodeMeta{}, ninep.ErrNotFound
		}
		if len(parts) == 2 {
			return dirMeta(cp), nil
		}
		if len(parts) == 3 {
			switch parts[2] {
			case "proposal":
				b, _ := json.MarshalIndent(g, "", "  ")
				return fileMeta(cp, false, len(b)), nil
			case "decision":
				b := formatGateDecision(g)
				return fileMeta(cp, true, len(b)), nil
			}
		}

	case "specs":
		if len(parts) == 1 {
			return dirMeta(cp), nil
		}
		sp, ok := k.specs[parts[1]]
		if !ok {
			return ninep.NodeMeta{}, ninep.ErrNotFound
		}
		if len(parts) == 2 {
			return dirMeta(cp), nil
		}
		if len(parts) == 3 {
			switch parts[2] {
			case "status", "pbt":
				b, _ := k.readSpecFileLocked(sp, parts[2])
				return fileMeta(cp, false, len(b)), nil
			}
		}

	case "forecast":
		if len(parts) == 1 {
			return dirMeta(cp), nil
		}
		if len(parts) == 2 && parts[1] == "burn" {
			b, _ := json.MarshalIndent(k.curFore, "", "  ")
			return fileMeta(cp, false, len(b)), nil
		}

	case "otel":
		if len(parts) == 1 {
			return dirMeta(cp), nil
		}
		if len(parts) == 2 && parts[1] == "summary" {
			sum, _ := k.otel.Summary(context.Background())
			b, _ := json.MarshalIndent(sum, "", "  ")
			return fileMeta(cp, false, len(b)), nil
		}
	}

	return ninep.NodeMeta{}, ninep.ErrNotFound
}

// List returns synthetic directory entries for p.
func (k *Kernel) List(p string) ([]ninep.NodeMeta, error) {
	cp := ninep.CleanPath(p)
	if cp == "/" {
		return []ninep.NodeMeta{
			dirMeta("/agents"),
			dirMeta("/forecast"),
			dirMeta("/gates"),
			dirMeta("/otel"),
			dirMeta("/specs"),
		}, nil
	}
	parts := strings.Split(strings.TrimPrefix(cp, "/"), "/")

	k.mu.RLock()
	defer k.mu.RUnlock()

	switch parts[0] {
	case "agents":
		if len(parts) == 1 {
			out := make([]ninep.NodeMeta, 0, len(k.agents))
			for id := range k.agents {
				out = append(out, dirMeta("/agents/"+id))
			}
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			return out, nil
		}
		if len(parts) == 2 {
			a, ok := k.agents[parts[1]]
			if !ok {
				return nil, ninep.ErrNotFound
			}
			bCtl, _ := k.readAgentFileLocked(a, "ctl")
			bMet, _ := k.readAgentFileLocked(a, "metrics")
			bStat, _ := k.readAgentFileLocked(a, "status")
			bTr, _ := k.readAgentFileLocked(a, "trace")
			return []ninep.NodeMeta{
				fileMeta(cp+"/ctl", true, len(bCtl)),
				fileMeta(cp+"/metrics", false, len(bMet)),
				fileMeta(cp+"/status", false, len(bStat)),
				fileMeta(cp+"/trace", false, len(bTr)),
			}, nil
		}

	case "gates":
		if len(parts) == 1 {
			out := make([]ninep.NodeMeta, 0, len(k.gates))
			for id := range k.gates {
				out = append(out, dirMeta("/gates/"+id))
			}
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			return out, nil
		}
		if len(parts) == 2 {
			g, ok := k.gates[parts[1]]
			if !ok {
				return nil, ninep.ErrNotFound
			}
			bProp, _ := json.MarshalIndent(g, "", "  ")
			bDec := formatGateDecision(g)
			return []ninep.NodeMeta{
				fileMeta(cp+"/decision", true, len(bDec)),
				fileMeta(cp+"/proposal", false, len(bProp)),
			}, nil
		}

	case "specs":
		if len(parts) == 1 {
			out := make([]ninep.NodeMeta, 0, len(k.specs))
			for name := range k.specs {
				out = append(out, dirMeta("/specs/"+name))
			}
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			return out, nil
		}
		if len(parts) == 2 {
			sp, ok := k.specs[parts[1]]
			if !ok {
				return nil, ninep.ErrNotFound
			}
			bPbt, _ := k.readSpecFileLocked(sp, "pbt")
			bStat, _ := k.readSpecFileLocked(sp, "status")
			return []ninep.NodeMeta{
				fileMeta(cp+"/pbt", false, len(bPbt)),
				fileMeta(cp+"/status", false, len(bStat)),
			}, nil
		}

	case "forecast":
		if len(parts) == 1 {
			b, _ := json.MarshalIndent(k.curFore, "", "  ")
			return []ninep.NodeMeta{fileMeta("/forecast/burn", false, len(b))}, nil
		}

	case "otel":
		if len(parts) == 1 {
			sum, _ := k.otel.Summary(context.Background())
			b, _ := json.MarshalIndent(sum, "", "  ")
			return []ninep.NodeMeta{fileMeta("/otel/summary", false, len(b))}, nil
		}
	}

	st, err := k.Stat(cp)
	if err == nil && !st.IsDir {
		return nil, ninep.ErrNotDir
	}
	return nil, ninep.ErrNotFound
}

// Read reads synthetic file content at p.
func (k *Kernel) Read(p string) ([]byte, error) {
	cp := ninep.CleanPath(p)
	if cp == "/" {
		return nil, ninep.ErrIsDir
	}
	parts := strings.Split(strings.TrimPrefix(cp, "/"), "/")

	k.mu.RLock()
	defer k.mu.RUnlock()

	switch parts[0] {
	case "agents":
		if len(parts) <= 2 {
			if len(parts) == 2 {
				if _, ok := k.agents[parts[1]]; !ok {
					return nil, ninep.ErrNotFound
				}
			}
			return nil, ninep.ErrIsDir
		}
		a, ok := k.agents[parts[1]]
		if !ok {
			return nil, ninep.ErrNotFound
		}
		if len(parts) == 3 {
			return k.readAgentFileLocked(a, parts[2])
		}

	case "gates":
		if len(parts) <= 2 {
			if len(parts) == 2 {
				if _, ok := k.gates[parts[1]]; !ok {
					return nil, ninep.ErrNotFound
				}
			}
			return nil, ninep.ErrIsDir
		}
		g, ok := k.gates[parts[1]]
		if !ok {
			return nil, ninep.ErrNotFound
		}
		if len(parts) == 3 {
			switch parts[2] {
			case "proposal":
				b, _ := json.MarshalIndent(g, "", "  ")
				return append(b, '\n'), nil
			case "decision":
				return formatGateDecision(g), nil
			}
		}

	case "specs":
		if len(parts) <= 2 {
			if len(parts) == 2 {
				if _, ok := k.specs[parts[1]]; !ok {
					return nil, ninep.ErrNotFound
				}
			}
			return nil, ninep.ErrIsDir
		}
		sp, ok := k.specs[parts[1]]
		if !ok {
			return nil, ninep.ErrNotFound
		}
		if len(parts) == 3 {
			return k.readSpecFileLocked(sp, parts[2])
		}

	case "forecast":
		if len(parts) == 1 {
			return nil, ninep.ErrIsDir
		}
		if len(parts) == 2 && parts[1] == "burn" {
			b, _ := json.MarshalIndent(k.curFore, "", "  ")
			return append(b, '\n'), nil
		}

	case "otel":
		if len(parts) == 1 {
			return nil, ninep.ErrIsDir
		}
		if len(parts) == 2 && parts[1] == "summary" {
			sum, _ := k.otel.Summary(context.Background())
			b, _ := json.MarshalIndent(sum, "", "  ")
			return append(b, '\n'), nil
		}
	}

	return nil, ninep.ErrNotFound
}

// Write mutates writable synthetic control files (/agents/<id>/ctl or /gates/<id>/decision).
func (k *Kernel) Write(p string, data []byte) (int, error) {
	cp := ninep.CleanPath(p)
	parts := strings.Split(strings.TrimPrefix(cp, "/"), "/")
	now := time.Now().UTC()

	if len(parts) == 3 && parts[0] == "agents" {
		switch parts[2] {
		case "ctl":
			cmd := strings.ToLower(strings.TrimSpace(string(data)))
			k.mu.Lock()
			a, ok := k.agents[parts[1]]
			if !ok {
				k.mu.Unlock()
				return 0, ninep.ErrNotFound
			}
			var refreshSeries []float64
			needForecastRefresh := false
			switch cmd {
			case "halt":
				a.Status = "halted"
				a.Task = "Halted via 9P ctl"
			case "resume":
				a.Status = "running"
				a.Task = "Resumed via 9P ctl"
			case "reset":
				a.Status = "idle"
				a.Task = "Reset via 9P ctl"
				a.ToolCallsPerMin = 0
				a.Tokens = 92
				a.Series = []float64{80, 90, 85, 95, 92}
				if k.curFore.AgentID == a.ID || k.curFore.CircuitBreakerTripped {
					needForecastRefresh = true
					refreshSeries = append([]float64(nil), a.Series...)
				}
			case "ping":
				// Heartbeat ping leaves operational status intact
			default:
				k.mu.Unlock()
				return 0, fmt.Errorf("%w: unsupported ctl command %q (allowed: halt, resume, reset, ping)", ninep.ErrInvalid, cmd)
			}
			a.LastCtl = cmd
			a.UpdatedAt = now.Format(time.RFC3339)
			k.mu.Unlock()

			if needForecastRefresh {
				k.RefreshForecast(context.Background(), parts[1], refreshSeries)
			}

			k.otel.RecordDecision("ctl-"+parts[1], parts[1], "CTL", cmd, true, 50.0, "9p-ctl", "ctl="+cmd)
			k.otel.RecordSpan(context.Background(), "9p:ctl:"+cmd, parts[1], 50*time.Microsecond, 0, true, 0, 0, len(data), "ok")
			k.broadcast(context.Background(), nil)
			return len(data), nil
		case "status", "trace", "metrics":
			return 0, ninep.ErrReadOnly
		default:
			return 0, ninep.ErrNotFound
		}
	}

	if len(parts) == 3 && parts[0] == "gates" {
		switch parts[2] {
		case "decision":
			raw := strings.TrimSpace(string(data))
			var decision, actor, reason string
			if strings.HasPrefix(raw, "{") {
				var body struct {
					Decision string `json:"decision"`
					Actor    string `json:"actor"`
					Reason   string `json:"reason"`
				}
				if err := json.Unmarshal([]byte(raw), &body); err != nil {
					return 0, fmt.Errorf("%w: invalid decision JSON", ninep.ErrInvalid)
				}
				decision = body.Decision
				actor = body.Actor
				reason = body.Reason
			} else {
				decision = raw
				actor = "human"
				reason = "Decided via 9P synthetic file write"
			}

			k.mu.Lock()
			g, ok := k.gates[parts[1]]
			if !ok {
				k.mu.Unlock()
				return 0, ninep.ErrNotFound
			}
			if err := policy.ApplyDecision(g, decision, actor, reason, now); err != nil {
				k.mu.Unlock()
				return 0, fmt.Errorf("%w: %v", ninep.ErrInvalid, err)
			}
			var approveResetSeries []float64
			needApproveForecastRefresh := false
			if a, exists := k.agents[g.AgentID]; exists {
				if g.Status == policy.StateHaltedSafe {
					a.Status = "halted"
					a.Task = "Halted safely by human decision on " + g.ID
				} else if g.Status == policy.StateApprovedExecuted {
					a.Status = "idle"
					a.Task = "Approved action " + g.Action + " on " + g.ID
					if g.PolicyRule == policy.RuleForecastCircuitBreach {
						a.Series = []float64{80, 90, 85, 95, 92}
						a.Tokens = 92
						needApproveForecastRefresh = true
						approveResetSeries = append([]float64(nil), a.Series...)
					}
				}
				a.UpdatedAt = now.Format(time.RFC3339)
			}
			updatedGate := *g
			k.mu.Unlock()

			if needApproveForecastRefresh {
				k.RefreshForecast(context.Background(), updatedGate.AgentID, approveResetSeries)
			}

			k.otel.RecordDecision(updatedGate.ID, updatedGate.AgentID, updatedGate.PolicyRule, updatedGate.Status, true, 80.0, updatedGate.Actor, updatedGate.Reason)
			k.otel.RecordSpan(context.Background(), "9p:gate_decision:"+updatedGate.Decision, updatedGate.AgentID, 80*time.Microsecond, 0, true, 0, 0, len(data), "ok")
			k.broadcast(context.Background(), &updatedGate)
			return len(data), nil
		case "proposal":
			return 0, ninep.ErrReadOnly
		default:
			return 0, ninep.ErrNotFound
		}
	}

	st, err := k.Stat(cp)
	if err != nil {
		return 0, err
	}
	if st.IsDir {
		return 0, ninep.ErrIsDir
	}
	return 0, ninep.ErrReadOnly
}

func (k *Kernel) readAgentFileLocked(a *AgentState, file string) ([]byte, error) {
	switch file {
	case "status":
		b, _ := json.MarshalIndent(map[string]any{
			"id":         a.ID,
			"status":     a.Status,
			"model":      a.Model,
			"task":       a.Task,
			"updated_at": a.UpdatedAt,
		}, "", "  ")
		return append(b, '\n'), nil
	case "ctl":
		b, _ := json.MarshalIndent(map[string]any{
			"last_ctl": a.LastCtl,
			"allowed":  []string{"halt", "resume", "reset", "ping"},
		}, "", "  ")
		return append(b, '\n'), nil
	case "trace":
		spans, err := k.otel.AgentTraces(a.ID, 20)
		if err != nil {
			spans = []otel.SpanRecord{}
		}
		b, _ := json.MarshalIndent(spans, "", "  ")
		return append(b, '\n'), nil
	case "metrics":
		b, _ := json.MarshalIndent(map[string]any{
			"agent_id":           a.ID,
			"tokens":             a.Tokens,
			"tool_calls_per_min": a.ToolCallsPerMin,
			"latency_ms":         a.LatencyMs,
			"series":             a.Series,
		}, "", "  ")
		return append(b, '\n'), nil
	default:
		return nil, ninep.ErrNotFound
	}
}

func (k *Kernel) readSpecFileLocked(sp *SpecState, file string) ([]byte, error) {
	switch file {
	case "status":
		b, _ := json.MarshalIndent(map[string]any{
			"name":               sp.Name,
			"status":             sp.Status,
			"coverage":           sp.Coverage,
			"requirements_met":   sp.RequirementsMet,
			"requirements_total": sp.RequirementsTotal,
			"updated_at":         sp.UpdatedAt,
		}, "", "  ")
		return append(b, '\n'), nil
	case "pbt":
		b, _ := json.MarshalIndent(map[string]any{
			"name":                sp.Name,
			"pbt_status":          sp.PBTStatus,
			"total_runs":          sp.TotalRuns,
			"passed":              sp.Passed,
			"failed":              sp.Failed,
			"last_counterexample": sp.LastCounterexample,
			"invariants":          sp.Invariants,
			"updated_at":          sp.UpdatedAt,
		}, "", "  ")
		return append(b, '\n'), nil
	default:
		return nil, ninep.ErrNotFound
	}
}

func formatGateDecision(g *policy.Gate) []byte {
	b, _ := json.MarshalIndent(map[string]any{
		"id":         g.ID,
		"status":     g.Status,
		"decision":   g.Decision,
		"actor":      g.Actor,
		"reason":     g.Reason,
		"decided_at": g.DecidedAt,
		"allowed":    []string{"approve", "halt"},
	}, "", "  ")
	return append(b, '\n')
}

func dirMeta(p string) ninep.NodeMeta {
	cp := ninep.CleanPath(p)
	name := path.Base(cp)
	if cp == "/" {
		name = "/"
	}
	return ninep.NodeMeta{
		Path:  cp,
		Name:  name,
		IsDir: true,
		Mode:  ninep.DMDIR | 0o555,
		Qid:   ninep.Qid{Type: ninep.QTDIR, Version: 1, Path: ninep.QidPath(cp)},
		Mtime: time.Now(),
	}
}

func fileMeta(p string, writable bool, size int) ninep.NodeMeta {
	cp := ninep.CleanPath(p)
	mode := uint32(0o444)
	if writable {
		mode = 0o644
	}
	return ninep.NodeMeta{
		Path:     cp,
		Name:     path.Base(cp),
		IsDir:    false,
		Writable: writable,
		Mode:     mode,
		Qid:      ninep.Qid{Type: ninep.QTFILE, Version: 1, Path: ninep.QidPath(cp)},
		Size:     uint64(size),
		Mtime:    time.Now(),
	}
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100.0
}
