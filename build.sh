#!/usr/bin/env bash
# Cross-compile release binaries. Run from the repository root.
set -euo pipefail
cd "$(dirname "$0")"

VERSION="${VERSION:-1.0.0}"
mkdir -p dist
LDFLAGS="-s -w -X main.version=${VERSION}"

echo "==> go mod tidy"
go mod tidy

echo "==> linux/amd64"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o dist/mas-panel-linux-amd64 .

echo "==> linux/arm64"
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$LDFLAGS" -o dist/mas-panel-linux-arm64 .

echo "==> windows/amd64"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o dist/mas-panel-windows-amd64.exe .

echo "==> artifacts"
ls -lh dist/
