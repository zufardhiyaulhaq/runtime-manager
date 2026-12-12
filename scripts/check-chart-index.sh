#!/usr/bin/env bash
# check-chart-index.sh [base-ref] guards the published Helm repo in
# charts/releases (index.yaml and the .tgz files).
#
#  1. Every chart version in the index at <base-ref> must still be there with
#     the same digest. A published chart never changes and never goes away.
#  2. Every entry in the current index must have its .tgz in charts/releases,
#     and the sha256 of that file must equal the digest in the index.
#
# A missing or empty index passes. Exit 0 if all is well, 1 with one line per
# problem if not. The default base ref is origin/main.
#
# index.yaml is read by a small parser for the layout `helm repo index` writes.
# It needs no PyYAML. If the file has a different shape, the check fails.
set -euo pipefail

base_ref="${1:-origin/main}"
root="$(git rev-parse --show-toplevel)"
dir="charts/releases"

if ! git -C "$root" rev-parse --verify --quiet "${base_ref}^{commit}" >/dev/null; then
  echo "base ref '${base_ref}' does not exist; fetch it first (fetch-depth: 0 in CI)" >&2
  exit 1
fi

base_index="$(mktemp)"
trap 'rm -f "$base_index"' EXIT
# The base index is absent only if the ref exists (checked above) and the path
# is not in it. Any other git error stops the check.
if git -C "$root" cat-file -e "${base_ref}:${dir}/index.yaml" 2>/dev/null; then
  if ! git -C "$root" show "${base_ref}:${dir}/index.yaml" >"$base_index"; then
    echo "cannot read ${dir}/index.yaml at '${base_ref}'" >&2
    exit 1
  fi
else
  : >"$base_index"
fi

python3 - "$root/$dir" "$base_index" <<'PY'
import hashlib
import os
import re
import sys

releases, base_path = sys.argv[1], sys.argv[2]


def parse(path):
    """Return {(name, version): {"digest": str, "urls": [str]}}."""
    try:
        with open(path, encoding="utf-8") as f:
            lines = f.read().splitlines()
    except FileNotFoundError:
        return {}
    if not any(l.strip() for l in lines):
        return {}
    # A non-empty index must look like what helm writes. Else it would parse
    # to 0 entries and pass without any check.
    if not any(re.match(r"apiVersion:", l) for l in lines) or not any(
        re.match(r"entries:", l) for l in lines
    ):
        raise ValueError("%s has an unknown shape (no apiVersion: and entries: lines)" % path)
    empty_entries = any(re.match(r"entries:\s*\{\s*\}\s*$", l) for l in lines)
    out = {}
    in_entries = False
    chart = None
    item = None

    def flush():
        nonlocal item
        if item is None:
            return
        name = item.get("name") or chart
        if not name or not item.get("version") or not item.get("digest"):
            raise ValueError("an entry under %r has no name, version or digest" % chart)
        if (name, item["version"]) in out:
            raise ValueError("duplicate entry %s %s" % (name, item["version"]))
        out[(name, item["version"])] = {"digest": item["digest"], "urls": item["urls"]}
        item = None

    def scalar(v):
        v = v.strip()
        if len(v) >= 2 and v[0] == v[-1] and v[0] in "'\"":
            v = v[1:-1]
        return v

    for raw in lines:
        if not raw.strip() or raw.lstrip().startswith("#"):
            continue
        indent = len(raw) - len(raw.lstrip(" "))
        text = raw.strip()
        if indent == 0:
            flush()
            in_entries = text == "entries:"
            chart = None
            continue
        if not in_entries:
            continue
        if indent == 2 and not text.startswith("- ") and text.endswith(":"):
            flush()
            chart = scalar(text[:-1])
            continue
        if chart is None:
            continue
        if text.startswith("- ") and indent == 2:
            flush()
            item = {"urls": []}
            text = text[2:]
            indent = 4
        elif item is None:
            continue
        if indent == 4 and text.startswith("- ") and item.get("_in_urls"):
            item["urls"].append(scalar(text[2:]))
            continue
        if indent == 4:
            m = re.match(r"([A-Za-z0-9_]+):\s*(.*)$", text)
            if not m:
                continue
            key, val = m.groups()
            item["_in_urls"] = key == "urls"
            if key in ("name", "version", "digest"):
                item[key] = scalar(val)
    flush()
    if not out and not empty_entries:
        raise ValueError("%s has an unknown shape (entries found but none parsed)" % path)
    return out


problems = []
try:
    base = parse(base_path)
    cur = parse(os.path.join(releases, "index.yaml"))
except ValueError as e:
    print("cannot read an index.yaml: %s" % e)
    sys.exit(1)

for (name, ver), b in sorted(base.items()):
    c = cur.get((name, ver))
    if c is None:
        problems.append("%s %s was removed from index.yaml" % (name, ver))
    elif c["digest"] != b["digest"]:
        problems.append(
            "digest of %s %s changed (%s -> %s)" % (name, ver, b["digest"], c["digest"])
        )

for (name, ver), c in sorted(cur.items()):
    if not c["urls"]:
        problems.append("%s %s has no url in index.yaml" % (name, ver))
        continue
    fname = c["urls"][0].rstrip("/").rsplit("/", 1)[-1]
    path = os.path.join(releases, fname)
    if not os.path.isfile(path):
        problems.append("%s is missing (listed for %s %s)" % (fname, name, ver))
        continue
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for block in iter(lambda: f.read(1 << 20), b""):
            h.update(block)
    if h.hexdigest() != c["digest"]:
        problems.append(
            "sha256 of %s does not match the index digest for %s %s" % (fname, name, ver)
        )

if problems:
    for p in problems:
        print("charts/releases: " + p)
    sys.exit(1)
print("charts/releases: %d published versions kept, %d entries checked" % (len(base), len(cur)))
PY
