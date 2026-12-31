#!/usr/bin/env bash
# measures SetDrift's footprint over a run and checks its CronJobs leave nothing behind, sourced by fixture.sh and kind.sh
# footprint-watch.py does the reading, this holds the steps
# the caller sources e2e-lib.sh first and defines say, and sets e2e_ctx to the cluster's context and e2e_keep to the run's folder
#
# footprint.json in the run's folder holds, per SetDrift container, CPU and memory used (median and peak), requests, limits, image size,
# and per namespace its Pod count and total use. its a measurement, it fails a run only when a container is missing a CPU or memory
# request or limit, went over a limit, or couldnt be measured
# E2E_FOOTPRINT=off skips it, E2E_FOOTPRINT_EVERY is the seconds between samples, 30 by default

fp_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fp_pid=""

# fp_start starts sampling in the background
fp_start() {
  [[ ${E2E_FOOTPRINT:-} != off ]] || return 0
  : >"$e2e_keep/footprint-samples.jsonl"
  python3 -I "$fp_dir/footprint-watch.py" watch "$e2e_ctx" "$e2e_keep/footprint-samples.jsonl" "${E2E_FOOTPRINT_EVERY:-30}" </dev/null >&2 &
  fp_pid=$!
}

# fp_stop stops the sampling, safe when none runs
fp_stop() {
  [[ -n $fp_pid ]] || return 0
  kill "$fp_pid" 2>/dev/null || true
  wait "$fp_pid" 2>/dev/null || true
  fp_pid=""
}

# fp_report takes one last sample, writes footprint.json, prints the table and fails on a problem it lists
fp_report() {
  [[ ${E2E_FOOTPRINT:-} != off ]] || { say "NOTE: the footprint measurement is off (E2E_FOOTPRINT=off)"; return 0; }
  fp_stop
  python3 -I "$fp_dir/footprint-watch.py" sample "$e2e_ctx" "$e2e_keep/footprint-samples.jsonl" </dev/null || say "WARNING: the last footprint sample failed"
  say "SetDrift's footprint, kept in $e2e_keep/footprint.json:"
  python3 -I "$fp_dir/footprint-watch.py" report "$e2e_ctx" "$e2e_keep/footprint-samples.jsonl" "$e2e_keep/footprint.json" </dev/null >&2
}

# fp_cronjob_left takes the run's namespace prefix, - for none, and its other namespaces, and prints what CronJobs left behind
# in them anything a CronJob made, and of SetDrift's own, Jobs over the history limits or past their TTL and Pods or ConfigMaps that outlived their maker
# LEFTOVERS_GONE=1 says SetDrift is uninstalled, so anything of its CronJobs and Jobs is left. it fails when the cluster cant be read
fp_cronjob_left() {
  local objs rc=0
  objs=$(mktemp)
  if kubectl --context "$e2e_ctx" --request-timeout=60s get cronjobs,jobs,pods,configmaps -A -o json >"$objs"; then
    python3 -I "$fp_dir/footprint-watch.py" leftovers "$objs" "$@" </dev/null || rc=1
  else
    rc=1
  fi
  rm -f "$objs"
  return "$rc"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
