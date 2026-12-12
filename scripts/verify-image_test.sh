#!/usr/bin/env bash
# Tests for scripts/verify-image.sh. It starts a local registry:2 container on
# a random port, pushes small unsigned images to it and checks that the script
# fails for them. Nothing is signed and nothing leaves this machine. The
# container and the test images are removed on exit.
#
# Needs docker with buildx (an image store that keeps attestations, e.g. the
# containerd image store) and cosign (on PATH or bin/tools/cosign).
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
script="$here/verify-image.sh"
work="$(mktemp -d)"
reg="rm-verify-test-$$"
images=()

cleanup() {
  docker rm -f -v "$reg" >/dev/null 2>&1 || true
  for i in ${images[@]+"${images[@]}"}; do docker image rm -f "$i" >/dev/null 2>&1 || true; done
  rm -rf "$work"
}
trap cleanup EXIT

pass=0
fail=0

ok() { pass=$((pass + 1)); echo "ok   $1"; }
bad() {
  fail=$((fail + 1))
  echo "FAIL $1"
  if [ -n "${2:-}" ]; then while IFS= read -r l; do echo "     $l"; done <<<"$2"; fi
  return 0
}

# expect <label> <want-exit> <output> <rc> <want-text>...: every text must
# be in the output.
expect() {
  local label="$1" want="$2" out="$3" rc="$4" t
  shift 4
  if [ "$rc" -ne "$want" ]; then bad "$label (exit $rc, want $want)" "$out"; return; fi
  for t in "$@"; do
    grep -qF -- "$t" <<<"$out" || { bad "$label (no '$t' in the output)" "$out"; return; }
  done
  ok "$label"
}

# 1. The policy is exactly the release workflow of this repo on a vX.Y.Z tag.
want_identity='^https://github\.com/zufardhiyaulhaq/runtime-manager/\.github/workflows/release\.yml@refs/tags/v[0-9]+\.[0-9]+\.[0-9]+$'
want_issuer='https://token.actions.githubusercontent.com'
out="$(bash "$script" --print-policy 2>&1)"
rc=$?
got_identity="$(sed -n 's/^identity-regexp: //p' <<<"$out")"
got_issuer="$(sed -n 's/^issuer: //p' <<<"$out")"
if [ "$rc" -eq 0 ] && [ "$got_identity" = "$want_identity" ] && [ "$got_issuer" = "$want_issuer" ] \
  && [ "$(wc -l <<<"$out" | tr -d ' ')" = 2 ]; then
  ok "print-policy prints the exact identity regexp and issuer"
else
  bad "print-policy (exit $rc)" "$out"
fi

# 2. The identity regexp matches a release tag and nothing else.
for id in \
  "https://github.com/zufardhiyaulhaq/runtime-manager/.github/workflows/release.yml@refs/tags/v0.1.0" \
  "https://github.com/zufardhiyaulhaq/runtime-manager/.github/workflows/release.yml@refs/tags/v10.20.30"; do
  if grep -qE -- "$got_identity" <<<"$id"; then ok "regexp matches $id"; else bad "regexp does not match $id"; fi
done
for id in \
  "https://github.com/zufardhiyaulhaq/runtime-manager/.github/workflows/release.yml@refs/heads/main" \
  "https://github.com/zufardhiyaulhaq/runtime-manager/.github/workflows/release.yml@refs/tags/v0.1.0-rc.1" \
  "https://github.com/zufardhiyaulhaq/runtime-manager/.github/workflows/ci.yml@refs/tags/v0.1.0" \
  "https://github.com/someone/runtime-manager/.github/workflows/release.yml@refs/tags/v0.1.0" \
  "https://github.com/zufardhiyaulhaq/runtime-manager/.github/workflows/releaseXyml@refs/tags/v0.1.0" \
  "https://github.com/zufardhiyaulhaq/runtime-manager/.github/workflows/release.yml@refs/tags/v0.1.0x"; do
  if grep -qE -- "$got_identity" <<<"$id"; then bad "regexp matches $id"; else ok "regexp rejects $id"; fi
done

# 3. No image: usage, exit 2.
out="$(bash "$script" 2>&1)"
expect "no argument is a usage error" 2 "$out" $? "usage"

# The registry and the test images.
docker info >/dev/null 2>&1 || { echo "FAIL docker is not running"; exit 1; }
docker image inspect registry:2 >/dev/null 2>&1 || docker pull -q registry:2 >/dev/null
docker run -d --name "$reg" -p 127.0.0.1::5000 registry:2 >/dev/null || { echo "FAIL cannot start registry:2"; exit 1; }
port="$(docker port "$reg" 5000/tcp | head -1 | sed 's/.*://')"
repo="localhost:$port/runtime-manager"
for _ in $(seq 30); do curl -fs "http://localhost:$port/v2/" >/dev/null && break; sleep 1; done

# A 2-platform image FROM scratch: no emulation needed to build it.
printf 'FROM scratch\nCOPY hello /hello\n' >"$work/Dockerfile"
echo hello >"$work/hello"
# build <tag> <extra buildx args...> pushes $repo:<tag> for amd64 and arm64.
build() {
  local tag="$1"
  shift
  images+=("$repo:$tag")
  docker buildx build -q --platform linux/amd64,linux/arm64 "$@" -t "$repo:$tag" --push "$work" >/dev/null
}

# 4. Unsigned, no SBOM and no provenance: every check fails, exit 1.
if build v0.0.1 --provenance=false --sbom=false; then
  out="$(bash "$script" "$repo:v0.0.1" 2>&1)"
  expect "unsigned image without attestations fails" 1 "$out" $? \
    "FAIL: signature" "FAIL: SBOM of linux/amd64" "FAIL: SBOM of linux/arm64" \
    "FAIL: provenance of linux/amd64" "FAIL: provenance of linux/arm64"
else
  bad "build v0.0.1"
fi

# 5. Unsigned, with SBOM and provenance (mode=max), as the release builds it:
# the attestation checks pass, the signature check fails, exit 1.
if build v0.0.2 --provenance=mode=max --sbom=true; then
  out="$(bash "$script" "$repo:v0.0.2" 2>&1)"
  expect "unsigned image with attestations fails on the signature" 1 "$out" $? \
    "FAIL: signature" "ok: SBOM of linux/amd64" "ok: SBOM of linux/arm64" \
    "ok: provenance of linux/amd64" "ok: provenance of linux/arm64"
  # By digest it is the same image and the same result.
  digest="$(docker buildx imagetools inspect "$repo:v0.0.2" --format '{{json .Manifest}}' | jq -r .digest)"
  out="$(bash "$script" "$repo@$digest" 2>&1)"
  expect "by digest too" 1 "$out" $? "FAIL: signature" "ok: SBOM of linux/arm64" "$repo@$digest"
else
  bad "build v0.0.2"
fi

# 6. One platform only: the missing platform fails. The present one still has
# its attestations (for one platform, buildx does not key them by platform).
images+=("$repo:v0.0.3")
if docker buildx build -q --platform linux/amd64 --provenance=mode=max --sbom=true -t "$repo:v0.0.3" --push "$work" >/dev/null; then
  out="$(bash "$script" "$repo:v0.0.3" 2>&1)"
  expect "a missing platform fails" 1 "$out" $? "FAIL: no linux/arm64 image" \
    "ok: SBOM of linux/amd64" "ok: provenance of linux/amd64"
else
  bad "build v0.0.3"
fi

# 7. An image that does not exist: exit 1.
out="$(bash "$script" "$repo:v9.9.9" 2>&1)"
expect "a missing image fails" 1 "$out" $? "FAIL"

echo "pass $pass, fail $fail"
[ "$fail" -eq 0 ]
