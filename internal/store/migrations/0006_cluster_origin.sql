-- Where a cluster's ArgoCD record came from: runtime-manager made it
-- (onboarded) or it was already there (adopted).
ALTER TABLE clusters ADD COLUMN origin text NOT NULL DEFAULT 'onboarded'
    CHECK (origin IN ('onboarded', 'adopted'));

-- cluster.onboarded / cluster.adopted (ONBOARDING -> READY),
-- cluster.offboarded / cluster.released (-> OFFBOARDED) and
-- cluster.inventory_missing (false -> true). The type of the first two pairs
-- depends on origin. Every event carries origin.
CREATE OR REPLACE FUNCTION cluster_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    path text := '/v1/clusters/' || NEW.name;
BEGIN
    IF OLD.state = 'ONBOARDING' AND NEW.state = 'READY' THEN
        INSERT INTO events (type, subject_kind, subject_key, data)
        VALUES (CASE NEW.origin WHEN 'adopted' THEN 'cluster.adopted' ELSE 'cluster.onboarded' END, 'cluster', NEW.name,
            jsonb_build_object('name', NEW.name, 'env', NEW.env, 'state', NEW.state, 'origin', NEW.origin, 'path', path));
    END IF;
    IF OLD.state <> 'OFFBOARDED' AND NEW.state = 'OFFBOARDED' THEN
        INSERT INTO events (type, subject_kind, subject_key, data)
        VALUES (CASE NEW.origin WHEN 'adopted' THEN 'cluster.released' ELSE 'cluster.offboarded' END, 'cluster', NEW.name,
            jsonb_build_object('name', NEW.name, 'env', NEW.env, 'state', NEW.state, 'origin', NEW.origin, 'path', path));
    END IF;
    IF NOT OLD.inventory_missing AND NEW.inventory_missing THEN
        INSERT INTO events (type, subject_kind, subject_key, data)
        VALUES ('cluster.inventory_missing', 'cluster', NEW.name,
            jsonb_build_object('name', NEW.name, 'inventory', NEW.inventory_source, 'origin', NEW.origin, 'path', path));
    END IF;
    RETURN NULL;
END;
$$;
