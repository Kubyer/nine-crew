package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kubyer/nine-crew/internal/forecast"
	"github.com/Kubyer/nine-crew/internal/kernel"
	"github.com/Kubyer/nine-crew/internal/ninep"
	"github.com/Kubyer/nine-crew/internal/policy"
)

// Backend resolves MCP tool requests against a live 9P UDS daemon or embedded Kernel.
type Backend interface {
	List9P(p string) ([]ninep.NodeMeta, error)
	Read9P(p string) ([]byte, error)
	Write9P(p string, data []byte) (int, error)
	ProposeGate(ctx context.Context, ev policy.HookEvent) (any, error)
	ForecastCheck(ctx context.Context, agentID string, series []float64, horizon int) forecast.Response
	OTelLedger(ctx context.Context) (any, error)
}

// LiveBackend attaches to a running 9crewd daemon via NINECREW_9P_SOCK / NINECREW_ADDR
// and falls back transparently to an embedded Kernel if the daemon is not running yet.
type LiveBackend struct {
	NinePSock    string
	HTTPAddr     string
	ForecastSock string
	Fallback     *kernel.Kernel
	FallbackInit func() *kernel.Kernel
	mu           sync.Mutex
	httpCli      *http.Client
}

func NewLiveBackend(ninepSock, httpAddr, forecastSock string, fallback *kernel.Kernel) *LiveBackend {
	if ninepSock == "" {
		ninepSock = "/tmp/9crew-9p.sock"
	}
	if httpAddr == "" {
		httpAddr = "127.0.0.1:9090"
	}
	if forecastSock == "" {
		forecastSock = forecast.DefaultSockPath
	}
	return &LiveBackend{
		NinePSock:    ninepSock,
		HTTPAddr:     httpAddr,
		ForecastSock: forecastSock,
		Fallback:     fallback,
		httpCli:      &http.Client{Timeout: 2 * time.Second},
	}
}

func (b *LiveBackend) fallbackKernel() *kernel.Kernel {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Fallback == nil && b.FallbackInit != nil {
		b.Fallback = b.FallbackInit()
	}
	return b.Fallback
}

// Close releases any lazily initialized fallback kernel.
func (b *LiveBackend) Close() {
	b.mu.Lock()
	fb := b.Fallback
	b.Fallback = nil
	b.mu.Unlock()
	if fb != nil {
		_ = fb.Close()
	}
}

func (b *LiveBackend) dialLive9P() (*ninep.Client, error) {
	return ninep.Dial(b.NinePSock, nil)
}

func (b *LiveBackend) List9P(p string) ([]ninep.NodeMeta, error) {
	if cli, err := b.dialLive9P(); err == nil {
		defer cli.Close()
		nodes, _, lErr := cli.List(p)
		return nodes, lErr
	}
	if fb := b.fallbackKernel(); fb != nil {
		return fb.List(p)
	}
	return nil, errors.New("9P daemon offline and no fallback kernel")
}

func (b *LiveBackend) Read9P(p string) ([]byte, error) {
	if cli, err := b.dialLive9P(); err == nil {
		defer cli.Close()
		data, _, rErr := cli.Read(p)
		return data, rErr
	}
	if fb := b.fallbackKernel(); fb != nil {
		return fb.Read(p)
	}
	return nil, errors.New("9P daemon offline and no fallback kernel")
}

func (b *LiveBackend) Write9P(p string, data []byte) (int, error) {
	if cli, err := b.dialLive9P(); err == nil {
		defer cli.Close()
		n, _, wErr := cli.Write(p, data)
		return n, wErr
	}
	if fb := b.fallbackKernel(); fb != nil {
		return fb.Write(p, data)
	}
	return 0, errors.New("9P daemon offline and no fallback kernel")
}

func (b *LiveBackend) ProposeGate(ctx context.Context, ev policy.HookEvent) (any, error) {
	if ev.Hook == "" {
		ev.Hook = "gate_propose"
	}
	// Try live HTTP hook endpoint first so gates surface immediately in daemon + Paper HUD.
	bodyBytes, _ := json.Marshal(ev)
	url := "http://" + strings.TrimPrefix(b.HTTPAddr, "http://") + "/api/hooks/event"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := b.httpCli.Do(req)
		if doErr == nil {
			defer resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				var out map[string]any
				if json.NewDecoder(resp.Body).Decode(&out) == nil {
					return out, nil
				}
			}
		}
	}
	if fb := b.fallbackKernel(); fb != nil {
		res, gate := fb.EvaluateHook(ctx, ev)
		return map[string]any{
			"ok":          true,
			"decision":    res.State,
			"allowed":     res.Allowed,
			"policy_rule": res.PolicyRule,
			"risk_reason": res.RiskReason,
			"gate":        gate,
		}, nil
	}
	res := policy.Evaluate(ev)
	return res, nil
}

func (b *LiveBackend) ForecastCheck(ctx context.Context, agentID string, series []float64, horizon int) forecast.Response {
	if cli, err := b.dialLive9P(); err == nil {
		_ = cli.Close()
		// Live daemon owns /forecast/burn; still query forecast UDS directly with 120ms timeout.
		fc := forecast.NewClient(b.ForecastSock, forecast.DefaultTimeout)
		return fc.Check(ctx, agentID, series, horizon)
	}
	if fb := b.fallbackKernel(); fb != nil {
		st := fb.RefreshForecast(ctx, agentID, series)
		return forecast.Response{
			Engine:         st.Engine,
			Predicted:      st.Predicted,
			Upper95:        st.Upper95,
			AnomalyScore:   st.AnomalyScore,
			BreakerTrip:    st.CircuitBreakerTripped,
			LatencyMs:      st.ForecastLatencyMs,
			FallbackReason: st.FallbackReason,
		}
	}
	fc := forecast.NewClient(b.ForecastSock, forecast.DefaultTimeout)
	return fc.Check(ctx, agentID, series, horizon)
}

func (b *LiveBackend) OTelLedger(ctx context.Context) (any, error) {
	if raw, err := b.Read9P("/otel/summary"); err == nil {
		var out map[string]any
		if json.Unmarshal(raw, &out) == nil {
			return out, nil
		}
		return string(raw), nil
	}
	if fb := b.fallbackKernel(); fb != nil {
		return fb.OTel().Summary(ctx)
	}
	return nil, errors.New("otel summary unavailable")
}

// Server serves Model Context Protocol JSON-RPC 2.0 requests over stdio.
type Server struct {
	backend Backend
	writeMu sync.Mutex
}

// NewServer constructs an MCP stdio server backed by backend.
func NewServer(backend Backend) *Server {
	return &Server{backend: backend}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve runs the JSON-RPC 2.0 stdio loop until EOF or ctx cancellation.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	reader := bufio.NewReader(in)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msgBytes, useContentLength, err := readMessage(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if len(bytes.TrimSpace(msgBytes)) == 0 {
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal(msgBytes, &req); err != nil {
			s.writeResponse(out, useContentLength, rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			continue
		}

		// Notifications carry no ID and require no reply.
		if len(req.ID) == 0 || string(bytes.TrimSpace(req.ID)) == "null" {
			if strings.HasPrefix(req.Method, "notifications/") {
				continue
			}
		}

		resp := s.dispatch(ctx, req)
		if len(req.ID) == 0 {
			continue
		}
		if err := s.writeResponse(out, useContentLength, resp); err != nil {
			return err
		}
	}
}

func readMessage(r *bufio.Reader) ([]byte, bool, error) {
	for {
		line, err := r.ReadString('\n')
		if err != nil && len(line) == 0 {
			return nil, false, err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if err != nil {
				return nil, false, err
			}
			continue
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
			val := strings.TrimSpace(trimmed[len("content-length:"):])
			n, convErr := strconv.Atoi(val)
			if convErr != nil || n < 0 {
				return nil, true, fmt.Errorf("invalid Content-Length %q", val)
			}
			// Drain header terminator lines until blank line
			for {
				hLine, hErr := r.ReadString('\n')
				if strings.TrimSpace(hLine) == "" {
					break
				}
				if hErr != nil {
					return nil, true, hErr
				}
			}
			payload := make([]byte, n)
			if _, rErr := io.ReadFull(r, payload); rErr != nil {
				return nil, true, rErr
			}
			return payload, true, nil
		}
		return []byte(trimmed), false, nil
	}
}

func (s *Server) writeResponse(w io.Writer, framed bool, resp rpcResponse) error {
	b, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if framed {
		hdr := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(b))
		if _, err := io.WriteString(w, hdr); err != nil {
			return err
		}
		_, err := w.Write(b)
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

func (s *Server) dispatch(ctx context.Context, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools": map[string]any{
						"listChanged": false,
					},
				},
				"serverInfo": map[string]any{
					"name":    "nine-crew",
					"version": "0.1.0",
				},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": toolDefinitions(),
			},
		}
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &call); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()},
			}
		}
		resText, isErr := s.callTool(ctx, call.Name, call.Arguments)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{
					{
						"type": "text",
						"text": resText,
					},
				},
				"isError": isErr,
			},
		}
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (string, bool) {
	switch name {
	case "9p_ls":
		var args struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		if args.Path == "" {
			args.Path = "/"
		}
		nodes, err := s.backend.List9P(args.Path)
		if err != nil {
			return "error: " + err.Error(), true
		}
		b, _ := json.MarshalIndent(nodes, "", "  ")
		return string(b), false

	case "9p_read":
		var args struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Path == "" {
			return "error: path argument is required", true
		}
		data, err := s.backend.Read9P(args.Path)
		if err != nil {
			return "error: " + err.Error(), true
		}
		return string(data), false

	case "9p_write":
		var args struct {
			Path string `json:"path"`
			Data string `json:"data"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || args.Path == "" {
			return "error: path and data arguments are required", true
		}
		n, err := s.backend.Write9P(args.Path, []byte(args.Data))
		if err != nil {
			return "error: " + err.Error(), true
		}
		b, _ := json.Marshal(map[string]any{"ok": true, "path": args.Path, "bytes": n})
		return string(b), false

	case "gate_propose":
		var args struct {
			AgentID string `json:"agent_id"`
			Action  string `json:"action"`
			Target  string `json:"target"`
			Command string `json:"command"`
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "error: invalid arguments", true
		}
		out, err := s.backend.ProposeGate(ctx, policy.HookEvent{
			Hook:    "gate_propose",
			AgentID: args.AgentID,
			Action:  args.Action,
			Target:  args.Target,
			Command: args.Command,
			Payload: args.Payload,
		})
		if err != nil {
			return "error: " + err.Error(), true
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		return string(b), false

	case "forecast_check":
		var args struct {
			AgentID string    `json:"agent_id"`
			Series  []float64 `json:"series"`
			Horizon int       `json:"horizon"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || len(args.Series) == 0 {
			return "error: series array is required", true
		}
		resp := s.backend.ForecastCheck(ctx, args.AgentID, args.Series, args.Horizon)
		b, _ := json.MarshalIndent(resp, "", "  ")
		return string(b), false

	case "otel_ledger":
		out, err := s.backend.OTelLedger(ctx)
		if err != nil {
			return "error: " + err.Error(), true
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		return string(b), false

	default:
		return "error: unknown tool " + name, true
	}
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "9p_ls",
			"description": "List files and directories in the 9Crew synthetic 9P2000.L namespace",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "Synthetic 9P path (e.g. /, /agents, /gates)"},
				},
				"required": []string{"path"},
			},
		},
		{
			"name":        "9p_read",
			"description": "Read a synthetic file over 9P2000.L (e.g. /agents/kiro-worker-1/status, /forecast/burn, /otel/summary)",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
				"required": []string{"path"},
			},
		},
		{
			"name":        "9p_write",
			"description": "Write a command or decision to a writable 9P control file (/agents/<id>/ctl or /gates/<id>/decision)",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
					"data": map[string]any{"type": "string"},
				},
				"required": []string{"path", "data"},
			},
		},
		{
			"name":        "gate_propose",
			"description": "Evaluate a proposed agent command or write against the zero-LLM deterministic maker-checker policy FSM",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"agent_id": map[string]any{"type": "string"},
					"action":   map[string]any{"type": "string"},
					"target":   map[string]any{"type": "string"},
					"command":  map[string]any{"type": "string"},
				},
				"required": []string{"agent_id", "action", "target", "command"},
			},
		},
		{
			"name":        "forecast_check",
			"description": "Check an agent token-velocity series via the local M5 Pro forecaster sidecar (or pure-Go Holt-Winters fallback)",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"agent_id": map[string]any{"type": "string"},
					"series":   map[string]any{"type": "array", "items": map[string]any{"type": "number"}},
					"horizon":  map[string]any{"type": "integer"},
				},
				"required": []string{"agent_id", "series"},
			},
		},
		{
			"name":        "otel_ledger",
			"description": "Read the embedded OpenTelemetry SQLite ledger summary (llm_calls_per_task, containment %, 9P RTT)",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
}
