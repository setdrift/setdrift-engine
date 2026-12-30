#!/usr/bin/env bash
# holds the lanes of a ground-truth run, one background process group per source cloud, sourced by run.sh and lanes_test.go
# each lane runs in its own process group, so stopping it stops every case, kubectl and sleep it started, never only the lane's shell
# the cleanup stops every lane and waits for it before it lists or deletes anything, so no case applies while the cleanup deletes
# it runs on the bash 3.2 macOS ships, so no associative arrays, mapfile or wait -n
#
# the caller defines say, as e2e-lib.sh does

# the pids of the running lanes, each its process group's id too
gt_lane_pids=()

# gt_lane_start takes a log file and a command, and runs the command in the background in a process group of its own
gt_lane_start() {
  local log=$1
  shift
  # job control gives each background job its own process group, turned off again at once so nothing else changes
  # stdin is /dev/null, so a CLI that asks a question fails at once instead of waiting on a lane nobody types in
  set -m
  "$@" >"$log" 2>&1 </dev/null &
  gt_lane_pids+=($!)
  set +m
}

# gt_lanes_wait waits for every lane and succeeds when each ended well
gt_lanes_wait() {
  local p fail=0
  for p in ${gt_lane_pids[@]+"${gt_lane_pids[@]}"}; do
    wait "$p" || fail=1
  done
  gt_lane_pids=()
  ((fail == 0))
}

# gt_lanes_stop stops every lane still running, TERM to its whole process group, KILL after 30 seconds, and waits for it
# it fails when a lane's process group is still there after the KILL, which the cleanup says loudly
gt_lanes_stop() {
  local p left=0 end
  for p in ${gt_lane_pids[@]+"${gt_lane_pids[@]}"}; do
    kill -TERM -- "-$p" 2>/dev/null || true
  done
  end=$(($(date +%s) + 30))
  for p in ${gt_lane_pids[@]+"${gt_lane_pids[@]}"}; do
    while kill -0 -- "-$p" 2>/dev/null && (($(date +%s) < end)); do sleep 1; done
    if kill -0 -- "-$p" 2>/dev/null; then
      say "lane $p didnt stop on TERM, killing it"
      kill -KILL -- "-$p" 2>/dev/null || true
      sleep 1
    fi
    wait "$p" 2>/dev/null || true
    if kill -0 -- "-$p" 2>/dev/null; then
      say "FAILED: lane $p is still running after KILL"
      left=1
    fi
  done
  gt_lane_pids=()
  ((left == 0))
}

# gt_workers_wait takes a number and waits until fewer of this shell's background jobs than that are running
gt_workers_wait() {
  while (($(jobs -pr | wc -l) >= $1)); do sleep 2; done
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
