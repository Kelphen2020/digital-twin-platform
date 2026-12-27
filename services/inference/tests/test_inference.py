"""Tests for the local CPU inference service (P57.0).

Run: python3 -m unittest discover -s services/inference/tests -v
Uses Pillow + numpy (already required by the service); ffmpeg-dependent tests
skip when ffmpeg is unavailable (CI runs them only where installed).
"""
from __future__ import annotations

import base64
import io
import json
import os
import sys
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer, ThreadingHTTPServer
from urllib import request as urlrequest

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, ROOT)

from PIL import Image, ImageDraw  # noqa: E402

from detector import COCO_TO_PLATFORM, MotionDetector, YoloDetector, build_detector  # noqa: E402
from frames import build_frame_command, ffmpeg_path, grab_frame  # noqa: E402
import infer_service  # noqa: E402
from infer_service import InferenceService, build_parser, start_http_server  # noqa: E402


def make_jpeg(rects: list[tuple[int, int, int, int]], size: tuple[int, int] = (320, 180)) -> bytes:
    """White canvas with black rectangles (x, y, w, h)."""
    image = Image.new("RGB", size, "white")
    draw = ImageDraw.Draw(image)
    for x, y, w, h in rects:
        draw.rectangle([x, y, x + w, y + h], fill="black")
    buffer = io.BytesIO()
    image.save(buffer, format="JPEG", quality=90)
    return buffer.getvalue()


def blank() -> bytes:
    return make_jpeg([])


class MotionDetectorTest(unittest.TestCase):
    def test_first_frame_is_baseline(self):
        detector = MotionDetector()
        self.assertEqual(detector.detect(blank()), [])

    def test_identical_frames_are_quiet(self):
        detector = MotionDetector()
        frame = make_jpeg([(40, 60, 40, 90)])  # tall rectangle -> person
        detector.detect(frame)
        self.assertEqual(detector.detect(frame), [])

    def test_tall_blob_is_person(self):
        detector = MotionDetector()
        detector.detect(blank())
        detections = detector.detect(make_jpeg([(60, 30, 40, 110)]))  # 40x110 tall
        self.assertGreaterEqual(len(detections), 1)
        first = detections[0]
        self.assertEqual(first["class"], "person")
        self.assertGreaterEqual(first["confidence"], 0.6)
        self.assertLessEqual(first["confidence"], 0.92)
        x1, y1, x2, y2 = first["bbox"]
        self.assertTrue(0 <= x1 < x2 <= 1 and 0 <= y1 < y2 <= 1)
        self.assertGreater(y2 - y1, x2 - x1)  # tall in normalised coords too

    def test_wide_blob_is_vehicle(self):
        detector = MotionDetector()
        detector.detect(blank())
        detections = detector.detect(make_jpeg([(30, 80, 140, 40)]))  # 140x40 wide
        self.assertGreaterEqual(len(detections), 1)
        self.assertEqual(detections[0]["class"], "vehicle")

    def test_full_frame_change_is_ignored(self):
        detector = MotionDetector()
        detector.detect(blank())
        # Entire canvas turns black: area ratio 1.0 > max_area_ratio → not a target.
        self.assertEqual(detector.detect(make_jpeg([(0, 0, 320, 180)])), [])

    def test_max_detections_cap(self):
        detector = MotionDetector(max_detections=2)
        detector.detect(blank())
        rects = [(10, 20, 20, 60), (70, 20, 20, 60), (130, 20, 20, 60), (190, 20, 20, 60), (250, 20, 20, 60)]
        detections = detector.detect(make_jpeg(rects))
        self.assertEqual(len(detections), 2)

    def test_invalid_jpeg_raises_value_error(self):
        with self.assertRaises(ValueError):
            MotionDetector().detect(b"not-a-jpeg")

    def test_reset_clears_history(self):
        detector = MotionDetector()
        detector.detect(blank())
        detector.reset()
        self.assertEqual(detector.detect(make_jpeg([(60, 30, 40, 110)])), [])

    def test_build_detector(self):
        self.assertIsInstance(build_detector("motion"), MotionDetector)
        try:
            import ultralytics  # noqa: F401
            self.assertIsInstance(build_detector("yolo", weights="yolov8n.pt"), YoloDetector)
        except ImportError:
            with self.assertRaises(RuntimeError):
                build_detector("yolo")

    def test_coco_mapping(self):
        self.assertEqual(COCO_TO_PLATFORM["person"], "person")
        for name in ("car", "truck", "bus", "bicycle", "motorcycle"):
            self.assertEqual(COCO_TO_PLATFORM[name], "vehicle")


class FrameCommandTest(unittest.TestCase):
    def test_hls_gateway_stream(self):
        cmd = build_frame_command({"stream_url": "/hls/cam_001/index.m3u8"}, "http://127.0.0.1:8080")
        self.assertIn("http://127.0.0.1:8080/hls/cam_001/index.m3u8", cmd)
        self.assertIn("mjpeg", cmd)

    def test_rtsp_source_uses_tcp(self):
        cmd = build_frame_command({"stream_url": None, "source_protocol": "rtsp", "source_url": "rtsp://cam/live"}, "http://api")
        self.assertIn("-rtsp_transport", cmd)
        self.assertIn("rtsp://cam/live", cmd)

    def test_test_source_uses_lavfi(self):
        cmd = build_frame_command({"source_protocol": "test", "source_url": "testsrc2"}, "http://api", random_offset=1.5)
        joined = " ".join(cmd)
        self.assertIn("lavfi", joined)
        self.assertIn("testsrc2", joined)
        self.assertIn("-ss", cmd)
        self.assertIn("1.500", joined)

    def test_absolute_stream_url(self):
        cmd = build_frame_command({"stream_url": "http://media/live.m3u8"}, "http://api")
        self.assertIn("http://media/live.m3u8", cmd)


class FrameGrabTest(unittest.TestCase):
    def test_requires_ffmpeg(self):
        if ffmpeg_path() is not None:
            self.skipTest("ffmpeg is installed; the missing-ffmpeg path cannot be exercised")
        with self.assertRaises(Exception):
            grab_frame({"source_protocol": "test", "source_url": "testsrc2"}, "http://api")

    def test_grab_test_source_moves(self):
        if ffmpeg_path() is None:
            self.skipTest("ffmpeg is not available on this host")
        camera = {"stream_url": "", "source_protocol": "test", "source_url": "testsrc2"}
        a = grab_frame(camera, "http://127.0.0.1:8080", width=320, timeout_seconds=15, random_offset=0.2)
        b = grab_frame(camera, "http://127.0.0.1:8080", width=320, timeout_seconds=15, random_offset=2.0)
        self.assertTrue(a.startswith(b"\xff\xd8"))
        self.assertTrue(b.startswith(b"\xff\xd8"))
        self.assertNotEqual(a, b, "test source frames at different seek offsets should differ")
        detector = MotionDetector()
        self.assertEqual(detector.detect(a), [])  # baseline
        self.assertGreaterEqual(len(detector.detect(b)), 1)


class FakePlatform:
    """In-process fake platform API used by the heartbeat/ingest loop test."""

    def __init__(self) -> None:
        self.log: list[tuple[str, dict]] = []
        self.server: ThreadingHTTPServer | None = None

    def start(self) -> str:
        outer = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):  # noqa: D401
                return

            def _send(self, code: int, payload: dict) -> None:
                data = json.dumps(payload).encode()
                self.send_response(code)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):  # noqa: N802
                if self.path.rstrip("/") == "/api/cameras":
                    self._send(200, {"items": [{
                        "id": "cam_001", "code": "CAM-001", "name": "cam",
                        "stream_url": "", "source_url": "testsrc2", "source_protocol": "test",
                    }]})
                else:
                    self._send(404, {"error": "not_found"})

            def do_POST(self):  # noqa: N802
                length = int(self.headers.get("Content-Length") or "0")
                body = json.loads(self.rfile.read(length).decode() or "{}")
                outer.log.append((self.path, body))
                if self.path == "/api/auth/login":
                    self._send(200, {"token": "test-jwt", "user": {"username": "admin"}})
                elif self.path == "/api/ingest/detections":
                    self._send(202, {"accepted": len(body.get("detections", [])), "dropped": 0, "events": []})
                elif self.path == "/api/inference/heartbeat":
                    self._send(200, {"ok": True})
                else:
                    self._send(404, {"error": "not_found"})

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        return f"http://127.0.0.1:{self.server.server_address[1]}"

    def stop(self) -> None:
        if self.server is not None:
            self.server.shutdown()
            self.server.server_close()


class ServiceHttpTest(unittest.TestCase):
    def setUp(self):
        self.args = build_parser().parse_args(["--backend", "motion", "--no-http", "--port", "0"])
        self.service = InferenceService(self.args)
        self.server = start_http_server(self.service, 0)
        self.base = f"http://127.0.0.1:{self.server.server_address[1]}"

    def tearDown(self):
        self.server.shutdown()
        self.server.server_close()

    def _post_detect(self, jpeg: bytes) -> dict:
        payload = json.dumps({"image_base64": base64.b64encode(jpeg).decode()}).encode()
        req = urlrequest.Request(self.base + "/detect", data=payload, headers={"Content-Type": "application/json"}, method="POST")
        with urlrequest.urlopen(req, timeout=5) as resp:
            return json.loads(resp.read())

    def test_health(self):
        with urlrequest.urlopen(self.base + "/health", timeout=5) as resp:
            body = json.loads(resp.read())
        self.assertEqual(body["service"], "dtp-inference")
        self.assertEqual(body["backend"], "motion")
        self.assertEqual(body["status"], "ok")

    def test_detect_json_baseline_then_person(self):
        first = self._post_detect(blank())
        self.assertEqual(first["detections"], [])
        second = self._post_detect(make_jpeg([(60, 30, 40, 110)]))
        self.assertGreaterEqual(len(second["detections"]), 1)
        self.assertEqual(second["detections"][0]["class"], "person")
        self.assertIn("latency_ms", second)

    def test_detect_raw_jpeg(self):
        self._post_detect(blank())
        req = urlrequest.Request(self.base + "/detect", data=make_jpeg([(30, 80, 140, 40)]),
                                 headers={"Content-Type": "image/jpeg"}, method="POST")
        with urlrequest.urlopen(req, timeout=5) as resp:
            body = json.loads(resp.read())
        self.assertEqual(body["detections"][0]["class"], "vehicle")

    def test_detect_errors(self):
        req = urlrequest.Request(self.base + "/detect", data=b"{}", headers={"Content-Type": "application/json"}, method="POST")
        with self.assertRaises(Exception) as ctx:
            urlrequest.urlopen(req, timeout=5)
        self.assertEqual(getattr(ctx.exception, "code", None), 400)


class ServiceLoopTest(unittest.TestCase):
    def test_tick_ingests_detections_and_heartbeat(self):
        if ffmpeg_path() is None:
            self.skipTest("ffmpeg is not available on this host")
        platform = FakePlatform()
        base = platform.start()
        try:
            args = build_parser().parse_args([
                "--api", base, "--backend", "motion", "--no-http", "--username", "admin", "--password", "x",
                "--interval", "0.2", "--cameras", "cam_001",
            ])
            service = InferenceService(args)
            service.login()
            cameras = service.fetch_cameras()
            self.assertEqual(len(cameras), 1)
            service.tick()  # baseline frame → no detection expected
            time.sleep(0.3)
            summary = service.tick()
            if summary["frames_total"] < 2:
                self.skipTest(f"ffmpeg could not grab frames: {summary['last_error']}")
            self.assertGreaterEqual(summary["detections_total"], 1, summary)
            self.assertEqual(summary["ingested_total"], 1)
            ingest = [body for path, body in platform.log if path == "/api/ingest/detections"]
            self.assertEqual(len(ingest), 1)
            self.assertEqual(ingest[0]["camera_code"], "CAM-001")
            self.assertIn(ingest[0]["detections"][0]["class"], ("person", "vehicle"))
            heartbeats = [body for path, body in platform.log if path == "/api/inference/heartbeat"]
            self.assertGreaterEqual(len(heartbeats), 1)
            self.assertEqual(heartbeats[-1]["service"], "dtp-inference")
            self.assertEqual(heartbeats[-1]["backend"], "motion")
            self.assertIn("avg_detect_ms", heartbeats[-1])
        finally:
            platform.stop()


if __name__ == "__main__":
    unittest.main()
