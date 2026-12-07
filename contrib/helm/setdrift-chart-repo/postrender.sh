#!/bin/sh
# runs setdrift helm-postrender under whichever name SetDrift was installed as
# setdrift for a release binary, kubectl-setdrift for a kubectl plugin like one from krew
# the arguments are the ones Helm passes from --post-renderer-args
# checking each name in turn, if one is on PATH the script becomes it with exec
for cmd in setdrift kubectl-setdrift; do
  if command -v "$cmd" >/dev/null 2>&1; then
    exec "$cmd" helm-postrender "$@"
  fi
done
# neither name is on PATH, so it exits with 127, the code sh gives a missing command
echo "setdrift-chart-repo: neither setdrift nor kubectl-setdrift is on PATH; install SetDrift first" >&2
exit 127

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
