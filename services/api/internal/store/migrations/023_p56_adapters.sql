-- P56: ONVIF device metadata + GB28181 stream bindings (external media gateway).
CREATE TABLE IF NOT EXISTS camera_onvif_devices (
    tenant_id        text NOT NULL DEFAULT 'default',
    camera_id        text NOT NULL,
    endpoint         text NOT NULL DEFAULT '',
    manufacturer     text NOT NULL DEFAULT '',
    model            text NOT NULL DEFAULT '',
    firmware_version text NOT NULL DEFAULT '',
    serial_number    text NOT NULL DEFAULT '',
    hardware_id      text NOT NULL DEFAULT '',
    profile_token    text NOT NULL DEFAULT '',
    profile_name     text NOT NULL DEFAULT '',
    stream_uri       text NOT NULL DEFAULT '',
    updated_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, camera_id)
);

CREATE TABLE IF NOT EXISTS gb28181_devices (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL DEFAULT 'default',
    camera_id   text NOT NULL,
    camera_code text NOT NULL DEFAULT '',
    device_id   text NOT NULL DEFAULT '',
    channel_id  text NOT NULL DEFAULT '',
    app         text NOT NULL DEFAULT '',
    stream      text NOT NULL DEFAULT '',
    source_uri  text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, camera_id, app, stream)
);
CREATE INDEX IF NOT EXISTS gb28181_devices_tenant_idx ON gb28181_devices (tenant_id, updated_at DESC);
