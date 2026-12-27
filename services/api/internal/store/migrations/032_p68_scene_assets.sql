-- P68: imported 3D scene assets (GeoJSON / OBJ / simplified CAD → glTF 2.0 + hints).
CREATE TABLE IF NOT EXISTS scene_assets (
    id               text PRIMARY KEY,
    tenant_id        text NOT NULL DEFAULT 'default',
    name             text NOT NULL,
    kind             text NOT NULL DEFAULT 'building',
    source_format    text NOT NULL,
    filename         text NOT NULL DEFAULT '',
    size_bytes       integer NOT NULL DEFAULT 0,
    gltf             bytea NOT NULL,
    gltf_size_bytes  integer NOT NULL DEFAULT 0,
    object_count     integer NOT NULL DEFAULT 0,
    vertex_count     integer NOT NULL DEFAULT 0,
    triangle_count   integer NOT NULL DEFAULT 0,
    bounds           jsonb NOT NULL DEFAULT '{}'::jsonb,
    lod_hints        jsonb NOT NULL DEFAULT '{}'::jsonb,
    instancing_hints jsonb NOT NULL DEFAULT '{}'::jsonb,
    metadata         jsonb NOT NULL DEFAULT '{}'::jsonb,
    applied          boolean NOT NULL DEFAULT false,
    transform        jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_by       text NOT NULL DEFAULT '',
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS scene_assets_tenant_idx ON scene_assets (tenant_id, created_at DESC);
