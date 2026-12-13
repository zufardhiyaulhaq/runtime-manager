-- A change of record_servers alone does not wake the workers. It is written in
-- the middle of a move or another push. A worker that wakes then looks at the
-- running move and takes the cluster lock for a moment, so the next call of the
-- user could get 409. Every other change of a row moves rv or leaves
-- record_servers as it is.
DROP TRIGGER clusters_notify ON clusters;
CREATE TRIGGER clusters_notify AFTER INSERT OR DELETE ON clusters
    FOR EACH ROW EXECUTE FUNCTION notify_change();
CREATE TRIGGER clusters_notify_update AFTER UPDATE ON clusters
    FOR EACH ROW WHEN (OLD.rv <> NEW.rv OR OLD.record_servers = NEW.record_servers)
    EXECUTE FUNCTION notify_change();
