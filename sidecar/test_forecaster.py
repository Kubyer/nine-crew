#!/usr/bin/env python3
"""Unit and UDS integration tests for 9Crew local forecaster sidecar."""

from __future__ import annotations

import importlib.util
import json
import os
import socket
import sys
import tempfile
import threading
import unittest
from pathlib import Path

SIDECAR_DIR = Path(__file__).resolve().parent
if str(SIDECAR_DIR) not in sys.path:
    sys.path.insert(0, str(SIDECAR_DIR))

import forecaster  # noqa: E402


class TestForecasterEngines(unittest.TestCase):
    def test_stdlib_steady_series_does_not_trip(self) -> None:
        engine = forecaster.ForecasterEngine(preferred="python-local-quantile")
        self.assertEqual(engine.info.name, "python-local-quantile")

        resp = engine.predict({
            "agent_id": "kiro-worker-1",
            "series": [100, 102, 98, 101, 100, 103, 99, 101],
            "horizon": 5,
            "timestamp": "2026-11-25T01:00:00Z",
        })
        self.assertEqual(resp["engine"], "python-local-quantile")
        self.assertEqual(len(resp["predicted"]), 5)
        self.assertEqual(len(resp["upper_95"]), 5)
        self.assertFalse(resp["breaker_trip"])
        self.assertGreaterEqual(resp["anomaly_score"], 0.0)
        self.assertLess(resp["anomaly_score"], 0.4)
        self.assertGreaterEqual(resp["latency_ms"], 0.0)
        for p, u in zip(resp["predicted"], resp["upper_95"]):
            self.assertGreaterEqual(u, p)

    def test_stdlib_gentle_linear_growth_does_not_trip(self) -> None:
        engine = forecaster.ForecasterEngine(preferred="python-local-quantile")
        resp = engine.predict({
            "agent_id": "kiro-worker-2",
            "series": [100, 105, 110, 115, 120],
            "horizon": 4,
        })
        self.assertEqual(len(resp["predicted"]), 4)
        self.assertFalse(resp["breaker_trip"])
        self.assertLess(resp["anomaly_score"], 0.35)

    def test_stdlib_runaway_burn_trips_circuit_breaker(self) -> None:
        engine = forecaster.ForecasterEngine(preferred="python-local-quantile")
        resp = engine.predict({
            "agent_id": "kiro-worker-1",
            "series": [120, 145, 190, 410, 890],
            "horizon": 5,
            "timestamp": "2026-11-25T01:00:00Z",
        })
        self.assertTrue(resp["breaker_trip"])
        self.assertGreaterEqual(resp["anomaly_score"], 0.72)
        self.assertLessEqual(resp["anomaly_score"], 1.0)
        self.assertEqual(len(resp["predicted"]), 5)
        self.assertGreater(resp["predicted"][-1], resp["predicted"][0])
        for p, u in zip(resp["predicted"], resp["upper_95"]):
            self.assertGreaterEqual(u, p)

    def test_edge_cases_empty_single_constant_and_spike(self) -> None:
        engine = forecaster.ForecasterEngine(preferred="python-local-quantile")

        empty = engine.predict({"agent_id": "a", "series": [], "horizon": 3})
        self.assertEqual(empty["predicted"], [0.0, 0.0, 0.0])
        self.assertFalse(empty["breaker_trip"])

        single = engine.predict({"agent_id": "a", "series": [42], "horizon": 3})
        self.assertEqual(single["predicted"], [42.0, 42.0, 42.0])
        self.assertFalse(single["breaker_trip"])

        flat = engine.predict({"agent_id": "a", "series": [50, 50, 50, 50, 50], "horizon": 3})
        self.assertEqual(flat["anomaly_score"], 0.0)
        self.assertFalse(flat["breaker_trip"])

        spike = engine.predict({"agent_id": "a", "series": [50, 50, 50, 50, 400], "horizon": 3})
        self.assertTrue(spike["breaker_trip"])
        self.assertGreaterEqual(spike["anomaly_score"], 0.85)

    def test_probe_fallback_when_optional_models_absent(self) -> None:
        info = forecaster.probe_engine(preferred="timesfm-3")
        self.assertEqual(info.name, "python-local-quantile")
        info2 = forecaster.probe_engine(preferred="timestral-209m")
        self.assertEqual(info2.name, "python-local-quantile")

    @unittest.skipUnless(
        importlib.util.find_spec("mlx") is not None and importlib.util.find_spec("mlx.core") is not None,
        "mlx not installed",
    )
    def test_mlx_local_matches_stdlib_contract(self) -> None:
        mlx_engine = forecaster.ForecasterEngine(preferred="mlx-local")
        stdlib_engine = forecaster.ForecasterEngine(preferred="python-local-quantile")
        self.assertEqual(mlx_engine.info.name, "mlx-local")

        req = {
            "agent_id": "kiro-worker-mlx",
            "series": [120, 145, 190, 410, 890],
            "horizon": 5,
            "timestamp": "2026-11-25T01:00:00Z",
        }
        r_mlx = mlx_engine.predict(req)
        r_std = stdlib_engine.predict(req)
        self.assertEqual(r_mlx["engine"], "mlx-local")
        self.assertTrue(r_mlx["breaker_trip"])
        self.assertAlmostEqual(r_mlx["anomaly_score"], r_std["anomaly_score"], delta=0.02)
        self.assertEqual(len(r_mlx["predicted"]), 5)
        for p_m, p_s in zip(r_mlx["predicted"], r_std["predicted"]):
            self.assertAlmostEqual(p_m, p_s, delta=0.25)


class TestForecastUDSServer(unittest.TestCase):
    def test_unix_domain_socket_ndjson_roundtrip(self) -> None:
        with tempfile.TemporaryDirectory() as tmpdir:
            sock_path = os.path.join(tmpdir, "9crew-forecast-test.sock")
            engine = forecaster.ForecasterEngine(preferred="python-local-quantile")
            server = forecaster.ForecastUDSServer(sock_path, engine)
            thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
            thread.start()
            try:
                with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as sock:
                    sock.settimeout(2.0)
                    sock.connect(sock_path)
                    req_lines = [
                        json.dumps({"agent_id": "w1", "series": [100, 102, 99, 101, 100], "horizon": 5}),
                        json.dumps({"agent_id": "w1", "series": [120, 145, 190, 410, 890], "horizon": 5}),
                        "{invalid-json",
                    ]
                    sock.sendall(("\n".join(req_lines) + "\n").encode("utf-8"))

                    reader = sock.makefile("r", encoding="utf-8")
                    r1 = json.loads(reader.readline())
                    r2 = json.loads(reader.readline())
                    r3 = json.loads(reader.readline())

                self.assertEqual(r1["engine"], "python-local-quantile")
                self.assertFalse(r1["breaker_trip"])
                self.assertEqual(len(r1["predicted"]), 5)

                self.assertTrue(r2["breaker_trip"])
                self.assertGreaterEqual(r2["anomaly_score"], 0.72)
                self.assertLess(r2["latency_ms"], 50.0)

                self.assertIn("error", r3)
                self.assertFalse(r3["breaker_trip"])
            finally:
                server.shutdown()
                server.server_close()
                thread.join(timeout=2.0)


if __name__ == "__main__":
    unittest.main()
