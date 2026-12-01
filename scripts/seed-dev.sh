#!/bin/sh
set -eu

cd "$(dirname "$0")/../server"
exec go run ./cmd/seed-dev
