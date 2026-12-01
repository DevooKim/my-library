#!/bin/sh
# Backup -> restore verification in two fully isolated compose projects (temporary volumes,
# throwaway credentials, loopback ports). Never touches a real volume or .env. Cleans up what it creates.
set -eu
cd "$(dirname "$0")/.."

PA="mylib-vr-a-$$"; PB="mylib-vr-b-$$"
PORT_A="${VERIFY_PORT_A:-18091}"; PORT_B="${VERIFY_PORT_B:-18092}"
TMP="$(mktemp -d)"
cleanup() {
  docker compose --env-file "$TMP/env-a" -p "$PA" down -v --remove-orphans >/dev/null 2>&1 || true
  docker compose --env-file "$TMP/env-b" -p "$PB" down -v --remove-orphans >/dev/null 2>&1 || true
  rm -rf "$TMP"
}
trap cleanup EXIT

rand() { LC_ALL=C tr -dc 'a-f0-9' </dev/urandom | head -c 48; }
umask 077
PW="verify-$(rand)"; SECRET="$(rand)"
for x in a b; do
  p=$PORT_A; [ "$x" = b ] && p=$PORT_B
  printf 'APP_PASSWORD=%s\nSESSION_SECRET=%s\nHOST_PORT=%s\nBIND_ADDR=127.0.0.1\n' "$PW" "$SECRET" "$p" >"$TMP/env-$x"
done
da() { docker compose --env-file "$TMP/env-a" -p "$PA" "$@"; }
db() { docker compose --env-file "$TMP/env-b" -p "$PB" "$@"; }
wait_up() { # url
  i=0; while [ "$i" -lt 40 ]; do curl -fsS "$1/healthz" >/dev/null 2>&1 && return 0; i=$((i+1)); sleep 1; done
  echo "server did not come up: $1" >&2; return 1
}
login() { # url jar
  printf '{"password":"%s"}' "$PW" | curl -fsS -c "$2" -H 'Content-Type: application/json' -d @- "$1/api/auth/login" -o /dev/null
}
# Compare only user data: work list sorted by id (poster URLs etc. are part of the contract).
norm() { python3 -c 'import json,sys; d=json.load(sys.stdin); print(json.dumps(sorted(d,key=lambda w:w["id"]),sort_keys=True,indent=1))'; }
A="http://127.0.0.1:$PORT_A"; B="http://127.0.0.1:$PORT_B"

echo "== A: start, log in, create records"
da up -d --no-build; wait_up "$A"; login "$A" "$TMP/jar-a"
# unauthenticated access must be refused
test "$(curl -s -o /dev/null -w '%{http_code}' "$A/api/works")" = 401
echo "ok: unauthenticated /api/works -> 401"
reg() { # json
  curl -fsS -b "$TMP/jar-a" -H 'Content-Type: application/json' -d "$1" "$A/api/works"
}
r1=$(reg '{"type":"movie","source":"manual","manual":{"title":"복원 검증 영화","creators":["감독"]},"rating":9,"review":"리뷰 한 줄"}')
r2=$(reg '{"type":"book","source":"manual","manual":{"title":"복원 검증 책"},"status":"in_progress"}')
id2=$(printf '%s' "$r2" | python3 -c 'import json,sys; print(json.load(sys.stdin)["work"]["id"])')
curl -fsS -b "$TMP/jar-a" -X PATCH -H 'Content-Type: application/json' \
  -d '{"startedAt":"2026-01-02","finishedAt":"2026-01-09","rating":7,"status":"done"}' "$A/api/works/$id2/entry" -o /dev/null
curl -fsS -b "$TMP/jar-a" "$A/api/works" | norm >"$TMP/before.json"
test "$(python3 -c 'import json;print(len(json.load(open("'"$TMP"'/before.json"))))')" -ge 2

echo "== A: backup"
curl -fsS -b "$TMP/jar-a" -D "$TMP/hdr" -o "$TMP/backup.zip" "$A/api/backup"
grep -qi 'application/zip' "$TMP/hdr"
unzip -Z1 "$TMP/backup.zip" | grep -qx manifest.json
unzip -Z1 "$TMP/backup.zip" | grep -qx library.db
if unzip -Z1 "$TMP/backup.zip" | grep -E '(^|/)\.env|\.tmp-|-wal$|-shm$'; then echo "forbidden entry in backup" >&2; exit 1; fi
echo "ok: backup zip has manifest + snapshot, no env/tmp/wal"
curl -fsS -b "$TMP/jar-a" "$A/api/export.json" -o /dev/null
curl -fsS -b "$TMP/jar-a" "$A/api/export.csv" -o /dev/null
echo "ok: json/csv export"

echo "== B: new empty volume, restore BEFORE starting the server"
db run --rm --no-deps -v "$TMP/backup.zip:/backup.zip:ro" app restore /backup.zip
# Restoring again into the now non-empty volume must refuse and change nothing.
if db run --rm --no-deps -v "$TMP/backup.zip:/backup.zip:ro" app restore /backup.zip >/dev/null 2>&1; then
  echo "restore overwrote a non-empty volume" >&2; exit 1
fi
echo "ok: second restore into non-empty volume refused"
db up -d --no-build; wait_up "$B"; login "$B" "$TMP/jar-b"
curl -fsS -b "$TMP/jar-b" "$B/api/works" | norm >"$TMP/after.json"
cmp "$TMP/before.json" "$TMP/after.json"
echo "ok: restored works identical (ratings, dates, reviews)"

echo "== corrupt zip must not write"
printf 'not a zip' >"$TMP/bad.zip"
if docker run --rm -v "$TMP/bad.zip:/bad.zip:ro" --tmpfs /fresh:uid=10001 my-library:local restore -data /fresh /bad.zip >/dev/null 2>&1; then
  echo "corrupt zip accepted" >&2; exit 1
fi
echo "ok: corrupt zip rejected"
echo "ALL OK"
