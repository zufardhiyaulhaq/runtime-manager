-- A cluster has labels, and no other field for such facts. env and provider become
-- labels. A label that is there already wins: it is what the selectors matched.
UPDATE clusters SET labels = CASE WHEN env <> '' THEN jsonb_build_object('env', env) ELSE '{}' END
    || CASE WHEN provider <> '' THEN jsonb_build_object('provider', provider) ELSE '{}' END
    || labels
    WHERE env <> '' OR provider <> '';

-- cluster_event is the one of migration 0006, with labels in place of env.
CREATE OR REPLACE FUNCTION cluster_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    path text := '/v1/clusters/' || NEW.name;
BEGIN
    IF OLD.state = 'ONBOARDING' AND NEW.state = 'READY' THEN
        INSERT INTO events (type, subject_kind, subject_key, data)
        VALUES (CASE NEW.origin WHEN 'adopted' THEN 'cluster.adopted' ELSE 'cluster.onboarded' END, 'cluster', NEW.name,
            jsonb_build_object('name', NEW.name, 'labels', NEW.labels, 'state', NEW.state, 'origin', NEW.origin, 'path', path));
    END IF;
    IF OLD.state <> 'OFFBOARDED' AND NEW.state = 'OFFBOARDED' THEN
        INSERT INTO events (type, subject_kind, subject_key, data)
        VALUES (CASE NEW.origin WHEN 'adopted' THEN 'cluster.released' ELSE 'cluster.offboarded' END, 'cluster', NEW.name,
            jsonb_build_object('name', NEW.name, 'labels', NEW.labels, 'state', NEW.state, 'origin', NEW.origin, 'path', path));
    END IF;
    IF NOT OLD.inventory_missing AND NEW.inventory_missing THEN
        INSERT INTO events (type, subject_kind, subject_key, data)
        VALUES ('cluster.inventory_missing', 'cluster', NEW.name,
            jsonb_build_object('name', NEW.name, 'inventory', NEW.inventory_source, 'origin', NEW.origin, 'path', path));
    END IF;
    RETURN NULL;
END;
$$;

-- access_provider: an inventory gives the kubeconfigs now.
ALTER TABLE clusters DROP COLUMN env, DROP COLUMN provider, DROP COLUMN access_provider;

-- Inventories that an admin adds through the API. The ones of the server config are
-- not here. token_ref points into credentials; '' means no token. rv comes from a
-- sequence, as in catalog_sources, so it never comes back.
CREATE SEQUENCE inventories_rv;
CREATE TABLE inventories (
    name             text PRIMARY KEY,
    url              text NOT NULL,
    interval_seconds integer NOT NULL DEFAULT 3600,
    token_ref        text NOT NULL DEFAULT '',
    rv               bigint NOT NULL DEFAULT nextval('inventories_rv'),
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now()
);

-- Tell the leader to compare its re-read loops with the table.
CREATE FUNCTION notify_inventories() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('runtime_manager', 'inventories');
    RETURN NULL;
END;
$$;

CREATE TRIGGER inventories_notify AFTER INSERT OR UPDATE OR DELETE ON inventories
    FOR EACH ROW EXECUTE FUNCTION notify_inventories();
