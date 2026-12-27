"""Tests for P60 colour attributes (Pillow-based, optional dependency)."""
from __future__ import annotations

import io
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from attributes import annotate_color_attributes, classify_color  # noqa: E402

try:
    from PIL import Image, ImageDraw
except Exception:  # pragma: no cover
    Image = None


@unittest.skipIf(Image is None, "Pillow not installed")
class ColourAttributeTests(unittest.TestCase):
    def _jpeg(self, rects: list[tuple[int, int, int, int, tuple[int, int, int]]]) -> bytes:
        image = Image.new("RGB", (120, 120), (245, 245, 245))
        draw = ImageDraw.Draw(image)
        for x1, y1, x2, y2, rgb in rects:
            draw.rectangle([x1, y1, x2, y2], fill=rgb)
        buffer = io.BytesIO()
        image.save(buffer, format="JPEG", quality=95)
        return buffer.getvalue()

    def test_classify_basic_colours(self):
        self.assertEqual(classify_color(220, 30, 30), "red")
        self.assertEqual(classify_color(30, 60, 220), "blue")
        self.assertEqual(classify_color(30, 190, 50), "green")
        self.assertEqual(classify_color(230, 220, 40), "yellow")
        self.assertEqual(classify_color(250, 140, 20), "orange")
        self.assertEqual(classify_color(20, 20, 20), "black")
        self.assertEqual(classify_color(240, 240, 240), "white")
        self.assertEqual(classify_color(128, 128, 128), "gray")
        self.assertEqual(classify_color(150, 40, 200), "purple")
        self.assertEqual(classify_color(40, 200, 220), "cyan")

    def test_annotate_attaches_bbox_colour(self):
        jpeg = self._jpeg([
            (10, 10, 50, 60, (220, 30, 30)),
            (70, 70, 110, 110, (30, 60, 220)),
        ])
        detections = [
            {"class": "person", "confidence": 0.8, "bbox": [0.08, 0.08, 0.42, 0.50]},
            {"class": "vehicle", "confidence": 0.7, "bbox": [0.58, 0.58, 0.92, 0.92]},
        ]
        result = annotate_color_attributes(jpeg, detections)
        self.assertEqual(len(result), 2)
        self.assertEqual(result[0]["attributes"]["color"], "red")
        self.assertEqual(result[1]["attributes"]["color"], "blue")
        self.assertEqual(result[0]["class"], "person")  # original fields preserved
        self.assertNotIn("attributes", detections[0])  # input is not mutated

    def test_existing_attributes_are_kept(self):
        jpeg = self._jpeg([(10, 10, 50, 60, (30, 180, 50))])
        detections = [{"class": "person", "bbox": [0.08, 0.08, 0.42, 0.5], "attributes": {"helmet": "yes"}}]
        result = annotate_color_attributes(jpeg, detections)
        self.assertEqual(result[0]["attributes"]["helmet"], "yes")
        self.assertEqual(result[0]["attributes"]["color"], "green")

    def test_empty_and_invalid_inputs_are_safe(self):
        self.assertEqual(annotate_color_attributes(b"not-a-jpeg", []), [])
        detections = [{"class": "person", "bbox": [0.1, 0.1, 0.5, 0.5]}]
        result = annotate_color_attributes(b"not-a-jpeg", detections)
        self.assertEqual(result, detections)
        # No PIL decode failure is raised for bad bboxes either.
        jpeg = self._jpeg([(10, 10, 50, 60, (220, 30, 30))])
        weird = [{"class": "person", "bbox": ["bad", 0, 1, 1]}, {"class": "person", "bbox": [0.9, 0.9, 0.2, 0.2]}]
        out = annotate_color_attributes(jpeg, weird)
        self.assertEqual(len(out), 2)


if __name__ == "__main__":
    unittest.main()
