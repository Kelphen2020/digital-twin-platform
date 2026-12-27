-- P61: device operations — maintenance profiles, image-quality checks, device tickets.
CREATE TABLE IF NOT EXISTS camera_maintenance (
    camera_id                text PRIMARY KEY,
    tenant_id                text NOT NULL DEFAULT 'default',
    camera_type              text NOT NULL DEFAULT 'fixed',
    vendor                   text NOT NULL DEFAULT '',
    model                    text NOT NULL DEFAULT '',
    serial                   text NOT NULL DEFAULT '',
    install_date             timestamptz,
    warranty_until           timestamptz,
    last_maintenance_at      timestamptz,
    maintenance_interval_days integer NOT NULL DEFAULT 0,
    contact                  text NOT NULL DEFAULT '',
    note                     text NOT NULL DEFAULT '',
    updated_at               timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS camera_maintenance_tenant_idx ON camera_maintenance (tenant_id, camera_id);

CREATE TABLE IF NOT EXISTS camera_quality_checks (
    id                  text PRIMARY KEY,
    tenant_id           text NOT NULL DEFAULT 'default',
    camera_id           text NOT NULL,
    camera_code         text NOT NULL DEFAULT '',
    status              text NOT NULL,
    score               integer NOT NULL DEFAULT 0,
    source              text NOT NULL DEFAULT 'live',
    issues              jsonb NOT NULL DEFAULT '[]'::jsonb,
    metrics             jsonb NOT NULL DEFAULT '{}'::jsonb,
    sample              bytea,
    sample_content_type text NOT NULL DEFAULT '',
    created_at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS camera_quality_checks_camera_idx ON camera_quality_checks (tenant_id, camera_id, created_at DESC);
CREATE INDEX IF NOT EXISTS camera_quality_checks_time_idx ON camera_quality_checks (tenant_id, created_at DESC);

CREATE TABLE IF NOT EXISTS device_tickets (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL DEFAULT 'default',
    camera_id   text NOT NULL,
    camera_code text NOT NULL DEFAULT '',
    category    text NOT NULL DEFAULT 'other',
    severity    text NOT NULL DEFAULT 'warning',
    title       text NOT NULL,
    description text NOT NULL DEFAULT '',
    status      text NOT NULL DEFAULT 'open',
    assignee    text NOT NULL DEFAULT '',
    source_ref  text NOT NULL DEFAULT '',
    created_by  text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    closed_at   timestamptz
);
CREATE INDEX IF NOT EXISTS device_tickets_status_idx ON device_tickets (tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS device_tickets_camera_idx ON device_tickets (tenant_id, camera_id, category);
