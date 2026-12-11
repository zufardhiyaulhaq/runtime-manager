package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
)

// Publisher puts content in the catalog source under test. Publish replaces
// every file under the source's root with files (path relative to the root,
// with "/" between parts, mapped to the content) and returns the revision the
// source will report for it. Two calls must give two different revisions.
// Publish fails the test itself when it cannot publish.
type Publisher interface {
	Publish(files map[string]string) (revision string)
}

// catalogSeed is the first content the suite publishes.
func catalogSeed() map[string]string {
	return map[string]string{
		"addons/a/addon.yaml":          "description: a\n",
		"addons/a/versions/1.0.0.yaml": "chart: a\n",
		"addons/b/addon.yaml":          "description: b\n",
	}
}

// catalogUpdate is the second content: one file changed, one deleted, one
// added and one kept.
func catalogUpdate() map[string]string {
	return map[string]string{
		"addons/a/addon.yaml":          "description: a, changed\n",
		"addons/a/versions/1.1.0.yaml": "chart: a\n",
		"addons/b/addon.yaml":          "description: b\n",
	}
}

// CatalogSource checks an adapter.CatalogSource. newSource returns a new
// source and the Publisher that writes to it; nothing is published yet. Each
// subtest gets a new pair.
func CatalogSource(t *testing.T, newSource func(t *testing.T) (adapter.CatalogSource, Publisher)) {
	t.Helper()
	t.Run("name", func(t *testing.T) {
		src, _ := newSource(t)
		report(t, checkCatalogName(src))
	})
	t.Run("first fetch", func(t *testing.T) { report(t, checkCatalogFirstFetch(newSource(t))) })
	t.Run("unchanged", func(t *testing.T) { report(t, checkCatalogUnchanged(newSource(t))) })
	t.Run("new publish", func(t *testing.T) { report(t, checkCatalogNewPublish(newSource(t))) })
	t.Run("cancelled context", func(t *testing.T) { report(t, checkCatalogCancelled(newSource(t))) })
}

func checkCatalogName(src adapter.CatalogSource) error {
	if src.Name() == "" {
		return errors.New("Name() is empty")
	}
	return nil
}

// sameCatalogFiles checks that got holds exactly the files in want, in any
// order, each path once.
func sameCatalogFiles(got []adapter.CatalogFile, want map[string]string) error {
	seen := map[string]bool{}
	for _, f := range got {
		if seen[f.Path] {
			return fmt.Errorf("file %q is in the snapshot twice", f.Path)
		}
		seen[f.Path] = true
		w, ok := want[f.Path]
		if !ok {
			return fmt.Errorf("file %q is in the snapshot but was not published (paths are relative to the source root and use \"/\")", f.Path)
		}
		if !bytes.Equal(f.Data, []byte(w)) {
			return fmt.Errorf("file %q has content %q, want %q", f.Path, f.Data, w)
		}
	}
	var missing []string
	for p := range want {
		if !seen[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("files %s were published but are not in the snapshot", strings.Join(missing, ", "))
	}
	return nil
}

func checkCatalogFirstFetch(src adapter.CatalogSource, pub Publisher) error {
	rev := pub.Publish(catalogSeed())
	snap, changed, err := src.Fetch(context.Background(), "")
	if err != nil {
		return fmt.Errorf("first Fetch gave an error: %w", err)
	}
	if !changed {
		return errors.New("first Fetch gave changed == false")
	}
	if snap.Revision == "" {
		return errors.New("first Fetch gave an empty revision")
	}
	if snap.Revision != rev {
		return fmt.Errorf("first Fetch gave revision %q, want the published %q", snap.Revision, rev)
	}
	return sameCatalogFiles(snap.Files, catalogSeed())
}

func checkCatalogUnchanged(src adapter.CatalogSource, pub Publisher) error {
	rev := pub.Publish(catalogSeed())
	if _, _, err := src.Fetch(context.Background(), ""); err != nil {
		return fmt.Errorf("first Fetch gave an error: %w", err)
	}
	snap, changed, err := src.Fetch(context.Background(), rev)
	if err != nil {
		return fmt.Errorf("Fetch with the current revision gave an error: %w", err)
	}
	if changed {
		return errors.New("Fetch with the current revision gave changed == true")
	}
	if snap.Files != nil {
		return fmt.Errorf("Fetch with the current revision gave %d files, want nil", len(snap.Files))
	}
	if snap.Revision != rev {
		return fmt.Errorf("Fetch with the current revision gave revision %q, want %q", snap.Revision, rev)
	}
	return nil
}

func checkCatalogNewPublish(src adapter.CatalogSource, pub Publisher) error {
	rev1 := pub.Publish(catalogSeed())
	if _, _, err := src.Fetch(context.Background(), ""); err != nil {
		return fmt.Errorf("first Fetch gave an error: %w", err)
	}
	rev2 := pub.Publish(catalogUpdate())
	if rev2 == rev1 {
		return fmt.Errorf("the Publisher gave revision %q twice", rev1)
	}
	snap, changed, err := src.Fetch(context.Background(), rev1)
	if err != nil {
		return fmt.Errorf("Fetch after a new publish gave an error: %w", err)
	}
	if !changed {
		return errors.New("Fetch after a new publish gave changed == false")
	}
	if snap.Revision != rev2 {
		return fmt.Errorf("Fetch after a new publish gave revision %q, want %q", snap.Revision, rev2)
	}
	return sameCatalogFiles(snap.Files, catalogUpdate())
}

func checkCatalogCancelled(src adapter.CatalogSource, pub Publisher) error {
	pub.Publish(catalogSeed())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := src.Fetch(ctx, ""); err == nil {
		return errors.New("first Fetch with a cancelled context gave no error")
	}
	if _, _, err := src.Fetch(context.Background(), ""); err != nil {
		return fmt.Errorf("Fetch after a cancelled one gave an error: %w", err)
	}
	pub.Publish(catalogUpdate())
	if _, _, err := src.Fetch(ctx, ""); err == nil {
		return errors.New("a later Fetch with a cancelled context gave no error")
	}
	return nil
}
