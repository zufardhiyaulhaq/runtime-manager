#!/usr/bin/env bash
# Checks a built runtime-manager image. Usage: scripts/check-image.sh <image>
# It starts a throwaway postgres:17 container and removes it on exit.
set -euo pipefail

image="${1:?usage: check-image.sh <image>}"
work="$(mktemp -d)"
pg="rm-check-pg-$$"
app="rm-check-app-$$"

cleanup() {
  docker rm -f "$app" "$pg" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }

docker image inspect "$image" >/dev/null 2>&1 || fail "image $image does not exist"

# 1. The version command prints the build version.
want="${image##*:}"
got="$(docker run --rm "$image" version)"
[ "$got" = "$want" ] || [ "${got#*"$want"}" != "$got" ] || fail "version prints '$got', want '$want'"
echo "ok: version prints $got"

# 2. Non-root user and both ports.
user="$(docker inspect -f '{{.Config.User}}' "$image")"
[ "$user" = "65532:65532" ] || fail "user is '$user', want 65532:65532"
ports="$(docker inspect -f '{{range $p, $_ := .Config.ExposedPorts}}{{$p}} {{end}}' "$image")"
for p in 8080/tcp 9090/tcp; do
  case " $ports" in *" $p "*) ;; *) fail "port $p is not exposed (have: $ports)";; esac
done
echo "ok: user $user, ports $ports"

# 3. No shell in the image.
if docker run --rm --entrypoint sh "$image" -c true >/dev/null 2>&1; then
  fail "the image has a shell"
fi
echo "ok: no shell"

# 4. The binary serves the UI.
docker run -d --name "$pg" -e POSTGRES_PASSWORD=pw -e POSTGRES_DB=rm -p 127.0.0.1::5432 postgres:17 >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -U postgres -d rm >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -U postgres -d rm >/dev/null 2>&1 || fail "postgres did not start"
sleep 2

cat >"$work/config.yaml" <<'YAML'
listen: ":8080"
ops_listen: ":9090"
YAML
chmod 755 "$work"
chmod 644 "$work/config.yaml"

key="$(head -c 32 /dev/urandom | base64)"
docker run -d --name "$app" \
  --link "$pg:db" \
  -e "DATABASE_URL=postgres://postgres:pw@db:5432/rm?sslmode=disable" \
  -e "RUNTIME_MANAGER_DB_KEY=$key" \
  -v "$work/config.yaml:/etc/runtime-manager/config.yaml:ro" \
  -p 127.0.0.1::8080 -p 127.0.0.1::9090 "$image" >/dev/null

http_port="$(docker port "$app" 8080/tcp | head -1 | sed 's/.*://')"
ops_port="$(docker port "$app" 9090/tcp | head -1 | sed 's/.*://')"

ready=""
for _ in $(seq 1 60); do
  if [ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$ops_port/readyz" || true)" = "200" ]; then
    ready=1; break
  fi
  [ "$(docker inspect -f '{{.State.Running}}' "$app")" = "true" ] || break
  sleep 1
done
if [ -z "$ready" ]; then
  docker logs "$app" >&2 || true
  fail "/readyz did not return 200"
fi
echo "ok: /readyz is 200"

body="$(curl -s "http://127.0.0.1:$http_port/")"
case "$body" in *"UI not built"*) fail "the binary has no UI";; esac
case "$body" in *"<html"*|*"<!doctype"*|*"<!DOCTYPE"*) ;; *) fail "GET / is not HTML: ${body:0:80}";; esac
echo "ok: GET / serves the UI"
echo "PASS"
