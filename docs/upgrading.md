# Upgrading

## Policy

- Versions follow SemVer. The chart version and the image tag move together: chart `X.Y.Z` runs image `vX.Y.Z`.
- Before 1.0, a minor version (`0.Y.0`) may change the config or the API. This page says so.
- A published chart version is never changed. A fix is a new version.
- Database migrations run at start, once, even with many replicas. They only move forward. Back up PostgreSQL before an upgrade, and keep `RUNTIME_MANAGER_DB_KEY`.

## How to upgrade

1. Read the entry for your target version below.
2. Back up the database.
3. Run:

   ```console
   helm repo update
   helm upgrade runtime-manager runtime-manager/runtime-manager \
     --version X.Y.Z -n runtime-manager -f values.yaml
   ```

4. [Verify the image](setup/install.md#verify-the-image) if you want to check the release.

To roll back the chart, use `helm rollback`. A new version may have changed the database, so restore the backup if the old version does not start.

## 0.1.0 (first release)

The first release. Nothing to upgrade from. Start with the [install guide](setup/install.md).

Known limits:

- Roles are global (`viewer`, `operator`, `admin`). There is no scope per team or per cluster.
- Traces are the only OpenTelemetry signal.

## Releasing (for maintainers)

The release PR adds chart `X.Y.Z` to `charts/releases` on `main`, and GitHub Pages serves it. Then a `vX.Y.Z` tag starts the release workflow. Its `image` job builds and signs the image. Its `acceptance` job installs the published chart with that image in kind. The workflow does not make the GitHub Release. Make it by hand after both jobs pass.

Once chart `X.Y.Z` is in the Helm index on GitHub Pages, it never changes. If a release run fails:

- A bug in the chart needs a new version, `X.Y.(Z+1)`, with its own release PR and tag.
- Only a cause outside the chart (the image build, the workflow, a test outside the chart) may reuse `X.Y.Z`. Then:
  1. Delete that image version from the GHCR package `runtime-manager`, if it was pushed.
  2. Fix the cause on `main`.
  3. Delete the git tag and create it again on the fixed commit:

     ```console
     git push origin :refs/tags/vX.Y.Z
     git tag -d vX.Y.Z
     git tag vX.Y.Z <fixed-commit>
     git push origin vX.Y.Z
     ```

Do not re-tag with the image still in GHCR: the signature of the first push would stay with the old digest.

A new GHCR package is private. The owner must make it public once, in the package settings, before anyone can pull it.

`make tools-cosign` installs cosign into `bin/tools`. It downloads Go 1.27 to build cosign.
