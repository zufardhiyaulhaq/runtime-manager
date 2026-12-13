package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// InClusterServer is the address every ArgoCD uses for the cluster it runs in.
// It means a different cluster in each ArgoCD instance.
const InClusterServer = "https://kubernetes.default.svc"

// ServerUsedError says that a live cluster uses an API server already. One API
// server belongs to one live cluster: 2 of them would share what runtime-manager
// makes on it. Callers map it to 409.
type ServerUsedError struct {
	Server, Cluster, ArgoCDInstance string
}

func (e *ServerUsedError) Error() string {
	return fmt.Sprintf("server %s is already used by cluster %s of ArgoCD instance %s", e.Server, e.Cluster, e.ArgoCDInstance)
}

// ServerUse is a server (no trailing '/') that a cluster uses, or that a
// RUNNING endpoint change moves it to.
type ServerUse struct {
	Server         string `db:"server"`
	Cluster        string `db:"cluster"`
	ArgoCDInstance string `db:"argocd_instance"`
	// NoRecord is Cluster.MadeNoRecord: the cluster has the server only while
	// its onboarding runs.
	NoRecord bool `db:"no_record"`
}

// blocks reports whether u stops another cluster, name of ArgoCD instance
// instance, from using server.
func (u ServerUse) blocks(name, instance, server string) bool {
	return u.Server == server && u.Cluster != name && (server != InClusterServer || u.ArgoCDInstance == instance)
}

// ServerUsed returns a *ServerUsedError when uses show that cluster name of an
// ArgoCD instance cannot use server (no trailing '/'). An onboarding that made
// no record does not count here. Tx.CheckServer also sees one that runs now, so
// call that where the server is taken.
func ServerUsed(uses []ServerUse, name, instance, server string) error {
	for _, u := range uses {
		if !u.NoRecord && u.blocks(name, instance, server) {
			return &ServerUsedError{Server: server, Cluster: u.Cluster, ArgoCDInstance: u.ArgoCDInstance}
		}
	}
	return nil
}

// serverUsesSQL lists every ServerUse. It is one statement, so a move that ends
// at the same time is seen either as RUNNING or in its cluster row. The params
// of an endpoint change are {"to": ...}, or {"request": {"to": ...}} when it
// was gated.
const serverUsesSQL = `
	SELECT rtrim(argocd_endpoint->>'server', '/') AS server, name AS cluster, argocd_instance,
		state = 'ONBOARDING' AND origin = 'onboarded' AND record_servers = '{}' AS no_record
	FROM clusters WHERE state <> 'OFFBOARDED' AND argocd_endpoint->>'server' <> ''
	UNION ALL
	SELECT rtrim(coalesce(o.params#>>'{request,to,server}', o.params#>>'{to,server}'), '/'), c.name, c.argocd_instance, false
	FROM operations o JOIN clusters c ON c.name = o.cluster
	WHERE o.kind = 'update-endpoint' AND o.state = 'RUNNING' AND c.state <> 'OFFBOARDED'
		AND coalesce(o.params#>>'{request,to,server}', o.params#>>'{to,server}') <> ''
	ORDER BY cluster, server`

// ServerUses lists the servers that clusters use now, for ServerUsed.
func (s *Store) ServerUses(ctx context.Context) ([]ServerUse, error) {
	rows, err := s.pool.Query(ctx, serverUsesSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[ServerUse])
}

// serverLockClass is the first key of every server lock (0x726d7376, "rmsv").
const serverLockClass = 1919775606

// CheckServer returns a *ServerUsedError when cluster name of an ArgoCD instance
// cannot use server (no trailing '/'): another live cluster uses it, or moves to
// it now. Call it in the transaction that writes the cluster row or starts the
// move. It holds a lock on the server until that transaction ends, so of 2 calls
// for one server the second one sees what the first one wrote.
//
// The caller holds the cluster lock of name. An onboarding that made no record
// counts for as long as it runs, which its cluster lock shows.
func (t *Tx) CheckServer(name, instance, server string) error {
	if err := t.Exec(`SELECT pg_advisory_xact_lock($1, hashtext(current_schema() || '/' || $2))`, serverLockClass, server); err != nil {
		return err
	}
	rows, err := t.tx.Query(t.ctx, serverUsesSQL)
	if err != nil {
		return err
	}
	uses, err := pgx.CollectRows(rows, pgx.RowToStructByName[ServerUse])
	if err != nil {
		return err
	}
	if err := ServerUsed(uses, name, instance, server); err != nil {
		return err
	}
	for _, u := range uses {
		if !u.NoRecord || !u.blocks(name, instance, server) {
			continue
		}
		free, err := t.TryLockCluster(u.Cluster)
		if err != nil {
			return err
		}
		if !free {
			return &ServerUsedError{Server: server, Cluster: u.Cluster, ArgoCDInstance: u.ArgoCDInstance}
		}
	}
	return nil
}
