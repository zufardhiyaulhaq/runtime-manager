-- Catalog sources that an admin adds through the API. The ones of the server
-- config are not here. token_ref points into credentials; '' means no token.
CREATE TABLE catalog_sources (
    name             text PRIMARY KEY,
    type             text NOT NULL CHECK (type IN ('git', 'http')),
    url              text NOT NULL,
    branch           text NOT NULL DEFAULT '',
    path             text NOT NULL DEFAULT '',
    interval_seconds integer NOT NULL DEFAULT 300,
    token_ref        text NOT NULL DEFAULT '',
    rv               bigint NOT NULL DEFAULT 1,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now()
);

-- Tell the leader to compare its sync loops with the table. notify_change() is
-- not used: it would wake the worker of every ArgoCD instance.
CREATE FUNCTION notify_catalog_sources() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('runtime_manager', 'catalog-sources');
    RETURN NULL;
END;
$$;

CREATE TRIGGER catalog_sources_notify AFTER INSERT OR UPDATE OR DELETE ON catalog_sources
    FOR EACH ROW EXECUTE FUNCTION notify_catalog_sources();
