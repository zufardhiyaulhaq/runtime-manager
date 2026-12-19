// Package adopt finds the ArgoCD cluster records runtime-manager does not
// manage, decides which of them it can adopt, and adopts one (M7). The checks
// live here, in one place, so the list and the adopt call cannot disagree.
package adopt

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/argocd"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/instances"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	api "github.com/zufardhiyaulhaq/runtime-manager/pkg/argocd"
)

// Error is a failure with its HTTP status.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

func fail(status int, format string, a ...any) error {
	return &Error{Status: status, Msg: fmt.Sprintf(format, a...)}
}

// Candidate is one ArgoCD record, with the verdict. It holds no login and no
// labels: only what the list shows.
type Candidate struct {
	Name string `json:"name"`
	// Server is without a user, a query or a fragment (validate.ShownURL).
	Server          string `json:"server"`
	ServerVersion   string `json:"server_version"`
	ConnectionState string `json:"connection_state"`
	Adoptable       bool   `json:"adoptable"`
	Reason          string `json:"reason,omitempty"`
}

// Service reads ArgoCD records and checks them against runtime-manager's
// clusters.
type Service struct {
	Store     *store.Store
	Registry  adapter.ArgoCDRegistry
	NewArgoCD func(adapter.ArgoCDInstance) *argocd.Client
	// Instances gives the repos the AppProject of an adopted cluster accepts.
	Instances *instances.Service
}

// Record is one ArgoCD record found by name.
type Record struct {
	// Cluster is the record as ArgoCD returned it. It may hold login and
	// labels: callers inside runtime-manager only, never an API response.
	Cluster api.Cluster
	Candidate
}

// Unmanaged lists the records of an ArgoCD instance whose name no live
// runtime-manager cluster of that instance has, sorted by name and server. A
// record of someone else with the name of such a cluster is not in the list:
// its name is taken, so it cannot be adopted. The cluster's last_error names it.
func (s *Service) Unmanaged(ctx context.Context, instance string) ([]Candidate, error) {
	records, err := s.records(ctx, instance)
	if err != nil {
		return nil, err
	}
	v, err := s.view(ctx, instance, records, "")
	if err != nil {
		return nil, err
	}
	out := []Candidate{}
	for _, r := range records {
		if v.managed[r.Name] {
			continue
		}
		out = append(out, v.candidate(r))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Server < out[j].Server
	})
	return out, nil
}

// Find looks up the record named name in an ArgoCD instance and applies the
// same checks as Unmanaged. It returns 404 when no record has the name, and
// 409 when a live runtime-manager cluster of the instance already has it. The
// row of a half-done adopt of name does not count: the next call finishes it.
// An onboarding that made no record does not count either: it owns nothing.
// A record that fails a check is returned with Adoptable false.
func (s *Service) Find(ctx context.Context, instance, name string) (Record, error) {
	records, err := s.records(ctx, instance)
	if err != nil {
		return Record{}, err
	}
	v, err := s.view(ctx, instance, records, name)
	if err != nil {
		return Record{}, err
	}
	var found []api.Cluster
	for _, r := range records {
		if r.Name == name {
			found = append(found, r)
		}
	}
	switch {
	case v.managed[name]:
		return Record{}, fail(http.StatusConflict, "cluster %s is already managed", name)
	case len(found) == 0:
		return Record{}, fail(http.StatusNotFound, "ArgoCD instance %s has no cluster record named %s", instance, name)
	}
	return Record{Cluster: found[0], Candidate: v.candidate(found[0])}, nil
}

// records reads every cluster record of the instance, with one ArgoCD call.
func (s *Service) records(ctx context.Context, instance string) ([]api.Cluster, error) {
	resolved, err := s.Registry.Get(ctx, instance)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, fail(http.StatusNotFound, "ArgoCD instance %s not found", instance)
	case err != nil:
		return nil, fail(http.StatusUnprocessableEntity, "%v", err)
	}
	records, err := s.NewArgoCD(resolved).ListClusters(ctx, "", "")
	if err != nil {
		return nil, fail(http.StatusBadGateway, "ArgoCD cluster records: %v", err)
	}
	return records, nil
}

// view is what the checks need: the live runtime-manager clusters, read once.
type view struct {
	instance string
	uses     []store.ServerUse
	managed  map[string]bool // names of live clusters of this instance
	liveBy   map[string]store.Cluster
	named    map[string]int // ArgoCD records per name
}

// halfAdopted reports whether c is a cluster of instance whose adopt started
// and did not finish.
func halfAdopted(c store.Cluster, instance string) bool {
	return c.State == store.ClusterOnboarding && c.Origin == store.OriginAdopted && c.ArgoCDInstance == instance
}

// view reads the clusters. resume is the name whose half-done adopt does not
// count as live ("" for none).
func (s *Service) view(ctx context.Context, instance string, records []api.Cluster, resume string) (*view, error) {
	v := &view{instance: instance, managed: map[string]bool{}, liveBy: map[string]store.Cluster{}, named: map[string]int{}}
	p := store.Page{Limit: 500}
	for {
		items, next, err := s.Store.ListClusters(ctx, store.ClusterFilter{}, p)
		if err != nil {
			return nil, err
		}
		for _, c := range items {
			if c.State == store.ClusterOffboarded || c.MadeNoRecord() || (c.Name == resume && halfAdopted(c, instance)) {
				continue
			}
			v.liveBy[c.Name] = c
			if c.ArgoCDInstance == instance {
				v.managed[c.Name] = true
			}
		}
		if next == "" {
			break
		}
		p.Cursor = next
	}
	uses, err := s.Store.ServerUses(ctx)
	if err != nil {
		return nil, err
	}
	v.uses = uses
	for _, r := range records {
		v.named[r.Name]++
	}
	return v, nil
}

// candidate applies the checks to one record, in a fixed order, and returns
// the first failure as the reason.
func (v *view) candidate(r api.Cluster) Candidate {
	c := Candidate{Name: r.Name, Server: validate.ShownURL(r.Server), ServerVersion: r.Info.ServerVersion, ConnectionState: r.Info.ConnectionState.Status}
	c.Reason = v.reason(r)
	c.Adoptable = c.Reason == ""
	return c
}

func (v *view) reason(r api.Cluster) string {
	if !validate.DNSLabel(r.Name) {
		return fmt.Sprintf("the name %q is not a DNS label (a-z, 0-9, -; at most 63 characters)", r.Name)
	}
	if n := v.named[r.Name]; n > 1 {
		return fmt.Sprintf("ArgoCD has %d records named %s", n, r.Name)
	}
	if o, ok := v.liveBy[r.Name]; ok && o.ArgoCDInstance != v.instance {
		return fmt.Sprintf("cluster %s of ArgoCD instance %s already has this name", o.Name, o.ArgoCDInstance)
	}
	// The cluster would show its server to every viewer, and no call can change
	// the endpoint of an adopted one.
	if err := validate.HTTPURL(clusterlogin.TrimServer(r.Server)); err != nil {
		return "its server " + err.Error()
	}
	if err := store.ServerUsed(v.uses, r.Name, v.instance, clusterlogin.TrimServer(r.Server)); err != nil {
		return err.Error()
	}
	return ""
}
