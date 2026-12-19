#!/usr/bin/env bash
# Prints the packages with integration tests: those whose test files change
# with the integration tag. go test ./... covers the others.
set -euo pipefail
cd "$(dirname "$0")/.."
files='{{.ImportPath}} {{join .TestGoFiles " "}} {{join .XTestGoFiles " "}}'
comm -13 <(go list -f "$files" ./... | sort) <(go list -tags=integration -f "$files" ./... | sort) | cut -d' ' -f1
