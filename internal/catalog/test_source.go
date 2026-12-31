package catalog

import (
	"context"
	"errors"
	"sort"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// ErrTestBusy means that this replica already tests a source. A test keeps a whole
// catalog in memory, so there is one at a time.
var ErrTestBusy = errors.New("another test runs now; try again when it is done")

// UnreadableError is a source that a test could not read. Its text is for the user.
type UnreadableError struct{ Err error }

func (e *UnreadableError) Error() string { return e.Err.Error() }
func (e *UnreadableError) Unwrap() error { return e.Err }

// TestResult is what a source holds now.
type TestResult struct {
	Revision string      `json:"revision"`
	Addons   []TestAddon `json:"addons"`
	// Gone are the addons that this source owns now and that are not in what
	// was read. After a sync, all their versions are missing.
	Gone []string `json:"gone"`
}

// TestAddon is one addon of a TestResult. Error is why a sync would leave it as it
// is: a broken file, or another owner.
type TestAddon struct {
	Name     string `json:"name"`
	Versions int    `json:"versions"`
	Overlays int    `json:"overlays"`
	Error    string `json:"error"`
}

// Test reads the source of spec and reports what a sync would find. It writes
// nothing. name is the source that is edited, "" for one with no name yet; the
// name of the spec is only for the errors. The caller checks the spec first.
func (s *Syncer) Test(ctx context.Context, name string, spec Spec) (TestResult, error) {
	if !s.testing.TryLock() {
		return TestResult{}, ErrTestBusy
	}
	defer s.testing.Unlock()
	src, err := Build(spec)
	if err != nil {
		return TestResult{}, &UnreadableError{errors.New(noPrefix(err))}
	}
	snap, _, err := src.Fetch(ctx, "")
	if err != nil {
		if ctx.Err() != nil {
			return TestResult{}, ctx.Err()
		}
		return TestResult{}, &UnreadableError{errors.New(noPrefix(err))}
	}
	parsed, broken := Parse(snap)
	if len(parsed) == 0 && len(broken) == 0 {
		return TestResult{}, &UnreadableError{errNoAddons}
	}

	owners, err := s.Store.AddonOwners(ctx)
	if err != nil {
		return TestResult{}, err
	}
	var known func(string) bool
	if err := s.Store.InTx(ctx, func(tx *store.Tx) (err error) { known, err = s.Known(tx); return err }); err != nil {
		return TestResult{}, err
	}
	out := TestResult{Revision: snap.Revision, Addons: []TestAddon{}, Gone: []string{}}
	for n, f := range parsed {
		a := TestAddon{Name: n, Versions: len(f.Versions), Overlays: len(f.Overlays)}
		// The same rule as lockOwn.
		if o, ok := owners[n]; ok && o != name && (o == "api" || known(o)) {
			a.Error = (&ownedError{o}).Error()
		}
		out.Addons = append(out.Addons, a)
	}
	for n, e := range broken {
		out.Addons = append(out.Addons, TestAddon{Name: n, Error: e.Error()})
	}
	sort.Slice(out.Addons, func(i, j int) bool { return out.Addons[i].Name < out.Addons[j].Name })
	for n, o := range owners {
		_, good := parsed[n]
		_, bad := broken[n]
		if name != "" && o == name && !good && !bad {
			out.Gone = append(out.Gone, n)
		}
	}
	sort.Strings(out.Gone)
	return out, nil
}
