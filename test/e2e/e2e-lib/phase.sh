#!/usr/bin/env bash
# say, the run's folder and phase, a part of e2e-lib.sh, which sources every part in order, never source it on its own

# say takes a message and prints it to stderr with the UTC time, unless the script already has its own
declare -F say >/dev/null || say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }

# e2e_keep_dir takes a name like aks and makes the folder the run keeps its snapshots, diagnostics and teardown snapshot in, at the start of the run
# it holds no secret values, but it names the cloud account, so it never goes into Git
e2e_keep_dir() {
  e2e_keep=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e}/$1-$(date -u +%Y%m%dT%H%M%SZ)
  mkdir -p "$e2e_keep"
}

# phase takes a name and a command, and runs the command as that phase, printing when it started and how long it took
# it is called plainly, never in an if or ||, so set -e still stops the run inside it, and e2e_phase names the phase that failed for the cleanup
phase() {
  local phase_name=$1 phase_t0
  shift
  # e2e_phase is read by the cleanup of the script that sourced this file
  # shellcheck disable=SC2034
  e2e_phase=$phase_name
  phase_t0=$(date +%s)
  say "phase $phase_name"
  "$@"
  say "phase $phase_name done in $(( $(date +%s) - phase_t0 ))s"
  # shellcheck disable=SC2034
  e2e_phase=""
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
