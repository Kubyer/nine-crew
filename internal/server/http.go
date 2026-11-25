package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Kubyer/nine-crew/internal/kernel"
	"github.com/Kubyer/nine-crew/internal/ninep"
	"github.com/Kubyer/nine-crew/internal/policy"
	"github.com/gorilla/websocket"
)

// Server exposes the HTTP REST API, WebSocket delta stream, and optional web/dist SPA.
type Server struct {
	kernel   *kernel.Kernel
	webDir   string
	upgrader websocket.Upgrader
	handler  http.Handler
}

// New constructs an HTTP + WebSocket server backed by kernel.
func New(k *kernel.Kernel, webDir string) *Server {
	s := &Server{
		kernel: k,
		webDir: webDir,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 16384,
			CheckOrigin:     func(_ *http.Request) bool { return true },
		},
	}
	s.handler = s.corsMiddleware(http.HandlerFunc(s.route))
	return s
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/ws" && r.Method == http.MethodGet:
		s.handleWS(w, r)
	case p == "/api/snapshot" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, s.kernel.Snapshot(r.Context()))
	case p == "/api/9p/tree" && r.Method == http.MethodGet:
		s.handle9PTree(w, r)
	case p == "/api/9p/read" && r.Method == http.MethodGet:
		s.handle9PRead(w, r)
	case p == "/api/9p/write" && r.Method == http.MethodPost:
		s.handle9PWrite(w, r)
	case strings.HasPrefix(p, "/api/gates/") && strings.HasSuffix(p, "/decision") && r.Method == http.MethodPost:
		s.handleGateDecision(w, r)
	case p == "/api/hooks/event" && r.Method == http.MethodPost:
		s.handleHookEvent(w, r)
	case p == "/api/demo/trigger" && r.Method == http.MethodPost:
		s.handleDemoTrigger(w, r)
	case p == "/api/otel/summary" && r.Method == http.MethodGet:
		sum, err := s.kernel.OTel().Summary(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, sum)
	case strings.HasPrefix(p, "/api/"):
		writeErr(w, http.StatusNotFound, "unknown api route")
	default:
		s.serveStatic(w, r)
	}
}

func (s *Server) handle9PTree(w http.ResponseWriter, _ *http.Request) {
	cli, err := s.kernel.NinePClient()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	nodes, rtt, err := cli.WalkTree("/")
	if err != nil {
		writeErr(w, statusFrom9PErr(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"nodes":      nodes,
		"rtt_us":     rtt.DurationUs,
		"wire_bytes": rtt.WireBytes,
	})
}

func (s *Server) handle9PRead(w http.ResponseWriter, r *http.Request) {
	targetPath := r.URL.Query().Get("path")
	if targetPath == "" {
		writeErr(w, http.StatusBadRequest, "missing path query parameter")
		return
	}
	cli, err := s.kernel.NinePClient()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	clean := ninep.CleanPath(targetPath)
	data, rtt, err := cli.Read(clean)
	if err != nil {
		writeErr(w, statusFrom9PErr(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":    clean,
		"content": string(data),
		"rtt_us":  rtt.DurationUs,
	})
}

func (s *Server) handle9PWrite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
		Data string `json:"data"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Path == "" {
		writeErr(w, http.StatusBadRequest, "path is required")
		return
	}
	cli, err := s.kernel.NinePClient()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	clean := ninep.CleanPath(body.Path)
	n, rtt, err := cli.Write(clean, []byte(body.Data))
	if err != nil {
		writeErr(w, statusFrom9PErr(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"path":   clean,
		"bytes":  n,
		"rtt_us": rtt.DurationUs,
	})
}

func (s *Server) handleGateDecision(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/gates/")
	gateID := strings.TrimSuffix(trimmed, "/decision")
	gateID = strings.Trim(gateID, "/")
	if gateID == "" || strings.Contains(gateID, "/") {
		writeErr(w, http.StatusBadRequest, "invalid gate id")
		return
	}

	var body struct {
		Decision string `json:"decision"`
		Actor    string `json:"actor"`
		Reason   string `json:"reason"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Decision == "" {
		writeErr(w, http.StatusBadRequest, "decision is required (approve or halt)")
		return
	}

	gate, rtt, err := s.kernel.DecideGate(r.Context(), gateID, body.Decision, body.Actor, body.Reason)
	if err != nil {
		writeErr(w, statusFrom9PErr(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"gate":     gate,
		"rtt_us":   rtt.DurationUs,
		"snapshot": s.kernel.Snapshot(r.Context()),
	})
}

func (s *Server) handleHookEvent(w http.ResponseWriter, r *http.Request) {
	var ev policy.HookEvent
	if err := decodeJSONBody(r, &ev); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, gate := s.kernel.EvaluateHook(r.Context(), ev)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"decision":    res.State,
		"allowed":     res.Allowed,
		"policy_rule": res.PolicyRule,
		"risk_reason": res.RiskReason,
		"gate":        gate,
		"snapshot":    s.kernel.Snapshot(r.Context()),
	})
}

func (s *Server) handleDemoTrigger(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Scenario string `json:"scenario"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Scenario == "" {
		body.Scenario = "destructive_push"
	}
	if err := s.kernel.TriggerScenario(r.Context(), body.Scenario); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"scenario": body.Scenario,
		"snapshot": s.kernel.Snapshot(r.Context()),
	})
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	subID, ch := s.kernel.Subscribe()
	defer s.kernel.Unsubscribe(subID)

	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.SetReadLimit(64 * 1024)
		_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		conn.SetPongHandler(func(string) error {
			return conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		})
		for {
			if _, _, rErr := conn.ReadMessage(); rErr != nil {
				return
			}
		}
	}()

	initEv := kernel.Event{
		Type:     "snapshot",
		Snapshot: s.kernel.Snapshot(r.Context()),
	}
	if err := writeWSJSON(conn, initEv); err != nil {
		return
	}

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-done:
			return
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := writeWSJSON(conn, ev); err != nil {
				return
			}
		case <-ticker.C:
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func writeWSJSON(conn *websocket.Conn, v any) error {
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return conn.WriteJSON(v)
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	if s.webDir != "" {
		indexPath := filepath.Join(s.webDir, "index.html")
		if _, err := os.Stat(indexPath); err == nil {
			clean := filepath.Clean("/" + r.URL.Path)
			candidate := filepath.Join(s.webDir, strings.TrimPrefix(clean, "/"))
			if info, sErr := os.Stat(candidate); sErr == nil && !info.IsDir() {
				http.ServeFile(w, r, candidate)
				return
			}
			http.ServeFile(w, r, indexPath)
			return
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>9Crew Control Kernel</title>
<style>body{background:#FAFAFA;color:#0A0A0A;font-family:system-ui,sans-serif;max-width:720px;margin:64px auto;padding:0 24px;line-height:1.5}code{background:#F0F0F0;padding:2px 6px;border-radius:3px}</style>
</head>
<body>
<h1>9Crew Daemon Online</h1>
<p>File-based safety controls and live limits for Kiro coding agents. Build <code>web/dist</code> to mount the Paper/Ink control surface.</p>
<p>Live endpoints: <a href="/api/snapshot">/api/snapshot</a> · <a href="/api/9p/tree">/api/9p/tree</a> · <a href="/api/otel/summary">/api/otel/summary</a></p>
</body></html>`)
}

// ListenAndServe runs the HTTP/WebSocket server until ctx is canceled.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	if addr == "" {
		addr = "127.0.0.1:9090"
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}()
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func decodeJSONBody(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"ok": false, "error": msg})
}

func statusFrom9PErr(err error) int {
	var we *ninep.WireError
	if errors.As(err, &we) {
		switch we.Errno {
		case ninep.ENOENT:
			return http.StatusNotFound
		case ninep.EROFS, ninep.EACCES, ninep.EPERM:
			return http.StatusForbidden
		case ninep.EINVAL, ninep.EISDIR, ninep.ENOTDIR:
			return http.StatusBadRequest
		}
	}
	switch {
	case errors.Is(err, ninep.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ninep.ErrReadOnly):
		return http.StatusForbidden
	case errors.Is(err, ninep.ErrIsDir), errors.Is(err, ninep.ErrNotDir), errors.Is(err, ninep.ErrInvalid), errors.Is(err, policy.ErrInvalidTransition):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}
