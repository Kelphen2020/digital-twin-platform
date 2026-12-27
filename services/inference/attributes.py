"""P60.0: lightweight colour attributes for motion detections.

Given a JPEG frame and the detector's bbox detections, estimate the dominant
colour inside each bbox (mean RGB of non-background pixels) and attach
``attributes: {"color": <name>}``.  This is a deliberately simple heuristic
(no trained colour classifier) that feeds the platform's attribute search;
Pillow is optional — when it is missing or the image cannot be decoded the
detections are returned unchanged.
"""
from __future__ import annotations

import io
from typing import Any

COLOR_NAMES = ("black", "white", "gray", "red", "orange", "yellow", "green", "cyan", "blue", "purple")


def classify_color(r: float, g: float, b: float) -> str:
    """Map mean RGB (0..255 floats) to a coarse colour name."""
    maximum, minimum = max(r, g, b), min(r, g, b)
    if maximum < 45:
        return "black"
    if minimum > 215 and maximum - minimum < 25:
        return "white"
    if maximum - minimum < 28:
        return "gray"
    if r >= g and r >= b:
        # Pure yellow has g≈r; orange is red-dominant (e.g. 250,140,20).
        if g >= r * 0.82 and g >= b * 1.05:
            return "yellow"
        if g >= r * 0.45 and g >= b * 1.3:
            return "orange"
        if b >= r * 0.72:
            return "purple"
        return "red"
    if g >= r and g >= b:
        if r >= g * 0.72 and r >= b * 1.05:
            return "yellow"
        if b >= g * 0.72 and b >= r * 1.05:
            return "cyan"
        return "green"
    # blue is the dominant channel
    if r >= b * 0.72 and r >= g * 1.05:
        return "purple"
    if g >= b * 0.72 and g >= r * 1.05:
        return "cyan"
    return "blue"


def _mean_rgb(image: Any, bbox: Any) -> tuple[float, float, float] | None:
    width, height = image.size
    if width <= 0 or height <= 0:
        return None
    try:
        x1, y1, x2, y2 = (float(value) for value in bbox)
    except Exception:
        return None
    left = max(0, min(width - 1, int(x1 * width)))
    top = max(0, min(height - 1, int(y1 * height)))
    right = max(left + 1, min(width, int(x2 * width) or left + 1))
    bottom = max(top + 1, min(height, int(y2 * height) or top + 1))
    crop = image.crop((left, top, right, bottom))
    if crop.width > 24 or crop.height > 24:
        crop = crop.resize((min(24, crop.width), min(24, crop.height)))
    pixels = list(crop.getdata())
    if not pixels:
        return None
    # Ignore near-white / near-black background pixels when enough coloured
    # pixels remain; this keeps a small moving subject from being washed out.
    coloured = [p for p in pixels if not (p[0] > 225 and p[1] > 225 and p[2] > 225) and max(p) > 40]
    chosen = coloured if len(coloured) >= max(3, len(pixels) // 8) else pixels
    count = float(len(chosen))
    return (
        sum(p[0] for p in chosen) / count,
        sum(p[1] for p in chosen) / count,
        sum(p[2] for p in chosen) / count,
    )


def annotate_color_attributes(jpeg_bytes: bytes, detections: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Return a copy of detections with ``attributes.color`` added (best effort)."""
    if not detections:
        return detections
    try:
        from PIL import Image
    except Exception:  # pragma: no cover - Pillow is optional
        return detections
    try:
        image = Image.open(io.BytesIO(jpeg_bytes)).convert("RGB")
    except Exception:  # noqa: BLE001 - a bad frame must not break inference
        return detections
    annotated: list[dict[str, Any]] = []
    for detection in detections:
        item = dict(detection)
        mean = _mean_rgb(image, item.get("bbox") or [0.0, 0.0, 1.0, 1.0])
        if mean is not None:
            attributes = dict(item.get("attributes") or {})
            attributes.setdefault("color", classify_color(*mean))
            item["attributes"] = attributes
        annotated.append(item)
    return annotated
