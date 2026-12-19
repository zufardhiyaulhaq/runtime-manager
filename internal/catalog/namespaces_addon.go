package catalog

import (
	"context"
	"errors"
	"log/slog"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/nschart"
	"github.com/zufardhiyaulhaq/runtime-manager/internal/store"
)

// WarnUnusedNamespacesAddon logs one warning when the catalog still holds an
// addon with the reserved name of the built-in namespaces chart. Older
// releases read the chart from that addon; this release does not use it,
// and does not delete it.
func WarnUnusedNamespacesAddon(ctx context.Context, st *store.Store, log *slog.Logger) {
	_, err := st.GetAddon(ctx, nschart.AddonName)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		log.Warn("could not check the catalog for the old namespaces addon", "addon", nschart.AddonName, "err", err.Error())
	default:
		log.Warn("catalog addon "+nschart.AddonName+" is not used: the server builds the namespaces Application from its built-in chart. "+
			"Delete the addon. To use a private chart mirror, set namespaces.chart in the config", "addon", nschart.AddonName)
	}
}
