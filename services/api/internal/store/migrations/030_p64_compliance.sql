-- P64: screen-capture trace codes (watermark traceability). Audit retention uses audit_log.
CREATE TABLE IF NOT EXISTS screen_traces (
    code       text PRIMARY KEY,
    tenant_id  text NOT NULL DEFAULT 'default',
    actor      text NOT NULL DEFAULT '',
    path       text NOT NULL DEFAULT '',
    note       text NOT NULL DEFAULT '',
    user_agent text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS screen_traces_tenant_time_idx ON screen_traces (tenant_id, created_at DESC);
