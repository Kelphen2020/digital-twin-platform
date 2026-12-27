-- P62: scheduled weekly/monthly report runs (xlsx + delivery record).
CREATE TABLE IF NOT EXISTS report_runs (
    id            text PRIMARY KEY,
    tenant_id     text NOT NULL DEFAULT 'default',
    report_type   text NOT NULL,
    title         text NOT NULL DEFAULT '',
    period_from   timestamptz NOT NULL,
    period_to     timestamptz NOT NULL,
    generated_at  timestamptz NOT NULL DEFAULT now(),
    triggered_by  text NOT NULL DEFAULT 'schedule',
    actor         text NOT NULL DEFAULT '',
    format        text NOT NULL DEFAULT 'generic',
    webhook_url   text NOT NULL DEFAULT '',
    status        text NOT NULL DEFAULT 'skipped',
    http_status   integer NOT NULL DEFAULT 0,
    error         text NOT NULL DEFAULT '',
    filename      text NOT NULL DEFAULT '',
    size_bytes    integer NOT NULL DEFAULT 0,
    xlsx          bytea,
    summary       jsonb NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX IF NOT EXISTS report_runs_tenant_time_idx ON report_runs (tenant_id, generated_at DESC);
