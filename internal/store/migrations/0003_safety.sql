-- M3: approval, delete breaker, orphans and release name.
ALTER TABLE operations ADD COLUMN started_at timestamptz;
UPDATE operations SET started_at = created_at;
ALTER TABLE operations ADD COLUMN gate text NOT NULL DEFAULT '';
ALTER TABLE operations ADD COLUMN gate_ref text NOT NULL DEFAULT '';
CREATE INDEX operations_waiting ON operations (created_at) WHERE state = 'WAITING_APPROVAL';

ALTER TABLE instances ADD COLUMN release_name text NOT NULL DEFAULT '';

ALTER TABLE argocd_instances ADD COLUMN delete_breaker_tripped_at timestamptz;
ALTER TABLE argocd_instances ADD COLUMN delete_breaker_message text NOT NULL DEFAULT '';

CREATE TABLE orphans (
    argocd_instance text NOT NULL REFERENCES argocd_instances(name) ON DELETE CASCADE,
    cluster    text NOT NULL,
    project    text NOT NULL,
    name       text NOT NULL,
    first_seen timestamptz NOT NULL DEFAULT now(),
    last_seen  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (argocd_instance, project, name)
);

-- An approved Operation must wake the workers even when no row changed
-- (for example an endpoint change). notify_change() sends '*' for a table it
-- does not name, so every worker runs.
CREATE TRIGGER operations_started AFTER UPDATE OF state ON operations
    FOR EACH ROW WHEN (OLD.state = 'WAITING_APPROVAL' AND NEW.state = 'RUNNING')
    EXECUTE FUNCTION notify_change();
