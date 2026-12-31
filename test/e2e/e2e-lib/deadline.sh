#!/usr/bin/env bash
# the deadlines, e2e_timed, the CLI bounds, the watchdog and the helpers it spares, a part of e2e-lib.sh, which sources every part in order, never source it on its own

# e2e_spare_file holds the process ids of the helpers a cleanup still needs, one a line, which the watchdog spares, see e2e_spare
e2e_spare_file=${TMPDIR:-/tmp}/sd-e2e-spare.$$

# e2e_spare takes the process id of a helper the cleanup still needs, like caffeinate, and keeps it from the watchdog's stop of the run,
# the watchdog reads the file when it fires, so a helper started after it is spared too, and the cleanup removes the file
e2e_spare() {
  echo "$1" >>"$e2e_spare_file"
}

# e2e_stay_awake keeps the Mac awake while the run lives, since traps dont run while it sleeps and a cluster bills on
# its process id is e2e_awake_pid, which the watchdog spares, so the Mac stays awake through the cleanup
e2e_stay_awake() {
  if command -v caffeinate >/dev/null; then
    caffeinate -dims -w $$ 2>/dev/null &
    e2e_awake_pid=$!
    e2e_spare "$e2e_awake_pid"
  fi
  return 0
}

# e2e_deadline takes a command and runs it with a wall-clock limit of E2E_CLI_DEADLINE seconds, 120 by default, so a hung cloud call
# can't hold the run, the command fails when the limit cuts it, and it fails before running it when neither timeout nor gtimeout is there
# timeout runs a program in a process of its own, so a shell function, which only a test's stand-in for a cloud CLI is, runs as it is
e2e_deadline() {
  if [[ $(type -t "$1") == function ]]; then "$@"; return; fi
  e2e_timed "$@"
}

# e2e_tree_runner is perl that takes a limit in seconds and a program, runs the program and, at the limit or on a TERM, stops every process
# under it, with TERM, then with KILL 5 seconds later, so a helper the program started never holds the pipe a caller reads
# it keeps the deadline itself, since timeout, told of a ctrl-c, drops its deadline (BSD) or kills its child 10 seconds on (GNU, -k)
# it outlives a ctrl-c, which the program still gets from the terminal, so a program that ignores it is still cut at the limit, and then it
# exits 130, as after a ctrl-c, which retry never retries, else it exits as the program did, or 124 at the limit
# it keeps the program in the run's process group, never one of its own, which ctrl-c wouldn't reach and where a read of the terminal stops
# it, so it finds what to stop by walking the tree every second, and after a ctrl-c it stops what the walk saw, like a background helper
# of a wrapper, which ignores ctrl-c and would hold the pipe once the wrapper ends, a helper that leaves the tree within a second is missed
# shellcheck disable=SC2089 # perl, passed as one argument
e2e_tree_runner='
  use Time::HiRes qw(time alarm);
  my $limit = shift;
  # a limit of 0 would disarm the alarm and a negative one kill perl, either way the program would run with no deadline
  if ($limit !~ /^[0-9]*\.?[0-9]+$/ || $limit < 0.01) { warn "the deadline must be a number of seconds over 0, not $limit\n"; exit 125 }
  my ($int, @seen) = (0);
  sub under { map { (under($_), $_) } split " ", `pgrep -P $_[0]` }
  sub stop {
    my %all = map { $_ => 1 } under($$), @_;
    my @all = grep { kill 0, $_ } keys %all;
    kill "TERM", @all;
    for (1 .. 50) { waitpid -1, 1; last unless grep { kill 0, $_ } @all; select undef, undef, undef, 0.1 }
    kill "KILL", grep { kill 0, $_ } @all;
  }
  my $pid = fork // exit 125;
  if (!$pid) { exec { $ARGV[0] } @ARGV or do { warn "cant run $ARGV[0]: $!\n"; exit 127 } }
  $SIG{INT} = $SIG{QUIT} = sub { $int = $_[0] eq "INT" ? 130 : 131 };
  $SIG{TERM} = sub { stop(@seen); exit($int || 143) };
  my $end = time + $limit;
  # the time left is read again after each walk, which can run past the limit under load, and a wait under 10 ms counts as none left,
  # since a negative alarm kills perl, which would leave the program running, and one that rounds to 0 disarms the alarm
  sub arm {
    my $left = $end - time;
    if ($left < 0.01) { stop(@seen); exit($int || 124) }
    alarm($left < 1 ? $left : 1);
  }
  $SIG{ALRM} = sub { if (time >= $end) { stop(@seen); exit($int || 124) } @seen = under($$); arm() };
  arm();
  waitpid $pid, 0;
  my $rc = $? & 127 ? 128 + ($? & 127) : $? >> 8;
  alarm 0;
  stop(@seen) if $int;
  exit($int && $rc ? $int : $rc);
'

# e2e_seconds takes what a limit is for and the limit, and succeeds when it is a whole number of seconds over 0, else it says so and fails,
# since a limit of 0 means none to timeout and to perl's alarm, and a sleep of 0 or less ends at once
e2e_seconds() {
  [[ $2 =~ ^[0-9]+$ ]] && ((10#$2 > 0)) && return 0
  say "FAILED: $1 must be a whole number of seconds over 0, not '$2'"
  return 1
}

# e2e_timed takes a program and its arguments and runs the program with a deadline, E2E_CLI_DEADLINE seconds, else the limit e2e_bound_clis set, else 120
# it runs the program found on PATH, never a shell function of its name, so a wrapper of e2e_bound_clis can call it
# with neither timeout nor gtimeout it runs the program with no deadline and warns, since a delete that never runs leaves what it should remove,
# a run checks for them before it makes anything, see e2e_tools_ready
e2e_timed() {
  local t rc=0 limit=${E2E_CLI_DEADLINE:-${e2e_cli_limit:-120}} start
  e2e_seconds "the deadline of $1" "$limit" || return 125
  t=$(command -v timeout || command -v gtimeout) || { say "WARNING: neither timeout nor gtimeout is installed, so $1 runs with no deadline"; command "$@"; return; }
  start=$(date +%s)
  # outside a cleanup e2e_tree_runner keeps the deadline in the run's process group, so ctrl-c reaches the program, never in a cleanup,
  # where it runs under timeout in a group of its own, which a second ctrl-c never reaches and timeout stops as a whole
  if [[ -n ${e2e_shielded:-} ]]; then
    "$t" -k 10 "$limit" "$@" || rc=$?
  else
    perl -e "$e2e_tree_runner" -- "$limit" "$@" || rc=$?
  fi
  # 124 is the status of a cut, 137 of a kill after it, and 130 of a cut after a ctrl-c, but a program can exit 124 or be killed
  # by the OOM killer, so it counts as a cut only once the limit passed
  if ((rc == 124 || rc == 137 || rc == 130)) && (($(date +%s) - start >= limit)); then
    if ((rc == 130)); then
      say "FAILED: $1 was stopped at its ${limit}s deadline after a ctrl-c: $(printf '%s ' "$@" | cut -c1-100)"
    else
      say "FAILED: $1 took over ${limit}s and was stopped: $(printf '%s ' "$@" | cut -c1-100)"
    fi
  fi
  return "$rc"
}

# e2e_tools_ready takes the programs a run and its cleanup call, and fails naming each one that isn't installed, so a run checks it before it makes anything
# it always needs timeout or gtimeout, perl and pgrep, which give every cloud call its deadline, see e2e_timed, since a cleanup missing a tool
# leaves what it should delete
e2e_tools_ready() {
  local t lack=()
  command -v timeout >/dev/null || command -v gtimeout >/dev/null || lack+=("timeout or gtimeout, from coreutils")
  for t in perl pgrep "$@"; do type -P "$t" >/dev/null || lack+=("$t"); done
  ((${#lack[@]} == 0)) && return 0
  say "the run needs what isn't installed, so nothing was made: ${lack[*]}"
  return 1
}

# e2e_bound_clis takes a limit in seconds and gives every az, aws, gcloud and eksctl call of the script from here on a deadline of it, see e2e_timed,
# and every kubectl and helm call one of at least E2E_KUBE_DEADLINE, 600 by default, which their own waits, like helm's --timeout 5m, fit in,
# as shell functions of their names, so no call is left out, a call longer by design sets E2E_CLI_DEADLINE for itself
# it never replaces a function of that name, like a test's stand-in or the region wrapper of cluster.sh
e2e_bound_clis() {
  local c
  e2e_cli_limit=${1:-120}
  e2e_kube_limit=${E2E_KUBE_DEADLINE:-600}
  ((e2e_kube_limit >= e2e_cli_limit)) || e2e_kube_limit=$e2e_cli_limit
  for c in az aws gcloud eksctl; do
    [[ $(type -t "$c") == function ]] && continue
    eval "$c() { e2e_timed $c \"\$@\"; }"
  done
  for c in kubectl helm; do
    [[ $(type -t "$c") == function ]] && continue
    eval "$c() { E2E_CLI_DEADLINE=\${E2E_CLI_DEADLINE:-\$e2e_kube_limit} e2e_timed $c \"\$@\"; }"
  done
}

# e2e_bash takes the arguments of bash and runs it with the functions of e2e_bound_clis, for a generated script like RESTORE.md's steps,
# which would otherwise run its kubectl and helm with no deadline
e2e_bash() (
  for c in az aws gcloud eksctl kubectl helm e2e_timed say; do
    [[ $(type -t "$c") != function ]] || export -f "${c?}"
  done
  # shellcheck disable=SC2090 # perl, passed as one argument
  export e2e_cli_limit e2e_kube_limit e2e_tree_runner
  bash "$@"
)

# e2e_watchdog takes a number of seconds and, past it, ends the run the way a ctrl-c would, so its cleanup trap still runs the sweep and the down
# it stops what the run is waiting on first, every process under the script, since bash runs a trap only once the command it waits on ends
# e2e_cleanup_begins stops the watchdog, so it never cuts a cleanup, and the watchdog stops its own sleep with it, so nothing of it is left
# it spares itself and each helper of e2e_spare, like caffeinate, so the Mac stays awake through the cleanup
e2e_watchdog() {
  local main=$$
  e2e_seconds "the run's limit" "$1" || return 1
  (
    s=""
    trap 'kill "$s" 2>/dev/null; exit 0' TERM
    sleep "$1" &
    s=$!
    wait "$s"
    say "FAILED: the run passed its limit of $1s, stopping it, its cleanup still runs"
    # the run first, so it goes to its cleanup the moment what it waits on ends, never to its next step
    kill -TERM "$main" 2>/dev/null
    # the watchdog's own process id, which bash 3.2, which macOS ships, has no BASHPID for
    e2e_kill_tree "$main" "$(exec sh -c 'echo "$PPID"') $(tr '\n' ' ' <"$e2e_spare_file" 2>/dev/null)"
  ) &
  e2e_watchdog_pid=$!
}

# e2e_tree takes a process id and the ids of the processes to spare, separated by spaces, and prints the ids of every process under the first,
# deepest first, but the spared ones and their own
e2e_tree() {
  local c
  for c in $(pgrep -P "$1"); do
    [[ " $2 " == *" $c "* ]] && continue
    e2e_tree "$c" "$2"
    echo "$c"
  done
  return 0
}

# e2e_kill_tree takes a process id and the ids of the processes to spare, and stops every process under the first, see e2e_tree,
# with TERM, then E2E_KILL_GRACE seconds later, 10 by default, with KILL for any still going, like a shell script that defers TERM
e2e_kill_tree() {
  local pids p
  pids=$(e2e_tree "$1" "$2")
  [[ -n $pids ]] || return 0
  for p in $pids; do kill -TERM "$p" 2>/dev/null; done
  sleep "${E2E_KILL_GRACE:-10}"
  for p in $pids; do kill -KILL "$p" 2>/dev/null; done
  return 0
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
