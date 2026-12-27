-- P59: alarm linkage playbooks (trigger + JSON DAG actions) and their run history.
CREATE TABLE IF NOT EXISTS playbooks (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL DEFAULT 'default',
    name        text NOT NULL,
    description text NOT NULL DEFAULT '',
    enabled     boolean NOT NULL DEFAULT true,
    trigger     jsonb NOT NULL DEFAULT '{}'::jsonb,
    nodes       jsonb NOT NULL DEFAULT '[]'::jsonb,
    edges       jsonb NOT NULL DEFAULT '[]'::jsonb,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS playbooks_tenant_idx ON playbooks (tenant_id, created_at);

CREATE TABLE IF NOT EXISTS playbook_runs (
    id            text PRIMARY KEY,
    tenant_id     text NOT NULL DEFAULT 'default',
    playbook_id   text NOT NULL,
    playbook_name text NOT NULL DEFAULT '',
    event_id      text NOT NULL,
    event_type    text NOT NULL DEFAULT '',
    severity      text NOT NULL DEFAULT '',
    camera_id     text NOT NULL DEFAULT '',
    camera_code   text NOT NULL DEFAULT '',
    status        text NOT NULL,
    nodes         jsonb NOT NULL DEFAULT '[]'::jsonb,
    started_at    timestamptz NOT NULL,
    finished_at   timestamptz NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS playbook_runs_tenant_time_idx ON playbook_runs (tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS playbook_runs_event_idx ON playbook_runs (tenant_id, event_id);
CREATE INDEX IF NOT EXISTS playbook_runs_playbook_idx ON playbook_runs (tenant_id, playbook_id, created_at DESC);
