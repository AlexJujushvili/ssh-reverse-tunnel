#!/usr/bin/env sh
set -eu

export CGO_ENABLED=0
export GOOS=windows
export GOARCH=amd64

mkdir -p ./bin
go build -ldflags="-s -w" -o ./bin/rssh.exe ./cmd/rssh-agent

echo "Built ./bin/rssh.exe successfully."