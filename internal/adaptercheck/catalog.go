package adaptercheck

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/catalog"
	"github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter"
	cathttp "github.com/zufardhiyaulhaq/runtime-manager/pkg/adapter/catalog/http"
)

func checkCatalog(ctx context.Context, c *checker) error {
	src, err := cathttp.New(cathttp.Options{Name: name, URL: c.o.URL, Token: c.o.Token, Client: c.client(cathttp.Timeout)})
	if err != nil {
		return errors.New(c.text(err))
	}

	snap, _, err := src.Fetch(ctx, "")
	if err != nil {
		c.result("fetch", []string{c.text(err)})
		c.skip("needs fetch", "files", "unchanged")
		return nil
	}
	c.result("fetch", nil)
	lines, _ := c.schema(http.MethodGet, "/catalog")
	c.result("files", append(c.brokenAddons(snap), lines...))
	c.result("unchanged", c.unchanged(ctx, src, snap.Revision))
	return nil
}

// brokenAddons gives what the core refuses in each addon. The error of Parse
// can quote a value, so only its problems are shown.
func (c *checker) brokenAddons(snap adapter.CatalogSnapshot) []string {
	_, errs := catalog.Parse(snap)
	var reasons []string
	for _, addon := range slices.Sorted(maps.Keys(errs)) {
		var broken *catalog.BrokenFolder
		if !errors.As(errs[addon], &broken) {
			reasons = append(reasons, fmt.Sprintf("addon %s: not valid", c.quote(addon, 100)))
			continue
		}
		for _, p := range broken.Problems {
			file := ""
			if p.File != "" {
				file = ", file " + c.quote(p.File, 100)
			}
			reasons = append(reasons, fmt.Sprintf("addon %s%s: %s", c.quote(addon, 100), file, p.Rule))
		}
	}
	return reasons
}

// unchanged asks with the revision that the service gave. The catalog can
// change between 2 calls, so a new revision gets one more call.
func (c *checker) unchanged(ctx context.Context, src *cathttp.Source, revision string) []string {
	for range 2 {
		snap, changed, err := src.Fetch(ctx, revision)
		switch {
		case err != nil:
			return []string{c.text(err)}
		case !changed:
			return nil
		}
		revision = snap.Revision
	}
	return []string{"the service gave a new revision again when it was asked with its newest one"}
}
