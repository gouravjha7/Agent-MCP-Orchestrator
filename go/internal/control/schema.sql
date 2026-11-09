CREATE TABLE IF NOT EXISTS runs (
  id TEXT PRIMARY KEY,
  tenant_id TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  request_hash TEXT NOT NULL,
  topic TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'ACCEPTED',
  max_model_requests INTEGER NOT NULL CHECK (max_model_requests BETWEEN 1 AND 10),
  model_requests INTEGER NOT NULL DEFAULT 0,
  approval_timeout_seconds INTEGER NOT NULL,
  cancelled BOOLEAN NOT NULL DEFAULT FALSE,
  artifact_key TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  version BIGINT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(tenant_id, idempotency_key)
);
CREATE TABLE IF NOT EXISTS commands (
  id TEXT PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id),
  kind TEXT NOT NULL, payload JSONB NOT NULL,
  delivered BOOLEAN NOT NULL DEFAULT FALSE,
  next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), attempts INTEGER NOT NULL DEFAULT 0,
  UNIQUE(run_id,kind)
);
CREATE TABLE IF NOT EXISTS operations (
  id TEXT PRIMARY KEY, run_id TEXT UNIQUE NOT NULL REFERENCES runs(id),
  action_digest TEXT NOT NULL, content TEXT NOT NULL, content_sha256 TEXT NOT NULL,
  artifact_key TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'PROPOSED',
  approval TEXT NOT NULL DEFAULT 'pending', expires_at TIMESTAMPTZ NOT NULL,
  completed_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS model_attempts (
  run_id TEXT NOT NULL REFERENCES runs(id), turn_id TEXT NOT NULL, attempt_id TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), PRIMARY KEY(run_id,turn_id,attempt_id)
);
CREATE TABLE IF NOT EXISTS model_turns (
  run_id TEXT NOT NULL REFERENCES runs(id), turn_id TEXT NOT NULL, result JSONB NOT NULL,
  PRIMARY KEY(run_id,turn_id)
);
CREATE TABLE IF NOT EXISTS events (
  id TEXT PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id), sequence BIGINT NOT NULL,
  type TEXT NOT NULL, payload JSONB NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  published BOOLEAN NOT NULL DEFAULT FALSE, next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(run_id,sequence)
);
CREATE INDEX IF NOT EXISTS commands_pending ON commands(next_attempt_at) WHERE NOT delivered;
CREATE INDEX IF NOT EXISTS events_pending ON events(next_attempt_at) WHERE NOT published;

-- Additive registry schema: existing run/history data is preserved.
CREATE TABLE IF NOT EXISTS registrations (
  id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('mcp','a2a')),
  name TEXT NOT NULL, endpoint TEXT NOT NULL, credential_ref TEXT NOT NULL DEFAULT '',
  tags JSONB NOT NULL DEFAULT '[]', requested_protocol_version TEXT NOT NULL DEFAULT '',
  config_hash TEXT NOT NULL, enabled BOOLEAN NOT NULL DEFAULT TRUE,
  status TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','READY','ERROR')),
  snapshot_digest TEXT NOT NULL DEFAULT '', generation BIGINT NOT NULL DEFAULT 1,
  last_error TEXT NOT NULL DEFAULT '', discovered_at TIMESTAMPTZ,
  next_refresh_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(tenant_id,kind,name), UNIQUE(tenant_id,kind,endpoint)
);
CREATE TABLE IF NOT EXISTS registration_snapshots (
  registration_id TEXT NOT NULL REFERENCES registrations(id),
  digest TEXT NOT NULL, metadata JSONB NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), PRIMARY KEY(registration_id,digest)
);
CREATE TABLE IF NOT EXISTS registration_events (
  id TEXT PRIMARY KEY, registration_id TEXT NOT NULL REFERENCES registrations(id),
  tenant_id TEXT NOT NULL, type TEXT NOT NULL, details JSONB NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS registrations_refresh ON registrations(next_refresh_at) WHERE enabled;
CREATE INDEX IF NOT EXISTS registration_events_lookup ON registration_events(tenant_id,registration_id,created_at);

CREATE TABLE IF NOT EXISTS capability_operations (
 operation_id TEXT PRIMARY KEY REFERENCES operations(id),
 registration_id TEXT NOT NULL REFERENCES registrations(id),
 kind TEXT NOT NULL CHECK(kind IN ('mcp','a2a')),
 capability_id TEXT NOT NULL, snapshot_digest TEXT NOT NULL,
 arguments JSONB NOT NULL, outcome TEXT NOT NULL DEFAULT '',
 result JSONB, error_code TEXT NOT NULL DEFAULT ''
);
