package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
)

// InClusterServer is the address every ArgoCD uses for the cluster it runs in.
// It means a different cluster in each ArgoCD instance.
const InClusterServer = "https://kubernetes.default.svc"

// ServerUsedError says that a live cluster uses an API server already. One API
// server belongs to one live cluster: 2 of them would share what runtime-manager
// makes on it. Callers map it to 409.
type ServerUsedError struct {
	Server, Cluster, ArgoCDInstance string
	// why says why the cluster has the server, and what ends that. It is empty for
	// the current server of a cluster that is not ONBOARDING.
	why string
}

func (e *ServerUsedError) Error() string {
	return fmt.Sprintf("server %s is already used by cluster %s of ArgoCD instance %s%s", validate.ShownURL(e.Server), e.Cluster, e.ArgoCDInstance, e.why)
}

// ServerUse is a server (no trailing '/') that a live cluster uses.
type ServerUse struct {
	Server         string `db:"server"`
	Cluster        string `db:"cluster"`
	ArgoCDInstance string `db:"argocd_instance"`
	// NoRecord is Cluster.MadeNoRecord: the cluster has the server only while
	// its onboarding runs.
	NoRecord bool `db:"no_record"`
	// State is the state of Cluster.
	State string `db:"state"`
	// Source says where the server is from: useCurrent, useMove or useRecord.
	Source string `db:"source"`
}

const (
	useCurrent = "current" // the server in the cluster row
	useMove    = "move"    // a running move goes to it
	useRecord  = "record"  // it is in record_servers
)

// usedError is the error for u, which blocks a cluster. uses tells whether Cluster
// has the server for a better reason too.
func (u ServerUse) usedError(uses []ServerUse) *ServerUsedError {
	e := &ServerUsedError{Server: u.Server, Cluster: u.Cluster, ArgoCDInstance: u.ArgoCDInstance}
	hasAt := func(server, source string) bool {
		return slices.ContainsFunc(uses, func(o ServerUse) bool {
			return o.Cluster == u.Cluster && o.Server == server && o.Source == source
		})
	}
	has := func(source string) bool { return hasAt(u.Server, source) }
	// An older build moved the cluster and did not store its current server. Then a
	// change that keeps this server can answer 409, and only the repair helps.
	oldList := slices.ContainsFunc(uses, func(o ServerUse) bool {
		return o.Cluster == u.Cluster && o.Source == useCurrent && !hasAt(o.Server, useRecord)
	})
	switch {
	case has(useCurrent) && u.State == ClusterOnboarding:
		// An onboarding or an adopt, which can also run now: the DELETE is then 409.
		e.why = fmt.Sprintf("; %s is still ONBOARDING: if you do not need it, remove it with DELETE /v1/clusters/%s", u.Cluster, u.Cluster)
	case has(useCurrent):
	case has(useMove):
		e.why = fmt.Sprintf("; an endpoint change of %s to this server runs now", u.Cluster)
	case u.State == ClusterOnboarding:
		e.why = fmt.Sprintf("; its onboarding did not finish, and it can have an ArgoCD record there: send the onboard call of %s again, or remove the cluster with DELETE /v1/clusters/%s; the server is free when one of them is done", u.Cluster, u.Cluster)
	case u.State == ClusterOffboarding:
		// Never an adopted cluster: it has no record_servers.
		e.why = fmt.Sprintf("; %s is being offboarded: the server is free when that ends; if its last offboard failed, send DELETE /v1/clusters/%s again", u.Cluster, u.Cluster)
	case oldList:
		e.why = fmt.Sprintf("; it is not the current server of %s, but the list of servers of %s (record_servers) has it and not the current one: docs/upgrading.md has the repair (record_servers)", u.Cluster, u.Cluster)
	default:
		// This change works for every login. The last_error of the cluster names more
		// calls (clusterlogin.Unused), but another error can be there in its place.
		e.why = fmt.Sprintf("; it is not the current server of %s, but %s can have an ArgoCD record there: to free it, send PATCH /v1/clusters/%s/argocd-endpoint with an empty argocd_endpoint", u.Cluster, u.Cluster, u.Cluster)
	}
	return e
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
			return u.usedError(uses)
		}
	}
	return nil
}

// serverUsesSQL lists every ServerUse: the server of each live cluster, the
// servers at which it has or may have an ArgoCD record, and the server that a
// running move goes to. So an old server whose record could not be deleted
// stays taken until it is, and after a clean move only the new one is. A server
// can be there twice. It is one statement, so a move that ends at the same time
// is seen either as RUNNING or in its cluster row. The params of an endpoint
// change are {"to": ...}, or {"request": {"to": ...}} when it was gated.
const serverUsesSQL = `
	SELECT rtrim(argocd_endpoint->>'server', '/') AS server, name AS cluster, argocd_instance,
		state = 'ONBOARDING' AND origin = 'onboarded' AND record_servers = '{}' AS no_record,
		state, 'current' AS source
	FROM clusters WHERE state <> 'OFFBOARDED' AND argocd_endpoint->>'server' <> ''
	UNION ALL
	SELECT rtrim(r, '/'), name, argocd_instance, false, state, 'record'
	FROM clusters, unnest(record_servers) AS r WHERE state <> 'OFFBOARDED'
	UNION ALL
	SELECT rtrim(coalesce(o.params#>>'{request,to,server}', o.params#>>'{to,server}'), '/'), c.name, c.argocd_instance, false, c.state, 'move'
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
// for one server the second one sees what the first one wrote. It is the last lock
// to take: see ShareArgoCDInstance for the order.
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
			return u.usedError(uses)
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
// they can log in with one token (see adapter.LoginInput.Shared). A read that
// fails counts as shared: the text says so. The text is a clause in the past
// tense, so it stays true in a message that is read later.
func (s *Store) SharedServer(ctx context.Context, c Cluster) string {
	uses, err := s.ServerUses(ctx)
	if err != nil {
		return fmt.Sprintf("runtime-manager could not read which clusters use the same API server (%v)", err)
	}
	for _, server := range append([]string{strings.TrimRight(c.Endpoint.Server, "/")}, c.RecordServers...) {
		var used *ServerUsedError
		if errors.As(ServerUsed(uses, c.Name, c.ArgoCDInstance, server), &used) {
			return fmt.Sprintf("cluster %s of ArgoCD instance %s used the same API server then", used.Cluster, used.ArgoCDInstance)
		}
	}
	return ""
}
