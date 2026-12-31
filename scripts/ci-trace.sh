#!/usr/bin/env bash
# go test -exec runs each test binary through this, strace records every file it and the processes it starts open, for ci-readers.sh
# go test starts the binary in its package's folder, the folder goes beside the trace
# strace exits with the test's own status, and fails the test if it cant trace

set -euo pipefail

f=$CI_TRACE/$$
pwd -P >"$f.dir"
exec strace -f --seccomp-bpf -qq -y -e trace=open,openat,openat2 -e status=successful -o "$f" "$@"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
