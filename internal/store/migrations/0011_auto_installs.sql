-- auto_install_since is set when an onboarded cluster becomes READY, and empty again
-- when its automatic installs (install_selector) were tried. So a crash in between
-- loses nothing. It is empty in every row that is there: nothing is installed on them.
ALTER TABLE clusters ADD COLUMN auto_install_since timestamptz;

-- auto_install_errors is a list of {addon, error, at}: the installs that failed.
ALTER TABLE clusters ADD COLUMN auto_install_errors jsonb NOT NULL DEFAULT '[]';

-- Both belong to one life of a READY cluster. A trigger empties them, because an older
-- build does not know them when it offboards a cluster or onboards the name again.
CREATE FUNCTION clear_auto_installs() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.auto_install_since := NULL;
    NEW.auto_install_errors := '[]';
    RETURN NEW;
END;
$$;

CREATE TRIGGER clusters_clear_auto_installs BEFORE UPDATE OF state ON clusters
    FOR EACH ROW WHEN (NEW.state <> 'READY') EXECUTE FUNCTION clear_auto_installs();
