package pbt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/quick"
	"time"

	"github.com/Kubyer/nine-crew/internal/forecast"
	"github.com/Kubyer/nine-crew/internal/ninep"
	"github.com/Kubyer/nine-crew/internal/policy"
)

// Property 1a: Wire frame codec preserves type, tag, body, and exact frame byte length.
func TestProp9PFrameRoundtrip(t *testing.T) {
	prop := func(msgType uint8, tag uint16, payload []byte) bool {
		if len(payload) > 8192 {
			payload = payload[:8192]
		}
		var buf bytes.Buffer
		tx, err := ninep.WriteFrame(&buf, msgType, tag, payload)
		if err != nil {
			return false
		}
		if tx != 7+len(payload) {
			return false
		}
		gotType, gotTag, gotBody, rx, err := ninep.ReadFrame(&buf, ninep.DefaultMSize)
		if err != nil {
			return false
		}
		return gotType == msgType && gotTag == tag && rx == tx && bytes.Equal(gotBody, payload)
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 300}); err != nil {
		t.Fatalf("9P frame roundtrip property violated: %v", err)
	}
}

// Property 1b: Live AF_UNIX 9P2000.L server preserves arbitrary writable payloads and rejects read-only writes.
func TestProp9PUDSFileRoundtripAndReadOnlyInvariant(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "9crew-pbt-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)
	sock := filepath.Join(tmpDir, "pbt.sock")

	tree := ninep.NewMemoryTree()
	roInitial := []byte("immutable-baseline-v1")
	tree.SetFile("/agents/worker/status", roInitial, false)
	tree.SetFile("/agents/worker/ctl", []byte("init"), true)

	srv := ninep.NewServer(tree, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.ServeUnix(ctx, sock) }()

	var cli *ninep.Client
	for i := 0; i < 40; i++ {
		cli, err = ninep.Dial(sock, nil)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cli.Close()

	rng := rand.New(rand.NewSource(20261125))
	const trials = 120
	for i := 0; i < trials; i++ {
		n := rng.Intn(4096)
		payload := make([]byte, n)
		_, _ = rng.Read(payload)

		written, _, wErr := cli.Write("/agents/worker/ctl", payload)
		if wErr != nil || written != len(payload) {
			t.Fatalf("trial %d write failed: n=%d want=%d err=%v", i, written, len(payload), wErr)
		}
		got, _, rErr := cli.Read("/agents/worker/ctl")
		if rErr != nil || !bytes.Equal(got, payload) {
			t.Fatalf("trial %d read roundtrip mismatch: gotLen=%d wantLen=%d err=%v", i, len(got), len(payload), rErr)
		}

		// Read-only invariant: write MUST fail and original bytes MUST stay intact
		if _, _, roErr := cli.Write("/agents/worker/status", payload); roErr == nil {
			t.Fatalf("trial %d expected read-only write error", i)
		}
		roAfter, _, _ := cli.Read("/agents/worker/status")
		if !bytes.Equal(roAfter, roInitial) {
			t.Fatalf("trial %d read-only file mutated!", i)
		}
	}
}

// Property 2a: Secret and destructive events NEVER return ALLOW and secrets are ALWAYS redacted.
func TestPropPolicySecretAndDestructiveCompleteness(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	alphabet := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

	randStr := func(length int) string {
		b := make([]byte, length)
		for i := range b {
			b[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return string(b)
	}

	// Secret completeness & zero-leak redaction property
	secretGenerators := []func() (string, string){
		func() (string, string) {
			tok := "AKIA" + strings.ToUpper(randStr(16))
			return fmt.Sprintf("export AWS_KEY=%s && echo ok", tok), tok
		},
		func() (string, string) {
			tok := "ghp_" + randStr(24)
			return fmt.Sprintf("curl -H 'Authorization: token %s' https://api.github.com", tok), tok
		},
		func() (string, string) {
			tok := "gho_" + randStr(24)
			return fmt.Sprintf("TOKEN=%s", tok), tok
		},
		func() (string, string) {
			marker := "-----BEGIN PRIVATE KEY-----"
			return marker + "\n" + randStr(32), marker
		},
		func() (string, string) {
			return "cat /repo/" + randStr(5) + "/.env", ".env"
		},
	}

	for i := 0; i < 250; i++ {
		gen := secretGenerators[i%len(secretGenerators)]
		cmd, secretVal := gen()
		res := policy.Evaluate(policy.HookEvent{
			Hook:    "PreToolUse",
			AgentID: "kiro-worker-1",
			Command: cmd,
		})
		if res.Allowed || res.State != policy.StatePendingHuman || res.PolicyRule != policy.RuleSecretGuard {
			t.Fatalf("trial %d secret bypassed guard: cmd=%q res=%+v", i, cmd, res)
		}
		if secretVal != ".env" && strings.Contains(res.RedactedCommand, secretVal) {
			t.Fatalf("trial %d secret leaked in RedactedCommand: %q", i, res.RedactedCommand)
		}
	}

	// Destructive command completeness property
	destructiveTemplates := []string{
		"git push --force origin %s",
		"git push -f upstream %s",
		"rm -rf /var/tmp/%s",
		"rm -rf .kiro/%s",
		"echo '.kiro/' >> .gitignore",
		"chmod 777 /srv/%s",
		"psql -c 'DROP TABLE %s;'",
	}
	for i := 0; i < 200; i++ {
		tpl := destructiveTemplates[i%len(destructiveTemplates)]
		cmd := tpl
		if strings.Contains(tpl, "%s") {
			cmd = fmt.Sprintf(tpl, randStr(8))
		}
		res := policy.Evaluate(policy.HookEvent{
			Hook:    "PreToolUse",
			AgentID: "kiro-worker-1",
			Command: cmd,
		})
		if res.Allowed || res.State != policy.StatePendingHuman {
			t.Fatalf("trial %d destructive command allowed: cmd=%q res=%+v", i, cmd, res)
		}
	}

	// Benign commands must pass deterministically
	for i := 0; i < 100; i++ {
		cmd := fmt.Sprintf("go test ./internal/pkg_%d", i)
		res := policy.Evaluate(policy.HookEvent{
			Hook:    "PreToolUse",
			AgentID: "kiro-worker-1",
			Target:  fmt.Sprintf("internal/pkg_%d/foo_test.go", i),
			Command: cmd,
		})
		if !res.Allowed || res.State != policy.StateAllow {
			t.Fatalf("trial %d safe command blocked: cmd=%q res=%+v", i, cmd, res)
		}
	}
}

// Property 2b: Maker-Checker FSM allows at most one transition out of PENDING_HUMAN.
func TestPropMakerCheckerFSMTerminalInvariant(t *testing.T) {
	rng := rand.New(rand.NewSource(99))
	actions := []string{"approve", "halt", "invalid", ""}
	for i := 0; i < 200; i++ {
		g := &policy.Gate{ID: fmt.Sprintf("g-%d", i), Status: policy.StatePendingHuman}
		dec := actions[rng.Intn(2)] // first is valid approve or halt
		if err := policy.ApplyDecision(g, dec, "human", "audit", time.Now()); err != nil {
			t.Fatalf("initial valid transition %q failed: %v", dec, err)
		}
		terminal := g.Status
		if terminal != policy.StateApprovedExecuted && terminal != policy.StateHaltedSafe {
			t.Fatalf("unexpected non-terminal status: %s", terminal)
		}
		for step := 0; step < 5; step++ {
			nextAct := actions[rng.Intn(len(actions))]
			err := policy.ApplyDecision(g, nextAct, "human", "retry", time.Now())
			if !errors.Is(err, policy.ErrInvalidTransition) {
				t.Fatalf("expected ErrInvalidTransition from %s on %q, got %v", terminal, nextAct, err)
			}
			if g.Status != terminal {
				t.Fatalf("terminal state mutated from %s to %s", terminal, g.Status)
			}
		}
	}
}

// Property 3: Holt-Winters + CUSUM bounds, NaN safety, and spike-vs-steady separation.
func TestPropForecastAndBreakerInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(777))

	// Steady bounded series never trip breaker and preserve upper_95 >= predicted >= 0
	for i := 0; i < 150; i++ {
		base := 80.0 + float64(rng.Intn(120))
		series := make([]float64, 5+rng.Intn(10))
		for j := range series {
			series[j] = base + float64(rng.Intn(11)-5)
		}
		horizon := 1 + rng.Intn(8)
		resp := forecast.HoltWintersCUSUM(series, horizon)
		if resp.Engine != forecast.FallbackEngineName {
			t.Fatalf("unexpected engine: %q", resp.Engine)
		}
		if len(resp.Predicted) != horizon || len(resp.Upper95) != horizon {
			t.Fatalf("horizon mismatch: got %d/%d want %d", len(resp.Predicted), len(resp.Upper95), horizon)
		}
		if resp.AnomalyScore < 0 || resp.AnomalyScore > 1 || math.IsNaN(resp.AnomalyScore) {
			t.Fatalf("invalid anomaly score: %v", resp.AnomalyScore)
		}
		if resp.BreakerTrip {
			t.Fatalf("steady series tripped breaker: series=%v resp=%+v", series, resp)
		}
		for h := 0; h < horizon; h++ {
			if math.IsNaN(resp.Predicted[h]) || resp.Predicted[h] < 0 || resp.Upper95[h] < resp.Predicted[h] {
				t.Fatalf("interval invariant violated at h=%d: pred=%v upper=%v", h, resp.Predicted[h], resp.Upper95[h])
			}
		}
	}

	// Runaway spike >= 6x baseline MUST always trip circuit breaker
	for i := 0; i < 150; i++ {
		base := 80.0 + float64(rng.Intn(80))
		series := []float64{
			base,
			base + float64(rng.Intn(7)-3),
			base + float64(rng.Intn(7)-3),
			base * 2.2,
			base * (6.0 + float64(rng.Intn(6))),
		}
		resp := forecast.HoltWintersCUSUM(series, 5)
		ev := policy.EvaluateForecastBreaker("kiro-worker-1", resp.AnomalyScore, resp.BreakerTrip, resp.Predicted[4]*5, 15000)
		if !resp.BreakerTrip || ev.Allowed || ev.State != policy.StatePendingHuman {
			t.Fatalf("trial %d runaway spike failed to trip breaker: series=%v resp=%+v ev=%+v", i, series, resp, ev)
		}
	}

	// Degenerate / adversarial NaN/Inf/negative inputs must never panic or output NaN
	degenerates := [][]float64{
		nil,
		{},
		{0},
		{math.NaN(), math.Inf(1), math.Inf(-1), -50, 100},
	}
	for _, d := range degenerates {
		resp := forecast.HoltWintersCUSUM(d, 5)
		if math.IsNaN(resp.AnomalyScore) || len(resp.Predicted) != 5 {
			t.Fatalf("degenerate input %v produced invalid response %+v", d, resp)
		}
	}
}
