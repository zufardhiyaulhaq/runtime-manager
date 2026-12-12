#!/usr/bin/env bash
# Verifies a runtime-manager release image.
#
# Usage: scripts/verify-image.sh <image>
#          e.g. ghcr.io/zufardhiyaulhaq/runtime-manager:v0.1.0, or <name>@sha256:...
#        scripts/verify-image.sh --print-policy
#          prints the signer identity regexp and the OIDC issuer it checks.
#
# The image passes only when all of these hold:
#   1. cosign verify finds a keyless signature made by .github/workflows/release.yml
#      of this repo on a vX.Y.Z tag, with the GitHub Actions OIDC issuer.
#   2. The image is an index with a linux/amd64 and a linux/arm64 image.
#   3. Each of these 2 images has an SPDX SBOM and a SLSA provenance
#      attestation (the buildx attestations, read with
#      docker buildx imagetools inspect).
# A tag is read once, at the start: every check then uses that digest, so a tag
# that moves during the run cannot mix 2 images.
#
# Exit 0 when every check passes, 1 when one fails, 2 on a usage error.
# Needs cosign v2 ($COSIGN, else bin/tools/cosign from make tools-cosign, else cosign
# on PATH), docker buildx and jq.
set -euo pipefail

IDENTITY_REGEXP='^https://github\.com/zufardhiyaulhaq/runtime-manager/\.github/workflows/release\.yml@refs/tags/v[0-9]+\.[0-9]+\.[0-9]+$'
ISSUER='https://token.actions.githubusercontent.com'
PLATFORMS=(linux/amd64 linux/arm64)

usage() {
  echo "usage: verify-image.sh <image> | --print-policy" >&2
  exit 2
}
[ $# -eq 1 ] || usage
case "$1" in
  --print-policy)
    printf 'identity-regexp: %s\nissuer: %s\n' "$IDENTITY_REGEXP" "$ISSUER"
    exit 0
    ;;
  -* | "") usage ;;
esac
ref=$1

root="$(cd "$(dirname "$0")/.." && pwd)"
cosign=${COSIGN:-}
if [ -z "$cosign" ]; then
  if [ -x "$root/bin/tools/cosign" ]; then cosign="$root/bin/tools/cosign"; else cosign=cosign; fi
fi
command -v "$cosign" >/dev/null || { echo "FAIL: cosign not found (run make tools-cosign)" >&2; exit 1; }
command -v jq >/dev/null || { echo "FAIL: jq not found" >&2; exit 1; }

failed=0
ok() { echo "ok: $*"; }
bad() {
  echo "FAIL: $*" >&2
  failed=$((failed + 1))
}

# The digest the ref points to now. The name is the ref without its tag or
# digest (a ":" in the last path part is a tag; one before it is a port).
if ! manifest=$(docker buildx imagetools inspect "$ref" --format '{{json .Manifest}}' 2>&1); then
  echo "FAIL: cannot read $ref: $manifest" >&2
  exit 1
fi
digest=$(jq -r '.digest // empty' <<<"$manifest")
case "$digest" in sha256:*) ;; *) echo "FAIL: no digest for $ref" >&2; exit 1 ;; esac
name=${ref%%@*}
case "${name##*/}" in *:*) name=${name%:*} ;; esac
image="$name@$digest"
echo "image: $image"

# 1. The signature, from the release workflow on a vX.Y.Z tag only.
sig_out="$(mktemp)"
trap 'rm -f "$sig_out"' EXIT
if err=$("$cosign" verify \
  --certificate-identity-regexp "$IDENTITY_REGEXP" \
  --certificate-oidc-issuer "$ISSUER" \
  "$image" 2>&1 >"$sig_out"); then
  ok "signature by $(jq -r '[.[].optional.Subject // empty] | unique | join(", ")' "$sig_out" 2>/dev/null || echo "the release workflow")"
else
  bad "signature: cosign verify failed for identity $IDENTITY_REGEXP, issuer $ISSUER"
  echo "$err" | tail -n 5 | sed 's/^/  /' >&2
fi

# 2 and 3. The platforms, and the SBOM and provenance of each. With 2 or more
# platforms, the keys of .SBOM and .Provenance are platforms (os/arch, with a
# variant if any). With one platform, buildx does not key them: .SBOM.SPDX is
# the SBOM of that one platform.
sbom=$(docker buildx imagetools inspect "$image" --format '{{json .SBOM}}' 2>&1) || {
  bad "cannot read the SBOM of $image: $sbom"
  sbom='{}'
}
prov=$(docker buildx imagetools inspect "$image" --format '{{json .Provenance}}' 2>&1) || {
  bad "cannot read the provenance of $image: $prov"
  prov='{}'
}
# has <json> <platform> <key>: the attestation of <platform> holds a non-empty <key>.
has() {
  jq -e --arg p "$2" --arg k "$3" '
    (if has($k) then [.[$k]]
     else [to_entries[] | select(.key == $p or (.key | startswith($p + "/"))) | .value[$k]] end)
    | map(select(type == "object" and length > 0)) | length > 0' <<<"$1" >/dev/null 2>&1
}
for p in "${PLATFORMS[@]}"; do
  if ! jq -e --arg p "$p" '[.manifests[]? | .platform | select(.os + "/" + .architecture == $p)] | length > 0' \
    <<<"$manifest" >/dev/null; then
    bad "no $p image in $image"
    continue
  fi
  if has "$sbom" "$p" SPDX; then ok "SBOM of $p"; else bad "SBOM of $p: no SPDX SBOM attestation"; fi
  if has "$prov" "$p" SLSA; then ok "provenance of $p"; else bad "provenance of $p: no SLSA provenance attestation"; fi
done

if [ "$failed" -gt 0 ]; then
  echo "FAIL: $failed check(s) failed for $image" >&2
  exit 1
fi
echo "PASS: $image"
