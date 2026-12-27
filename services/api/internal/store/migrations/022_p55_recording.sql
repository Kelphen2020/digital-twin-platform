-- P55: per-camera recording switch + indexed MP4 segments for playback/replay.
ALTER TABLE cameras ADD COLUMN IF NOT EXISTS record_enabled boolean NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS recording_segments (
    id               text PRIMARY KEY,
    tenant_id        text NOT NULL DEFAULT 'default',
    camera_id        text NOT NULL,
    camera_code      text NOT NULL DEFAULT '',
    file_name        text NOT NULL,
    started_at       timestamptz NOT NULL,
    ended_at         timestamptz NOT NULL,
    duration_seconds double precision NOT NULL DEFAULT 0,
    size_bytes       bigint NOT NULL DEFAULT 0,
    created_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, file_name)
);
CREATE INDEX IF NOT EXISTS recording_segments_cam_time_idx ON recording_segments (tenant_id, camera_id, started_at DESC);
CREATE INDEX IF NOT EXISTS recording_segments_time_idx ON recording_segments (tenant_id, started_at);
