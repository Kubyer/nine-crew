package otel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/Kubyer/nine-crew/internal/policy"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	_ "modernc.org/sqlite"
)

// SpanRecord mirrors an exported OpenTelemetry span stored in SQLite and returned in API JSON.
type SpanRecord struct {
	ID            string  `json:"id"`
	TraceID       string  `json:"trace_id,omitempty"`
	Name          string  `json:"name"`
	AgentID       string  `json:"agent_id"`
	DurationMs    float64 `json:"duration_ms"`
	RTTUs         float64 `json:"rtt_us"`
	Deterministic bool    `json:"deterministic"`
	LLMCalls      int     `json:"llm_calls"`
	Tokens        int     `json:"tokens"`
	WireBytes     int     `json:"wire_bytes"`
	Status        string  `json:"status"`
	Timestamp     string  `json:"timestamp"`
}

// Summary matches otel_summary.json, /otel/summary, and GET /api/otel/summary.
type Summary struct {
	LLMCallsPerTask             float64      `json:"llm_calls_per_task"`
	DeterministicContainmentPct float64      `json:"deterministic_containment_pct"`
	E2EP50Ms                    float64      `json:"e2e_p50_ms"`
	E2EP95Ms                    float64      `json:"e2e_p95_ms"`
	NinePRTTP50Us               float64      `json:"ninep_rtt_p50_us"`
	TotalTokensPerTask          float64      `json:"total_tokens_per_task"`
	WirePayloadBytes            int64        `json:"wire_payload_bytes"`
	TotalSpans                  int64        `json:"total_spans"`
	TotalTasks                  int64        `json:"total_tasks"`
	TotalDecisions              int64        `json:"total_decisions"`
	DeterministicDecisions      int64        `json:"deterministic_decisions"`
	LLMCallsTotal               int64        `json:"llm_calls_total"`
	Spans                       []SpanRecord `json:"spans"`
}

// Store is an embedded OpenTelemetry collector backed exclusively by local SQLite (zero external egress).
type Store struct {
	db     *sql.DB
	tp     *sdktrace.TracerProvider
	tracer trace.Tracer
	mu     sync.Mutex
}

// Open initializes the SQLite WAL store at dbPath and attaches an embedded OTel TracerProvider.
func Open(dbPath string) (*Store, error) {
	if dbPath == "" {
		dbPath = "data/9crew.db"
	}
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection eliminates SQLITE_BUSY under concurrent goroutines.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA synchronous=NORMAL;`,
		`PRAGMA busy_timeout=5000;`,
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("sqlite pragma %q: %w", p, err)
		}
	}

	schema := `
	CREATE TABLE IF NOT EXISTS spans (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		trace_id TEXT NOT NULL,
		span_id TEXT NOT NULL,
		name TEXT NOT NULL,
		agent_id TEXT NOT NULL,
		duration_us REAL NOT NULL,
		rtt_us REAL NOT NULL,
		deterministic INTEGER NOT NULL,
		llm_calls INTEGER NOT NULL,
		tokens INTEGER NOT NULL,
		wire_bytes INTEGER NOT NULL,
		status TEXT NOT NULL,
		attributes_json TEXT NOT NULL,
		created_at TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS rtt_samples (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		op TEXT NOT NULL,
		path TEXT NOT NULL,
		duration_us REAL NOT NULL,
		wire_bytes INTEGER NOT NULL,
		created_at TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS decisions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		gate_id TEXT NOT NULL,
		agent_id TEXT NOT NULL,
		policy_rule TEXT NOT NULL,
		state TEXT NOT NULL,
		deterministic INTEGER NOT NULL,
		duration_us REAL NOT NULL,
		actor TEXT NOT NULL,
		reason TEXT NOT NULL,
		created_at TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_spans_agent ON spans(agent_id, id DESC);
	CREATE INDEX IF NOT EXISTS idx_rtt_id ON rtt_samples(id DESC);
	`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}

	s := &Store{db: db}
	exp := &sqliteSpanExporter{store: s}
	s.tp = sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	s.tracer = s.tp.Tracer("github.com/Kubyer/nine-crew")
	return s, nil
}

// Close flushes the OTel TracerProvider and closes SQLite.
func (s *Store) Close() error {
	var firstErr error
	if s.tp != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.tp.Shutdown(ctx); err != nil {
			firstErr = err
		}
	}
	if s.db != nil {
		if err := s.db.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Tracer returns the embedded OpenTelemetry tracer.
func (s *Store) Tracer() trace.Tracer {
	return s.tracer
}

// RecordSpan executes and exports a real OTel span into local SQLite.
func (s *Store) RecordSpan(
	ctx context.Context,
	name string,
	agentID string,
	duration time.Duration,
	rttUs float64,
	deterministic bool,
	llmCalls int,
	tokens int,
	wireBytes int,
	status string,
) {
	if status == "" {
		status = "ok"
	}
	if agentID == "" {
		agentID = "kernel"
	}
	cleanName := policy.RedactSecrets(name)

	_, span := s.tracer.Start(ctx, cleanName, trace.WithAttributes(
		attribute.String("ninecrew.agent_id", agentID),
		attribute.Float64("ninecrew.duration_us", float64(duration.Nanoseconds())/1000.0),
		attribute.Float64("ninecrew.rtt_us", rttUs),
		attribute.Bool("ninecrew.deterministic", deterministic),
		attribute.Int("ninecrew.llm_calls", llmCalls),
		attribute.Int("ninecrew.tokens", tokens),
		attribute.Int("ninecrew.wire_bytes", wireBytes),
		attribute.String("ninecrew.status", status),
	))
	if status == "error" || status == "blocked" {
		span.SetStatus(codes.Error, status)
	} else {
		span.SetStatus(codes.Ok, status)
	}
	span.End()
}

// RecordRTTSample persists one real 9P AF_UNIX UDS operation latency and wire payload size.
func (s *Store) RecordRTTSample(op, path string, durationUs float64, wireBytes int) {
	if durationUs <= 0 {
		durationUs = 1.0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(
		`INSERT INTO rtt_samples(op, path, duration_us, wire_bytes, created_at) VALUES (?, ?, ?, ?, ?)`,
		op,
		policy.RedactSecrets(path),
		durationUs,
		wireBytes,
		time.Now().UTC().Format(time.RFC3339Nano),
	)
}

// RecordDecision persists an immutable maker-checker policy decision.
func (s *Store) RecordDecision(gateID, agentID, rule, state string, deterministic bool, durationUs float64, actor, reason string) {
	detInt := 0
	if deterministic {
		detInt = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(
		`INSERT INTO decisions(gate_id, agent_id, policy_rule, state, deterministic, duration_us, actor, reason, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		gateID,
		agentID,
		rule,
		state,
		detInt,
		durationUs,
		actor,
		policy.RedactSecrets(reason),
		time.Now().UTC().Format(time.RFC3339Nano),
	)
}

// AgentTraces returns recent spans for a given agent ID.
func (s *Store) AgentTraces(agentID string, limit int) ([]SpanRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.Query(
		`SELECT span_id, trace_id, name, agent_id, duration_us, rtt_us, deterministic, llm_calls, tokens, wire_bytes, status, created_at
		 FROM spans WHERE agent_id = ? ORDER BY id DESC LIMIT ?`,
		agentID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSpans(rows)
}

// Summary aggregates live OTel metrics and recent spans from SQLite.
func (s *Store) Summary(ctx context.Context) (Summary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var sum Summary

	// Span aggregates
	var spanWireBytes sql.NullInt64
	var spanLLMTotal sql.NullInt64
	var spanTokensTotal sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(wire_bytes), 0), COALESCE(SUM(llm_calls), 0), COALESCE(SUM(tokens), 0)
		FROM spans
	`).Scan(&sum.TotalSpans, &spanWireBytes, &spanLLMTotal, &spanTokensTotal)
	if err != nil {
		return sum, err
	}

	var rttWireBytes sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(wire_bytes), 0) FROM rtt_samples`).Scan(&rttWireBytes); err != nil {
		return sum, err
	}

	sum.WirePayloadBytes = spanWireBytes.Int64 + rttWireBytes.Int64
	sum.LLMCallsTotal = spanLLMTotal.Int64

	// Decisions aggregates
	var detDecisions sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(deterministic), 0) FROM decisions
	`).Scan(&sum.TotalDecisions, &detDecisions); err != nil {
		return sum, err
	}
	sum.DeterministicDecisions = detDecisions.Int64
	if sum.TotalDecisions > 0 {
		sum.DeterministicContainmentPct = round2(100.0 * float64(sum.DeterministicDecisions) / float64(sum.TotalDecisions))
	} else {
		sum.DeterministicContainmentPct = 100.0
	}

	tasks := sum.TotalDecisions
	if tasks == 0 {
		tasks = sum.TotalSpans
	}
	sum.TotalTasks = tasks
	if tasks > 0 {
		sum.LLMCallsPerTask = round2(float64(sum.LLMCallsTotal) / float64(tasks))
		sum.TotalTokensPerTask = round2(float64(spanTokensTotal.Int64) / float64(tasks))
	}

	// Span durations for E2E p50/p95
	durRows, err := s.db.QueryContext(ctx, `SELECT duration_us FROM spans ORDER BY id DESC LIMIT 2000`)
	if err != nil {
		return sum, err
	}
	var durationsMs []float64
	for durRows.Next() {
		var us float64
		if scanErr := durRows.Scan(&us); scanErr == nil {
			durationsMs = append(durationsMs, us/1000.0)
		}
	}
	_ = durRows.Close()
	sum.E2EP50Ms = round3(percentile(durationsMs, 50))
	sum.E2EP95Ms = round3(percentile(durationsMs, 95))

	// 9P RTT p50 in microseconds
	rttRows, err := s.db.QueryContext(ctx, `SELECT duration_us FROM rtt_samples ORDER BY id DESC LIMIT 2000`)
	if err != nil {
		return sum, err
	}
	var rttsUs []float64
	for rttRows.Next() {
		var us float64
		if scanErr := rttRows.Scan(&us); scanErr == nil {
			rttsUs = append(rttsUs, us)
		}
	}
	_ = rttRows.Close()
	sum.NinePRTTP50Us = round2(percentile(rttsUs, 50))

	// Recent spans
	recentRows, err := s.db.QueryContext(ctx,
		`SELECT span_id, trace_id, name, agent_id, duration_us, rtt_us, deterministic, llm_calls, tokens, wire_bytes, status, created_at
		 FROM spans ORDER BY id DESC LIMIT 25`,
	)
	if err != nil {
		return sum, err
	}
	defer recentRows.Close()
	spans, err := scanSpans(recentRows)
	if err != nil {
		return sum, err
	}
	sum.Spans = spans
	return sum, nil
}

func scanSpans(rows *sql.Rows) ([]SpanRecord, error) {
	out := make([]SpanRecord, 0)
	for rows.Next() {
		var r SpanRecord
		var durUs float64
		var detInt int
		if err := rows.Scan(
			&r.ID, &r.TraceID, &r.Name, &r.AgentID, &durUs, &r.RTTUs,
			&detInt, &r.LLMCalls, &r.Tokens, &r.WireBytes, &r.Status, &r.Timestamp,
		); err != nil {
			return nil, err
		}
		r.DurationMs = round3(durUs / 1000.0)
		r.RTTUs = round2(r.RTTUs)
		r.Deterministic = detInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

type sqliteSpanExporter struct {
	store *Store
}

func (e *sqliteSpanExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	if len(spans) == 0 {
		return nil
	}
	e.store.mu.Lock()
	defer e.store.mu.Unlock()

	tx, err := e.store.db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`
		INSERT INTO spans(trace_id, span_id, name, agent_id, duration_us, rtt_us, deterministic, llm_calls, tokens, wire_bytes, status, attributes_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()

	for _, sp := range spans {
		agentID := "kernel"
		var explicitDurUs float64
		var rttUs float64
		deterministic := true
		llmCalls := 0
		tokens := 0
		wireBytes := 0
		status := "ok"
		attrMap := make(map[string]any)

		for _, kv := range sp.Attributes() {
			k := string(kv.Key)
			switch k {
			case "ninecrew.agent_id":
				agentID = kv.Value.AsString()
			case "ninecrew.duration_us":
				explicitDurUs = kv.Value.AsFloat64()
			case "ninecrew.rtt_us":
				rttUs = kv.Value.AsFloat64()
			case "ninecrew.deterministic":
				deterministic = kv.Value.AsBool()
			case "ninecrew.llm_calls":
				llmCalls = int(kv.Value.AsInt64())
			case "ninecrew.tokens":
				tokens = int(kv.Value.AsInt64())
			case "ninecrew.wire_bytes":
				wireBytes = int(kv.Value.AsInt64())
			case "ninecrew.status":
				status = kv.Value.AsString()
			default:
				attrMap[k] = policy.RedactSecrets(fmt.Sprint(kv.Value.AsInterface()))
			}
		}

		measuredUs := float64(sp.EndTime().Sub(sp.StartTime()).Nanoseconds()) / 1000.0
		durUs := explicitDurUs
		if durUs <= 0 {
			durUs = measuredUs
		}
		if durUs <= 0 {
			durUs = 1.0
		}
		detInt := 0
		if deterministic {
			detInt = 1
		}
		attrJSON, _ := json.Marshal(attrMap)
		_, err = stmt.Exec(
			sp.SpanContext().TraceID().String(),
			sp.SpanContext().SpanID().String(),
			policy.RedactSecrets(sp.Name()),
			agentID,
			durUs,
			rttUs,
			detInt,
			llmCalls,
			tokens,
			wireBytes,
			status,
			string(attrJSON),
			sp.EndTime().UTC().Format(time.RFC3339Nano),
		)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (e *sqliteSpanExporter) Shutdown(_ context.Context) error {
	return nil
}

func percentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]float64, len(vals))
	copy(cp, vals)
	sort.Float64s(cp)
	if len(cp) == 1 {
		return cp[0]
	}
	rank := (p / 100.0) * float64(len(cp)-1)
	lo := int(math.Floor(rank))
	hi := int(math.Ceil(rank))
	if lo == hi {
		return cp[lo]
	}
	frac := rank - float64(lo)
	return cp[lo]*(1-frac) + cp[hi]*frac
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func round3(v float64) float64 {
	return math.Round(v*1000) / 1000
}
