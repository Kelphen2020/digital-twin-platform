"""FFmpeg-based single-frame grabbing for the inference service (P57.0)."""
from __future__ import annotations

import shutil
import subprocess
from typing import Any


class FrameGrabError(RuntimeError):
    """Raised when ffmpeg cannot produce a frame from a camera source."""


def ffmpeg_path() -> str | None:
    return shutil.which("ffmpeg")


def build_frame_command(
    camera: dict[str, Any],
    api_base: str,
    width: int = 640,
    timeout_seconds: float = 12.0,
    random_offset: float | None = None,
) -> list[str]:
    """Build an ffmpeg command that writes one MJPEG frame to stdout.

    Preference order: gateway HLS (stream_url starts with /hls/) → absolute
    stream_url → camera source (rtsp/hls/file) → synthetic lavfi test source.
    `random_offset` (seconds) is only used for the synthetic source so two
    consecutive grabs differ (otherwise testsrc2 would be identical every time).
    """
    ffmpeg = ffmpeg_path() or "ffmpeg"
    base = [ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin"]
    output = [
        "-frames:v", "1", "-an", "-vf", f"scale={width}:-2",
        "-f", "image2pipe", "-vcodec", "mjpeg", "-",
    ]
    stream_url = str(camera.get("stream_url") or "").strip()
    source_url = str(camera.get("source_url") or "").strip()
    protocol = str(camera.get("source_protocol") or "").strip()

    if stream_url.startswith("/hls/"):
        return base + ["-i", api_base.rstrip("/") + stream_url] + output
    if stream_url.startswith("http://") or stream_url.startswith("https://"):
        return base + ["-i", stream_url] + output
    if protocol == "rtsp" and source_url:
        return base + ["-rtsp_transport", "tcp", "-timeout", "5000000", "-i", source_url] + output
    if protocol in ("hls", "file") and source_url:
        return base + ["-re", "-i", source_url] + output
    # Synthetic fallback: testsrc2 is deterministic from t=0, so seek to a
    # pseudo-random offset to get frame-to-frame motion.
    offset = 0.0 if random_offset is None else max(0.0, random_offset)
    return base + [
        "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=15",
        "-ss", f"{offset:.3f}", "-frames:v", "1", "-an",
        "-vf", f"scale={width}:-2", "-f", "image2pipe", "-vcodec", "mjpeg", "-",
    ]


def grab_frame(
    camera: dict[str, Any],
    api_base: str,
    width: int = 640,
    timeout_seconds: float = 12.0,
    random_offset: float | None = None,
) -> bytes:
    """Capture one JPEG frame for a camera; raises FrameGrabError on failure."""
    if ffmpeg_path() is None:
        raise FrameGrabError("ffmpeg is not available on this host")
    cmd = build_frame_command(camera, api_base, width=width, timeout_seconds=timeout_seconds, random_offset=random_offset)
    try:
        proc = subprocess.run(cmd, capture_output=True, timeout=timeout_seconds, check=False)
    except subprocess.TimeoutExpired as exc:
        raise FrameGrabError(f"ffmpeg timed out after {timeout_seconds:.0f}s") from exc
    if proc.returncode != 0 or not proc.stdout.startswith(b"\xff\xd8"):
        detail = (proc.stderr or b"").decode("utf-8", "replace").strip()
        if len(detail) > 240:
            detail = detail[-240:]
        raise FrameGrabError(f"ffmpeg exited {proc.returncode}: {detail or 'no JPEG frame produced'}")
    return proc.stdout
