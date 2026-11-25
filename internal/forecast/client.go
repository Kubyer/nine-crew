package forecast

import (
	"bufio"
	"context"
	"encoding/json"
	"math"
	"net"
	"strings"
	"time"
)

const (
	// DefaultSockPath is the local Python ML sidecar Unix domain socket.
	DefaultSockPath = "/tmp/9crew-forecast.sock"
	// DefaultTimeout bounds sidecar IPC before cleanly falling back to pure-Go Holt-Winters.
	DefaultTimeout = 120 * time.Millisecond
	// FallbackEngineName identifies the honest pure-Go double-exponential + CUSUM fallback.
	FallbackEngineName = "go-holt-winters-fallback"
)

// Request matches the sidecar NDJSON schema on NINECREW_FORECAST_SOCK.
type Request struct {
	AgentID   string    `json:"agent_id"`
	Series    []float64 `json:"series"`
	Horizon   int       `json:"horizon"`
	Timestamp string    `json:"timestamp"`
}

// Response captures either the ML sidecar prediction or the honest Go fallback prediction.
type Response struct {
	Engine         string    `json:"engine"`
	Predicted      []float64 `json:"predicted"`
	Upper95        []float64 `json:"upper_95"`
	AnomalyScore   float64   `json:"anomaly_score"`
	BreakerTrip    bool      `json:"breaker_trip"`
	LatencyMs      float64   `json:"latency_ms"`
	FallbackReason string    `json:"fallback_reason,omitempty"`
}

// Client queries the Python UDS forecaster with a 120ms timeout and honest Go fallback.
type Client struct {
	sockPath string
	timeout  time.Duration
}

// NewClient constructs a forecast UDS client.
func NewClient(sockPath string, timeout time.Duration) *Client {
	if sockPath == "" {
		sockPath = DefaultSockPath
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Client{
		sockPath: sockPath,
		timeout:  timeout,
	}
}

// SockPath returns the configured Unix socket path.
func (c *Client) SockPath() string {
	return c.sockPath
}

// Check queries the sidecar over AF_UNIX NDJSON and falls back to HoltWintersCUSUM if offline or timed out.
func (c *Client) Check(ctx context.Context, agentID string, series []float64, horizon int) Response {
	if horizon <= 0 {
		horizon = 5
	}
	if agentID == "" {
		agentID = "kiro-worker-1"
	}
	cleanSeries := sanitizeSeries(series)

	resp, err := c.callSidecar(ctx, Request{
		AgentID:   agentID,
		Series:    cleanSeries,
		Horizon:   horizon,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})
	if err == nil && resp.Engine != "" && len(resp.Predicted) > 0 {
		return resp
	}

	reason := "sidecar offline"
	if err != nil {
		reason = err.Error()
	}
	fb := HoltWintersCUSUM(cleanSeries, horizon)
	fb.FallbackReason = reason
	return fb
}

func (c *Client) callSidecar(ctx context.Context, req Request) (Response, error) {
	start := time.Now()
	dialer := net.Dialer{Timeout: c.timeout}
	conn, err := dialer.DialContext(ctx, "unix", c.sockPath)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(c.timeout))
	payload, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}
	payload = append(payload, '\n')
	if _, err := conn.Write(payload); err != nil {
		return Response{}, err
	}

	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil && strings.TrimSpace(line) == "" {
		return Response{}, err
	}
	var resp Response
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		return Response{}, err
	}
	if resp.LatencyMs <= 0 {
		resp.LatencyMs = round3(float64(time.Since(start).Nanoseconds()) / 1e6)
	}
	if math.IsNaN(resp.AnomalyScore) || math.IsInf(resp.AnomalyScore, 0) {
		resp.AnomalyScore = 0
	}
	return resp, nil
}

// HoltWintersCUSUM runs pure-Go double-exponential smoothing (Holt linear trend)
// paired with a one-sided upward CUSUM residual detector.
func HoltWintersCUSUM(series []float64, horizon int) Response {
	start := time.Now()
	if horizon <= 0 {
		horizon = 5
	}
	s := sanitizeSeries(series)
	if len(s) == 0 {
		zeros := make([]float64, horizon)
		return Response{
			Engine:       FallbackEngineName,
			Predicted:    zeros,
			Upper95:      zeros,
			AnomalyScore: 0,
			BreakerTrip:  false,
			LatencyMs:    elapsedMs(start),
		}
	}
	if len(s) == 1 {
		pred := make([]float64, horizon)
		upper := make([]float64, horizon)
		sigma := math.Max(15.0, 0.1*s[0])
		for h := 0; h < horizon; h++ {
			pred[h] = round2(s[0])
			upper[h] = round2(s[0] + 1.96*sigma*math.Sqrt(float64(h+1)))
		}
		return Response{
			Engine:       FallbackEngineName,
			Predicted:    pred,
			Upper95:      upper,
			AnomalyScore: 0,
			BreakerTrip:  false,
			LatencyMs:    elapsedMs(start),
		}
	}

	const (
		alpha = 0.45
		beta  = 0.30
	)
	level := s[0]
	trend := s[1] - s[0]
	residuals := make([]float64, 0, len(s)-1)

	for t := 1; t < len(s); t++ {
		forecast := level + trend
		res := s[t] - forecast
		residuals = append(residuals, res)
		prevLevel := level
		level = alpha*s[t] + (1-alpha)*(level+trend)
		trend = beta*(level-prevLevel) + (1-beta)*trend
	}

	// Estimate baseline volatility from earlier points (excluding the latest spike point).
	baseSlice := s[:len(s)-1]
	baseMean := mean(baseSlice)
	baseStd := stddev(baseSlice, baseMean)
	prevResStd := stddev(residuals[:max(1, len(residuals)-1)], 0)
	sigma := math.Max(15.0, math.Max(0.08*math.Max(1.0, baseMean), math.Max(baseStd, prevResStd)))

	// One-sided upward CUSUM over normalized residuals.
	slack := 0.5 * sigma
	cusum := 0.0
	for _, r := range residuals {
		cusum = math.Max(0.0, cusum+(r-slack))
	}
	lastRes := residuals[len(residuals)-1]
	zLast := math.Max(0.0, lastRes) / sigma
	cusumRatio := cusum / (3.0 * sigma)

	lastVal := s[len(s)-1]
	jumpRatio := 0.0
	if baseMean > 0 {
		jumpRatio = math.Max(0.0, (lastVal/baseMean)-1.5)
	} else if lastVal > 50 {
		jumpRatio = lastVal / 50.0
	}

	rawSignal := 0.45*zLast + 0.35*cusumRatio + 0.35*jumpRatio
	anomalyScore := 0.0
	if rawSignal > 0 {
		anomalyScore = rawSignal / (1.0 + rawSignal)
	}
	if anomalyScore > 1.0 {
		anomalyScore = 1.0
	}

	pred := make([]float64, horizon)
	upper := make([]float64, horizon)
	for h := 1; h <= horizon; h++ {
		p := math.Max(0.0, level+float64(h)*trend)
		u := p + 1.96*sigma*math.Sqrt(float64(h))
		pred[h-1] = round2(p)
		upper[h-1] = round2(u)
	}

	trip := anomalyScore >= 0.72 || (lastVal > 2.2*math.Max(50.0, baseMean) && trend > 0)

	return Response{
		Engine:       FallbackEngineName,
		Predicted:    pred,
		Upper95:      upper,
		AnomalyScore: round3(anomalyScore),
		BreakerTrip:  trip,
		LatencyMs:    elapsedMs(start),
	}
}

func sanitizeSeries(in []float64) []float64 {
	out := make([]float64, len(in))
	for i, v := range in {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			out[i] = 0
		} else {
			out[i] = v
		}
	}
	return out
}

func mean(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}

func stddev(vals []float64, m float64) float64 {
	if len(vals) <= 1 {
		return 0
	}
	var ss float64
	for _, v := range vals {
		d := v - m
		ss += d * d
	}
	return math.Sqrt(ss / float64(len(vals)-1))
}

func elapsedMs(start time.Time) float64 {
	ms := float64(time.Since(start).Nanoseconds()) / 1e6
	if ms < 0.001 {
		return 0.001
	}
	return round3(ms)
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func round3(v float64) float64 {
	return math.Round(v*1000) / 1000
}
