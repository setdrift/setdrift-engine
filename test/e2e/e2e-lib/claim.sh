#!/usr/bin/env bash
# the run lock and the cluster claims with their heartbeat, a part of e2e-lib.sh, which sources every part in order, never source it on its own

# e2e_studio_only takes what is starting and succeeds on the Studio, where fixture runs start, and stops it on any other host
# a run's lock and a test cluster's .up stamp are files on the host it runs on, so the Studio's backstop sees only the Studio's own
# and would down a cluster a run from another host is using, E2E_NOT_STUDIO=1 starts one elsewhere anyway, with a warning
e2e_studio_only() {
  local host
  host=$(hostname -s 2>/dev/null || hostname)
  [[ $host == studio ]] && return 0
  if [[ ${E2E_NOT_STUDIO:-} == 1 ]]; then
    say "WARNING: $1 on $host, not the Studio, the Studio's backstop can't see its lock and may down its cluster mid-run"
    return 0
  fi
  say "REFUSED: $1 starts only on the Studio, this is $host, set E2E_NOT_STUDIO=1 to start it here anyway"
  return 1
}

# e2e_mkdir_once takes a folder and makes it, failing when it is already there, the test and set every lock is built on
# it is perl's mkdir, the one mkdir(2) call, since the mkdir of uutils coreutils, which Ubuntu 26.04 ships, can let two racers both succeed
e2e_mkdir_once() { perl -e 'mkdir($ARGV[0]) or exit 1' "$1" 2>/dev/null; }

# e2e_lock takes a cloud and takes its lock, so two runs on one cloud never race, a lock whose run has ended is taken over
# taking it is one e2e_mkdir_once, and the pid goes in by a temporary file and a rename, so a reader never sees half a pid
# a takeover holds the lock's .takeover folder, renames the ended run's folder away and then makes a new one, so two takers never both win
e2e_lock() {
  local dir=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/locks/$1 holder stale
  mkdir -p "$(dirname "$dir")"
  if ! e2e_mkdir_once "$dir"; then
    holder=$(e2e_lock_holder "$dir")
    if e2e_lock_alive "$holder"; then
      say "another $1 run (pid ${holder/#starting/not yet written}) holds $dir, stopping before creating anything"
      return 1
    fi
    # only one taker at a time may take over, the folder is made by one e2e_mkdir_once and holds that takers pid
    if ! e2e_mkdir_once "$dir.takeover"; then
      say "another run is taking over the $1 lock at $dir, stopping before creating anything, remove $dir.takeover if no run is"
      return 1
    fi
    e2e_lock_pid "$dir.takeover"
    # reading the holder again under the takeover, since another taker may have finished one first
    holder=$(e2e_lock_holder "$dir")
    if e2e_lock_alive "$holder"; then
      rm -rf "$dir.takeover"
      say "another $1 run (pid ${holder/#starting/not yet written}) took the lock at $dir first, stopping before creating anything"
      return 1
    fi
    stale=$dir.stale.$$
    if mv "$dir" "$stale" 2>/dev/null; then rm -rf "$stale"; fi
    if ! e2e_mkdir_once "$dir"; then
      rm -rf "$dir.takeover"
      say "another $1 run took the lock at $dir first, stopping before creating anything"
      return 1
    fi
    # the pid goes in before the takeover folder goes, so no reader ever finds the new lock without either
    e2e_lock_pid "$dir"
    rm -rf "$dir.takeover"
    say "taking over the lock of an ended $1 run"
  else
    e2e_lock_pid "$dir"
  fi
  e2e_lock_dir=$dir
}

# e2e_lock_pid takes a lock folder and writes this run's pid in it, by a temporary file and a rename
e2e_lock_pid() {
  local tmp
  tmp=$(mktemp "$1/pid.XXXXXX")
  echo $$ >"$tmp"
  mv -f "$tmp" "$1/pid"
}

# e2e_lock_grace is how many seconds a lock folder, or its .takeover, with no pid yet counts as held,
# a run between its mkdir and its pid, read the same way by e2e_lock here and by lock_held in testclusters.sh
e2e_lock_grace=60

# e2e_lock_holder takes a lock folder and prints the pid that holds it, starting when it has no pid yet and is younger than e2e_lock_grace,
# or its age cant be read, and nothing when it has no pid and is older, or is gone
e2e_lock_holder() {
  local holder mt
  holder=$(cat "$1/pid" 2>/dev/null || true)
  [[ -n $holder ]] && { echo "$holder"; return 0; }
  [[ -d $1 ]] || return 0
  # GNU stat's -c %Y, then BSD stat's -f %m
  mt=$(stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null || true)
  # the pid may have gone in meanwhile
  holder=$(cat "$1/pid" 2>/dev/null || true)
  [[ -n $holder ]] && { echo "$holder"; return 0; }
  if [[ ! $mt =~ ^[0-9]+$ ]] || (($(date +%s) - mt < e2e_lock_grace)); then echo starting; fi
  return 0
}

# e2e_lock_alive takes what e2e_lock_holder printed, and a pid that doesnt count, and succeeds when that holder is a live run
e2e_lock_alive() {
  [[ $1 == starting ]] && return 0
  [[ -n $1 && $1 != "${2:-}" ]] && kill -0 "$1" 2>/dev/null
}

# e2e_unlock gives the lock back, called by the cleanup of the script that took it, and only while this run holds it
e2e_unlock() {
  if [[ -n ${e2e_lock_dir:-} ]] && [[ $(cat "$e2e_lock_dir/pid" 2>/dev/null || true) == "$$" ]]; then
    rm -rf "$e2e_lock_dir"
  fi
  e2e_lock_dir=""
}

# e2e_claim takes a run id, a cloud and a cluster name, and says the cluster is this run's, so the backstop doesnt alarm on it
# a claim is one file per cluster holding this run's pid, its id and a heartbeat, so one run never covers another's cluster
# a helper renews the heartbeat every minute while the run lives, so a crashed run's claim goes stale and the backstop alarms again
e2e_claim() {
  local f id=$1 helper
  f=$(e2e_claim_file "$2" "$3")
  mkdir -p "$(dirname "$f")"
  e2e_claim_beat "$f" "$id"
  (
    while sleep "${E2E_CLAIM_BEAT:-60}" || true; do
      # stopping once the run has ended, or the claim was given back or taken by another run
      kill -0 $$ 2>/dev/null || exit 0
      [[ $(cat "$f" 2>/dev/null || true) == "$$ "* ]] || exit 0
      e2e_claim_beat "$f" "$id" || true
    done
  ) </dev/null >/dev/null 2>&1 &
  helper=$!
  # the watchdog's stop of the run spares the helper, since the cluster is still the run's while the cleanup deletes it
  e2e_spare "$helper"
  e2e_claimed+=("$f:$helper")
}
e2e_claimed=()

# e2e_claim_file takes a cloud and a cluster name and prints the path of its claim
e2e_claim_file() { echo "${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/claims/$1.$2"; }

# e2e_claim_beat takes a claim file and a run id and writes the claim with the time now, by a temporary file and a rename
e2e_claim_beat() {
  echo "$$ $2 $(date +%s)" >"$1.$$.tmp" && mv -f "$1.$$.tmp" "$1"
}

# e2e_claimed_by_run takes a cloud, a cluster name and the seconds a heartbeat stays good, and succeeds when a live run claims the cluster
# a heartbeat that old, unreadable or more than 5 minutes ahead of the clock protects nothing
e2e_claimed_by_run() {
  local holder id beat rest age
  { read -r holder id beat rest <"$(e2e_claim_file "$1" "$2")"; } 2>/dev/null || return 1
  [[ $holder =~ ^[1-9][0-9]*$ && -n $id && $beat =~ ^[0-9]{1,12}$ && -z $rest ]] || return 1
  age=$(($(date +%s) - 10#$beat))
  ((age >= -300 && age < $3)) && kill -0 "$holder" 2>/dev/null
}

# e2e_unclaim gives back every claim of this run, called by the cleanup, a claim another run has since taken is left
e2e_unclaim() {
  local c f
  for c in ${e2e_claimed[@]+"${e2e_claimed[@]}"}; do
    f=${c%:*}
    # waiting on the helper here keeps bash from printing that it ended
    { kill "${c##*:}" && wait "${c##*:}"; } 2>/dev/null || true
    if [[ $(cat "$f" 2>/dev/null || true) == "$$ "* ]]; then rm -f "$f"; fi
  done
  e2e_claimed=()
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
