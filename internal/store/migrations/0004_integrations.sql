-- M4a: inventory flags, the event outbox and the sync status of sources.
ALTER TABLE clusters ADD COLUMN inventory_missing boolean NOT NULL DEFAULT false;
ALTER TABLE clusters ADD COLUMN inventory_note text NOT NULL DEFAULT '';

-- The outbox. A row is written in the same transaction as the change. The
-- leader fans each row out once (fanned_out), so an event whose transaction
-- commits late is never skipped.
CREATE TABLE events (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    seq          bigserial UNIQUE,
    type         text NOT NULL,
    subject_kind text NOT NULL,
    subject_key  text NOT NULL,
    at           timestamptz NOT NULL DEFAULT now(),
    data         jsonb NOT NULL DEFAULT '{}',
    fanned_out   boolean NOT NULL DEFAULT false
);
CREATE INDEX events_new ON events (seq) WHERE NOT fanned_out;

-- One row per event and sink, with its own retry state.
CREATE TABLE event_deliveries (
    event_id   uuid NOT NULL REFERENCES events (id) ON DELETE CASCADE,
    sink       text NOT NULL,
    state      text NOT NULL DEFAULT 'PENDING' CHECK (state IN ('PENDING', 'DELIVERED', 'DEAD')),
    attempts   int NOT NULL DEFAULT 0,
    next_at    timestamptz NOT NULL DEFAULT now(),
    last_error text NOT NULL DEFAULT '',
    PRIMARY KEY (event_id, sink)
);
CREATE INDEX event_deliveries_due ON event_deliveries (next_at) WHERE state = 'PENDING';

CREATE TABLE sync_status (
    kind            text NOT NULL CHECK (kind IN ('inventory', 'catalog')),
    name            text NOT NULL,
    revision        text NOT NULL DEFAULT '',
    error           text NOT NULL DEFAULT '',
    errors          jsonb NOT NULL DEFAULT '{}',
    last_attempt_at timestamptz,
    last_success_at timestamptz,
    PRIMARY KEY (kind, name)
);

-- Event triggers. Each builds data from named columns only: never
-- operations.params, instance values or any config column.

-- operation.<state>: a new Operation, or a change of its state. message can
-- hold ArgoCD's error text, so the event gets only its first 1000 characters.
CREATE FUNCTION operation_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO events (type, subject_kind, subject_key, data)
    VALUES ('operation.' || lower(NEW.state), 'operation', NEW.id::text,
        jsonb_build_object('id', NEW.id::text, 'kind', NEW.kind, 'cluster', NEW.cluster, 'instance', NEW.instance,
            'state', NEW.state, 'message', left(NEW.message, 1000), 'target_generation', NEW.target_generation,
            'actor', NEW.actor, 'path', '/v1/operations/' || NEW.id::text));
    RETURN NULL;
END;
$$;

CREATE TRIGGER operations_event_insert AFTER INSERT ON operations
    FOR EACH ROW EXECUTE FUNCTION operation_event();
CREATE TRIGGER operations_event_update AFTER UPDATE OF state ON operations
    FOR EACH ROW WHEN (OLD.state IS DISTINCT FROM NEW.state)
    EXECUTE FUNCTION operation_event();

-- cluster.onboarded (ONBOARDING -> READY), cluster.offboarded (-> OFFBOARDED)
-- and cluster.inventory_missing (false -> true).
CREATE FUNCTION cluster_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    path text := '/v1/clusters/' || NEW.name;
BEGIN
    IF OLD.state = 'ONBOARDING' AND NEW.state = 'READY' THEN
        INSERT INTO events (type, subject_kind, subject_key, data)
        VALUES ('cluster.onboarded', 'cluster', NEW.name,
            jsonb_build_object('name', NEW.name, 'env', NEW.env, 'state', NEW.state, 'path', path));
    END IF;
    IF OLD.state <> 'OFFBOARDED' AND NEW.state = 'OFFBOARDED' THEN
        INSERT INTO events (type, subject_kind, subject_key, data)
        VALUES ('cluster.offboarded', 'cluster', NEW.name,
            jsonb_build_object('name', NEW.name, 'env', NEW.env, 'state', NEW.state, 'path', path));
    END IF;
    IF NOT OLD.inventory_missing AND NEW.inventory_missing THEN
        INSERT INTO events (type, subject_kind, subject_key, data)
        VALUES ('cluster.inventory_missing', 'cluster', NEW.name,
            jsonb_build_object('name', NEW.name, 'inventory', NEW.inventory_source, 'path', path));
    END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER clusters_event AFTER UPDATE OF state, inventory_missing ON clusters
    FOR EACH ROW WHEN (OLD.state IS DISTINCT FROM NEW.state OR OLD.inventory_missing IS DISTINCT FROM NEW.inventory_missing)
    EXECUTE FUNCTION cluster_event();

-- instance.health_changed.
CREATE FUNCTION instance_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO events (type, subject_kind, subject_key, data)
    VALUES ('instance.health_changed', 'instance', NEW.cluster || '/' || NEW.instance,
        jsonb_build_object('cluster', NEW.cluster, 'instance', NEW.instance, 'health', NEW.health,
            'previous_health', OLD.health, 'state', NEW.state, 'generation', NEW.generation,
            'path', '/v1/clusters/' || NEW.cluster || '/instances/' || NEW.instance));
    RETURN NULL;
END;
$$;

CREATE TRIGGER instances_event AFTER UPDATE OF health ON instances
    FOR EACH ROW WHEN (OLD.health IS DISTINCT FROM NEW.health)
    EXECUTE FUNCTION instance_event();

-- breaker.tripped (tripped_at set) and breaker.reset (tripped_at cleared).
CREATE FUNCTION breaker_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO events (type, subject_kind, subject_key, data)
    VALUES (CASE WHEN NEW.delete_breaker_tripped_at IS NULL THEN 'breaker.reset' ELSE 'breaker.tripped' END,
        'argocd_instance', NEW.name,
        jsonb_build_object('argocd_instance', NEW.name, 'message', NEW.delete_breaker_message,
            'path', '/v1/argocd-instances/' || NEW.name));
    RETURN NULL;
END;
$$;

CREATE TRIGGER argocd_instances_event AFTER UPDATE OF delete_breaker_tripped_at ON argocd_instances
    FOR EACH ROW WHEN ((OLD.delete_breaker_tripped_at IS NULL) <> (NEW.delete_breaker_tripped_at IS NULL))
    EXECUTE FUNCTION breaker_event();

-- orphan.found: a new orphan row. An upsert that only updates last_seen does
-- not fire an AFTER INSERT trigger.
CREATE FUNCTION orphan_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO events (type, subject_kind, subject_key, data)
    VALUES ('orphan.found', 'orphan', NEW.argocd_instance || '/' || NEW.project || '/' || NEW.name,
        jsonb_build_object('argocd_instance', NEW.argocd_instance, 'cluster', NEW.cluster, 'project', NEW.project,
            'name', NEW.name, 'path', '/v1/orphans?cluster=' || NEW.cluster));
    RETURN NULL;
END;
$$;

CREATE TRIGGER orphans_event AFTER INSERT ON orphans
    FOR EACH ROW EXECUTE FUNCTION orphan_event();
