CREATE TABLE IF NOT EXISTS a2a_tasks (
    id UUID PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    caller_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    operation_id TEXT NOT NULL,
    context_id TEXT NOT NULL,
    topic TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('submitted','working','completed','failed','canceled')),
    claim_token UUID,
    lease_expires_at TIMESTAMPTZ,
    completion_hash TEXT NOT NULL DEFAULT '',
    result JSONB,
    failure_code TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, caller_id, message_id),
    UNIQUE (tenant_id, caller_id, operation_id),
    CHECK (octet_length(topic) BETWEEN 1 AND 2048),
    CHECK (result IS NULL OR octet_length(result::text) <= 65536)
);
CREATE INDEX IF NOT EXISTS a2a_tasks_pending_lease ON a2a_tasks(tenant_id, lease_expires_at)
    WHERE state = 'working';
