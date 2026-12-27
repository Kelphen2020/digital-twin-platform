-- P54: saved video-wall layouts / auto-rotation tours.
CREATE TABLE IF NOT EXISTS video_wall_presets (
    id            text PRIMARY KEY,
    tenant_id     text NOT NULL DEFAULT 'default',
    name          text NOT NULL,
    layout        integer NOT NULL DEFAULT 4,
    dwell_seconds integer NOT NULL DEFAULT 15,
    camera_ids    jsonb NOT NULL DEFAULT '[]'::jsonb,
    auto_rotate   boolean NOT NULL DEFAULT true,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS video_wall_presets_tenant_idx ON video_wall_presets (tenant_id, created_at, id);
