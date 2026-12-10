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

// ErrCleanup means the new record was saved, but old records with the same
// name could not all be removed. Push wraps every error that comes after a
// successful create with it.
var ErrCleanup = errors.New("new record saved; old records not cleaned")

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
// first delete error. Applications are never touched.
func Push(ctx context.Context, c *argocd.Client, next api.Cluster) (stale []string, err error) {
	at, err := c.ListClusters(ctx, "", next.Server)
	if err != nil {
		return nil, err
	}
	upsert := false
	for _, r := range at {
		if r.Name != next.Name {
			return nil, fmt.Errorf("%w as %s", ErrServerTaken, r.Name)
		}
		upsert = true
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
		if r.Name != next.Name || r.Server == next.Server {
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
	switch {
	case len(stale) > 0:
		return fmt.Sprintf("new endpoint is live; old record at %s was not deleted; Applications report a duplicate name until it is gone", strings.Join(stale, ", "))
	case errors.Is(err, ErrCleanup):
		return fmt.Sprintf("new record is live; old records could not be checked: %v; Applications may report a duplicate name", err)
	}
	return ""
}
