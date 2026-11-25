package otel

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSQLiteOTelStore(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "9crew.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	st.RecordRTTSample("read", "/agents/kiro-worker-1/status", 84.5, 192)
	st.RecordRTTSample("write", "/gates/gate-1/decision", 112.0, 210)
	st.RecordDecision("gate-1", "kiro-worker-1", "DESTRUCTIVE_COMMAND", "PENDING_HUMAN", true, 320.0, "policy", "git push --force")
	st.RecordDecision("gate-2", "kiro-worker-1", "ALLOW", "ALLOW", true, 120.0, "policy", "go test")

	// Secret must be redacted if passed in span name
	st.RecordSpan(ctx, "hook_eval AKIAIOSFODNN7EXAMPLE", "kiro-worker-1", 400*time.Microsecond, 84.5, true, 0, 120, 402, "blocked")

	summary, err := st.Summary(ctx)
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if summary.LLMCallsPerTask != 0 {
		t.Fatalf("expected 0 llm_calls_per_task, got %v", summary.LLMCallsPerTask)
	}
	if summary.DeterministicContainmentPct != 100 {
		t.Fatalf("expected 100%% containment, got %v", summary.DeterministicContainmentPct)
	}
	if summary.WirePayloadBytes <= 0 || summary.NinePRTTP50Us <= 0 {
		t.Fatalf("expected positive wire bytes & rtt, got %+v", summary)
	}
	if len(summary.Spans) != 1 || strings.Contains(summary.Spans[0].Name, "AKIA") {
		t.Fatalf("expected redacted span name, got %+v", summary.Spans)
	}
}
