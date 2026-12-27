"""CPU detection backends for the local inference service (P57.0).

Two backends are provided behind one `detect(jpeg_bytes) -> list[dict]` API:

* MotionDetector (default): a dependency-light foreground detector built on
  Pillow + numpy. It compares consecutive downscaled grayscale frames, groups
  changed pixels into connected components, derives normalised boxes and maps
  each blob to a platform class by aspect ratio (tall -> person, wide ->
  vehicle). It is an HONEST heuristic fallback — not a trained model.
* YoloDetector (optional): a real Ultralytics YOLO model if the optional
  `ultralytics` package and weights are installed. COCO classes are mapped to
  the platform's classes (person; bicycle/motorcycle/car/bus/truck -> vehicle).

The same detection contract is exposed over HTTP by infer_service.py (/detect),
so an external Triton/KServe gateway or a custom model can be swapped in
without touching the platform.
"""
from __future__ import annotations

import io
from collections import deque

import numpy as np
from PIL import Image

DEFAULT_WIDTH = 160
DEFAULT_HEIGHT = 90


def _box_blur(arr: np.ndarray) -> np.ndarray:
    """3x3 box blur using array shifts (fast, edge-clamped)."""
    padded = np.pad(arr, 1, mode="edge")
    return (
        padded[:-2, :-2] + padded[:-2, 1:-1] + padded[:-2, 2:]
        + padded[1:-1, :-2] + padded[1:-1, 1:-1] + padded[1:-1, 2:]
        + padded[2:, :-2] + padded[2:, 1:-1] + padded[2:, 2:]
    ) / 9.0


class MotionDetector:
    """Foreground/motion detector with per-camera frame history."""

    backend = "motion"
    model = "foreground-v1"
    classes = ("person", "vehicle")

    def __init__(
        self,
        width: int = DEFAULT_WIDTH,
        height: int = DEFAULT_HEIGHT,
        threshold: float = 26.0,
        min_area_ratio: float = 0.0016,
        max_area_ratio: float = 0.6,
        max_detections: int = 3,
        min_confidence: float = 0.6,
    ) -> None:
        self.width = width
        self.height = height
        self.threshold = threshold
        self.min_area_ratio = min_area_ratio
        self.max_area_ratio = max_area_ratio
        self.max_detections = max_detections
        self.min_confidence = min_confidence
        self.prev: np.ndarray | None = None

    def reset(self) -> None:
        self.prev = None

    def detect(self, jpeg_bytes: bytes) -> list[dict]:
        try:
            image = Image.open(io.BytesIO(jpeg_bytes)).convert("L")
        except Exception as exc:  # Pillow raises several unrelated exception types
            raise ValueError(f"cannot decode JPEG frame: {exc}") from exc
        small = np.asarray(image.resize((self.width, self.height)), dtype=np.float32)
        small = _box_blur(small)
        if self.prev is None:
            self.prev = small
            return []
        diff = np.abs(small - self.prev)
        self.prev = small
        mask = diff > self.threshold
        components = self._components(mask)

        min_pixels = max(8, int(self.width * self.height * self.min_area_ratio))
        detections: list[dict] = []
        for count, min_x, min_y, max_x, max_y in components:
            area_ratio = count / float(self.width * self.height)
            if count < min_pixels or area_ratio > self.max_area_ratio:
                continue
            x1, y1 = min_x / self.width, min_y / self.height
            x2, y2 = (max_x + 1) / self.width, (max_y + 1) / self.height
            bw, bh = x2 - x1, y2 - y1
            if bh >= bw * 1.2:
                cls, base = "person", 0.70
            elif bw >= bh * 1.25:
                cls, base = "vehicle", 0.68
            else:
                cls, base = "person", 0.62
            confidence = round(min(0.92, base + min(0.2, area_ratio * 2.0)), 2)
            if confidence < self.min_confidence:
                continue
            detections.append(
                {
                    "class": cls,
                    "confidence": confidence,
                    "bbox": [round(x1, 4), round(y1, 4), round(x2, 4), round(y2, 4)],
                    "_area": count,
                }
            )

        detections.sort(key=lambda item: item["_area"], reverse=True)
        detections = detections[: self.max_detections]
        for item in detections:
            item.pop("_area", None)
        return detections

    @staticmethod
    def _components(mask: np.ndarray) -> list[tuple[int, int, int, int, int]]:
        """4-connected components as (pixel_count, min_x, min_y, max_x, max_y)."""
        height, width = mask.shape
        visited = np.zeros_like(mask, dtype=bool)
        components: list[tuple[int, int, int, int, int]] = []
        # Scan only the pixels that actually changed; motion masks are sparse.
        ys, xs = np.nonzero(mask)
        for start_y, start_x in zip(ys.tolist(), xs.tolist()):
            if visited[start_y, start_x]:
                continue
            visited[start_y, start_x] = True
            queue: deque[tuple[int, int]] = deque([(start_y, start_x)])
            count = 0
            min_x = max_x = start_x
            min_y = max_y = start_y
            while queue:
                y, x = queue.popleft()
                count += 1
                if x < min_x:
                    min_x = x
                if x > max_x:
                    max_x = x
                if y < min_y:
                    min_y = y
                if y > max_y:
                    max_y = y
                for ny, nx in ((y - 1, x), (y + 1, x), (y, x - 1), (y, x + 1)):
                    if 0 <= ny < height and 0 <= nx < width and mask[ny, nx] and not visited[ny, nx]:
                        visited[ny, nx] = True
                        queue.append((ny, nx))
            components.append((count, min_x, min_y, max_x, max_y))
        return components


COCO_TO_PLATFORM = {
    "person": "person",
    "bicycle": "vehicle",
    "motorcycle": "vehicle",
    "car": "vehicle",
    "bus": "vehicle",
    "truck": "vehicle",
}


class YoloDetector:
    """Optional real-model backend (requires `pip install ultralytics` + weights)."""

    backend = "yolo"
    model = "yolov8"

    def __init__(self, weights: str | None = None, max_detections: int = 5, min_confidence: float = 0.25) -> None:
        try:
            from ultralytics import YOLO  # type: ignore
        except Exception as exc:  # pragma: no cover - optional dependency
            raise RuntimeError(
                "the yolo backend requires the optional ultralytics package "
                "(pip install ultralytics) and a YOLO weights file"
            ) from exc
        self._model = YOLO(weights or "yolov8n.pt")  # type: ignore[no-untyped-call]
        self.weights = weights or "yolov8n.pt"
        self.model = f"yolo:{self.weights}"
        self.max_detections = max_detections
        self.min_confidence = min_confidence

    def reset(self) -> None:
        return None

    def detect(self, jpeg_bytes: bytes) -> list[dict]:  # pragma: no cover - optional dependency
        image = Image.open(io.BytesIO(jpeg_bytes)).convert("RGB")
        result = self._model.predict(image, verbose=False, conf=self.min_confidence)[0]
        detections: list[dict] = []
        for box in result.boxes:
            name = str(self._model.names[int(box.cls[0])])
            mapped = COCO_TO_PLATFORM.get(name)
            if not mapped:
                continue
            x1, y1, x2, y2 = (float(v) for v in box.xyxyn[0])
            detections.append(
                {
                    "class": mapped,
                    "confidence": round(float(box.conf[0]), 2),
                    "bbox": [round(x1, 4), round(y1, 4), round(x2, 4), round(y2, 4)],
                }
            )
        detections.sort(key=lambda item: item["confidence"], reverse=True)
        return detections[: self.max_detections]


def build_detector(backend: str = "motion", **kwargs) -> MotionDetector | YoloDetector:
    """Create a detector by backend name ('motion' | 'yolo')."""
    if backend == "yolo":
        return YoloDetector(weights=kwargs.get("weights"), max_detections=kwargs.get("max_detections", 5))
    return MotionDetector(max_detections=kwargs.get("max_detections", 3))
