-- P67: VLM event review records (OpenAI-compatible / mock provider).
CREATE TABLE IF NOT EXISTS event_vlm_reviews (
    id               text PRIMARY KEY,
    tenant_id        text NOT NULL DEFAULT 'default',
    event_id         text NOT NULL,
    provider         text NOT NULL DEFAULT '',
    model            text NOT NULL DEFAULT '',
    verdict          text NOT NULL,
    confidence       double precision NOT NULL DEFAULT 0,
    description      text NOT NULL DEFAULT '',
    reason           text NOT NULL DEFAULT '',
    tags             jsonb NOT NULL DEFAULT '[]'::jsonb,
    suggested_action text NOT NULL DEFAULT '',
    used_image       boolean NOT NULL DEFAULT false,
    latency_ms       integer NOT NULL DEFAULT 0,
    raw_response     text NOT NULL DEFAULT '',
    actor            text NOT NULL DEFAULT '',
    created_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS event_vlm_reviews_event_idx ON event_vlm_reviews (tenant_id, event_id, created_at DESC);
CREATE INDEX IF NOT EXISTS event_vlm_reviews_time_idx ON event_vlm_reviews (tenant_id, created_at DESC);
