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

# a delete by pattern runs only on a cluster the kubeconfig has, never a fixture, by its context or the cluster entry it points at
cat >"$scratch/kubeconfig" <<'YAML'
apiVersion: v1
kind: Config
clusters:
- {name: setdrift-e2e-1229a, cluster: {server: "https://127.0.0.1:1"}}
- {name: setdrift-fixture, cluster: {server: "https://127.0.0.1:2"}}
- {name: acme/sd-aws-fixture-eks, cluster: {server: "https://127.0.0.1:3"}}
- {name: gke_acme_us-central1-a_sd-gcp-fixture-gke, cluster: {server: "https://127.0.0.1:4"}}
- {name: gke_acme_us-central1-a_setdrift-e2e-1229b, cluster: {server: "https://127.0.0.1:5"}}
contexts:
- {name: setdrift-e2e-1229a, context: {cluster: setdrift-e2e-1229a, user: u}}
- {name: setdrift-fixture, context: {cluster: setdrift-fixture, user: u}}
- {name: shop, context: {cluster: acme/sd-aws-fixture-eks, user: u}}
- {name: gke_acme_us-central1-a_sd-gcp-fixture-gke, context: {cluster: gke_acme_us-central1-a_sd-gcp-fixture-gke, user: u}}
- {name: gke_acme_us-central1-a_setdrift-e2e-1229b, context: {cluster: gke_acme_us-central1-a_setdrift-e2e-1229b, user: u}}
- {name: setdrift-e2e-1229c, context: {cluster: setdrift-fixture, user: u}}
users:
- {name: u, user: {}}
YAML
export KUBECONFIG=$scratch/kubeconfig
expect "a run's own cluster passes the fixture guard" e2e_not_fixture setdrift-e2e-1229a
expect "setdrift-fixture doesn't" not e2e_not_fixture setdrift-fixture
expect "nor a context named otherwise that points at sd-aws-fixture-eks" not e2e_not_fixture shop
expect "nor sd-gcp-fixture-gke" not e2e_not_fixture gke_acme_us-central1-a_sd-gcp-fixture-gke
expect "nor a context the kubeconfig doesn't have" not e2e_not_fixture setdrift-e2e-1229z
# split-steps.sh's guard before its namespace deletes: the run's own cluster by name, context and kubeconfig entry
# shellcheck source=split-steps.sh
source "$here/split-steps.sh"
own() { distribution=$1 name=$2 E2E_CLUSTER=$2 context=$3 split_own_cluster; }
expect "split's guard passes the run's own AKS cluster" own aks setdrift-e2e-1229a setdrift-e2e-1229a
expect "and its own GKE one" own gke setdrift-e2e-1229b gke_acme_us-central1-a_setdrift-e2e-1229b
expect "not a fixture by name" not own aks setdrift-fixture setdrift-fixture
expect "not an e2e name whose context points at the fixture" not own aks setdrift-e2e-1229c setdrift-e2e-1229c
expect "not the GKE fixture" not own gke sd-gcp-fixture-gke gke_acme_us-central1-a_sd-gcp-fixture-gke
expect "not a context that isn't the run's cluster" not own aks setdrift-e2e-1229a shop
unset KUBECONFIG

if ((fails > 0)); then
  say "$fails failed"
  exit 1
fi
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
