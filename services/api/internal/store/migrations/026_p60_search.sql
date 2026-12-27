-- P60: structured event attributes, event snapshots + image-search descriptors.
ALTER TABLE events ADD COLUMN IF NOT EXISTS attributes jsonb NOT NULL DEFAULT '{}'::jsonb;
CREATE INDEX IF NOT EXISTS events_attributes_gin_idx ON events USING gin (attributes);

CREATE TABLE IF NOT EXISTS event_snapshots (
    event_id     text PRIMARY KEY,
    tenant_id    text NOT NULL DEFAULT 'default',
    camera_id    text NOT NULL DEFAULT '',
    content_type text NOT NULL DEFAULT 'image/jpeg',
    width        integer NOT NULL DEFAULT 0,
    height       integer NOT NULL DEFAULT 0,
    size_bytes   integer NOT NULL DEFAULT 0,
    dhash        text NOT NULL DEFAULT '',
    histogram    jsonb NOT NULL DEFAULT '[]'::jsonb,
    image        bytea NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS event_snapshots_tenant_idx ON event_snapshots (tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS event_snapshots_camera_idx ON event_snapshots (tenant_id, camera_id);
