-- P58: false-positive governance — richer detection rules + event feedback.
ALTER TABLE camera_rules ADD COLUMN IF NOT EXISTS confirm_frames         integer NOT NULL DEFAULT 1;
ALTER TABLE camera_rules ADD COLUMN IF NOT EXISTS confirm_window_seconds integer NOT NULL DEFAULT 10;
ALTER TABLE camera_rules ADD COLUMN IF NOT EXISTS min_track_seconds     double precision NOT NULL DEFAULT 0;
ALTER TABLE camera_rules ADD COLUMN IF NOT EXISTS min_box_area          double precision NOT NULL DEFAULT 0;
ALTER TABLE camera_rules ADD COLUMN IF NOT EXISTS max_box_area          double precision NOT NULL DEFAULT 0;
ALTER TABLE camera_rules ADD COLUMN IF NOT EXISTS time_thresholds       jsonb NOT NULL DEFAULT '[]'::jsonb;

CREATE TABLE IF NOT EXISTS event_feedback (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL DEFAULT 'default',
    event_id    text NOT NULL,
    camera_id   text NOT NULL DEFAULT '',
    camera_code text NOT NULL DEFAULT '',
    event_type  text NOT NULL DEFAULT '',
    severity    text NOT NULL DEFAULT '',
    verdict     text NOT NULL,
    actor       text NOT NULL DEFAULT '',
    note        text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS event_feedback_tenant_time_idx ON event_feedback (tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS event_feedback_event_idx ON event_feedback (tenant_id, event_id);
CREATE INDEX IF NOT EXISTS event_feedback_camera_idx ON event_feedback (tenant_id, camera_id, event_type);
