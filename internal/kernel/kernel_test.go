package kernel

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKernel9PAndScenarios(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "9crew-kern-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	k, err := New(Config{
		NinePSockPath:    filepath.Join(tmpDir, "9p.sock"),
		ForecastSockPath: filepath.Join(tmpDir, "missing-fc.sock"),
		DBPath:           filepath.Join(tmpDir, "9crew.db"),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer k.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := k.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Trigger destructive_push over real 9P UDS
	if err := k.TriggerScenario(ctx, "destructive_push"); err != nil {
		t.Fatalf("destructive_push: %v", err)
	}
	snap := k.Snapshot(ctx)
	if len(snap.Gates) != 1 || snap.Gates[0].Status != "PENDING_HUMAN" {
		t.Fatalf("expected 1 PENDING_HUMAN gate, got %+v", snap.Gates)
	}
	gateID := snap.Gates[0].ID

	// Approve gate via 9P decision write
	g, rtt, err := k.DecideGate(ctx, gateID, "approve", "human", "verified")
	if err != nil {
		t.Fatalf("DecideGate: %v", err)
	}
	if g.Status != "APPROVED_EXECUTED" || rtt.WireBytes <= 0 {
		t.Fatalf("unexpected gate after approve: %+v rtt=%+v", g, rtt)
	}

	// Trigger runaway_loop and verify Go Holt-Winters fallback
	if err := k.TriggerScenario(ctx, "runaway_loop"); err != nil {
		t.Fatalf("runaway_loop: %v", err)
	}
	snap2 := k.Snapshot(ctx)
	if !snap2.Forecast.CircuitBreakerTripped || snap2.Forecast.Engine != "go-holt-winters-fallback" {
		t.Fatalf("unexpected forecast state: %+v", snap2.Forecast)
	}

	// Trigger pbt_check
	if err := k.TriggerScenario(ctx, "pbt_check"); err != nil {
		t.Fatalf("pbt_check: %v", err)
	}
	cli, err := k.NinePClient()
	if err != nil {
		t.Fatal(err)
	}

	// Writing reset to /agents/kiro-worker-1/ctl must clear tripped forecast breaker
	if _, _, err := cli.Write("/agents/kiro-worker-1/ctl", []byte("reset")); err != nil {
		t.Fatalf("ctl reset failed: %v", err)
	}
	snapReset := k.Snapshot(ctx)
	if snapReset.Forecast.CircuitBreakerTripped {
		t.Fatalf("expected ctl reset to clear CircuitBreakerTripped, got %+v", snapReset.Forecast)
	}

	otelRaw, _, err := cli.Read("/otel/summary")
	if err != nil || !strings.Contains(string(otelRaw), "deterministic_containment_pct") {
		t.Fatalf("unexpected /otel/summary: %q err=%v", string(otelRaw), err)
	}
}
