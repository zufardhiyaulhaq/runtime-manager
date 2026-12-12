#!/usr/bin/env bash
# Tests for scripts/check-chart-index.sh. Each case builds a temp git repo with
# charts/releases made by the real `helm package` and `helm repo index`.
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
script="$here/check-chart-index.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

pass=0
fail=0

# mkchart <dir> <name> <version> writes a minimal chart.
mkchart() {
  mkdir -p "$1/templates"
  printf 'apiVersion: v2\nname: %s\nversion: %s\ndescription: a test chart\n' "$2" "$3" >"$1/Chart.yaml"
}

# newrepo <name> makes a git repo with one empty commit on main.
newrepo() {
  local r="$work/$1"
  mkdir -p "$r/charts/releases"
  git -C "$r" init -q -b main
  git -C "$r" config user.name t
  git -C "$r" config user.email t@example.com
  git -C "$r" commit -q --allow-empty -m init
  echo "$r"
}

# release <repo> <name> <version> packages one chart into charts/releases and
# rebuilds the index with the real helm, merging the older entries.
release() {
  local r="$1" src="$work/src-$2-$3"
  mkchart "$src" "$2" "$3"
  helm package "$src" -d "$r/charts/releases" >/dev/null
  if [ -f "$r/charts/releases/index.yaml" ]; then
    helm repo index "$r/charts/releases" --url https://example.com/r --merge "$r/charts/releases/index.yaml"
  else
    helm repo index "$r/charts/releases" --url https://example.com/r
  fi
}

commit() { git -C "$1" add -A && git -C "$1" commit -q -m "$2"; }

# expect <label> <want-exit> <want-text> <repo> [base-ref]
expect() {
  local label="$1" want="$2" text="$3" repo="$4" ref="${5:-main}" out rc
  out="$(cd "$repo" && bash "$script" "$ref" 2>&1)"
  rc=$?
  if [ "$rc" -eq "$want" ] && { [ -z "$text" ] || grep -qF -- "$text" <<<"$out"; }; then
    pass=$((pass + 1))
    echo "ok   $label"
  else
    fail=$((fail + 1))
    echo "FAIL $label (exit $rc, want $want, text '$text')"
    echo "$out" | sed 's/^/     /'
  fi
}

# 1. No index at all (only .gitkeep): passes.
r="$(newrepo none)"
touch "$r/charts/releases/.gitkeep"
commit "$r" base
expect "missing index passes" 0 "" "$r"

# 2. Empty index file: passes.
r="$(newrepo empty)"
: >"$r/charts/releases/index.yaml"
commit "$r" base
expect "empty index passes" 0 "" "$r"

# 3. First release on a base with no index: passes.
r="$(newrepo first)"
touch "$r/charts/releases/.gitkeep"
commit "$r" base
release "$r" runtime-manager 0.1.0
expect "first release passes" 0 "" "$r"

# 4. Adding a version keeps the old entry: passes.
r="$(newrepo add)"
release "$r" runtime-manager 0.1.0
commit "$r" base
release "$r" runtime-manager 0.2.0
release "$r" system-namespaces 0.1.0
expect "added versions pass" 0 "" "$r"

# 5. Nothing changed: passes.
r="$(newrepo same)"
release "$r" runtime-manager 0.1.0
commit "$r" base
expect "unchanged index passes" 0 "" "$r"

# 6. Digest of an existing entry changed (the .tgz is rebuilt): fails.
r="$(newrepo digest)"
release "$r" runtime-manager 0.1.0
commit "$r" base
rm "$r/charts/releases/runtime-manager-0.1.0.tgz" "$r/charts/releases/index.yaml"
src="$work/src-rebuilt"
mkchart "$src" runtime-manager 0.1.0
printf 'extra: 1\n' >"$src/values.yaml"
helm package "$src" -d "$r/charts/releases" >/dev/null
helm repo index "$r/charts/releases" --url https://example.com/r
expect "changed digest fails" 1 "digest of runtime-manager 0.1.0 changed" "$r"

# 7. An existing entry removed from the index: fails.
r="$(newrepo removed)"
release "$r" runtime-manager 0.1.0
release "$r" runtime-manager 0.2.0
commit "$r" base
rm "$r/charts/releases/runtime-manager-0.1.0.tgz" "$r/charts/releases/index.yaml"
helm repo index "$r/charts/releases" --url https://example.com/r
expect "removed entry fails" 1 "runtime-manager 0.1.0 was removed" "$r"

# 8. Every entry gone (index emptied): fails.
r="$(newrepo wiped)"
release "$r" runtime-manager 0.1.0
commit "$r" base
: >"$r/charts/releases/index.yaml"
expect "emptied index fails" 1 "runtime-manager 0.1.0 was removed" "$r"

# 9. Entry whose .tgz is missing: fails.
r="$(newrepo notgz)"
release "$r" runtime-manager 0.1.0
rm "$r/charts/releases/runtime-manager-0.1.0.tgz"
expect "missing tgz fails" 1 "runtime-manager-0.1.0.tgz is missing" "$r"

# 10. A .tgz whose sha256 differs from the index: fails.
r="$(newrepo badsum)"
release "$r" runtime-manager 0.1.0
printf 'tamper' >>"$r/charts/releases/runtime-manager-0.1.0.tgz"
expect "sha256 mismatch fails" 1 "sha256 of runtime-manager-0.1.0.tgz does not match" "$r"

# 11. A base ref that does not exist: fails with a clear reason.
r="$(newrepo noref)"
expect "unknown base ref fails" 1 "base ref" "$r" origin/nope

# 12. Works from a subdirectory of the repo.
r="$(newrepo subdir)"
release "$r" runtime-manager 0.1.0
commit "$r" base
mkdir -p "$r/sub"
out="$(cd "$r/sub" && bash "$script" main 2>&1)"; rc=$?
if [ "$rc" -eq 0 ]; then pass=$((pass + 1)); echo "ok   runs from a subdirectory"; else fail=$((fail + 1)); echo "FAIL subdirectory ($out)"; fi

# 13. A JSON-style index (an unknown shape) must fail, not pass with 0 entries.
r="$(newrepo json)"
release "$r" runtime-manager 0.1.0
printf '{"apiVersion":"v1","entries":{"runtime-manager":[{"name":"runtime-manager","version":"0.1.0","digest":"abc","urls":["x/runtime-manager-0.1.0.tgz"]}]}}\n' >"$r/charts/releases/index.yaml"
expect "json-style index fails" 1 "unknown shape" "$r"

# 14. Another indentation: entries exist but parse to 0 entries: fails.
r="$(newrepo indent)"
release "$r" runtime-manager 0.1.0
sed 's/^/  /' "$r/charts/releases/index.yaml" | sed 's/^  apiVersion/apiVersion/; s/^  entries:/entries:/; s/^  generated/generated/' >"$r/charts/releases/index.new"
mv "$r/charts/releases/index.new" "$r/charts/releases/index.yaml"
expect "other indentation fails" 1 "unknown shape" "$r"

# 15. A non-empty file with no apiVersion and entries keys: fails.
r="$(newrepo junk)"
printf 'hello: world\n' >"$r/charts/releases/index.yaml"
expect "junk index fails" 1 "unknown shape" "$r"

# 16. A real empty helm index (entries: {}) passes.
r="$(newrepo emptyhelm)"
printf 'apiVersion: v1\nentries: {}\ngenerated: "2026-01-01T00:00:00Z"\n' >"$r/charts/releases/index.yaml"
commit "$r" base
expect "entries: {} passes" 0 "" "$r"

# 17. A duplicate (name, version) in the current index: fails.
r="$(newrepo dupcur)"
release "$r" runtime-manager 0.1.0
python3 - "$r/charts/releases/index.yaml" <<'PY'
import sys,re
p=sys.argv[1]; s=open(p).read()
m=re.search(r"  runtime-manager:\n((?:  - .*\n|    .*\n)+)", s)
body=m.group(1)
s=s.replace(body, body+body.replace(re.search(r"digest: (\w+)",body).group(1),"0"*64))
open(p,"w").write(s)
PY
expect "duplicate entry fails" 1 "duplicate entry runtime-manager 0.1.0" "$r"

# 18. A duplicate in the base index: fails too.
r="$(newrepo dupbase)"
release "$r" runtime-manager 0.1.0
python3 - "$r/charts/releases/index.yaml" <<'PY'
import sys,re
p=sys.argv[1]; s=open(p).read()
m=re.search(r"  runtime-manager:\n((?:  - .*\n|    .*\n)+)", s)
body=m.group(1)
s=s.replace(body, body+body)
open(p,"w").write(s)
PY
commit "$r" base
expect "duplicate in base fails" 1 "duplicate entry runtime-manager 0.1.0" "$r"

# 19. A ref that is a well-formed but unknown sha: fails (not "no base index").
r="$(newrepo zeros)"
expect "unknown sha fails" 1 "base ref" "$r" 0000000000000000000000000000000000000001

echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
