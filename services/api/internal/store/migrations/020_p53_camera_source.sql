-- P53: per-camera upstream source for the media gateway (RTSP/HLS/file/test).
ALTER TABLE cameras ADD COLUMN IF NOT EXISTS source_url      text NOT NULL DEFAULT '';
ALTER TABLE cameras ADD COLUMN IF NOT EXISTS source_protocol text NOT NULL DEFAULT '';
