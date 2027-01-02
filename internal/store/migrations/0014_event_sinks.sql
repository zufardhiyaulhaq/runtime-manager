-- Approval is gone. A change that still waits for one ends, and a cancelled one
-- counts as a failed one. Both are old news, so they write no event.
ALTER TABLE operations DISABLE TRIGGER operations_event_update;
UPDATE operations SET state = 'FAILED', message = 'approval is removed; send the change again', finished_at = now(), updated_at = now()
    WHERE state = 'WAITING_APPROVAL';
UPDATE operations SET state = 'FAILED', message = 'cancelled before it started' WHERE state = 'CANCELLED';
ALTER TABLE operations ENABLE TRIGGER operations_event_update;

-- An approved change kept its request under "request", and a direct one keeps it at the
-- top. Now there is only the second form. An offboard reads its mode from here.
UPDATE operations SET params = (params - 'request' - 'rv') || (params->'request')
    WHERE state = 'RUNNING' AND jsonb_typeof(params->'request') = 'object';

-- operations.approval_ref, gate and gate_ref, the 2 old states in the check and the
-- index on them stay: version 0.8.0 needs them after a rollback.

-- What version 0.8.0 no longer reads.
DROP TABLE login_states;
ALTER TABLE sessions DROP COLUMN groups;
ALTER TABLE addons DROP COLUMN allow_freeform_values;

-- Event webhooks that an admin adds through the API. The sinks of the server config are
-- not here. types are prefixes of event types; none means every event. secret_ref points
-- into credentials. rv comes from a sequence, as in inventories, so it never comes back.
CREATE SEQUENCE event_sinks_rv;
CREATE TABLE event_sinks (
    name       text PRIMARY KEY,
    url        text NOT NULL,
    types      text[] NOT NULL DEFAULT '{}',
    secret_ref text NOT NULL,
    rv         bigint NOT NULL DEFAULT nextval('event_sinks_rv'),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Whose delivery it is: of a webhook of event_sinks, or of a sink of the config. Both can
-- have the same name. Version 0.8.0 knows only the config, so the default is right for it.
ALTER TABLE event_deliveries ADD COLUMN stored boolean NOT NULL DEFAULT false;
