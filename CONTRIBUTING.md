# Contributing

## Sign your commits (DCO)

Every commit must carry a `Signed-off-by` line, which certifies the
[Developer Certificate of Origin](https://developercertificate.org/). Use `git commit -s`.

## Before you open a PR

```bash
make check
```

`make check` builds the UI, so it needs Node 24 and network access for `npm ci`.

`make docker` builds the container image, and `scripts/check-image.sh runtime-manager:dev` checks it.

Database tests read `RUNTIME_MANAGER_TEST_DATABASE_URL`. Without it they are skipped locally; CI always sets it.

```bash
docker run -d --name rm-test-pg -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=rm_test -p 55432:5432 postgres:17
export RUNTIME_MANAGER_TEST_DATABASE_URL='postgres://postgres:postgres@localhost:55432/rm_test?sslmode=disable'
```

## Chart and release tooling

| Command | What it does |
|---|---|
| `make tools` | Installs helm-docs and kubeconform into `bin/tools`. |
| `make tools-cosign` | Installs cosign into `bin/tools`. It downloads Go 1.27 to build it. |
| `make chart-test` | Renders the chart and checks the output. |
| `make readme` | Writes `charts/runtime-manager/README.md` from `README.md.gotmpl`. |
| `make e2e-chart` | Installs the chart in kind and runs the e2e flows. `RM_E2E_CHART`, `RM_E2E_CHART_VERSION` and `RM_E2E_IMAGE` pick a published chart and image. `RM_E2E_CHART_ONLY=1` only finds the chart. |
| `make verify-image-test` | Tests `scripts/verify-image.sh` against unsigned images in a local registry. |

The config reference `docs/reference/configuration.md` must name every key of `internal/config`. `TestConfigReferenceComplete` fails when one is missing.

For how a release is made and how to recover a failed one, see [Upgrading](docs/upgrading.md#releasing-for-maintainers).

## Naming

Examples, tests and fixtures use neutral names only: `example.com`, `10.0.0.x`, clusters `c1`, `c2`.
