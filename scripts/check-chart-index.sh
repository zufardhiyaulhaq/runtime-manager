#!/usr/bin/env bash
# check-chart-index.sh [base-ref] guards the published Helm repo in
# charts/releases (index.yaml and the .tgz files).
#
#  1. Every chart version in the index at <base-ref> must still be there, and
#     every field of its entry must be the same text: digest, urls,
#     appVersion, created, sources, maintainers, annotations and the rest. A
#     published chart never changes and never goes away.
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
    """Return {(name, version): {"fields": {key: text}, "digest": str, "urls": [str]}}.

    "fields" holds every field of the entry. The text of a field is its value
    on the key line plus every line under it (lists, maps, block scalars), as
    written. So 2 entries are equal only if each field is the same text.
    """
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
    item = None  # {key: [value on the key line, lines under it...]}
    key = None

    def scalar(v):
        v = v.strip()
        if len(v) >= 2 and v[0] == v[-1] and v[0] in "'\"":
            v = v[1:-1]
        return v

    def flush():
        nonlocal item, key
        if item is None:
            return
        fields = {}
        for k, body in item.items():
            while len(body) > 1 and not body[-1].strip():
                body.pop()
            fields[k] = "\n".join(body)
        name = scalar(item["name"][0]) if "name" in item else chart
        version = scalar(item["version"][0]) if "version" in item else ""
        digest = scalar(item["digest"][0]) if "digest" in item else ""
        if not name or not version or not digest:
            raise ValueError("an entry under %r has no name, version or digest" % chart)
        if (name, version) in out:
            raise ValueError("duplicate entry %s %s" % (name, version))
        urls = [
            scalar(l.strip()[2:])
            for l in item.get("urls", [])[1:]
            if l.startswith("    - ")
        ]
        out[(name, version)] = {"fields": fields, "digest": digest, "urls": urls}
        item = None
        key = None

    def shape(n, raw):
        return ValueError("%s has an unknown shape (line %d: %r)" % (path, n, raw))

    for n, raw in enumerate(lines, 1):
        indent = len(raw) - len(raw.lstrip(" "))
        text = raw.strip()
        # Inside an entry, a blank line or a deeper line belongs to the field
        # above it: a list item, a map key, or a line of a block scalar.
        if item is not None and key is not None and (not text or indent > 4):
            item[key].append(raw.rstrip())
            continue
        if not text or (text.startswith("#") and indent <= 2):
            continue
        if indent == 0:
            flush()
            in_entries = text == "entries:"
            chart = None
            continue
        if not in_entries:
            continue
        if indent == 2 and not text.startswith("- "):
            if not text.endswith(":"):
                raise shape(n, raw)
            flush()
            chart = scalar(text[:-1])
            continue
        if chart is None:
            raise shape(n, raw)
        if indent == 2:  # "- key: value" starts the next entry
            flush()
            item = {}
            text = text[2:]
        elif indent != 4 or item is None:
            raise shape(n, raw)
        elif text.startswith("- "):  # helm writes list items at the key indent
            if key is None:
                raise shape(n, raw)
            item[key].append(raw.rstrip())
            continue
        m = re.match(r"([A-Za-z0-9_]+):(?:\s+(.*))?$", text)
        if not m:
            raise shape(n, raw)
        key = m.group(1)
        if key in item:
            raise ValueError("%s has a field %s twice in one entry under %r" % (path, key, chart))
        item[key] = [(m.group(2) or "").strip()]
    flush()
    if not out and not empty_entries:
        raise ValueError("%s has an unknown shape (entries found but none parsed)" % path)
    return out


def oneline(t):
    return "\n" not in t and len(t) <= 120


problems = []
try:
    base = parse(base_path)
    cur = parse(os.path.join(releases, "index.yaml"))
except ValueError as e:
    print("cannot read an index.yaml: %s" % e)
    sys.exit(1)

# A published entry must stay exactly as it is: every field, not only the
# digest. A new url or appVersion is a hand edit, and so is a new created time.
for (name, ver), b in sorted(base.items()):
    c = cur.get((name, ver))
    if c is None:
        problems.append("%s %s was removed from index.yaml" % (name, ver))
        continue
    bf, cf = b["fields"], c["fields"]
    for k in sorted(set(bf) | set(cf)):
        if k not in cf:
            problems.append("%s was removed from %s %s" % (k, name, ver))
        elif k not in bf:
            problems.append("%s was added to %s %s" % (k, name, ver))
        elif bf[k] != cf[k]:
            if oneline(bf[k]) and oneline(cf[k]):
                problems.append(
                    "%s of %s %s changed (%s -> %s)" % (k, name, ver, bf[k], cf[k])
                )
            else:
                problems.append("%s of %s %s changed" % (k, name, ver))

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
