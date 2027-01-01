# Develop the UI

The UI is in `web/` (React, Vite, TypeScript). It needs Node 24 (`web/.node-version`). npm never runs package scripts here: use `npm ci --ignore-scripts`.

1. Run the server on `:8080` with `external_url: http://localhost:5173` in its config, and the env var `RM_ADMIN_TOKEN` with the token that you log in with. Without this `external_url` the login answers `403`, because Vite changes the `Host` header.
2. In `web/`, run `npm ci --ignore-scripts`, then `npm run dev`. Vite serves the UI on `http://localhost:5173` and sends `/v1` and `/auth` to `http://localhost:8080`.

Other commands:

| Command | What it does |
|---|---|
| `make web` | Builds the UI into `internal/ui/dist` (git ignored). |
| `make build` | `make web`, then `go build -tags ui`: one binary with the UI in it. |
| `npm test` (in `web/`) | The unit tests (Vitest). |
| `npm run lint` (in `web/`) | ESLint, the Prettier check and `tsc`. |
| `npm run gen:api` (in `web/`) | Makes `web/src/api/schema.d.ts` from `api/openapi.yaml`. `make generate` runs it, and CI fails when the file is not up to date. |
| `make e2e` | The kind e2e. It builds the UI and runs a browser test (Playwright, Chromium, with an axe check) as the subtest `TestE2EUI`. Set `RM_E2E_SKIP_UI=1` to skip only that subtest. On a failure, the traces and the report are in `web/e2e-results/`. |
| `make e2e-chart` | The M1 e2e flows against the Helm chart installed in kind: it builds the image, runs PostgreSQL in the cluster and installs the chart with the Secret and values of the chart README. `RM_E2E_CHART`, `RM_E2E_CHART_VERSION` and `RM_E2E_IMAGE` choose a published chart and image instead; see `test/e2e/chart.sh`. `make e2e-down` deletes the clusters. |

