#!/bin/sh
# Local compose smoke: isolated project, temporary volume, throwaway credentials, loopback port.
# Touches only resources it creates (project mylib-smoke-$$) and removes them on exit.
set -eu
cd "$(dirname "$0")/.."

PORT_SMOKE="${SMOKE_PORT:-18090}"
PROJECT="mylib-smoke-$$"
TMP="$(mktemp -d)"
trap 'docker compose --env-file "$TMP/env" -p "$PROJECT" down -v --remove-orphans >/dev/null 2>&1 || true; rm -rf "$TMP"' EXIT

rand() { LC_ALL=C tr -dc 'a-f0-9' </dev/urandom | head -c 48; }
umask 077
{
  echo "APP_PASSWORD=smoke-$(rand)"
  echo "SESSION_SECRET=$(rand)"
  echo "HOST_PORT=$PORT_SMOKE"
  echo "BIND_ADDR=127.0.0.1"
} >"$TMP/env"

dc() { docker compose --env-file "$TMP/env" -p "$PROJECT" "$@"; }
wait_healthy() {
  i=0
  while [ "$i" -lt 40 ]; do
    [ "$(docker inspect -f '{{.State.Health.Status}}' "$(dc ps -q app)" 2>/dev/null)" = healthy ] && return 0
    i=$((i + 1)); sleep 2
  done
  echo "not healthy" >&2; dc logs --tail 20 app >&2; return 1
}
url="http://127.0.0.1:$PORT_SMOKE"

dc up -d --no-build
wait_healthy
curl -fsS "$url/healthz" | grep -q '"status":"ok"'
curl -fsS -o /dev/null "$url/"
echo "ok: healthy, SPA served"

dc exec -T app sh -c 'test "$(id -u)" = 10001 && test -w /data && test -f /data/library.db'
echo "ok: non-root, /data writable, DB created"

# Data must survive container replacement (volume, not the container layer).
dc exec -T app sh -c 'echo persist >/data/.smoke-marker'
dc down
dc up -d --no-build
wait_healthy
dc exec -T app sh -c 'test "$(cat /data/.smoke-marker)" = persist'
echo "ok: /data persists across container replacement"
