-- +goose Up
CREATE TABLE vfs_managed_scopes (
    scope_key TEXT PRIMARY KEY,
    namespace TEXT NOT NULL,
    workspace_id TEXT NOT NULL,
    root_path TEXT NOT NULL UNIQUE,
    inventory_revision BIGINT NOT NULL DEFAULT 1 CHECK (inventory_revision > 0),
    UNIQUE(namespace, workspace_id)
);
CREATE TABLE vfs_managed_documents (
    handle TEXT PRIMARY KEY,
    scope_key TEXT NOT NULL REFERENCES vfs_managed_scopes(scope_key),
    node_id UUID UNIQUE REFERENCES vfs_nodes(id) ON DELETE SET NULL,
    path TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('raw', 'artifact')),
    revision BIGINT NOT NULL CHECK (revision > 0),
    checksum TEXT NOT NULL,
    total_bytes BIGINT NOT NULL CHECK (total_bytes >= 0)
);
CREATE UNIQUE INDEX vfs_managed_live_path ON vfs_managed_documents(scope_key, path) WHERE node_id IS NOT NULL;
CREATE TABLE vfs_managed_receipts (
    scope_key TEXT NOT NULL REFERENCES vfs_managed_scopes(scope_key),
    mutation_id TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    receipt JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(scope_key, mutation_id)
);
CREATE TABLE vfs_managed_resources (
    scope_key TEXT NOT NULL REFERENCES vfs_managed_scopes(scope_key),
    resource TEXT NOT NULL,
    fence BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY(scope_key, resource)
);
CREATE TABLE vfs_managed_lease_requests (
    scope_key TEXT NOT NULL REFERENCES vfs_managed_scopes(scope_key),
    lease_request_id TEXT NOT NULL,
    resource TEXT NOT NULL,
    holder TEXT NOT NULL,
    operation_id TEXT NOT NULL,
    priority INTEGER NOT NULL CHECK (priority IN (0, 1)),
    role TEXT NOT NULL CHECK (role IN ('retrieval','outbox','lifecycle')),
    request_hash TEXT NOT NULL,
    sequence BIGSERIAL NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('queued', 'granted', 'lost', 'released')),
    fence BIGINT,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY(scope_key, lease_request_id),
    FOREIGN KEY(scope_key, resource) REFERENCES vfs_managed_resources(scope_key, resource)
);
CREATE INDEX vfs_managed_queue ON vfs_managed_lease_requests(scope_key,resource,state,priority,sequence);
CREATE UNIQUE INDEX vfs_managed_one_grant ON vfs_managed_lease_requests(scope_key,resource) WHERE state='granted';

-- Guard even workers and legacy repository calls that predate the managed API.
-- +goose StatementBegin
CREATE FUNCTION vfs_guard_managed_nodes() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE allowed TEXT := current_setting('ffs.managed_scope', true); candidate RECORD;
BEGIN
    FOR candidate IN SELECT scope_key, root_path FROM vfs_managed_scopes LOOP
        IF candidate.scope_key IS DISTINCT FROM allowed THEN
            IF TG_OP <> 'INSERT' AND (
                OLD.absolute_path = candidate.root_path OR
                starts_with(OLD.absolute_path, candidate.root_path || '/') OR
                ((TG_OP = 'DELETE' OR NEW.absolute_path IS DISTINCT FROM OLD.absolute_path) AND
                 (OLD.absolute_path = '/' OR starts_with(candidate.root_path, OLD.absolute_path || '/')))
            ) THEN
                RAISE EXCEPTION 'managed namespace requires structured access' USING ERRCODE='42501';
            END IF;
            IF TG_OP <> 'DELETE' AND (NEW.absolute_path = candidate.root_path OR starts_with(NEW.absolute_path, candidate.root_path || '/')) THEN
                RAISE EXCEPTION 'managed namespace requires structured access' USING ERRCODE='42501';
            END IF;
        END IF;
    END LOOP;
    IF TG_OP='DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER vfs_managed_node_guard BEFORE INSERT OR UPDATE OR DELETE ON vfs_nodes FOR EACH ROW EXECUTE FUNCTION vfs_guard_managed_nodes();

-- +goose Down
-- Downgrade fails closed while managed data/scopes exist: rollback must never
-- reopen managed RAW to legacy commands. Explicit migration of data is separate.
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM vfs_managed_scopes) THEN
  RAISE EXCEPTION 'cannot remove managed guards while registered scopes exist';
 END IF;
END $$;
-- +goose StatementEnd
DROP TRIGGER vfs_managed_node_guard ON vfs_nodes;
DROP FUNCTION vfs_guard_managed_nodes();
DROP TABLE vfs_managed_lease_requests;
DROP TABLE vfs_managed_resources;
DROP TABLE vfs_managed_receipts;
DROP TABLE vfs_managed_documents;
DROP TABLE vfs_managed_scopes;
