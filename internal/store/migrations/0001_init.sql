-- Initial schema: spec section 6. Every object table carries rv (the ETag).

CREATE TABLE argocd_instances (
    name        text PRIMARY KEY,
    url         text NOT NULL,
    namespace   text NOT NULL DEFAULT 'argocd',
    token_ref   text NOT NULL DEFAULT '',
    status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'draining')),
    rv          bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE addons (
    name                  text PRIMARY KEY,
    category              text NOT NULL DEFAULT '',
    type                  text NOT NULL DEFAULT 'argocd-helm',
    target_namespace      text NOT NULL,
    depends_on            text[] NOT NULL DEFAULT '{}',
    allow_freeform_values boolean NOT NULL DEFAULT false,
    install_selector      text NOT NULL DEFAULT '',
    uninstall_policy      text NOT NULL DEFAULT 'cascade' CHECK (uninstall_policy IN ('cascade', 'orphan')),
    source                text NOT NULL DEFAULT 'api',
    rv                    bigint NOT NULL DEFAULT 1,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE addon_versions (
    addon            text NOT NULL REFERENCES addons (name),
    version          text NOT NULL,
    artifact         jsonb NOT NULL,
    default_values   jsonb NOT NULL DEFAULT '{}',
    values_schema    jsonb NOT NULL DEFAULT '{}',
    k8s_min          text NOT NULL DEFAULT '',
    k8s_max          text NOT NULL DEFAULT '',
    argocd           jsonb NOT NULL DEFAULT '{}',
    requires_secrets jsonb NOT NULL DEFAULT '[]',
    status           text NOT NULL DEFAULT 'available'
                     CHECK (status IN ('available', 'default', 'deprecated', 'blocked', 'missing')),
    rv               bigint NOT NULL DEFAULT 1,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (addon, version)
);
CREATE UNIQUE INDEX addon_versions_one_default ON addon_versions (addon) WHERE status = 'default';

CREATE TABLE overlays (
    addon      text NOT NULL REFERENCES addons (name),
    name       text NOT NULL,
    selector   text NOT NULL DEFAULT '',
    priority   integer NOT NULL DEFAULT 0,
    "values"   jsonb NOT NULL DEFAULT '{}',
    source     text NOT NULL DEFAULT 'api',
    rv         bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (addon, name)
);

CREATE TABLE clusters (
    name                   text PRIMARY KEY,
    env                    text NOT NULL DEFAULT '',
    provider               text NOT NULL DEFAULT '',
    labels                 jsonb NOT NULL DEFAULT '{}',
    argocd_instance        text NOT NULL REFERENCES argocd_instances (name),
    argocd_endpoint        jsonb NOT NULL DEFAULT '{}',
    auth_strategy          text NOT NULL,
    auth_config            jsonb NOT NULL DEFAULT '{}',
    access_provider        text NOT NULL DEFAULT 'inline',
    access_config          jsonb NOT NULL DEFAULT '{}',
    inventory_source       text NOT NULL DEFAULT 'builtin',
    state                  text NOT NULL DEFAULT 'ONBOARDING'
                           CHECK (state IN ('ONBOARDING', 'READY', 'OFFBOARDING', 'OFFBOARDED')),
    k8s_version            text NOT NULL DEFAULT '',
    k8s_version_checked_at timestamptz,
    rv                     bigint NOT NULL DEFAULT 1,
    created_at             timestamptz NOT NULL DEFAULT now(),
    updated_at             timestamptz NOT NULL DEFAULT now()
);

-- version has no foreign key: imported instances may run versions outside the catalog.
CREATE TABLE instances (
    cluster             text NOT NULL REFERENCES clusters (name),
    instance            text NOT NULL,
    addon               text NOT NULL REFERENCES addons (name),
    namespace           text NOT NULL,
    version             text NOT NULL,
    "values"            jsonb NOT NULL DEFAULT '{}',
    freeform            boolean NOT NULL DEFAULT false,
    desired             boolean NOT NULL DEFAULT true,
    management_mode     text NOT NULL DEFAULT 'MANAGED' CHECK (management_mode IN ('MANAGED', 'IMPORTED')),
    generation          bigint NOT NULL DEFAULT 1,
    observed_generation bigint NOT NULL DEFAULT 0,
    state               text NOT NULL DEFAULT 'PENDING',
    health              text NOT NULL DEFAULT '',
    last_error          text NOT NULL DEFAULT '',
    warnings            text[] NOT NULL DEFAULT '{}',
    rv                  bigint NOT NULL DEFAULT 1,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cluster, instance)
);
CREATE INDEX instances_addon ON instances (addon);

CREATE TABLE namespaces (
    cluster     text NOT NULL REFERENCES clusters (name),
    name        text NOT NULL,
    labels      jsonb NOT NULL DEFAULT '{}',
    annotations jsonb NOT NULL DEFAULT '{}',
    desired     boolean NOT NULL DEFAULT true,
    rv          bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cluster, name)
);

CREATE TABLE operations (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    kind              text NOT NULL,
    cluster           text NOT NULL,
    instance          text NOT NULL DEFAULT '',
    target_generation bigint NOT NULL DEFAULT 0,
    state             text NOT NULL DEFAULT 'RUNNING'
                      CHECK (state IN ('RUNNING', 'WAITING_APPROVAL', 'SUCCEEDED', 'FAILED', 'SUPERSEDED', 'CANCELLED')),
    approval_ref      text NOT NULL DEFAULT '',
    message           text NOT NULL DEFAULT '',
    actor             text NOT NULL DEFAULT '',
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    finished_at       timestamptz
);
CREATE INDEX operations_cluster_state ON operations (cluster, state);
CREATE INDEX operations_finished ON operations (finished_at) WHERE finished_at IS NOT NULL;

CREATE TABLE audit_log (
    id          bigserial PRIMARY KEY,
    at          timestamptz NOT NULL DEFAULT now(),
    actor       text NOT NULL,
    action      text NOT NULL,
    object_kind text NOT NULL,
    object_key  text NOT NULL,
    before      jsonb,
    after       jsonb
);
CREATE INDEX audit_log_object ON audit_log (object_kind, object_key);
CREATE INDEX audit_log_actor ON audit_log (actor);

CREATE TABLE sessions (
    id         text PRIMARY KEY,
    subject    text NOT NULL,
    groups     text[] NOT NULL DEFAULT '{}',
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE credentials (
    ref        text PRIMARY KEY,
    nonce      bytea NOT NULL,
    ciphertext bytea NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Wake the reconciler. The payload is the ArgoCD instance whose worker must
-- run, or '*' when every worker must run (catalog and instance-set changes).
CREATE FUNCTION notify_change() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    payload text := '*';
    cname   text;
BEGIN
    IF TG_TABLE_NAME = 'clusters' THEN
        payload := COALESCE(NEW.argocd_instance, OLD.argocd_instance);
    ELSIF TG_TABLE_NAME IN ('instances', 'namespaces') THEN
        IF TG_OP = 'DELETE' THEN cname := OLD.cluster; ELSE cname := NEW.cluster; END IF;
        SELECT argocd_instance INTO payload FROM clusters WHERE name = cname;
        payload := COALESCE(payload, '*');
    END IF;
    PERFORM pg_notify('runtime_manager', payload);
    RETURN NULL;
END;
$$;

CREATE TRIGGER instances_notify AFTER INSERT OR UPDATE OR DELETE ON instances
    FOR EACH ROW EXECUTE FUNCTION notify_change();
CREATE TRIGGER namespaces_notify AFTER INSERT OR UPDATE OR DELETE ON namespaces
    FOR EACH ROW EXECUTE FUNCTION notify_change();
CREATE TRIGGER clusters_notify AFTER INSERT OR UPDATE OR DELETE ON clusters
    FOR EACH ROW EXECUTE FUNCTION notify_change();
CREATE TRIGGER argocd_instances_notify AFTER INSERT OR UPDATE OR DELETE ON argocd_instances
    FOR EACH ROW EXECUTE FUNCTION notify_change();
CREATE TRIGGER addon_versions_notify AFTER INSERT OR UPDATE OR DELETE ON addon_versions
    FOR EACH ROW EXECUTE FUNCTION notify_change();
CREATE TRIGGER overlays_notify AFTER INSERT OR UPDATE OR DELETE ON overlays
    FOR EACH ROW EXECUTE FUNCTION notify_change();
