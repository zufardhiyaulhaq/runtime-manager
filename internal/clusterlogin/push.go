package clusterlogin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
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

// Push writes the record of cl, with login cfg at server, to ArgoCD and removes
// the other records with its name (plan decisions D11 and D12):
//
//  1. List the records at server. One with another name: ErrServerTaken.
//  2. Create the record: with upsert when the record at that server is ours, a
//     plain create when there is none. ArgoCD checks the server first; if the
//     create fails, the error is returned and nothing else was sent.
//  3. List the records named cl.Name and delete, by server, every one not
//     at server.
//
// The records of an adopted cluster are not ours: Push sends nothing and
// returns the error of CheckOwner.
//
// stale lists the servers whose records could not be deleted, and err is the
// first delete error. Applications are never touched. server is trimmed first
// (TrimServer), as ArgoCD stores it.
func Push(ctx context.Context, c *argocd.Client, cl store.Cluster, server string, cfg api.ClusterConfig) (stale []string, err error) {
	if err := CheckOwner(cl); err != nil {
		return nil, err
	}
	return push(ctx, c, api.Cluster{Name: cl.Name, Server: server, Config: cfg}, nil, nil)
}

// ErrSave means Mine.Save failed. The database is the problem, not ArgoCD.
var ErrSave = errors.New("save the servers of our ArgoCD records")

// Mine is what an onboarding knows about its own ArgoCD records.
type Mine struct {
	// Servers are the servers at which this onboarding made, or may have
	// made, a record. A record with the cluster's name at any other server is
	// someone else's.
	Servers []string
	// Save stores a new value of Servers. CheckNew and PushNew call it when
	// Servers changes, and before the create is sent.
	Save func(servers []string) error
}

func (m *Mine) has(server string) bool { return slices.Contains(m.Servers, TrimServer(server)) }

func (m *Mine) set(servers []string) error {
	if slices.Equal(servers, m.Servers) {
		return nil
	}
	if err := m.Save(servers); err != nil {
		return fmt.Errorf("%w: %w", ErrSave, err)
	}
	m.Servers = servers
	return nil
}

// without returns m.Servers with server left out. It never changes m.Servers.
func (m *Mine) without(server string) []string {
	return slices.DeleteFunc(slices.Clone(m.Servers), func(s string) bool { return s == server })
}

// CheckNew refuses an onboarding of name at server that would touch a record
// that is not in mine. A record named name gives ErrNameTaken, also when it is
// at server; a record of another name at server gives ErrServerTaken. It
// writes nothing to ArgoCD.
//
// The list that shows such a record also shows which of our own records are
// really there. On a refusal, the servers without one leave mine, so an
// onboarding that has no record left does not block an adopt.
func CheckNew(ctx context.Context, c *argocd.Client, name, server string, mine *Mine) error {
	server = TrimServer(server)
	recs, err := c.ListClusters(ctx, "", "")
	if err != nil {
		return err
	}
	var there []string // our records that exist
	foreign, other := "", ""
	for _, r := range recs {
		switch {
		case r.Name == name && mine.has(r.Server):
			there = append(there, TrimServer(r.Server))
		case r.Name == name && foreign == "":
			foreign = r.Server
		case r.Name != name && TrimServer(r.Server) == server:
			other = r.Name
		}
	}
	if foreign == "" && other == "" {
		return nil
	}
	left := slices.DeleteFunc(slices.Clone(mine.Servers), func(s string) bool { return !slices.Contains(there, s) })
	if err := mine.set(left); err != nil {
		return err
	}
	if foreign != "" {
		return nameTaken(name, foreign, there)
	}
	return serverTaken(other)
}

// nameTaken says what to do about the record of name at server. there are our
// own records of name: an adopt cannot work while one exists.
func nameTaken(name, server string, there []string) error {
	if len(there) > 0 {
		return fmt.Errorf("%w: ArgoCD has a record named %s at %s that runtime-manager cannot prove it made, and one from this onboarding at %s: delete one of them in ArgoCD, then send the onboard call again", ErrNameTaken, name, server, strings.Join(there, ", "))
	}
	return fmt.Errorf("%w: ArgoCD already has a record named %s at %s, and onboarding does not replace or delete a record it cannot prove it made: adopt it with POST /v1/clusters/%s:adopt, or delete it in ArgoCD first", ErrNameTaken, name, server, name)
}

func serverTaken(name string) error { return fmt.Errorf("%w as %s", ErrServerTaken, name) }

// PushNew is Push for onboarding. It makes the checks of CheckNew first, and it
// replaces and deletes only records at mine.Servers.
//
// next.Server joins mine before the create is sent, so a record that ArgoCD
// saved is ours even when its answer, or this process, got lost. It leaves
// mine again only when it is certain that ArgoCD has no record of ours there.
// When PushNew succeeds, next.Server is the only one left. After ErrCleanup
// the records that are still there stay in mine, so a retry at any of them
// works.
func PushNew(ctx context.Context, c *argocd.Client, next api.Cluster, mine *Mine) error {
	next.Server = TrimServer(next.Server)
	if err := CheckNew(ctx, c, next.Name, next.Server, mine); err != nil {
		return err
	}
	known := mine.has(next.Server)
	sent, plain := false, false
	// push asks which records are ours as they were before the create.
	before := &Mine{Servers: mine.Servers}
	stale, err := push(ctx, c, next, before.has, func(upsert bool) error {
		if !known {
			if err := mine.set(append(slices.Clone(mine.Servers), next.Server)); err != nil {
				return err
			}
		}
		sent, plain = true, !upsert
		return nil
	})
	after := mine.Servers
	var ae *argocd.Error
	switch {
	case !sent:
		return err
	case err == nil || (errors.Is(err, ErrCleanup) && len(stale) > 0):
		after = append([]string{next.Server}, stale...)
	case errors.Is(err, ErrCleanup):
		// The records could not be listed: all may be there.
	case plain && errors.As(err, &ae) && ae.Refused():
		// There was no record right before, and ArgoCD made none. One that is
		// there now is someone else's, also at a server that was in mine.
		after = mine.without(next.Server)
	case noRecord(ctx, c, next):
		after = mine.without(next.Server)
	}
	// mine is now larger than needed at worst, which is safe for a retry.
	return errors.Join(err, mine.set(after))
}

// noRecord reports whether ArgoCD shows that it has no record of next. A list
// that fails shows nothing.
func noRecord(ctx context.Context, c *argocd.Client, next api.Cluster) bool {
	at, err := c.ListClusters(ctx, "", next.Server)
	if err != nil {
		return false
	}
	return !slices.ContainsFunc(at, func(r api.Cluster) bool { return r.Name == next.Name && TrimServer(r.Server) == next.Server })
}

// push is Push. ours, when set, limits the upsert of step 2 and the deletes of
// step 3 to the servers it accepts. before, when set, runs right before the
// create is sent, and gets whether it is an upsert; its error stops the push.
func push(ctx context.Context, c *argocd.Client, next api.Cluster, ours func(server string) bool, before func(upsert bool) error) (stale []string, err error) {
	next.Server = TrimServer(next.Server)
	at, err := c.ListClusters(ctx, "", next.Server)
	if err != nil {
		return nil, err
	}
	upsert := false
	for _, r := range at {
		if r.Name != next.Name {
			return nil, serverTaken(r.Name)
		}
		if ours != nil && !ours(next.Server) {
			return nil, nameTaken(r.Name, r.Server, nil)
		}
		upsert = true
	}
	if before != nil {
		if err := before(upsert); err != nil {
			return nil, err
		}
	}
	if _, err := c.CreateCluster(ctx, next, upsert); err != nil {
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
