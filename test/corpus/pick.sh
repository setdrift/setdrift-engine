#!/usr/bin/env bash
# Picks corpus sets at random, reproducibly: the same seed always gives the same sets.
# Usage: test/corpus/pick.sh --seed N --count K [--tag cloud=aws ...] [--copy DIR] [--sets FILE]
# Prints one line per set (name, directory, tags), or with --copy the directory each was copied to.
# The seed goes to stderr on every run, so a failing run can be replayed with it.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./test/corpus/cmd/corpus pick "$@"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
