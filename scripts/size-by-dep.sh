#!/usr/bin/env bash
# prints how much of the setdrift binary each module takes, largest first
# it builds linux/amd64 with symbols, sums go tool nm -size by the package each symbol is in, and maps packages to modules
# go list gives the package to module map, so a package is never guessed from its path
# a pull request that adds a dependency runs it before and after, so the cost of each sdk shows
# the numbers are symbol sizes, which leave out the line tables, so the total is well under the binary
# compare runs with each other, not with make size
set -euo pipefail

# running from the repo root no matter where the script was called from
cd "$(dirname "$0")/.."
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT

# listing package|module for every package linked in, std for the standard library
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go list -deps \
  -f '{{.ImportPath}}|{{with .Module}}{{.Path}}{{else}}std{{end}}' ./cmd/setdrift >"$out/modules"
# without -s -w, so the symbols are there to read
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o "$out/setdrift" ./cmd/setdrift
# reading every symbol with its size
go tool nm -size "$out/setdrift" >"$out/symbols"

# summing the symbol sizes by module, then sorting them largest first
awk -F'|' '
  # the package to module map, read first
  NR == FNR { mod[$1] = $2; next }
  {
    # nm prints address, size, type, then the name
    # skipping B and b, zeroed memory the binary doesnt hold, like a 32 MiB fips buffer
    size = $2; name = $4
    if ($3 == "B" || $3 == "b") next
    # dropping the prefixes the linker puts on types and itabs, and generic arguments
    sub(/^(type:|go:itab\.)?\*?/, "", name); sub(/\[.*/, "", name)
    # the package is everything up to the first dot after the last slash
    i = match(name, /\/[^\/]*$/); head = i ? substr(name, 1, i) : ""; tail = i ? substr(name, i + 1) : name
    pkg = head substr(tail, 1, index(tail ".", ".") - 1)
    # walking up the path when the symbol is in a package go list didnt name, like a generated one
    while (pkg != "" && !(pkg in mod)) { if (!sub(/\/[^\/]*$/, "", pkg)) pkg = "" }
    m = pkg in mod ? mod[pkg] : "other (runtime tables)"
    total += size; by[m] += size
  }
  END {
    for (m in by) printf "%9.2f MiB  %s\n", by[m] / 1048576, m
    printf "%9.2f MiB  total\n", total / 1048576 > "/dev/stderr"
  }
' FS='|' "$out/modules" FS=' ' "$out/symbols" | sort -rn

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
