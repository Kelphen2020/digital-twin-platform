-- P63: OAuth2 client_credentials clients/tokens + outbound integration adapters & deliveries.
CREATE TABLE IF NOT EXISTS oauth_clients (
    id            text PRIMARY KEY,
    tenant_id     text NOT NULL DEFAULT 'default',
    client_id     text NOT NULL UNIQUE,
    secret_hash   text NOT NULL,
    secret_prefix text NOT NULL DEFAULT '',
    name          text NOT NULL,
    description   text NOT NULL DEFAULT '',
    scopes        jsonb NOT NULL DEFAULT '[]'::jsonb,
    enabled       boolean NOT NULL DEFAULT true,
    created_by    text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    last_used_at  timestamptz
);
CREATE INDEX IF NOT EXISTS oauth_clients_tenant_idx ON oauth_clients (tenant_id, created_at DESC);

CREATE TABLE IF NOT EXISTS oauth_access_tokens (
    token_hash text PRIMARY KEY,
    tenant_id  text NOT NULL DEFAULT 'default',
    client_id  text NOT NULL,
    client_ref text NOT NULL DEFAULT '',
    scopes     jsonb NOT NULL DEFAULT '[]'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz
);
CREATE INDEX IF NOT EXISTS oauth_tokens_client_idx ON oauth_access_tokens (tenant_id, client_id);
CREATE INDEX IF NOT EXISTS oauth_tokens_expiry_idx ON oauth_access_tokens (expires_at);

CREATE TABLE IF NOT EXISTS integration_adapters (
    id               text PRIMARY KEY,
    tenant_id        text NOT NULL DEFAULT 'default',
    name             text NOT NULL,
    kind             text NOT NULL DEFAULT 'generic',
    description      text NOT NULL DEFAULT '',
    webhook_url      text NOT NULL,
    secret           text NOT NULL DEFAULT '',
    secret_hint      text NOT NULL DEFAULT '',
    enabled          boolean NOT NULL DEFAULT true,
    event_types      jsonb NOT NULL DEFAULT '[]'::jsonb,
    severities       jsonb NOT NULL DEFAULT '[]'::jsonb,
    timeout_seconds  integer NOT NULL DEFAULT 5,
    max_attempts     integer NOT NULL DEFAULT 3,
    backoff_seconds  integer NOT NULL DEFAULT 1,
    signature_header text NOT NULL DEFAULT 'X-DTP-Signature',
    created_by       text NOT NULL DEFAULT '',
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    last_delivery_at timestamptz,
    last_status      text NOT NULL DEFAULT '',
    last_error       text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS integration_adapters_tenant_idx ON integration_adapters (tenant_id, created_at DESC);

CREATE TABLE IF NOT EXISTS integration_deliveries (
    id               text PRIMARY KEY,
    tenant_id        text NOT NULL DEFAULT 'default',
    adapter_id       text NOT NULL,
    adapter_name     text NOT NULL DEFAULT '',
    kind             text NOT NULL DEFAULT '',
    event_id         text NOT NULL DEFAULT '',
    event_type       text NOT NULL DEFAULT '',
    severity         text NOT NULL DEFAULT '',
    camera_id        text NOT NULL DEFAULT '',
    camera_code      text NOT NULL DEFAULT '',
    status           text NOT NULL,
    attempts         integer NOT NULL DEFAULT 1,
    http_status      integer NOT NULL DEFAULT 0,
    duration_ms      integer NOT NULL DEFAULT 0,
    error            text NOT NULL DEFAULT '',
    request_sha256   text NOT NULL DEFAULT '',
    response_snippet text NOT NULL DEFAULT '',
    triggered_by     text NOT NULL DEFAULT 'auto',
    created_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS integration_deliveries_adapter_idx ON integration_deliveries (tenant_id, adapter_id, created_at DESC);
CREATE INDEX IF NOT EXISTS integration_deliveries_event_idx ON integration_deliveries (tenant_id, event_id);
