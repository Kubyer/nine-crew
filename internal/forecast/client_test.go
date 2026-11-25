package forecast

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHoltWintersCUSUMFallback(t *testing.T) {
	// Sidecar offline -> honest fallback
	c := NewClient("/tmp/nonexistent-9crew-forecast-test.sock", 60*time.Millisecond)

	steady := c.Check(context.Background(), "kiro-worker-1", []float64{100, 105, 102, 108, 110}, 5)
	if steady.Engine != FallbackEngineName {
		t.Fatalf("expected fallback engine, got %q", steady.Engine)
	}
	if steady.BreakerTrip {
		t.Fatalf("expected steady series not to trip breaker: %+v", steady)
	}
	if len(steady.Predicted) != 5 || len(steady.Upper95) != 5 {
		t.Fatalf("expected horizon=5 arrays, got %+v", steady)
	}

	runaway := c.Check(context.Background(), "kiro-worker-1", []float64{120, 145, 190, 410, 890}, 5)
	if !runaway.BreakerTrip || runaway.AnomalyScore < 0.72 {
		t.Fatalf("expected runaway series to trip breaker, got %+v", runaway)
	}
}

func TestSidecarUDSClientAndTimeout(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "9crew-fc-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)
	sock := filepath.Join(tmpDir, "fc.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				var req Request
				_ = json.Unmarshal([]byte(line), &req)
				if req.AgentID == "slow" {
					time.Sleep(250 * time.Millisecond)
					return
				}
				resp := Response{
					Engine:       "python-local-quantile",
					Predicted:    []float64{950, 1100, 1250},
					Upper95:      []float64{1100, 1300, 1500},
					AnomalyScore: 0.91,
					BreakerTrip:  true,
					LatencyMs:    1.8,
				}
				b, _ := json.Marshal(resp)
				_, _ = c.Write(append(b, '\n'))
			}(conn)
		}
	}()

	client := NewClient(sock, 100*time.Millisecond)
	live := client.Check(context.Background(), "kiro-worker-1", []float64{120, 145, 190, 410, 890}, 3)
	if live.Engine != "python-local-quantile" || !live.BreakerTrip {
		t.Fatalf("expected live UDS response, got %+v", live)
	}

	// Timeout falls back cleanly to Go Holt-Winters
	timedOut := client.Check(context.Background(), "slow", []float64{120, 145, 190, 410, 890}, 3)
	if timedOut.Engine != FallbackEngineName || !timedOut.BreakerTrip {
		t.Fatalf("expected timeout fallback, got %+v", timedOut)
	}
}
