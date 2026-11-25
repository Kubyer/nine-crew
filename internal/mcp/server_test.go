package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kubyer/nine-crew/internal/kernel"
)

func TestMCPStdioTools(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "9crew-mcp-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	k, err := kernel.New(kernel.Config{
		NinePSockPath:    filepath.Join(tmpDir, "9p.sock"),
		ForecastSockPath: filepath.Join(tmpDir, "missing-fc.sock"),
		DBPath:           filepath.Join(tmpDir, "9crew.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := k.Start(ctx); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(NewLiveBackend(filepath.Join(tmpDir, "9p.sock"), "127.0.0.1:0", filepath.Join(tmpDir, "missing-fc.sock"), k))

	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"9p_ls","arguments":{"path":"/"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"9p_read","arguments":{"path":"/agents/kiro-worker-1/status"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"9p_write","arguments":{"path":"/agents/kiro-worker-1/ctl","data":"ping"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"gate_propose","arguments":{"agent_id":"kiro-worker-1","action":"force_push","target":"main","command":"git push --force origin main"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"forecast_check","arguments":{"agent_id":"kiro-worker-1","series":[120,145,190,410,890]}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"otel_ledger","arguments":{}}}`,
	}

	var out bytes.Buffer
	if err := srv.Serve(ctx, strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 8 {
		t.Fatalf("expected 8 JSON-RPC responses, got %d:\n%s", len(lines), out.String())
	}

	// Check tools/list has all 6 tools
	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Result.Tools) != 6 {
		t.Fatalf("expected 6 MCP tools, got %d", len(listResp.Result.Tools))
	}

	// Check gate_propose returned PENDING_HUMAN
	if !strings.Contains(lines[5], "PENDING_HUMAN") {
		t.Fatalf("expected gate_propose PENDING_HUMAN, got %s", lines[5])
	}
	// Check forecast_check returned fallback engine + breaker_trip
	var fcWrap struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[6]), &fcWrap); err != nil {
		t.Fatal(err)
	}
	var fcBody struct {
		Engine      string `json:"engine"`
		BreakerTrip bool   `json:"breaker_trip"`
	}
	if err := json.Unmarshal([]byte(fcWrap.Result.Content[0].Text), &fcBody); err != nil {
		t.Fatal(err)
	}
	if fcBody.Engine != "go-holt-winters-fallback" || !fcBody.BreakerTrip {
		t.Fatalf("expected forecast_check breaker_trip, got %+v", fcBody)
	}
}
