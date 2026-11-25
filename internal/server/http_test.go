package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kubyer/nine-crew/internal/kernel"
	"github.com/gorilla/websocket"
)

func TestHTTPAndWebSocketRoutes(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "9crew-http-*")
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

	srv := New(k, "")
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Connect WebSocket
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	wsConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial: %v", err)
	}
	defer wsConn.Close()

	var initMsg kernel.Event
	if err := wsConn.ReadJSON(&initMsg); err != nil || initMsg.Type != "snapshot" {
		t.Fatalf("expected initial WS snapshot, got %+v err=%v", initMsg, err)
	}

	// GET /api/9p/tree
	resp, err := http.Get(ts.URL + "/api/9p/tree")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET /api/9p/tree failed: %v %v", resp, err)
	}
	resp.Body.Close()

	// POST /api/demo/trigger destructive_push
	trigResp, err := http.Post(ts.URL+"/api/demo/trigger", "application/json", bytes.NewBufferString(`{"scenario":"destructive_push"}`))
	if err != nil || trigResp.StatusCode != 200 {
		t.Fatalf("demo trigger failed: %v %v", trigResp, err)
	}
	var trigOut struct {
		OK       bool            `json:"ok"`
		Snapshot kernel.Snapshot `json:"snapshot"`
	}
	if err := json.NewDecoder(trigResp.Body).Decode(&trigOut); err != nil {
		t.Fatal(err)
	}
	trigResp.Body.Close()
	if len(trigOut.Snapshot.Gates) == 0 {
		t.Fatalf("expected created gate in snapshot")
	}
	gateID := trigOut.Snapshot.Gates[0].ID

	// Verify WS delta arrived promptly
	_ = wsConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var deltaMsg kernel.Event
	if err := wsConn.ReadJSON(&deltaMsg); err != nil || deltaMsg.Type != "delta" {
		t.Fatalf("expected WS delta after trigger, got %+v err=%v", deltaMsg, err)
	}

	// POST /api/gates/:id/decision
	decResp, err := http.Post(ts.URL+"/api/gates/"+gateID+"/decision", "application/json", bytes.NewBufferString(`{"decision":"halt","actor":"human","reason":"test halt"}`))
	if err != nil || decResp.StatusCode != 200 {
		t.Fatalf("gate decision failed: %v %v", decResp, err)
	}
	decResp.Body.Close()

	// GET /api/9p/read?path=/gates/<id>/proposal
	readResp, err := http.Get(ts.URL + "/api/9p/read?path=/gates/" + gateID + "/proposal")
	if err != nil || readResp.StatusCode != 200 {
		t.Fatalf("9p read failed: %v %v", readResp, err)
	}
	readResp.Body.Close()

	// POST /api/9p/write to /agents/kiro-worker-1/ctl
	wResp, err := http.Post(ts.URL+"/api/9p/write", "application/json", bytes.NewBufferString(`{"path":"/agents/kiro-worker-1/ctl","data":"reset"}`))
	if err != nil || wResp.StatusCode != 200 {
		t.Fatalf("9p write failed: %v %v", wResp, err)
	}
	wResp.Body.Close()

	// GET /api/otel/summary
	oResp, err := http.Get(ts.URL + "/api/otel/summary")
	if err != nil || oResp.StatusCode != 200 {
		t.Fatalf("otel summary failed: %v %v", oResp, err)
	}
	oResp.Body.Close()
}
