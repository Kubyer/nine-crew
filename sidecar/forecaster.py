#!/usr/bin/env python3
"""Local M5 Pro UDS NDJSON forecaster sidecar for 9Crew.

Listens on AF_UNIX socket NINECREW_FORECAST_SOCK (default /tmp/9crew-forecast.sock).
Probes cleanly for Timestral / TimesFM-3 / MLX if installed locally; otherwise
runs a pure-Python stdlib double-exponential Holt + quantile anomaly detector
("python-local-quantile") with zero external network calls and zero mocks.
"""

from __future__ import annotations

import importlib.util
import json
import math
import os
import signal
import socket
import socketserver
import sys
import threading
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Callable

DEFAULT_SOCK_PATH = "/tmp/9crew-forecast.sock"
DEFAULT_HORIZON = 5
MAX_HORIZON = 64
DEFAULT_BREAKER_THRESHOLD = 0.72


@dataclass(frozen=True)
class EngineInfo:
    name: str
    backend: str
    available: bool
    detail: str


def _quantile_sorted(sorted_vals: list[float], q: float) -> float:
    """Linear-interpolated empirical quantile on a pre-sorted non-empty list."""
    if not sorted_vals:
        return 0.0
    if len(sorted_vals) == 1:
        return sorted_vals[0]
    pos = max(0.0, min(1.0, q)) * (len(sorted_vals) - 1)
    lo = int(math.floor(pos))
    hi = int(math.ceil(pos))
    if lo == hi:
        return sorted_vals[lo]
    frac = pos - lo
    return sorted_vals[lo] * (1.0 - frac) + sorted_vals[hi] * frac


def _quantile(vals: list[float], q: float) -> float:
    if not vals:
        return 0.0
    return _quantile_sorted(sorted(vals), q)


def _holt_stdlib_forecast(
    series: list[float],
    horizon: int,
    breaker_threshold: float,
    alpha: float = 0.45,
    beta: float = 0.25,
) -> tuple[list[float], list[float], float, bool]:
    """Pure-Python double-exponential Holt + quantile residual anomaly detector."""
    n = len(series)
    if n == 0:
        return [0.0] * horizon, [0.0] * horizon, 0.0, False

    if n == 1:
        x0 = series[0]
        margin = max(1.0, abs(x0) * 0.10)
        preds = [round(x0, 4)] * horizon
        uppers = [round(x0 + margin * math.sqrt(k + 1), 4) for k in range(horizon)]
        return preds, uppers, 0.0, False

    clamp_nonneg = min(series) >= 0.0
    level = series[0]
    trend = series[1] - series[0]
    abs_res: list[float] = []

    for t in range(1, n):
        forecast_t = level + trend
        abs_res.append(abs(series[t] - forecast_t))
        prev_level = level
        level = alpha * series[t] + (1.0 - alpha) * (level + trend)
        trend = beta * (level - prev_level) + (1.0 - beta) * trend

    preds: list[float] = []
    for step in range(1, horizon + 1):
        val = level + step * trend
        if clamp_nonneg and val < 0.0:
            val = 0.0
        preds.append(val)

    sorted_res = sorted(abs_res)
    q95 = _quantile_sorted(sorted_res, 0.95)
    med_res = _quantile_sorted(sorted_res, 0.50)
    mad = _quantile([abs(r - med_res) for r in abs_res], 0.50) * 1.4826
    base_floor = 0.03 * max(abs(level), 1.0)
    spread = max(q95, 1.96 * mad, base_floor)

    uppers = [
        round(preds[k] + spread * math.sqrt(k + 1), 4)
        for k in range(horizon)
    ]
    preds_rounded = [round(p, 4) for p in preds]

    if n < 3:
        rel_jump = abs(series[-1] - series[0]) / max(abs(series[0]), 1.0)
        anomaly_score = min(1.0, max(0.0, math.tanh(max(0.0, rel_jump - 1.0) / 2.0)))
    else:
        prior_vals = series[:-1]
        base_med = _quantile(prior_vals, 0.50)
        base_scale = max(abs(base_med), 1.0)
        prior_diffs = [abs(prior_vals[i] - prior_vals[i - 1]) for i in range(1, len(prior_vals))]
        prior_errs = abs_res[:-1]
        prior_err_med = _quantile(prior_errs, 0.50)
        prior_err_q75 = _quantile(prior_errs, 0.75)
        diff_med = _quantile(prior_diffs, 0.50) if prior_diffs else 0.0
        scale = max(prior_err_q75, prior_err_med * 1.4826, diff_med * 1.5, 0.05 * base_scale)

        z_resid = abs_res[-1] / scale
        surge_ratio = (series[-1] - base_med) / base_scale
        prev_step = series[-2] - series[-3]
        last_step = series[-1] - series[-2]
        accel = (last_step - prev_step) / base_scale

        score = (
            0.50 * math.tanh(z_resid / 3.0)
            + 0.30 * math.tanh(max(0.0, surge_ratio - 0.5) / 1.5)
            + 0.20 * math.tanh(max(0.0, accel) / 0.8)
        )
        anomaly_score = max(0.0, min(1.0, score))

    anomaly_rounded = round(anomaly_score, 4)
    return preds_rounded, uppers, anomaly_rounded, anomaly_rounded >= breaker_threshold


class ForecasterEngine:
    """Probes local ML backends without network access and serves predictions."""

    def __init__(self, preferred: str | None = None, breaker_threshold: float | None = None) -> None:
        self.breaker_threshold = (
            breaker_threshold
            if breaker_threshold is not None
            else float(os.environ.get("NINECREW_ANOMALY_THRESHOLD", DEFAULT_BREAKER_THRESHOLD))
        )
        self._mx: Any = None
        self._timestral_model: Any = None
        self._timesfm_model: Any = None
        self.info: EngineInfo = self._probe(preferred)
        self._infer_fn: Callable[[list[float], int], tuple[list[float], list[float], float, bool]] = (
            self._select_infer_fn()
        )

    def _probe(self, preferred: str | None) -> EngineInfo:
        mode = (preferred or os.environ.get("NINECREW_FORECAST_ENGINE", "auto")).strip().lower()
        if mode in ("python-local-quantile", "stdlib", "local"):
            return EngineInfo(
                name="python-local-quantile",
                backend="stdlib",
                available=True,
                detail="pure-Python double-exponential Holt + quantile detector",
            )

        if mode in ("auto", "timestral", "timestral-209m"):
            ts_path = os.environ.get("TIMESTRAL_MODEL_PATH", "").strip()
            if importlib.util.find_spec("timestral") is not None and ts_path and Path(ts_path).exists():
                try:
                    timestral = importlib.import_module("timestral")
                    if hasattr(timestral, "load_local"):
                        self._timestral_model = timestral.load_local(ts_path)
                        return EngineInfo(
                            name="timestral-209m",
                            backend="timestral",
                            available=True,
                            detail=f"local weights at {ts_path}",
                        )
                except Exception:
                    pass
            if mode in ("timestral", "timestral-209m"):
                return EngineInfo(
                    name="python-local-quantile",
                    backend="stdlib",
                    available=True,
                    detail="timestral unavailable locally; fell back to stdlib quantile",
                )

        if mode in ("auto", "timesfm", "timesfm-3"):
            tf_path = os.environ.get("TIMESFM_MODEL_PATH", "").strip()
            if importlib.util.find_spec("timesfm") is not None and tf_path and Path(tf_path).exists():
                try:
                    timesfm = importlib.import_module("timesfm")
                    if hasattr(timesfm, "TimesFm"):
                        self._timesfm_model = timesfm.TimesFm(checkpoint_path=tf_path)
                        return EngineInfo(
                            name="timesfm-3",
                            backend="timesfm",
                            available=True,
                            detail=f"local checkpoint at {tf_path}",
                        )
                except Exception:
                    pass
            if mode in ("timesfm", "timesfm-3"):
                return EngineInfo(
                    name="python-local-quantile",
                    backend="stdlib",
                    available=True,
                    detail="timesfm unavailable locally; fell back to stdlib quantile",
                )

        if mode in ("auto", "mlx", "mlx-local"):
            if importlib.util.find_spec("mlx") is not None and importlib.util.find_spec("mlx.core") is not None:
                try:
                    import mlx.core as mx  # type: ignore[import-not-found]

                    # Warm up Metal shader compilation once at startup so inference stays sub-5ms.
                    warm = mx.array([1.0, 2.0, 3.0], dtype=mx.float32)
                    mx.eval(mx.mean(warm) + mx.tanh(warm))
                    self._mx = mx
                    return EngineInfo(
                        name="mlx-local",
                        backend="mlx",
                        available=True,
                        detail=f"Apple Silicon MLX ({mx.default_device()})",
                    )
                except Exception:
                    self._mx = None

        return EngineInfo(
            name="python-local-quantile",
            backend="stdlib",
            available=True,
            detail="pure-Python double-exponential Holt + quantile detector",
        )

    def _select_infer_fn(self) -> Callable[[list[float], int], tuple[list[float], list[float], float, bool]]:
        if self.info.name == "mlx-local" and self._mx is not None:
            return self._infer_mlx
        if self.info.name == "timestral-209m" and self._timestral_model is not None:
            return self._infer_timestral
        if self.info.name == "timesfm-3" and self._timesfm_model is not None:
            return self._infer_timesfm
        return self._infer_stdlib

    def _infer_stdlib(self, series: list[float], horizon: int) -> tuple[list[float], list[float], float, bool]:
        return _holt_stdlib_forecast(series, horizon, self.breaker_threshold)

    def _infer_timestral(self, series: list[float], horizon: int) -> tuple[list[float], list[float], float, bool]:
        out = self._timestral_model.forecast(series, horizon=horizon)
        preds = [round(float(v), 4) for v in out["median"][:horizon]]
        uppers = [round(float(v), 4) for v in out["q95"][:horizon]]
        _, _, score, trip = _holt_stdlib_forecast(series, horizon, self.breaker_threshold)
        return preds, uppers, score, trip

    def _infer_timesfm(self, series: list[float], horizon: int) -> tuple[list[float], list[float], float, bool]:
        point_forecast, quantile_forecast = self._timesfm_model.forecast([series], freq=[0])
        preds = [round(float(v), 4) for v in point_forecast[0][:horizon]]
        uppers = [round(float(v), 4) for v in quantile_forecast[0][:horizon, -1]]
        _, _, score, trip = _holt_stdlib_forecast(series, horizon, self.breaker_threshold)
        return preds, uppers, score, trip

    def _infer_mlx(self, series: list[float], horizon: int) -> tuple[list[float], list[float], float, bool]:
        """Run Holt trend projection & quantile uncertainty scoring on Apple Silicon MLX."""
        mx = self._mx
        n = len(series)
        if n < 2:
            return _holt_stdlib_forecast(series, horizon, self.breaker_threshold)

        alpha = 0.45
        beta = 0.25
        x_arr = mx.array(series, dtype=mx.float32)
        clamp_nonneg = float(mx.min(x_arr).item()) >= 0.0

        level = series[0]
        trend = series[1] - series[0]
        abs_res_list: list[float] = []
        for t in range(1, n):
            forecast_t = level + trend
            abs_res_list.append(abs(series[t] - forecast_t))
            prev_level = level
            level = alpha * series[t] + (1.0 - alpha) * (level + trend)
            trend = beta * (level - prev_level) + (1.0 - beta) * trend

        steps = mx.arange(1, horizon + 1, dtype=mx.float32)
        pred_t = mx.array(level, dtype=mx.float32) + steps * mx.array(trend, dtype=mx.float32)
        if clamp_nonneg:
            pred_t = mx.maximum(pred_t, mx.array(0.0, dtype=mx.float32))

        res_t = mx.sort(mx.array(abs_res_list, dtype=mx.float32))
        m = len(abs_res_list)
        q95_idx = min(m - 1, max(0, int(math.floor(0.95 * (m - 1)))))
        med_idx = (m - 1) // 2
        q95_val = res_t[q95_idx]
        med_val = res_t[med_idx]
        mad_diffs = mx.sort(mx.abs(res_t - med_val))
        mad_val = mad_diffs[med_idx] * mx.array(1.4826, dtype=mx.float32)
        base_floor = mx.array(0.03 * max(abs(level), 1.0), dtype=mx.float32)
        spread = mx.maximum(q95_val, mx.maximum(mad_val * mx.array(1.96, dtype=mx.float32), base_floor))
        upper_t = pred_t + spread * mx.sqrt(steps)

        if n < 3:
            rel_jump = abs(series[-1] - series[0]) / max(abs(series[0]), 1.0)
            score_t = mx.tanh(mx.array(max(0.0, rel_jump - 1.0) / 2.0, dtype=mx.float32))
        else:
            prior_t = mx.sort(x_arr[:-1])
            p_len = n - 1
            base_med = float(prior_t[(p_len - 1) // 2].item())
            base_scale = max(abs(base_med), 1.0)
            prior_diffs_t = mx.sort(mx.abs(x_arr[1:-1] - x_arr[:-2])) if p_len >= 2 else mx.array([0.0], dtype=mx.float32)
            diff_med = float(prior_diffs_t[(max(1, p_len - 1) - 1) // 2].item()) if p_len >= 2 else 0.0

            prior_errs = sorted(abs_res_list[:-1])
            prior_err_med = _quantile_sorted(prior_errs, 0.50)
            prior_err_q75 = _quantile_sorted(prior_errs, 0.75)
            scale = max(prior_err_q75, prior_err_med * 1.4826, diff_med * 1.5, 0.05 * base_scale)

            z_resid = abs_res_list[-1] / scale
            surge_ratio = (series[-1] - base_med) / base_scale
            prev_step = series[-2] - series[-3]
            last_step = series[-1] - series[-2]
            accel = (last_step - prev_step) / base_scale

            score_t = (
                mx.array(0.50, dtype=mx.float32) * mx.tanh(mx.array(z_resid / 3.0, dtype=mx.float32))
                + mx.array(0.30, dtype=mx.float32) * mx.tanh(mx.array(max(0.0, surge_ratio - 0.5) / 1.5, dtype=mx.float32))
                + mx.array(0.20, dtype=mx.float32) * mx.tanh(mx.array(max(0.0, accel) / 0.8, dtype=mx.float32))
            )

        mx.eval(pred_t, upper_t, score_t)
        preds = [round(float(v), 4) for v in pred_t.tolist()]
        uppers = [round(float(v), 4) for v in upper_t.tolist()]
        anomaly_score = round(max(0.0, min(1.0, float(score_t.item()))), 4)
        return preds, uppers, anomaly_score, anomaly_score >= self.breaker_threshold

    def predict(self, payload: dict[str, Any]) -> dict[str, Any]:
        """Validate request payload and return deterministic forecast dictionary."""
        t0 = time.perf_counter()
        raw_series = payload.get("series", [])
        if not isinstance(raw_series, list):
            raise ValueError("series must be a list of finite numbers")

        series: list[float] = []
        for idx, item in enumerate(raw_series):
            if isinstance(item, bool) or not isinstance(item, (int, float)):
                raise ValueError(f"series[{idx}] must be numeric")
            val = float(item)
            if not math.isfinite(val):
                raise ValueError(f"series[{idx}] must be finite")
            series.append(val)

        raw_horizon = payload.get("horizon", DEFAULT_HORIZON)
        if isinstance(raw_horizon, bool) or not isinstance(raw_horizon, int):
            raise ValueError("horizon must be an integer")
        horizon = max(1, min(MAX_HORIZON, raw_horizon))

        predicted, upper_95, anomaly_score, breaker_trip = self._infer_fn(series, horizon)
        latency_ms = round((time.perf_counter() - t0) * 1000.0, 3)

        return {
            "engine": self.info.name,
            "predicted": predicted,
            "upper_95": upper_95,
            "anomaly_score": anomaly_score,
            "breaker_trip": breaker_trip,
            "latency_ms": latency_ms,
        }


def probe_engine(preferred: str | None = None) -> EngineInfo:
    """Convenience probe helper returning discovered engine metadata."""
    return ForecasterEngine(preferred=preferred).info


class _UDSRequestHandler(socketserver.StreamRequestHandler):
    """Handles newline-delimited JSON forecast requests on AF_UNIX connections."""

    server: "ForecastUDSServer"

    def handle(self) -> None:
        while True:
            raw_line = self.rfile.readline(1024 * 1024)
            if not raw_line:
                break
            line = raw_line.decode("utf-8", errors="replace").strip()
            if not line:
                continue

            t0 = time.perf_counter()
            try:
                req = json.loads(line)
                if not isinstance(req, dict):
                    raise ValueError("request must be a JSON object")
                resp = self.server.engine.predict(req)
            except Exception as exc:
                resp = {
                    "engine": self.server.engine.info.name,
                    "predicted": [],
                    "upper_95": [],
                    "anomaly_score": 0.0,
                    "breaker_trip": False,
                    "latency_ms": round((time.perf_counter() - t0) * 1000.0, 3),
                    "error": str(exc),
                }

            encoded = (json.dumps(resp, separators=(",", ":")) + "\n").encode("utf-8")
            self.wfile.write(encoded)
            self.wfile.flush()


class ForecastUDSServer(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True

    def __init__(self, sock_path: str, engine: ForecasterEngine) -> None:
        self.sock_path = sock_path
        self.engine = engine
        path = Path(sock_path)
        path.parent.mkdir(parents=True, exist_ok=True)
        if path.exists():
            path.unlink()
        super().__init__(sock_path, _UDSRequestHandler)
        os.chmod(sock_path, 0o600)

    def server_close(self) -> None:
        super().server_close()
        try:
            if os.path.exists(self.sock_path):
                os.unlink(self.sock_path)
        except OSError:
            pass


def serve_uds(
    sock_path: str | None = None,
    preferred_engine: str | None = None,
    ready_event: threading.Event | None = None,
) -> None:
    """Start blocking AF_UNIX NDJSON server until interrupted."""
    target_sock = sock_path or os.environ.get("NINECREW_FORECAST_SOCK", DEFAULT_SOCK_PATH)
    engine = ForecasterEngine(preferred=preferred_engine)
    server = ForecastUDSServer(target_sock, engine)

    def _shutdown_handler(_signum: int, _frame: Any) -> None:
        threading.Thread(target=server.shutdown, daemon=True).start()

    if threading.current_thread() is threading.main_thread():
        signal.signal(signal.SIGINT, _shutdown_handler)
        signal.signal(signal.SIGTERM, _shutdown_handler)

    sys.stderr.write(
        f"[9crew-sidecar] listening={target_sock} engine={engine.info.name} ({engine.info.detail})\n"
    )
    sys.stderr.flush()
    if ready_event is not None:
        ready_event.set()
    try:
        server.serve_forever(poll_interval=0.1)
    finally:
        server.server_close()


def main(argv: list[str] | None = None) -> int:
    args = argv if argv is not None else sys.argv[1:]
    if args and args[0] == "--probe":
        info = probe_engine()
        print(json.dumps(info.__dict__))
        return 0
    serve_uds()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
