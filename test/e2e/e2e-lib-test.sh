#!/usr/bin/env bash
# tests e2e-lib.sh without a cluster or a cloud, with stand-in commands that fail on cue
# it checks retry by class, its fast fail on errors no retry fixes, its deadline, the retried download of a pinned input, stdin kept for every try, the trap order and masking
#
#   e2e-lib-test.sh   prints ok or FAILED for each case, and exits 1 when any failed
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
export E2E_RETRY_FIRST_PAUSE=0
scratch=$(mktemp -d)
# cleanup deletes the scratch folder however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -rf "$scratch"
  exit "$rc"
}
trap cleanup EXIT
fails=0

# expect takes a description and a command, and counts a failure when the command fails
expect() {
  local what=$1
  shift
  if "$@"; then say "ok: $what"; else say "FAILED: $what"; fails=$((fails + 1)); fi
}

# flaky takes how many times to fail and the error to fail with, then succeeds, counting its tries in scratch/tries and keeping its stdin in scratch/input.<try>
flaky() {
  local n try
  try=$(( $(cat "$scratch/tries" 2>/dev/null || echo 0) + 1 ))
  echo "$try" >"$scratch/tries"
  n=$1
  shift
  [[ $* == *-f\ -* ]] && cat >"$scratch/input.$try"
  if ((try <= n)); then echo "$ERR" >&2; return 1; fi
  echo 'done'
}
# tries prints how many times flaky ran, and starts the count again
tries() { cat "$scratch/tries"; rm -f "$scratch/tries"; }

# a transient error of the class is retried until the command works
ERR='Unable to connect to the server: net/http: TLS handshake timeout'
expect "kube retries a TLS handshake timeout" test "$(retry kube 30 -- flaky 2 2>/dev/null)" = "done"
expect "kube tried three times" test "$(tries)" = 3

# an error that isnt transient for the class fails at once
ERR='Error from server (NotFound): deployments.apps "hello" not found'
retry kube 30 -- flaky 5 >/dev/null 2>&1 && say "FAILED: NotFound passed" && fails=$((fails + 1))
expect "kube tried NotFound once" test "$(tries)" = 1

# an error no retry fixes fails at once, even when it also matches the class
ERR='(RequestDisallowedByPolicy) Resource was disallowed by policy. ServiceUnavailable'
retry az 30 -- flaky 5 >/dev/null 2>&1 && say "FAILED: a policy deny passed" && fails=$((fails + 1))
expect "az tried a policy deny once" test "$(tries)" = 1
ERR='ZONE_RESOURCE_POOL_EXHAUSTED: try again'
retry gcloud 30 -- flaky 5 >/dev/null 2>&1 && say "FAILED: a stockout passed" && fails=$((fails + 1))
expect "gcloud tried a stockout once" test "$(tries)" = 1

# az retries what Azure says is transient, like a principal still replicating, but not a conflict on create
ERR='(PrincipalNotFound) Principal abc does not exist in the directory'
expect "az retries PrincipalNotFound" test "$(retry az 30 -- flaky 1 2>/dev/null)" = "done"
tries >/dev/null
ERR='(Conflict) The resource already exists'
retry az 30 -- flaky 5 >/dev/null 2>&1 && say "FAILED: a conflict passed" && fails=$((fails + 1))
expect "az tried a conflict once" test "$(tries)" = 1

# the deadline ends the retries, even of a transient error
ERR='TLS handshake timeout'
export E2E_RETRY_FIRST_PAUSE=1
retry kube 1 -- flaky 50 >/dev/null 2>&1 && say "FAILED: the deadline didnt stop it" && fails=$((fails + 1))
expect "the deadline stopped after at most two tries" test "$(tries)" -le 2
export E2E_RETRY_FIRST_PAUSE=0

# stdin is kept, so the second try of apply -f - gets the same input as the first
ERR='TLS handshake timeout'
printf 'kind: Namespace\nname: sd-test\n' | retry kube 30 -- flaky 1 apply -f - >/dev/null 2>&1
expect "the retried apply -f - got its input again" cmp -s "$scratch/input.1" "$scratch/input.2"
expect "and the input wasnt empty" test -s "$scratch/input.2"
tries >/dev/null
expect "e2e_reads_stdin finds -f -" e2e_reads_stdin kubectl apply -f -
expect "e2e_reads_stdin finds --filename=-" e2e_reads_stdin kubectl apply --filename=-
# not takes a command and succeeds when it fails
not() { ! "$@"; }
expect "e2e_reads_stdin skips a file" not e2e_reads_stdin kubectl apply -f x.yaml

# a pinned input whose download meets a GitHub 503 is fetched again until it lands, and a 404 fails at once with nothing left behind
# curl here is a stand-in that fails its first $FAILS tries with $ERR, then writes the file named after -o
curl() {
  local try out=""
  try=$(( $(cat "$scratch/tries" 2>/dev/null || echo 0) + 1 ))
  echo "$try" >"$scratch/tries"
  while (($#)); do [[ $1 == -o ]] && out=$2; shift; done
  if ((try <= FAILS)); then : >"$out"; echo "$ERR" >&2; return 22; fi
  echo 'kind: List' >"$out"
}
# quietly takes a command and runs it with its stderr dropped, so the retry lines dont fill the test's output
quietly() { "$@" 2>/dev/null; }
e2e_inputs=$scratch/inputs
mkdir -p "$e2e_inputs"
ERR='curl: (22) The requested URL returned error: 503' FAILS=2
expect "fetch retries a 503" quietly e2e_fetch_url https://example.invalid/install.yaml one.yaml
expect "fetch tried three times" test "$(tries)" = 3
expect "and the file landed whole" test "$(cat "$e2e_inputs/one.yaml")" = "kind: List"
ERR='curl: (7) Failed to connect to raw.githubusercontent.com port 443' FAILS=1
expect "fetch retries a refused connection" quietly e2e_fetch_url https://example.invalid/install.yaml two.yaml
tries >/dev/null
ERR='curl: (22) The requested URL returned error: 404' FAILS=5
e2e_fetch_url https://example.invalid/install.yaml three.yaml >/dev/null 2>&1 && say "FAILED: a 404 passed" && fails=$((fails + 1))
expect "fetch tried a 404 once" test "$(tries)" = 1
expect "and left no file or part behind" test ! -e "$e2e_inputs/three.yaml" -a ! -e "$e2e_inputs/three.yaml.part"
unset -f curl

# the minimum uptime waits after ready, but never after ctrl-c or a cluster that never showed ready
E2E_MIN_UPTIME=3
e2e_ready_at=$(date +%s) e2e_signal=""
t0=$(date +%s); e2e_min_uptime 2>/dev/null
expect "the minimum uptime waited" test $(( $(date +%s) - t0 )) -ge 2
e2e_ready_at=$(date +%s) e2e_signal=INT
t0=$(date +%s); e2e_min_uptime 2>/dev/null
expect "ctrl-c skips the minimum uptime" test $(( $(date +%s) - t0 )) -le 1
e2e_ready_at="" e2e_signal=""
t0=$(date +%s); e2e_min_uptime 2>/dev/null
expect "a cluster never ready skips the minimum uptime" test $(( $(date +%s) - t0 )) -le 1
unset E2E_MIN_UPTIME

# the traps, ctrl-c records the signal and runs the cleanup once, a phase that fails under set -e stops the run and names itself
cat >"$scratch/run.sh" <<SCRIPT
set -euo pipefail
source "$here/e2e-lib.sh"
cleanup() { local rc=\$?; e2e_cleanup_begins 2>/dev/null; false; echo "cleanup rc=\$rc signal=\${e2e_signal:-none} phase=\${e2e_phase:-none}"; exit "\$rc"; }
e2e_traps cleanup
step() { false; echo "after false"; }
case \$1 in
  fail) phase populate step ;;
  int) sleep 30 & wait ;;
esac
SCRIPT
out=$(bash "$scratch/run.sh" fail 2>/dev/null) || true
expect "a failing phase stops at its first error and names itself, and a failed cleanup step doesnt stop the cleanup" test "$out" = "cleanup rc=1 signal=none phase=populate"
bash "$scratch/run.sh" int >"$scratch/int.out" 2>/dev/null &
sleep 1
# a background job ignores SIGINT, so the test sends TERM, which takes the same path as ctrl-c
kill -TERM $! 2>/dev/null || true
wait $! 2>/dev/null || true
expect "a signal is recorded and the cleanup runs once" test "$(cat "$scratch/int.out")" = "cleanup rc=143 signal=TERM phase=none"

# phase keeps the caller's names, a command run as a phase sees the script's name, nodes and started, never the library's locals
name=setdrift-e2e-aks-1 nodes=2 started=7
seen() { echo "$name $nodes $started"; }
expect "phase hides none of the caller's names" test "$(phase identity seen 2>/dev/null)" = "setdrift-e2e-aks-1 2 7"
# no local of the library takes a name the scripts use as a global
expect "the library declares no local the scripts use as a global" \
  not grep -nE 'local [^#]*\b(name|context|config|nodes|started|run|work|zone|project|cloud|rg|version|size|location)\b' "$here/e2e-lib.sh"

# mask hides subscription ids, account ids and addresses
expect "mask hides ids and addresses" test "$(echo 'sub 00000000-1111-2222-3333-444444444444 acct 123456789012 ip 10.1.2.3' | mask)" = 'sub <id> acct <account> ip <ip>'

# e2e_lock lets one of two racing takers win, on a free lock and on the lock of an ended run, and the loser stops
locks=$scratch/cache/setdrift-e2e/locks
cat >"$scratch/taker.sh" <<SCRIPT
say() { printf '%s\n' "\$*" >&2; }
source "$here/e2e-lib.sh"
e2e_lock race || exit 1
echo won >"$scratch/won.\$\$"
sleep 2
SCRIPT
# race takes how the lock starts, free or ended, runs two takers at once and prints how many won
race() {
  rm -rf "$locks" "$scratch"/won.*
  mkdir -p "$locks"
  if [[ $1 == ended ]]; then
    mkdir "$locks/race"
    bash -c 'echo $$' >"$locks/race/pid"
  fi
  XDG_CACHE_HOME=$scratch/cache bash "$scratch/taker.sh" 2>/dev/null &
  local a=$!
  XDG_CACHE_HOME=$scratch/cache bash "$scratch/taker.sh" 2>/dev/null &
  local b=$!
  wait "$a" || true
  wait "$b" || true
  find "$scratch" -maxdepth 1 -name 'won.*' | wc -l | tr -d ' '
}
lock_ok=1
for _ in 1 2 3 4 5; do
  [[ $(race free) == 1 ]] || lock_ok=0
  [[ $(race ended) == 1 ]] || lock_ok=0
done
expect "one of two racing takers wins a free lock and an ended runs lock" test "$lock_ok" = 1
expect "a takeover leaves no takeover or stale folder" test -z "$(find "$locks" -maxdepth 1 -name 'race.*')"
# a holder that is alive keeps its lock, and e2e_unlock leaves a lock another run took
rm -rf "$locks"
mkdir -p "$locks/race"
echo $$ >"$locks/race/pid"
expect "a live holder keeps its lock" not env XDG_CACHE_HOME="$scratch/cache" bash "$scratch/taker.sh"
expect "e2e_unlock leaves a lock this run doesnt hold" bash -c "say() { :; }; source '$here/e2e-lib.sh'; e2e_lock_dir='$locks/race'; echo 1 >'$locks/race/pid'; e2e_unlock; test -d '$locks/race'"
# a lock folder with no pid yet is held for e2e_lock_grace, 60 seconds, the grace lock_held in testclusters.sh gives it too, then taken over
# ago takes seconds and prints that time ago for touch -t, BSD date then GNU date
ago() { date -v-"$1"S +%Y%m%d%H%M.%S 2>/dev/null || date -d "-$1 sec" +%Y%m%d%H%M.%S; }
rm -rf "$locks"
mkdir -p "$locks/race"
touch -t "$(ago 30)" "$locks/race"
expect "a lock folder 30 seconds old with no pid yet is held" not env XDG_CACHE_HOME="$scratch/cache" bash "$scratch/taker.sh"
expect "the grace of a lock folder with no pid is 60 seconds" test "${e2e_lock_grace:-}" = 60
touch -t "$(ago 90)" "$locks/race"
expect "a lock folder 90 seconds old with no pid is taken over" env XDG_CACHE_HOME="$scratch/cache" bash "$scratch/taker.sh"
# a takeover writes the new lock's pid before it removes its .takeover folder, so a reader always finds one of them with a pid
rm -rf "$locks" "$scratch/order"
mkdir -p "$locks/race"
bash -c 'echo $$' >"$locks/race/pid"
expect "a takeover writes the pid before it removes .takeover" bash -c "
  say() { :; }
  source '$here/e2e-lib.sh'
  rm() { if [[ \${!#} == *.takeover ]]; then if [[ -s \${!#%.takeover}/pid ]]; then echo pid-first >>'$scratch/order'; else echo pid-late >>'$scratch/order'; fi; fi; command rm \"\$@\"; }
  XDG_CACHE_HOME='$scratch/cache' e2e_lock race && [[ \$(cat '$scratch/order') == pid-first ]]"
rm -rf "$locks"

# e2e_mkdir_once lets exactly one of many racers make a folder, which the mkdir of uutils coreutils doesnt, and fails on one already there
mk_ok=1
for _ in 1 2 3 4 5; do
  rm -rf "$scratch/once" "$scratch"/made.*
  for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16; do
    (e2e_mkdir_once "$scratch/once" && : >"$scratch/made.$i") &
  done
  wait
  [[ $(find "$scratch" -maxdepth 1 -name 'made.*' | wc -l | tr -d ' ') == 1 ]] || mk_ok=0
done
expect "one of 16 racers makes a folder with e2e_mkdir_once" test "$mk_ok" = 1
expect "e2e_mkdir_once fails on a folder already there" not e2e_mkdir_once "$scratch/once"
# every test and set of a lock in the library goes through e2e_mkdir_once, never a bare mkdir
expect "the library takes no lock with a bare mkdir" not grep -nE '(^|[^_])mkdir "\$(dir|1)' "$here/e2e-lib.sh"

# the class of an EKS cluster's NLB is the one it serves, a standard cluster with the AWS Load Balancer Controller its, Auto Mode's otherwise
# kubectl stands in for the cluster's CRDs and CSIDrivers, named in FAKE_CRDS, failing when FAKE_CRDS is fail, or on the one in FAKE_CRD_FAIL alone
kubectl() {
  [[ ${FAKE_CRDS:-} == fail ]] && return 1
  [[ -n ${FAKE_CRD_FAIL:-} && " $* " == *" get "*" $FAKE_CRD_FAIL "* ]] && return 1
  local crd
  for crd in ${FAKE_CRDS:-}; do [[ " $* " == *" get crd $crd "* || " $* " == *" get csidriver $crd "* ]] && echo "x/$crd"; done
  return 0
}
expect "a cluster with the AWS Load Balancer Controller and no Auto Mode gets its class" \
  test "$(FAKE_CRDS=targetgroupbindings.elbv2.k8s.aws e2e_eks_nlb_class shop)" = service.k8s.aws/nlb
expect "an Auto Mode cluster gets Auto Mode's class" test "$(FAKE_CRDS=nodeclasses.eks.amazonaws.com e2e_eks_nlb_class shop)" = eks.amazonaws.com/nlb
expect "an Auto Mode cluster that also runs the controller keeps Auto Mode's class" \
  test "$(FAKE_CRDS="nodeclasses.eks.amazonaws.com targetgroupbindings.elbv2.k8s.aws" e2e_eks_nlb_class shop)" = eks.amazonaws.com/nlb
nlb_fails() { ! FAKE_CRDS=fail e2e_eks_nlb_class shop >/dev/null; }
expect "a cluster whose CRDs cant be read fails the pick" nlb_fails
nlb_auto_unread() { ! FAKE_CRDS=targetgroupbindings.elbv2.k8s.aws FAKE_CRD_FAIL=nodeclasses.eks.amazonaws.com e2e_eks_nlb_class shop >/dev/null; }
expect "a cluster whose Auto Mode CRD cant be read fails the pick, never takes it for a standard one" nlb_auto_unread
# the EBS provisioner is the one the cluster runs, the EBS CSI driver's on a standard cluster, Auto Mode's otherwise
expect "a cluster with the EBS CSI driver and no Auto Mode gets its provisioner" test "$(FAKE_CRDS=ebs.csi.aws.com e2e_eks_ebs_provisioner shop)" = ebs.csi.aws.com
expect "an Auto Mode cluster gets Auto Mode's provisioner" test "$(FAKE_CRDS=nodeclasses.eks.amazonaws.com e2e_eks_ebs_provisioner shop)" = ebs.csi.eks.amazonaws.com
expect "an Auto Mode cluster that also runs the EBS CSI driver keeps Auto Mode's provisioner" \
  test "$(FAKE_CRDS="nodeclasses.eks.amazonaws.com ebs.csi.aws.com" e2e_eks_ebs_provisioner shop)" = ebs.csi.eks.amazonaws.com
ebs_auto_unread() { ! FAKE_CRDS=ebs.csi.aws.com FAKE_CRD_FAIL=nodeclasses.eks.amazonaws.com e2e_eks_ebs_provisioner shop >/dev/null; }
expect "a cluster whose Auto Mode CRD cant be read fails the provisioner pick" ebs_auto_unread
ebs_csi_unread() { ! FAKE_CRD_FAIL=ebs.csi.aws.com e2e_eks_ebs_provisioner shop >/dev/null; }
expect "a cluster whose CSIDriver cant be read fails the provisioner pick" ebs_csi_unread
unset -f kubectl

if ((fails > 0)); then
  say "$fails failed"
  exit 1
fi
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
