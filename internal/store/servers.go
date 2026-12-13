package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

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

// ServerUse is a server (no trailing '/') that a live cluster uses.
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

// serverUsesSQL lists every ServerUse: the server of each live cluster, the
// servers at which it has or may have an ArgoCD record, and the server that a
// running move goes to. A server can be there twice. It is one statement, so a move that ends
// at the same time is seen either as RUNNING or in its cluster row. The params
// of an endpoint change are {"to": ...}, or {"request": {"to": ...}} when it
// was gated.
const serverUsesSQL = `
	SELECT rtrim(argocd_endpoint->>'server', '/') AS server, name AS cluster, argocd_instance,
		state = 'ONBOARDING' AND origin = 'onboarded' AND record_servers = '{}' AS no_record
	FROM clusters WHERE state <> 'OFFBOARDED' AND argocd_endpoint->>'server' <> ''
	UNION ALL
	SELECT rtrim(r, '/'), name, argocd_instance, false
	FROM clusters, unnest(record_servers) AS r WHERE state <> 'OFFBOARDED'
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
	uses, err := t.serverUses()
	if err != nil {
		return err
	}
	if err := ServerUsed(uses, name, instance, server); err != nil {
		return err
	}
	return t.checkRunningOnboards(uses, name, instance, server)
}

func (t *Tx) serverUses() ([]ServerUse, error) {
	rows, err := t.tx.Query(t.ctx, serverUsesSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[ServerUse])
}

// checkRunningOnboards refuses the server when an onboarding in uses that made
// no record runs now, or finished after uses was read.
func (t *Tx) checkRunningOnboards(uses []ServerUse, name, instance, server string) error {
	locked := false
	for _, u := range uses {
		if !u.NoRecord || !u.blocks(name, instance, server) {
			continue
		}
		locked = true
		free, err := t.TryLockCluster(u.Cluster)
		if err != nil {
			return err
		}
		if !free {
			return &ServerUsedError{Server: server, Cluster: u.Cluster, ArgoCDInstance: u.ArgoCDInstance}
		}
	}
	if !locked {
		return nil
	}
	// None of them runs now. This transaction has their locks, so what it
	// reads now stays true until it ends.
	uses, err := t.serverUses()
	if err != nil {
		return err
	}
	return ServerUsed(uses, name, instance, server)
}

// SharedServer says which other live cluster uses an API server of c, or ""
// when none does. Databases from before CheckServer can hold such clusters, and
// they can log in with one token, so a caller that would delete a login of c on
// the cluster must keep it. A read that fails counts as shared: the text says
// so.
func (s *Store) SharedServer(ctx context.Context, c Cluster) string {
	uses, err := s.ServerUses(ctx)
	if err != nil {
		return fmt.Sprintf("cannot read whether another cluster uses the same API server: %v", err)
	}
	for _, server := range append([]string{strings.TrimRight(c.Endpoint.Server, "/")}, c.RecordServers...) {
		var used *ServerUsedError
		if errors.As(ServerUsed(uses, c.Name, c.ArgoCDInstance, server), &used) {
			return fmt.Sprintf("cluster %s of ArgoCD instance %s uses the same API server", used.Cluster, used.ArgoCDInstance)
		}
	}
	return ""
}

// FormerClusters names the OFFBOARDED clusters whose last API server is the one
// of c. What runtime-manager made there for one of them can be left: an
// offboard keeps it while another cluster shares the server.
func (s *Store) FormerClusters(ctx context.Context, c Cluster) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT name FROM clusters WHERE state = 'OFFBOARDED' AND name <> $1
		AND rtrim(argocd_endpoint->>'server', '/') = $2 AND ($2 <> $3 OR argocd_instance = $4) ORDER BY name`,
		c.Name, strings.TrimRight(c.Endpoint.Server, "/"), InClusterServer, c.ArgoCDInstance)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
