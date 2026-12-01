#!/bin/sh
set -eu
cd "$(dirname "$0")"
root=$(cd .. && pwd)
# Keep the caller's DATA_DIR/PORT; .env's DATA_DIR is the production path.
caller_data=${DATA_DIR:-}
caller_port=${PORT:-}
# Load the repo-root .env into this process only. Values are never printed.
if [ -f "$root/.env" ]; then
    set -a
    # shellcheck disable=SC1091
    . "$root/.env"
    set +a
fi
export DATA_DIR="${caller_data:-$root/data/dev}"
[ -z "$caller_port" ] || export PORT="$caller_port"
tmp=$(mktemp -d)
pid=
cleanup() {
    if [ -n "$pid" ]; then
        kill -TERM "$pid" 2>/dev/null || :
        wait "$pid" 2>/dev/null || :
    fi
    rm -rf "$tmp"
}
trap cleanup 0
trap 'exit 130' INT
trap 'exit 143' TERM
go build -o "$tmp/dev" ./cmd/dev
"$tmp/dev" &
pid=$!
wait "$pid"
