# Contributing

## Sign your commits (DCO)

Every commit must carry a `Signed-off-by` line, which certifies the
[Developer Certificate of Origin](https://developercertificate.org/). Use `git commit -s`.

## Before you open a PR

```bash
make check
```

`make docker` builds the container image, and `scripts/check-image.sh runtime-manager:dev` checks it.

Database tests read `RUNTIME_MANAGER_TEST_DATABASE_URL`. Without it they are skipped locally; CI always sets it.

```bash
docker run -d --name rm-test-pg -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=rm_test -p 55432:5432 postgres:17
export RUNTIME_MANAGER_TEST_DATABASE_URL='postgres://postgres:postgres@localhost:55432/rm_test?sslmode=disable'
```

## Naming

Examples, tests and fixtures use neutral names only: `example.com`, `10.0.0.x`, clusters `c1`, `c2`.
