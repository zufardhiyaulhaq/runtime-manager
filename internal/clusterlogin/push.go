package clusterlogin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// ErrServerTaken means another cluster name already has a record at the
// server. It is wrapped with that name; callers map it to 409.
var ErrServerTaken = errors.New("server already registered")

// ErrNameTaken means ArgoCD has a record with the cluster's name, at any
// server, and onboarding cannot prove that record is its own. Callers map it
// to 409.
var ErrNameTaken = errors.New("name already registered")

// TrimServer returns server without trailing '/'. ArgoCD stores a record's
// server this way, so every server we store, list or compare is trimmed too.
func TrimServer(server string) string { return strings.TrimRight(server, "/") }

// ErrCleanup means the new record was saved, but old records with the same
// name could not all be removed. Push wraps every error that comes after a
// successful create with it.
var ErrCleanup = errors.New("new record saved; old records not cleaned")

// notSaved marks an error that came before ArgoCD saved anything.
type notSaved struct{ error }

func (e notSaved) Unwrap() error { return e.error }

// NotSaved reports whether err from PushNew proves that this push made or
// changed no record. A caller that keeps the server as proof of ownership must
// drop it then.
func NotSaved(err error) bool {
	var n notSaved
	return errors.As(err, &n)
}

// Push writes next to ArgoCD and removes the other records with its name
// (plan decisions D11 and D12):
//
//  1. List the records at next.Server. One with another name: ErrServerTaken.
//  2. Create next: with upsert when the record at that server is ours, a
//     plain create when there is none. ArgoCD checks the server first; if the
//     create fails, the error is returned and nothing else was sent.
//  3. List the records named next.Name and delete, by server, every one not
//     at next.Server.
//
// stale lists the servers whose records could not be deleted, and err is the
// first delete error. Applications are never touched. next.Server is trimmed
// first (TrimServer), as ArgoCD stores it.
func Push(ctx context.Context, c *argocd.Client, next api.Cluster) (stale []string, err error) {
	return push(ctx, c, next, nil)
}

// CheckNew refuses an onboarding that would touch a record it cannot prove is
// its own. A record named name gives ErrNameTaken, also when it is at server;
// a record of another name at server gives ErrServerTaken. Only the record at
// prev is ours: the server an earlier failed attempt of this onboarding used
// ("" for none). It only reads.
func CheckNew(ctx context.Context, c *argocd.Client, name, server, prev string) error {
	server, prev = TrimServer(server), TrimServer(prev)
	recs, err := c.ListClusters(ctx, "", "")
	if err != nil {
		return err
	}
	for _, r := range recs {
		switch at := TrimServer(r.Server); {
		case r.Name == name && (prev == "" || at != prev):
			return nameTaken(name, r.Server)
		case r.Name != name && at == server:
			return serverTaken(r.Name)
		}
	}
	return nil
}

func nameTaken(name, server string) error {
	return fmt.Errorf("%w: ArgoCD already has a record named %s at %s, and onboarding does not replace or delete a record it cannot prove it made: adopt it with POST /v1/clusters/%s:adopt, or delete it in ArgoCD first", ErrNameTaken, name, server, name)
}

func serverTaken(name string) error { return fmt.Errorf("%w as %s", ErrServerTaken, name) }

// PushNew is Push for onboarding. It makes the checks of CheckNew first, so
// it never replaces or deletes a record it cannot prove is its own. The record
// at prev is ours: it is replaced when next has the same server, else step 3
// deletes it, and only it.
func PushNew(ctx context.Context, c *argocd.Client, next api.Cluster, prev string) (stale []string, err error) {
	if err := CheckNew(ctx, c, next.Name, next.Server, prev); err != nil {
		return nil, notSaved{err}
	}
	prev = TrimServer(prev)
	return push(ctx, c, next, func(server string) bool { return prev != "" && server == prev })
}

// push is Push; ours, when set, limits the upsert of step 2 and the deletes of
// step 3 to the servers it accepts.
func push(ctx context.Context, c *argocd.Client, next api.Cluster, ours func(server string) bool) (stale []string, err error) {
	next.Server = TrimServer(next.Server)
	at, err := c.ListClusters(ctx, "", next.Server)
	if err != nil {
		return nil, notSaved{err}
	}
	upsert := false
	for _, r := range at {
		if r.Name != next.Name {
			return nil, notSaved{serverTaken(r.Name)}
		}
		if ours != nil && !ours(next.Server) {
			return nil, notSaved{nameTaken(r.Name, r.Server)}
		}
		upsert = true
	}
	if _, err := c.CreateCluster(ctx, next, upsert); err != nil {
		// ArgoCD said no. After any other error it may have saved the record.
		var ae *argocd.Error
		if errors.Is(err, argocd.ErrTargetUnreachable) || (errors.As(err, &ae) && ae.Status < 500) {
			return nil, notSaved{err}
		}
		return nil, err
	}
	named, err := c.ListClusters(ctx, next.Name, "")
	if err != nil {
		return nil, fmt.Errorf("%w: list records named %s: %w", ErrCleanup, next.Name, err)
	}
	var first error
	for _, r := range named {
		// Check the name here too: never trust a list filter alone,
		// or a list that ignored it would delete other clusters' records.
		if r.Name != next.Name || r.Server == next.Server || (ours != nil && !ours(r.Server)) {
			continue
		}
		err := DeleteRecord(ctx, c, r.Server)
		if err == nil {
			continue
		}
		stale = append(stale, r.Server)
		if first == nil {
			first = fmt.Errorf("%w: delete record at %s: %w", ErrCleanup, r.Server, err)
		}
	}
	return stale, first
}

// DeleteRecord deletes the record at server. The status of a failed delete
// does not tell whether the record is gone: real ArgoCD answers 403 for a
// record that is already gone, and 404 for a path its gateway cannot route.
// So after any error the server is listed again, and the record counts as
// deleted only when it is no longer listed.
func DeleteRecord(ctx context.Context, c *argocd.Client, server string) error {
	derr := c.DeleteClusterByServer(ctx, server)
	if derr == nil {
		return nil
	}
	recs, err := c.ListClusters(ctx, "", server)
	if err != nil {
		return errors.Join(derr, err)
	}
	for _, r := range recs {
		if r.Server == server {
			return derr
		}
	}
	return nil
}

// LeftoverMessage is the cluster's last_error after a Push that saved the new
// record but left old records of the same name (decision D11). It is empty
// when nothing was left. Callers keep it on the cluster until a later push
// cleans up.
func LeftoverMessage(stale []string, err error) string {
	const remedy = "; PATCH argocd-endpoint (an empty argocd_endpoint is fine) to delete it"
	switch {
	case len(stale) > 0:
		return fmt.Sprintf("new endpoint is live; old record at %s was not deleted; Applications report a duplicate name until it is gone", strings.Join(stale, ", ")) + remedy
	case errors.Is(err, ErrCleanup):
		return fmt.Sprintf("new record is live; old records could not be checked: %v; Applications may report a duplicate name", err) + remedy
	}
	return ""
}
