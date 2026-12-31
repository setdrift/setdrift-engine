#!/usr/bin/env bash
# the goose check, a few seconds of the cheap tells that most often failed a long run late, run before it
# each test here is a static read of the repo that failed CI or a kind run minutes in, in the 7 days to 2026-12-31
#   TestNoRawErrorText, a raw error turned into text, failed the test and race jobs 60 times, a median 18 minutes in
#   TestEveryWaitFitsItsDeadline and TestNoCallGetsPastItsDeadline, a shell wait past its deadline, failed race (rest) 8 times
#   TestChartContainersHaveLimits, a chart container without a request or limit, failed the kind footprint check 7 times, 11 to 21 minutes in
# the full tests still run behind it, a pass here proves nothing more than the tells are absent
set -euo pipefail

cd "$(dirname "$0")/.."

#   goose.sh        every check, for CI's door, where the build cache is warm, about 5 seconds
#   goose.sh kind   the checks a kind or cloud run can fail on, without TestNoRawErrorText, which type checks the whole module and takes minutes on a cold cache
case ${1:-ci} in
ci)
  run='^(TestNoRawErrorText|TestEveryWaitFitsItsDeadline|TestNoCallGetsPastItsDeadline|TestChartContainersHaveLimits)$'
  pkgs=(./internal/rawerr ./test/e2e ./deploy/agent)
  ;;
kind)
  run='^(TestEveryWaitFitsItsDeadline|TestNoCallGetsPastItsDeadline|TestChartContainersHaveLimits)$'
  pkgs=(./test/e2e ./deploy/agent)
  ;;
*)
  echo "goose.sh: say ci or kind, not $1" >&2
  exit 2
  ;;
esac

# the step running it caps its time too, this keeps a hung test from holding a local run
go test -count=1 -timeout 2m -run "$run" "${pkgs[@]}"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
