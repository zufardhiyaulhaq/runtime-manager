package inventory

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/clusterlogin"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/validate"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// ErrTestBusy means that this replica already tests an inventory. A test keeps a
// whole list in memory, so there is one at a time.
var ErrTestBusy = errors.New("another test runs now; try again when it is done")

// UnreadableError is an inventory that could not be read. Its text is for the user.
type UnreadableError struct{ Err error }

func (e *UnreadableError) Error() string { return e.Err.Error() }
func (e *UnreadableError) Unwrap() error { return e.Err }

// Cluster is one cluster that an inventory has now.
type Cluster struct {
	Name          string            `json:"name"`
	Labels        map[string]string `json:"labels"`
	Server        string            `json:"server"`
	HasKubeconfig bool              `json:"has_kubeconfig"`
	// State is the state of the cluster here, "" when it is not here.
	State string `json:"state"`
	// Error is why an onboarding would refuse the entry.
	Error string `json:"error"`
}

// TestResult is what an inventory has now.
type TestResult struct {
	Clusters       int         `json:"clusters"`
	WithKubeconfig int         `json:"with_kubeconfig"`
	Errors         []TestError `json:"errors"`
	// Gone are the live clusters of this inventory that are not in the list.
	// After a re-read they are marked missing.
	Gone []string `json:"gone"`
}

// TestError is an entry that an onboarding would refuse.
type TestError struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

// read lists an inventory and checks each entry, by name. It asks for no
// kubeconfig.
func read(ctx context.Context, inv adapter.ClusterInventory) ([]Cluster, error) {
	list, err := inv.List(ctx)
	if err == nil {
		err = CheckNames(list)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &UnreadableError{errors.New(noPrefix(err))}
	}
	out := make([]Cluster, 0, len(list))
	for _, c := range list {
		row := Cluster{Name: c.Name, Labels: c.Labels, Server: clusterlogin.TrimServer(c.Endpoint.Server), HasKubeconfig: c.HasKubeconfig}
		if row.Labels == nil {
			row.Labels = map[string]string{}
		}
		err := check(c)
		if err == nil || row.Server != "" {
			if uerr := validate.Endpoint(row.Server, c.Endpoint.ProxyURL); uerr != nil {
				row.Server = "" // it can hold a login
				err = cmp.Or(err, error(errors.New("endpoint."+uerr.Error())))
			}
		}
		if !validate.DNSLabel(c.Name) {
			err = errors.New("the name must be a DNS label: lower case letters, digits and '-', at most 63")
		}
		if err != nil {
			row.Error = err.Error()
		}
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b Cluster) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

// Clusters reads the clusters that inventory name has now. An unknown inventory is
// ErrUnknown, and one that cannot be read is an *UnreadableError.
func (s *Service) Clusters(ctx context.Context, name string) ([]Cluster, error) {
	inv, g, err := s.lookup(ctx, name)
	if err != nil {
		if g != nil {
			err = &UnreadableError{err}
		}
		return nil, err
	}
	list, err := read(ctx, inv)
	if err != nil {
		return nil, err
	}
	states, err := s.Store.ClusterStates(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].State = states[list[i].Name]
	}
	return list, nil
}

// Test reads the inventory of spec and reports what it has. It writes nothing. name
// is the inventory that is edited, "" for one with no name yet. The caller checks
// the spec first.
func (s *Service) Test(ctx context.Context, name string, spec Spec) (TestResult, error) {
	if !s.testing.TryLock() {
		return TestResult{}, ErrTestBusy
	}
	defer s.testing.Unlock()
	inv, err := spec.Build()
	if err != nil {
		return TestResult{}, &UnreadableError{errors.New(noPrefix(err))}
	}
	list, err := read(ctx, inv)
	if err != nil {
		return TestResult{}, err
	}
	out := TestResult{Clusters: len(list), Errors: []TestError{}, Gone: []string{}}
	has := make(map[string]bool, len(list))
	for _, c := range list {
		has[c.Name] = true
		if c.HasKubeconfig {
			out.WithKubeconfig++
		}
		if c.Error != "" {
			out.Errors = append(out.Errors, TestError{c.Name, c.Error})
		}
	}
	if name == "" {
		return out, nil
	}
	owned, err := s.Store.ClustersOfInventory(ctx, name)
	if err != nil {
		return TestResult{}, err
	}
	for _, c := range owned {
		if live(c, name) && !has[c.Name] {
			out.Gone = append(out.Gone, c.Name)
		}
	}
	return out, nil
}
