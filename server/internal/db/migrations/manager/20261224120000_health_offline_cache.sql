-- Transient 48h offline daily health summary cache (Manager PostgreSQL, Health module).
-- Composite primary key (credential_id, kind) allows future snapshot kinds without online PK rebuild.

CREATE TABLE IF NOT EXISTS health_offline_snapshots (
    credential_id  text NOT NULL CHECK (length(credential_id) BETWEEN 1 AND 128),
    kind           text NOT NULL DEFAULT 'summary' CHECK (kind IN ('summary')),
    device_name    text NOT NULL DEFAULT '',
    client_hint    text NOT NULL DEFAULT '',
    as_of          timestamptz NOT NULL,
    expires_at     timestamptz NOT NULL,
    time_zone      text NOT NULL DEFAULT '',
    window_days    integer NOT NULL CHECK (window_days BETWEEN 1 AND 90),
    metrics        jsonb NOT NULL CHECK (jsonb_typeof(metrics) = 'array'),
    rows_json      jsonb NOT NULL CHECK (jsonb_typeof(rows_json) = 'object'),
    payload_bytes  integer NOT NULL CHECK (payload_bytes BETWEEN 2 AND 262144),
    content_sha256 bytea NOT NULL,
    updated_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (credential_id, kind)
);

CREATE INDEX IF NOT EXISTS health_offline_snapshots_expires
    ON health_offline_snapshots (expires_at);
