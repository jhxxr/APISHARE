#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export CGO_ENABLED=0
export PYTHONDONTWRITEBYTECODE=1
go test ./... -count=1
go vet ./...
node --test tests/*.test.cjs
python -m unittest discover -s scripts -p 'test_*.py'
build_dir="$(mktemp -d)"
trap 'rm -rf "$build_dir"' EXIT
go build -trimpath -o "$build_dir/apishare" ./cmd/apishare
