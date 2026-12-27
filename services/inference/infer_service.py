#!/usr/bin/env python3
"""Local CPU inference service for the digital twin platform (P57.0).

It closes the loop "video frame -> detection -> /api/ingest/detections -> rule
engine -> event -> WebSocket -> 3D" WITHOUT the Python simulator:

* discovers cameras from the platform API (GET /api/cameras),
* grabs one JPEG frame per camera via ffmpeg (gateway HLS or the camera source),
* runs a pluggable detector (default: motion/foreground heuristic; optional yolo),
* pushes detections to /api/ingest/detections (the existing contract),
* reports a heartbeat to /api/inference/heartbeat and exposes /health, /stats
  and POST /detect for external callers.

CLI example:
    python3 services/inference/infer_service.py --api http://127.0.0.1:8080 \
        --username admin --password Admin@123456 --interval 2 \
        --backend motion --port 18090 --cameras cam_001
"""
from __future__ import annotations

import argparse
import base64
import io
import json
import os
import signal
import statistics
import sys
import threading
import time
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any
from urllib import error as urlerror
from urllib import request as urlrequest

from attributes import annotate_color_attributes
from detector import MotionDetector, YoloDetector, build_detector
from frames import FrameGrabError, grab_frame

SERVICE_NAME = "dtp-inference"
VERSION = "0.1.0"
MAX_LATENCY_SAMPLES = 500


def iso_now() -> str:
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")


def _mean(values: list[float]) -> float:
    return round(statistics.fmean(values), 2) if values else 0.0


def _p95(values: list[float]) -> float:
    if not values:
        return 0.0
    ordered = sorted(values)
    index = min(len(ordered) - 1, int(round(0.95 * (len(ordered) - 1))))
    return round(ordered[index], 2)


def _trim(samples: list[float]) -> None:
    if len(samples) > MAX_LATENCY_SAMPLES:
        del samples[: len(samples) - MAX_LATENCY_SAMPLES]


class InferenceService:
    """Owns configuration, detectors, statistics and the frame-push loop."""

    def __init__(self, args: argparse.Namespace) -> None:
        self.args = args
        self.api_base = str(args.api).rstrip("/")
        self.token = str(args.token or "")
        self.interval = max(0.2, float(args.interval))
        self.backend = str(args.backend or "motion")
        self.max_detections = max(1, int(args.max_detections))
        self.camera_filter = str(args.cameras or "all")
        self.lock = threading.Lock()
        self.stop_event = threading.Event()
        self.started_at = time.time()
        self.cameras: list[dict[str, Any]] = []
        self.detectors: dict[str, Any] = {}
        self.api_detector = self._new_detector()
        self.stats: dict[str, Any] = {
            "frames_total": 0,
            "detections_total": 0,
            "ingested_total": 0,
            "accepted_total": 0,
            "dropped_total": 0,
            "errors_total": 0,
            "cycles": 0,
            "last_frame_at": None,
            "last_detection_at": None,
            "last_error": "",
        }
        self.detect_latencies: list[float] = []
        self.cycle_latencies: list[float] = []
        self.camera_stats: dict[str, dict[str, Any]] = {}

    # ---- detectors -------------------------------------------------------
    def _new_detector(self) -> MotionDetector | YoloDetector:
        return build_detector(
            self.backend,
            weights=self.args.yolo_weights or None,
            max_detections=self.max_detections,
        )

    def model_name(self) -> str:
        if self.backend == "yolo":
            return getattr(self.api_detector, "model", "yolo")
        return MotionDetector.model

    # ---- platform HTTP helpers ------------------------------------------
    def _request(self, method: str, path: str, payload: dict[str, Any] | None = None, auth: bool = True) -> tuple[int, Any]:
        url = self.api_base + path
        data = None
        headers = {"Accept": "application/json"}
        if payload is not None:
            data = json.dumps(payload).encode("utf-8")
            headers["Content-Type"] = "application/json"
        if auth and self.token:
            headers["Authorization"] = "Bearer " + self.token
        if path == "/api/ingest/detections" or path == "/api/inference/heartbeat":
            token = str(self.args.ingest_token or "")
            if token:
                headers["X-Ingest-Token"] = token
        req = urlrequest.Request(url, data=data, headers=headers, method=method)
        try:
            with urlrequest.urlopen(req, timeout=max(4.0, float(self.args.grab_timeout))) as resp:
                raw = resp.read().decode("utf-8", "replace")
                body: Any
                try:
                    body = json.loads(raw) if raw else {}
                except json.JSONDecodeError:
                    body = raw
                return resp.status, body
        except urlerror.HTTPError as exc:
            raw = exc.read().decode("utf-8", "replace")
            try:
                body = json.loads(raw) if raw else {}
            except json.JSONDecodeError:
                body = raw
            return exc.code, body
        except urlerror.URLError as exc:
            return 0, {"error": str(exc.reason)}

    def login(self) -> None:
        if self.token:
            return
        if not self.args.username:
            raise RuntimeError("no --token and no --username configured")
        status, body = self._request(
            "POST",
            "/api/auth/login",
            {"username": self.args.username, "password": self.args.password, "tenant_id": self.args.tenant or "default"},
            auth=False,
        )
        if status != 200 or not isinstance(body, dict) or not body.get("token"):
            raise RuntimeError(f"login failed: HTTP {status} {body}")
        self.token = str(body["token"])

    def fetch_cameras(self) -> list[dict[str, Any]]:
        status, body = self._request("GET", "/api/cameras")
        if status != 200 or not isinstance(body, dict):
            raise RuntimeError(f"cannot list cameras: HTTP {status} {body}")
        cameras = body.get("items") or []
        wanted: set[str] = set()
        if self.camera_filter.strip() and self.camera_filter.lower() != "all":
            wanted = {item.strip() for item in self.camera_filter.split(",") if item.strip()}
        selected: list[dict[str, Any]] = []
        for camera in cameras:
            if not isinstance(camera, dict):
                continue
            camera_id = str(camera.get("id") or "")
            code = str(camera.get("code") or "")
            if wanted and camera_id not in wanted and code not in wanted:
                continue
            if not camera.get("stream_url") and not camera.get("source_url"):
                continue
            selected.append(camera)

        # For YOLO the model is stateless and expensive to load: share one
        # instance. Motion detectors are stateful (previous frame per camera).
        shared: Any = None
        if self.backend == "yolo":
            shared = self.api_detector
        self.detectors = {}
        self.camera_stats = {}
        for camera in selected:
            camera_id = str(camera["id"])
            self.detectors[camera_id] = shared if shared is not None else self._new_detector()
            self.camera_stats[camera_id] = {
                "frames": 0, "detections": 0, "errors": 0,
                "last_error": "", "last_frame_at": None, "last_detection_at": None,
            }
        self.cameras = selected
        return selected

    # ---- one cycle -------------------------------------------------------
    def tick(self) -> dict[str, Any]:
        cycle_start = time.perf_counter()
        cycle_errors = 0
        cycle_had_error = False
        for camera in list(self.cameras):
            camera_id = str(camera["id"])
            code = str(camera.get("code") or camera_id)
            detector = self.detectors.get(camera_id)
            if detector is None:
                continue
            offset = None
            if not camera.get("stream_url") and str(camera.get("source_protocol") or "") == "test":
                offset = 0.3 + (time.time() % 2.7)
            grab_start = time.perf_counter()
            try:
                jpeg = grab_frame(
                    camera, self.api_base, width=int(self.args.frame_width),
                    timeout_seconds=float(self.args.grab_timeout), random_offset=offset,
                )
            except FrameGrabError as exc:
                with self.lock:
                    self._record_error(camera_id, str(exc))
                cycle_errors += 1
                cycle_had_error = True
                continue
            grab_ms = (time.perf_counter() - grab_start) * 1000.0

            detect_start = time.perf_counter()
            try:
                detections = detector.detect(jpeg)
            except Exception as exc:  # noqa: BLE001 - keep the loop alive on any detector error
                with self.lock:
                    self._record_error(camera_id, f"detect: {exc}")
                cycle_errors += 1
                cycle_had_error = True
                continue
            detect_ms = (time.perf_counter() - detect_start) * 1000.0
            if detections:
                # P60: attach a coarse colour attribute (mean RGB inside the bbox).
                detections = annotate_color_attributes(jpeg, detections)

            now = iso_now()
            with self.lock:
                self.stats["frames_total"] += 1
                self.stats["last_frame_at"] = now
                stats = self.camera_stats.setdefault(camera_id, {"frames": 0, "detections": 0, "errors": 0, "last_error": "", "last_frame_at": None, "last_detection_at": None})
                stats["frames"] += 1
                stats["last_frame_at"] = now
                self.detect_latencies.append(detect_ms)
                _trim(self.detect_latencies)

            if detections:
                ingest_start = time.perf_counter()
                status, body = self._request(
                    "POST", "/api/ingest/detections",
                    {"camera_code": code, "ts": iso_now(), "detections": detections},
                )
                ingest_ms = (time.perf_counter() - ingest_start) * 1000.0
                accepted = 0
                dropped = 0
                if status == 202 and isinstance(body, dict):
                    accepted = int(body.get("accepted") or 0)
                    dropped = int(body.get("dropped") or 0)
                with self.lock:
                    if status != 202:
                        cycle_had_error = True
                    self.stats["detections_total"] += len(detections)
                    self.stats["last_detection_at"] = iso_now()
                    if status == 202:
                        self.stats["ingested_total"] += 1
                    else:
                        self.stats["errors_total"] += 1
                        self.stats["last_error"] = f"ingest HTTP {status}: {str(body)[:160]}"
                    self.stats["accepted_total"] += accepted
                    self.stats["dropped_total"] += dropped
                    stats["detections"] += len(detections)
                    stats["last_detection_at"] = iso_now()
                if self.args.verbose:
                    print(
                        f"[infer] {code}: {len(detections)} det -> ingest {status} accepted={accepted} dropped={dropped}"
                        f" (grab={grab_ms:.0f}ms detect={detect_ms:.0f}ms ingest={ingest_ms:.0f}ms)",
                        file=sys.stderr,
                    )

        elapsed_ms = (time.perf_counter() - cycle_start) * 1000.0
        with self.lock:
            self.stats["cycles"] += 1
            self.cycle_latencies.append(elapsed_ms)
            _trim(self.cycle_latencies)
        try:
            self.send_heartbeat()
        except Exception as exc:  # noqa: BLE001 - heartbeat best effort
            cycle_had_error = True
            with self.lock:
                self.stats["last_error"] = f"heartbeat: {exc}"
        # A clean cycle clears a stale transient error (e.g. an API restart seen
        # by the heartbeat) so the UI does not keep showing an old warning.
        if cycle_errors == 0 and not cycle_had_error:
            with self.lock:
                self.stats["last_error"] = ""
        summary = self.snapshot()
        summary["cycle_ms"] = round(elapsed_ms, 1)
        summary["cycle_errors"] = cycle_errors
        return summary

    def _record_error(self, camera_id: str, message: str) -> None:
        self.stats["errors_total"] += 1
        self.stats["last_error"] = message[:300]
        stats = self.camera_stats.setdefault(camera_id, {"frames": 0, "detections": 0, "errors": 0, "last_error": "", "last_frame_at": None, "last_detection_at": None})
        stats["errors"] += 1
        stats["last_error"] = message[:300]

    # ---- snapshots / heartbeat ------------------------------------------
    def snapshot(self) -> dict[str, Any]:
        with self.lock:
            detect = list(self.detect_latencies)
            cycle = list(self.cycle_latencies)
            payload = {
                "status": "ok",
                "service": SERVICE_NAME,
                "version": VERSION,
                "backend": self.backend,
                "model": self.model_name(),
                "cameras": [str(camera.get("id")) for camera in self.cameras],
                "camera_codes": [str(camera.get("code")) for camera in self.cameras],
                "interval_seconds": self.interval,
                "frames_total": self.stats["frames_total"],
                "detections_total": self.stats["detections_total"],
                "ingested_total": self.stats["ingested_total"],
                "accepted_total": self.stats["accepted_total"],
                "dropped_total": self.stats["dropped_total"],
                "errors_total": self.stats["errors_total"],
                "cycles": self.stats["cycles"],
                "last_frame_at": self.stats["last_frame_at"],
                "last_detection_at": self.stats["last_detection_at"],
                "last_error": self.stats["last_error"],
                "avg_detect_ms": _mean(detect),
                "p95_detect_ms": _p95(detect),
                "avg_cycle_ms": _mean(cycle),
                "p95_cycle_ms": _p95(cycle),
                "uptime_seconds": round(time.time() - self.started_at, 1),
                "camera_stats": self.camera_stats,
            }
        return payload

    def send_heartbeat(self) -> None:
        snap = self.snapshot()
        heartbeat = {
            "service": snap["service"],
            "version": snap["version"],
            "backend": snap["backend"],
            "model": snap["model"],
            "cameras": snap["cameras"],
            "interval_seconds": snap["interval_seconds"],
            "frames_total": snap["frames_total"],
            "detections_total": snap["detections_total"],
            "ingested_total": snap["ingested_total"],
            "last_frame_at": snap["last_frame_at"],
            "last_detection_at": snap["last_detection_at"],
            "avg_detect_ms": snap["avg_detect_ms"],
            "avg_cycle_ms": snap["avg_cycle_ms"],
            "last_error": snap["last_error"],
        }
        status, body = self._request("POST", "/api/inference/heartbeat", heartbeat, auth=False)
        if status != 200:
            raise RuntimeError(f"HTTP {status}: {str(body)[:160]}")

    def run_once(self) -> dict[str, Any]:
        """Run two cycles (needed for a motion baseline) and return the summary."""
        self.login()
        self.fetch_cameras()
        if not self.cameras:
            raise RuntimeError("no cameras selected (check --cameras and camera sources)")
        self.tick()
        time.sleep(min(1.0, self.interval))
        return self.tick()

    def run_forever(self) -> None:
        self.login()
        self.fetch_cameras()
        print(
            f"[infer] {SERVICE_NAME} {VERSION} backend={self.backend} model={self.model_name()} "
            f"cameras={[c.get('code') for c in self.cameras]} interval={self.interval}s api={self.api_base}",
            flush=True,
        )
        while not self.stop_event.is_set():
            started = time.perf_counter()
            try:
                summary = self.tick()
                if self.args.verbose:
                    print(f"[infer] cycle {summary['cycles']} in {summary['cycle_ms']}ms", file=sys.stderr)
            except Exception as exc:  # noqa: BLE001 - never let one bad cycle kill the loop
                with self.lock:
                    self.stats["errors_total"] += 1
                    self.stats["last_error"] = f"cycle: {exc}"[:300]
                if self.args.verbose:
                    print(f"[infer] cycle error: {exc}", file=sys.stderr)
            elapsed = time.perf_counter() - started
            self.stop_event.wait(max(0.05, self.interval - elapsed))


# ---- HTTP API: /health, /stats, /detect ------------------------------------

class InferenceHandler(BaseHTTPRequestHandler):
    service: InferenceService

    def log_message(self, format: str, *args: Any) -> None:  # noqa: A002 - stdlib signature
        return

    def _send_json(self, code: int, payload: dict[str, Any]) -> None:
        data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self) -> None:  # noqa: N802 - stdlib naming
        path = self.path.split("?", 1)[0]
        if path in ("/health", "/"):
            self._send_json(200, self.service.snapshot())
        elif path == "/stats":
            self._send_json(200, self.service.snapshot())
        else:
            self._send_json(404, {"error": "not_found"})

    def do_POST(self) -> None:  # noqa: N802 - stdlib naming
        path = self.path.split("?", 1)[0]
        if path != "/detect":
            self._send_json(404, {"error": "not_found"})
            return
        length = int(self.headers.get("Content-Length") or "0")
        if length <= 0 or length > 12 * 1024 * 1024:
            self._send_json(400, {"error": "image body is required (max 12MB)"})
            return
        raw = self.rfile.read(length)
        content_type = (self.headers.get("Content-Type") or "").lower()
        image_bytes = raw
        if "application/json" in content_type:
            try:
                parsed = json.loads(raw.decode("utf-8"))
                image_bytes = base64.b64decode(str(parsed.get("image_base64") or ""), validate=False)
            except Exception:  # noqa: BLE001
                self._send_json(400, {"error": "invalid JSON or base64 image"})
                return
        elif not content_type.startswith("image/"):
            self._send_json(400, {"error": "send image/* bytes or JSON {image_base64}"})
            return
        if not image_bytes:
            self._send_json(400, {"error": "empty image"})
            return
        started = time.perf_counter()
        try:
            detections = self.service.api_detector.detect(image_bytes)
        except ValueError as exc:
            self._send_json(400, {"error": str(exc)})
            return
        except Exception as exc:  # noqa: BLE001
            self._send_json(500, {"error": f"detector error: {exc}"})
            return
        latency_ms = (time.perf_counter() - started) * 1000.0
        self._send_json(
            200,
            {
                "detections": detections,
                "backend": self.service.backend,
                "model": self.service.model_name(),
                "latency_ms": round(latency_ms, 2),
                "note": "motion backend is stateful: the first frame is a baseline and returns no detections",
            },
        )


def start_http_server(service: InferenceService, port: int, host: str = "127.0.0.1") -> ThreadingHTTPServer:
    handler = type("BoundInferenceHandler", (InferenceHandler,), {"service": service})
    server = ThreadingHTTPServer((host, port), handler)
    thread = threading.Thread(target=server.serve_forever, name="inference-http", daemon=True)
    thread.start()
    return server


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="Local CPU inference service for the digital twin platform (P57)")
    parser.add_argument("--api", default=os.environ.get("INFERENCE_API", "http://127.0.0.1:8080"))
    parser.add_argument("--username", default=os.environ.get("INFERENCE_USERNAME", "admin"))
    parser.add_argument("--password", default=os.environ.get("INFERENCE_PASSWORD", "Admin@123456"))
    parser.add_argument("--tenant", default=os.environ.get("INFERENCE_TENANT", "default"))
    parser.add_argument("--token", default=os.environ.get("INFERENCE_TOKEN", ""), help="JWT (skips login)")
    parser.add_argument("--ingest-token", default=os.environ.get("INFERENCE_INGEST_TOKEN", ""))
    parser.add_argument("--interval", type=float, default=float(os.environ.get("INFERENCE_INTERVAL", "2.0")))
    parser.add_argument("--backend", choices=["motion", "yolo"], default=os.environ.get("INFERENCE_BACKEND", "motion"))
    parser.add_argument("--yolo-weights", default=os.environ.get("INFERENCE_YOLO_WEIGHTS", ""))
    parser.add_argument("--port", type=int, default=int(os.environ.get("INFERENCE_HTTP_PORT", "18090")))
    parser.add_argument("--cameras", default=os.environ.get("INFERENCE_CAMERAS", "all"), help="all or comma list of ids/codes")
    parser.add_argument("--frame-width", type=int, default=int(os.environ.get("INFERENCE_FRAME_WIDTH", "640")))
    parser.add_argument("--grab-timeout", type=float, default=float(os.environ.get("INFERENCE_GRAB_TIMEOUT", "12")))
    parser.add_argument("--max-detections", type=int, default=int(os.environ.get("INFERENCE_MAX_DETECTIONS", "3")))
    parser.add_argument("--once", action="store_true", help="run two cycles, print the summary and exit")
    parser.add_argument("--no-http", action="store_true", help="do not start the /health,/detect HTTP server")
    parser.add_argument("--verbose", action="store_true")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        service = InferenceService(args)
    except Exception as exc:  # noqa: BLE001
        print(f"[infer] cannot initialise service: {exc}", file=sys.stderr)
        return 2
    server: ThreadingHTTPServer | None = None
    if not args.no_http:
        try:
            server = start_http_server(service, args.port)
        except OSError as exc:
            print(f"[infer] cannot listen on 127.0.0.1:{args.port}: {exc}", file=sys.stderr)
            return 2
        print(f"[infer] http api on http://127.0.0.1:{args.port} (GET /health, /stats, POST /detect)", flush=True)

    def handle_signal(signum: int, _frame: Any) -> None:  # noqa: ARG001
        service.stop_event.set()

    signal.signal(signal.SIGINT, handle_signal)
    signal.signal(signal.SIGTERM, handle_signal)

    try:
        if args.once:
            summary = service.run_once()
            print(json.dumps(summary, ensure_ascii=False))
            return 0
        service.run_forever()
    except KeyboardInterrupt:
        pass
    except Exception as exc:  # noqa: BLE001
        print(f"[infer] fatal: {exc}", file=sys.stderr)
        return 1
    finally:
        service.stop_event.set()
        if server is not None:
            server.shutdown()
            server.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
