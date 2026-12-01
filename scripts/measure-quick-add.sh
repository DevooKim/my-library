#!/bin/sh
# Measures quick-add timing against a fresh, throwaway DATA_DIR on a spare port.
# Never touches data/dev or a running dev server. Keys come from .env in a subshell and are never printed.
# Usage (repo root, after `make build`): sh scripts/measure-quick-add.sh
set -eu
cd "$(dirname "$0")/.."
[ -x bin/my-library ] || { echo "run make build first" >&2; exit 1; }
data=$(mktemp -d "${TMPDIR:-/tmp}/quick-add-data.XXXXXX")
port=${QUICK_ADD_PORT:-18490}
pid=
cleanup() {
    if [ -n "$pid" ]; then kill -TERM "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :; fi
    rm -rf "$data"
}
trap cleanup 0
trap 'exit 130' INT
trap 'exit 143' TERM
(
    if [ -f .env ]; then set -a; . ./.env; set +a; fi
    DATA_DIR="$data" PORT="$port" exec ./bin/my-library
) >"$data/server.log" 2>&1 &
pid=$!
i=0
until curl -sf "http://127.0.0.1:$port/healthz" >/dev/null; do
    i=$((i + 1)); [ "$i" -lt 50 ] || { echo "server did not start" >&2; exit 1; }
    sleep 0.2
done
node scripts/measure-quick-add.mjs "http://127.0.0.1:$port"
