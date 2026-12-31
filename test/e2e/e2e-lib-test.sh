#!/usr/bin/env bash
# tests e2e-lib.sh without a cluster or a cloud, with stand-in commands that fail on cue
# it checks a cloud read that fails is never read as gone, in e2e_read, e2e_none_left, cluster.sh, aks.sh, gke.sh, agent.sh, matrix-steps.sh and split-steps.sh,
# retry by class, its fast fail on errors no retry fixes, its deadline, the retried download of a pinned input, stdin kept for every try, the trap order and masking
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
# sh_not takes a command and succeeds when it fails for a reason of its own, never for a function or command it couldnt find
sh_not() {
  local out
  out=$("$@" 2>&1) && return 1
  ! grep -q "command not found" <<<"$out"
}
# tries prints how many times flaky ran, and starts the count again
tries() { cat "$scratch/tries"; rm -f "$scratch/tries"; }

# a transient error of the class is retried until the command works
ERR='Unable to connect to the server: net/http: TLS handshake timeout'
expect "kube retries a TLS handshake timeout" test "$(retry kube 30 -- flaky 2 2>/dev/null)" = "done"
expect "kube tried three times" test "$(tries)" = 3

# a namespace made while the control plane was paused has no default service account yet, the pod is retried until the controller makes it
ERR='Error from server (Forbidden): error when creating "apps.yaml": pods "web" is forbidden: error looking up service account sd-apps/default: serviceaccount "default" not found'
expect "kube retries a missing default service account" test "$(retry kube 30 -- flaky 2 2>/dev/null)" = "done"
expect "kube tried it three times" test "$(tries)" = 3

# a named service account that doesnt exist is a real error, not a lag
ERR='Error from server (Forbidden): error when creating "apps.yaml": pods "web" is forbidden: error looking up service account sd-apps/shop: serviceaccount "shop" not found'
retry kube 30 -- flaky 5 >/dev/null 2>&1 && say "FAILED: missing named service account passed" && fails=$((fails + 1))
expect "kube tried a missing named service account once" test "$(tries)" = 1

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

# a setdrift call the cluster's API server didnt answer runs again, an export into a folder cleared for each try, and its own errors fail at once
ERR="error: can't reach the API server of context sd-aws-fixture-eks at https://203.0.113.9: no answer in 15s. Is the cluster running"
mkdir -p "$scratch/out" && touch "$scratch/out/partial"
expect "e2e_sd retries an API server that didnt answer" test "$(e2e_sd e2e_fresh "$scratch/out" flaky 2 2>/dev/null)" = "done"
expect "e2e_sd tried it three times" test "$(tries)" = 3
expect "and e2e_fresh cleared the folder" test ! -e "$scratch/out/partial"
for ERR in 'error: snapshot: decoding Deployment shop/web: unexpected field' 'error: --cloud needs a kubeconfig context of a cloud cluster' \
  'Error from server (NotFound): namespaces "shop" not found' 'error: no matches for kind "BackendConfig" in version "cloud.google.com/v1"'; do
  e2e_sd flaky 5 >/dev/null 2>&1 && say "FAILED: e2e_sd passed on $ERR" && fails=$((fails + 1))
  expect "e2e_sd didnt retry its own error: ${ERR:0:40}" test "$(tries)" = 1
done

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
# not takes a command and succeeds when it fails, as sh_not
not() { sh_not "$@"; }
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

# the footprint measures only a session that means to install SetDrift, read from what it asked for, as cloud-run.sh and the EKS make targets ask
inst() { local d=$1; shift; env -u E2E_STEPS -u E2E_AGENT -u E2E_FOOTPRINT "$@" bash -c 'source "$1/e2e-lib.sh"; e2e_installs_setdrift "$2"' _ "$here" "$d"; }
expect "a session with no install isn't measured" not inst eks
expect "the split steps are, on every cloud" inst aks E2E_STEPS=/x/split-steps.sh
expect "other steps aren't" not inst gke E2E_STEPS=/x/translate.sh
expect "the agent step on GKE is" inst gke E2E_AGENT=1
expect "E2E_AGENT on AKS isn't, aks.sh never runs the agent step" not inst aks E2E_AGENT=1
expect "an install by hand with E2E_FOOTPRINT=1 is" inst eks E2E_FOOTPRINT=1
expect "cloud-run.sh's footprint_begin asks it" grep -q 'e2e_installs_setdrift "$distribution"' "$here/cloud-run.sh"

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
# steps_run refuses a fixture before its first call: kubectl, but for reading the kubeconfig, helm and go only record, so nothing is changed whatever it tries
steps_on() {
  local calls=$scratch/steps-calls pid
  : >"$calls"
  (
    kubectl() { if [ "$1" = config ]; then command kubectl "$@"; else echo "kubectl $*" >>"$calls"; fi; }
    helm() { echo "helm $*" >>"$calls"; }
    go() { echo "go $*" >>"$calls"; }
    check() { [ "$2" != false ] || echo "check failed: $1" >>"$calls.checks"; }
    fails=0 checks_ok=0 e2e_root=$here/../..
    distribution=$1 name=$2 E2E_CLUSTER=$2 context=$3 steps_run
  ) >/dev/null 2>&1 &
  pid=$!
  # a steps_run that got past its guard goes on with the stand-ins, so it's stopped after 10 seconds and fails
  for _ in $(seq 100); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
  if kill -0 "$pid" 2>/dev/null; then
    pkill -P "$pid" 2>/dev/null || true
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    return 0
  fi
  wait "$pid"
}
refused_first() {
  rm -f "$scratch/steps-calls.checks"
  ! steps_on "$@" && ! grep -q . "$scratch/steps-calls" && grep -q "own e2e cluster, so the split steps may change it" "$scratch/steps-calls.checks"
}
expect "steps_run refuses setdrift-fixture before any call that could change it" refused_first aks setdrift-fixture setdrift-fixture
expect "and an e2e name whose context points at the fixture" refused_first aks setdrift-e2e-1229c setdrift-e2e-1229c
expect "and the GKE fixture" refused_first gke sd-gcp-fixture-gke gke_acme_us-central1-a_sd-gcp-fixture-gke
unset KUBECONFIG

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
# ago takes seconds and prints that time ago for touch -t, GNU date then BSD date, since GNU and uutils take some BSD flags with another meaning
ago() { date -d "-$1 sec" +%Y%m%d%H%M.%S 2>/dev/null || date -v-"$1"S +%Y%m%d%H%M.%S; }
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
# every test and set of a lock in the e2e scripts goes through e2e_mkdir_once, never a bare mkdir, which is the only use of a mkdir without -p,
# so any mkdir without -p in a script that isn't a test fails this, the comments aside
bare_mkdirs() {
  find "$here" -name '*.sh' ! -name '*-test.sh' -exec grep -nHE '(^|[^_[:alnum:]-])mkdir( |$)' {} + |
    grep -vE '^[^:]+:[0-9]+:[[:space:]]*#' | sed -E 's/(^|[^_[:alnum:]-])mkdir +-p( |$)/\1mkdir_p\2/g' | grep -E '(^|[^_[:alnum:]-])mkdir( |$)' || true
}
expect "no e2e script takes a lock with a bare mkdir" test -z "$(bare_mkdirs)"
# the check sees a bare mkdir, so it would catch one
bare_seen() { printf 'gt_locked() {\n  mkdir "$lock" || return 2\n}\n' >"$scratch/bare-lock.sh"; [[ $(here=$scratch bare_mkdirs) == *bare-lock.sh* ]]; }
expect "the bare mkdir check finds a lock taken with mkdir" bare_seen
# a line that makes a folder with -p as well doesnt hide a bare mkdir after it
bare_after_p() { printf 'mkdir -p "$work" && mkdir "$lock"\n' >"$scratch/bare-after.sh"; [[ $(here=$scratch bare_mkdirs) == *bare-after.sh* ]]; }
expect "the bare mkdir check finds a bare mkdir after a mkdir -p" bare_after_p

# the class of an EKS cluster's NLB is the one it serves, a standard cluster with the AWS Load Balancer Controller its, Auto Mode's otherwise
# kubectl stands in for the cluster's CRDs and CSIDrivers, named in FAKE_CRDS, failing when FAKE_CRDS is fail, or on the one in FAKE_CRD_FAIL alone
kubectl() {
  [[ ${FAKE_CRDS:-} == fail ]] && return 1
  [[ -n ${FAKE_CRD_FAIL:-} && " $* " == *" get "*" $FAKE_CRD_FAIL "* ]] && return 1
  local crd
  for crd in ${FAKE_CRDS:-}; do [[ " $* " == *" get crd $crd "* || " $* " == *" get csidriver $crd "* ]] && echo "x/$crd"; done
  # the list of every CSIDriver, which the pick names when it finds neither EBS one
  if [[ " $* " == *" get csidriver -o name "* ]]; then for crd in ${FAKE_CSIDRIVERS:-}; do echo "csidriver.storage.k8s.io/$crd"; done; fi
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
# the EBS provisioner is the one whose CSIDriver the cluster has, never a guess
expect "a cluster with the EBS CSI driver's CSIDriver gets its provisioner" test "$(FAKE_CRDS=ebs.csi.aws.com e2e_eks_ebs_provisioner shop)" = ebs.csi.aws.com
expect "a cluster with Auto Mode's CSIDriver gets Auto Mode's provisioner" test "$(FAKE_CRDS=ebs.csi.eks.amazonaws.com e2e_eks_ebs_provisioner shop)" = ebs.csi.eks.amazonaws.com
ebs_none() { ! FAKE_CRDS=nodeclasses.eks.amazonaws.com e2e_eks_ebs_provisioner shop >/dev/null 2>&1; }
expect "a cluster with neither CSIDriver fails the pick, even with Auto Mode's NodeClass CRD, it never falls back" ebs_none
ebs_none_says() {
  local out
  out=$(FAKE_CRDS=nodeclasses.eks.amazonaws.com FAKE_CSIDRIVERS="efs.csi.aws.com secrets-store.csi.k8s.io" e2e_eks_ebs_provisioner shop 2>&1 >/dev/null) || true
  grep -q "the CSIDrivers it has are: efs.csi.aws.com secrets-store.csi.k8s.io" <<<"$out" &&
    grep -q "a per-run EKS Auto Mode cluster may not show ebs.csi.eks.amazonaws.com as a CSIDriver object" <<<"$out"
}
expect "with neither, the pick names the CSIDrivers it found and says an Auto Mode cluster may not show its own" ebs_none_says
ebs_both() { ! FAKE_CRDS="ebs.csi.aws.com ebs.csi.eks.amazonaws.com" e2e_eks_ebs_provisioner shop >/dev/null 2>&1; }
expect "a cluster with both CSIDrivers fails the pick" ebs_both
ebs_csi_unread() { ! FAKE_CRDS=ebs.csi.eks.amazonaws.com FAKE_CRD_FAIL=ebs.csi.aws.com e2e_eks_ebs_provisioner shop >/dev/null 2>&1; }
expect "a cluster whose EBS CSI driver's CSIDriver cant be read fails the pick" ebs_csi_unread
ebs_auto_unread() { ! FAKE_CRDS=ebs.csi.aws.com FAKE_CRD_FAIL=ebs.csi.eks.amazonaws.com e2e_eks_ebs_provisioner shop >/dev/null 2>&1; }
expect "a cluster whose Auto Mode CSIDriver cant be read fails the pick" ebs_auto_unread
unset -f kubectl

# kubectl stands in for the claims of a namespace, each in FAKE_PVCS as name=phase, failing on the one in FAKE_PVC_FAIL
kubectl() {
  local c
  [[ -n ${FAKE_PVC_FAIL:-} && " $* " == *" get pvc $FAKE_PVC_FAIL "* ]] && return 1
  for c in ${FAKE_PVCS:-}; do [[ " $* " == *" get pvc ${c%%=*} "* ]] && printf '%s' "${c#*=}"; done
  return 0
}
claims_bound() { FAKE_PVCS="scratch=Bound data-db-0=Bound" e2e_claims_bound shop sd-apps scratch data-db-0; }
expect "claims all Bound are bound" claims_bound
claims_pending() { ! FAKE_PVCS="scratch=Bound data-db-0=Pending" e2e_claims_bound shop sd-apps scratch data-db-0; }
expect "a Pending claim isnt bound" claims_pending
claims_missing() { ! FAKE_PVCS="scratch=Bound" e2e_claims_bound shop sd-apps scratch data-db-0; }
expect "a missing claim isnt bound" claims_missing
claims_unread() { ! FAKE_PVCS="scratch=Bound data-db-0=Bound" FAKE_PVC_FAIL=data-db-0 e2e_claims_bound shop sd-apps scratch data-db-0; }
expect "a claim that cant be read isnt bound" claims_unread
unset -f kubectl

# a cloud call that hangs, a program on PATH like aws, which also starts a child that hangs, as a CLI's helper would
mkdir -p "$scratch/bin"
printf '#!/usr/bin/env bash\nsleep 300 &\nsleep 300\n' >"$scratch/bin/hungcloud"
printf '#!/usr/bin/env bash\necho answered\n' >"$scratch/bin/quickcloud"
# stubborncloud ignores TERM, so only a KILL stops it
printf '#!/usr/bin/env bash\ntrap "" TERM\nsleep 300 &\nwait\n' >"$scratch/bin/stubborncloud"
chmod +x "$scratch/bin/hungcloud" "$scratch/bin/quickcloud" "$scratch/bin/stubborncloud"
# cut takes a command and succeeds when it fails within 10 seconds, the deadline being 2
cut_within() {
  local start rc=0
  start=$(date +%s)
  PATH="$scratch/bin:$PATH" E2E_CLI_DEADLINE=2 "$@" >/dev/null 2>&1 || rc=$?
  ((rc != 0 && $(date +%s) - start < 10))
}
expect "a hung cloud call is cut by its deadline and fails" cut_within e2e_deadline hungcloud list
expect "a quick cloud call passes through its deadline with its answer" test "$(PATH="$scratch/bin:$PATH" e2e_deadline quickcloud)" = answered
deadline_status() { local rc=0; e2e_deadline false || rc=$?; ((rc == 1)); }
expect "a cloud call's own failure keeps its status" deadline_status
# with neither timeout nor gtimeout a cloud call still runs, with a warning, since a cleanup's delete that never runs leaves what it should remove
mkdir -p "$scratch/bare"
printf '#!/bin/sh\necho answered\n' >"$scratch/bare/shopcloud"
chmod +x "$scratch/bare/shopcloud"
no_timeout() {
  local out
  out=$(PATH="$scratch/bare" "$BASH" -c 'source "$1"; e2e_deadline shopcloud' _ "$here/e2e-lib.sh" 2>"$scratch/bare.err") &&
    test "$out" = answered && grep -q "WARNING: neither timeout nor gtimeout is installed, so shopcloud runs with no deadline" "$scratch/bare.err"
}
expect "without timeout or gtimeout a cloud call still runs, with a warning" no_timeout
# e2e_bound_clis gives az, aws, gcloud and eksctl a deadline as functions of their names, so a call with no e2e_deadline of its own is bounded too
bound_cut() {
  local cli=$1 rc=0 start
  start=$(date +%s)
  (
    E2E_KUBE_DEADLINE=2 e2e_bound_clis 2
    ln -sf "$scratch/bin/hungcloud" "$scratch/bin/$cli"
    PATH="$scratch/bin:$PATH" "$cli" list >/dev/null 2>&1
  ) || rc=$?
  rm -f "$scratch/bin/$cli"
  ((rc != 0 && $(date +%s) - start < 10))
}
for c in az aws gcloud eksctl kubectl helm; do expect "a hung $c call with no deadline of its own is cut by the one e2e_bound_clis set" bound_cut "$c"; done
# cluster.sh, the per-run EKS cluster, keeps its own aws, which runs under a deadline too
cluster_aws_cut() {
  local rc=0 start
  start=$(date +%s)
  (
    export region=us-east-2
    eval "$(grep '^aws()' "$here/cluster.sh")"
    ln -sf "$scratch/bin/hungcloud" "$scratch/bin/aws"
    PATH="$scratch/bin:$PATH" E2E_CLI_DEADLINE=2 aws cloudformation describe-stacks >/dev/null 2>&1
  ) || rc=$?
  rm -f "$scratch/bin/aws"
  ((rc != 0 && $(date +%s) - start < 10))
}
expect "a hung aws call of cluster.sh is cut by its deadline" cluster_aws_cut
# cluster.sh's background deploy runs its aws through e2e_bash, which keeps the region and the deadline of its aws
cluster_bg_cut() {
  local rc=0 start
  start=$(date +%s)
  (
    region=us-east-2
    eval "$(grep '^aws()' "$here/cluster.sh")"
    ln -sf "$scratch/bin/hungcloud" "$scratch/bin/aws"
    export region
    PATH="$scratch/bin:$PATH" E2E_CLI_DEADLINE=2 e2e_bash -c 'set -e; aws cloudformation describe-stacks' >/dev/null 2>&1
  ) || rc=$?
  rm -f "$scratch/bin/aws"
  ((rc != 0 && rc != 127 && $(date +%s) - start < 10))
}
expect "a hung aws call of cluster.sh's background deploy is cut by its deadline" cluster_bg_cut
# a call read into a variable returns at its deadline, though a program it started, which holds the pipe, ignores TERM
printf '#!/usr/bin/env bash\n(trap "" TERM; exec sleep 40) &\nwait\n' >"$scratch/bin/wrappercloud"
chmod +x "$scratch/bin/wrappercloud"
captured_cut() {
  local rc=0 start out
  start=$(date +%s)
  out=$(PATH="$scratch/bin:$PATH" E2E_CLI_DEADLINE=2 e2e_timed "$1" list 2>/dev/null) || rc=$?
  ((rc != 0 && $(date +%s) - start < 15))
}
expect "a captured call is cut with all it started" captured_cut wrappercloud
expect "a captured call of a wrapper that waits on its program is cut with it" captured_cut hungcloud
# a status of 124 or 137 that comes before the limit, a program's own or the OOM killer's, isn't a cut, so retry never takes it for one
not_a_cut() {
  local rc=0
  e2e_timed sh -c "$1" 2>"$scratch/notcut.err" || rc=$?
  ((rc == $2)) && ! grep -q "took over" "$scratch/notcut.err"
}
expect "a program killed before its limit isn't counted as cut" not_a_cut 'kill -KILL $$' 137
expect "nor one that exits 124 itself" not_a_cut 'exit 124' 124
# a walk of the process tree that ends past the deadline, as under load, still cuts the call at it, with 124, and leaves nothing running
# the stand-in pgrep takes 0.35 seconds a call, so the second walk of a 3 second limit ends past it, and a cut with no time left is at once
mkdir -p "$scratch/slowwalk"
printf '#!/usr/bin/env bash\nsleep 0.35\nexec %s "$@"\n' "$(type -P pgrep)" >"$scratch/slowwalk/pgrep"
chmod +x "$scratch/slowwalk/pgrep"
slow_walk_cut() {
  local rc=0 start out took
  start=$(date +%s)
  out=$(PATH="$scratch/slowwalk:$PATH" E2E_CLI_DEADLINE=$1 e2e_timed sleep 37 2>&1) || rc=$?
  took=$(($(date +%s) - start))
  ((rc == 124 && took >= $1 && took < $1 + 8)) && [[ $out == *"took over $1s"* ]] && ! pgrep -f "^sleep 37$" >/dev/null
}
for l in 2 3 4; do expect "a call whose tree walk runs past its ${l}s deadline is still cut at it, with nothing left" slow_walk_cut "$l"; done
# the bare runner, with limits that land mid-walk, every one cut with 124 and none left running
slow_walk_runner() {
  local l rc pids=() bad=0
  for l in 1.2 1.5 1.7 2.1 2.4 2.6 2.9 3.3; do
    PATH="$scratch/slowwalk:$PATH" perl -e "$e2e_tree_runner" -- "$l" sleep 38 2>/dev/null &
    pids+=("$!")
  done
  for l in "${pids[@]}"; do rc=0; wait "$l" || rc=$?; ((rc == 124)) || bad=$((bad + 1)); done
  ((bad == 0)) && ! pgrep -f "^sleep 38$" >/dev/null
}
expect "a runner whose walk runs past its deadline cuts at it, at any phase of the walk" slow_walk_runner
# a limit of 0, below 0 or not a number is refused before the program runs, since 0 disarms the alarm and timeout, and below 0 kills perl
bad_limit() {
  local rc=0
  E2E_CLI_DEADLINE=$1 e2e_timed touch "$scratch/ran" 2>"$scratch/bad.err" || rc=$?
  ((rc == 125)) && [[ ! -e $scratch/ran ]] && grep -q "must be a whole number of seconds over 0" "$scratch/bad.err"
}
for l in 0 -3 1.5 x; do expect "a deadline of '$l' is refused before the call runs" bad_limit "$l"; done
runner_bad_limit() { local rc=0; perl -e "$e2e_tree_runner" -- "$1" touch "$scratch/ran" 2>/dev/null || rc=$?; ((rc == 125)) && [[ ! -e $scratch/ran ]]; }
for l in 0 0.001 -1 x; do expect "the runner refuses a limit of '$l'" runner_bad_limit "$l"; done
watchdog_bad_limit() { local rc=0; (e2e_watchdog "$1") 2>/dev/null || rc=$?; ((rc == 1)); }
for l in 0 -5; do expect "the watchdog refuses a limit of '$l' and never starts" watchdog_bad_limit "$l"; done

missing_says() { local rc=0; e2e_timed shop-missing-cli 2>"$scratch/missing.err" || rc=$?; ((rc == 127)) && grep -q "shop-missing-cli" "$scratch/missing.err"; }
expect "a program that isn't installed fails 127 and says so" missing_says
quick_status() { local rc=0; e2e_timed sh -c 'exit 7' || rc=$?; ((rc == 7)) && test "$(echo shop | e2e_timed cat)" = shop; }
expect "a bounded call keeps the program's status and its input" quick_status
# the cleanup's teardown snapshot, a setdrift export, is cut by its deadline, so a hung export never holds the cleanup
snapshot_cut() {
  local rc=0 start
  start=$(date +%s)
  (
    kubectl() { return 0; }
    e2e_ctx=shop e2e_keep=$scratch/keep E2E_SETDRIFT_BIN=$scratch/bin/hungcloud E2E_SNAPSHOT_DEADLINE=2 e2e_snapshot 2>/dev/null
  ) || rc=$?
  ((rc == 0 && $(date +%s) - start < 10)) && grep -q "took over 2s" "$scratch/keep/teardown/export.log"
}
expect "a hung teardown snapshot is cut by its deadline, and the cleanup goes on" snapshot_cut
# a call longer by design sets E2E_CLI_DEADLINE for itself and runs past the default
printf '#!/usr/bin/env bash\nsleep 3\necho done\n' >"$scratch/bin/slowcloud"
chmod +x "$scratch/bin/slowcloud"
long_call() {
  local out
  out=$(
    e2e_bound_clis 1
    ln -sf "$scratch/bin/slowcloud" "$scratch/bin/az"
    PATH="$scratch/bin:$PATH" E2E_CLI_DEADLINE=8 az aks stop 2>/dev/null
  )
  rm -f "$scratch/bin/az"
  test "$out" = "done"
}
expect "a call that sets a longer deadline runs past the default" long_call
# kubectl and helm get the longer of the cloud limit and E2E_KUBE_DEADLINE, so a helm --wait that fits in it isn't cut
kube_floor() {
  local out
  out=$(
    E2E_KUBE_DEADLINE=8 e2e_bound_clis 1
    ln -sf "$scratch/bin/slowcloud" "$scratch/bin/helm"
    PATH="$scratch/bin:$PATH" helm uninstall shop 2>/dev/null
  )
  rm -f "$scratch/bin/helm"
  test "$out" = "done" && test "$(e2e_bound_clis 900; echo "$e2e_kube_limit")" = 900
}
expect "kubectl and helm get the longer of the two limits" kube_floor
# ctrl-c is a signal to the run's process group, which a bounded call must be in, and a cleanup's call must outlive it
# int_group takes what SHIELD_BEGINS is and a script, sends INT to the script's group 2 seconds in, and prints how long the script took
int_group() {
  python3 -I - "$BASH" "$1" "$here/e2e-lib.sh" "$scratch" <<'PY'
import os, signal, subprocess, sys, time
start = time.time()
p = subprocess.Popen(sys.argv[1:], start_new_session=True,
                     preexec_fn=lambda: signal.signal(signal.SIGINT, signal.SIG_DFL), stderr=subprocess.DEVNULL)
time.sleep(2)
os.killpg(p.pid, signal.SIGINT)
p.wait()
print(int(time.time() - start))
PY
}
mkdir -p "$scratch/int"
printf '#!/usr/bin/env bash\nexec sleep "${FAKE_SLEEP:-25}"\n' >"$scratch/int/kubectl"
chmod +x "$scratch/int/kubectl"
cat >"$scratch/int.sh" <<'SH'
set -euo pipefail
source "$1"
PATH=$2/int:$PATH
e2e_bound_clis 60
cleanup() { local rc=$?; : >"$cleaned"; exit "$rc"; }
cleaned=$2/int.cleaned
e2e_traps cleanup
kubectl get nodes
e2e_done=1
SH
int_reaches_call() {
  local took
  rm -f "$scratch/int.cleaned"
  took=$(int_group "$scratch/int.sh")
  [[ -f $scratch/int.cleaned ]] && ((took < 10))
}
expect "ctrl-c reaches a bounded call, and the cleanup starts at once" int_reaches_call
# a call that ignores ctrl-c is still cut at its deadline, which the ctrl-c must not drop, and isn't tried again, so the cleanup starts then
mkdir -p "$scratch/deaf" "$scratch/wrap"
printf '#!/usr/bin/env bash\necho x >>"$FAKE_CALLS"\ntrap "" INT\nsleep 30\n' >"$scratch/deaf/aws"
# a wrapper whose helper ignores ctrl-c, as a background job does, and holds the pipe once the wrapper ends
printf '#!/usr/bin/env bash\necho x >>"$FAKE_CALLS"\nsleep 30 &\nwait\n' >"$scratch/wrap/aws"
chmod +x "$scratch/deaf/aws" "$scratch/wrap/aws"
cat >"$scratch/deaf.sh" <<'SH'
set -euo pipefail
source "$1"
PATH=$2/$FAKE_DIR:$PATH
E2E_RETRY_FIRST_PAUSE=0
e2e_bound_clis 6
cleanup() { local rc=$?; : >"$cleaned"; exit "$rc"; }
cleaned=$2/deaf.cleaned
e2e_traps cleanup
id=$(retry aws 300 -- aws sts get-caller-identity)
e2e_done=1
SH
int_keeps_deadline() {
  local took
  rm -f "$scratch/deaf.cleaned" "$scratch/deaf.calls"
  took=$(FAKE_DIR=$1 FAKE_CALLS=$scratch/deaf.calls int_group "$scratch/deaf.sh")
  [[ -f $scratch/deaf.cleaned ]] && ((took >= $2 && took < $3)) && test "$(wc -l <"$scratch/deaf.calls" | tr -d ' ')" = 1
}
expect "a call that ignores ctrl-c is cut at its deadline after one, and not tried again" int_keeps_deadline deaf 6 10
expect "a wrapper's helper that ignores ctrl-c is stopped with it" int_keeps_deadline wrap 0 6
cat >"$scratch/shield.sh" <<'SH'
set -euo pipefail
source "$1"
PATH=$2/int:$PATH
# longer than the 2 seconds to the ctrl-c and timeout's 10 seconds to a kill, so a call it reached never ends by itself
export FAKE_SLEEP=15
e2e_bound_clis 60
own() { kubectl delete pod shop; }
child() { "$BASH" -c 'source "$1"; e2e_timed kubectl delete pod cart' _ "$lib"; }
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  ${SHIELD_BEGINS:-e2e_cleanup_begins}
  "$SHIELD_CALL" && : >"$shield_done"
  exit 0
}
lib=$1 shield_done=$2/shield.done
e2e_traps cleanup
e2e_done=1
SH
cleanup_outlives_int() {
  rm -f "$scratch/shield.done"
  SHIELD_BEGINS=$1 SHIELD_CALL=$2 int_group "$scratch/shield.sh" >/dev/null
  [[ -f $scratch/shield.done ]]
}
expect "a second ctrl-c never cuts a cleanup's call" cleanup_outlives_int e2e_cleanup_begins own
expect "nor one of a script the cleanup runs" cleanup_outlives_int e2e_cleanup_begins child
expect "nor a call of an EXIT trap that skips e2e_cleanup_begins" cleanup_outlives_int : own
spare_removed() {
  local f
  f=$("$BASH" -c 'source "$1"; c() { exit 0; }; e2e_traps c; e2e_spare 1; echo "$e2e_spare_file"' _ "$here/e2e-lib.sh")
  [[ -n $f && ! -e $f ]]
}
expect "a run's EXIT trap removes its spare file" spare_removed
# a generated script, like RESTORE.md's steps, keeps the deadlines through e2e_bash
bash_bounded() {
  local rc=0 start
  start=$(date +%s)
  (
    E2E_KUBE_DEADLINE=2 e2e_bound_clis 2
    ln -sf "$scratch/bin/hungcloud" "$scratch/bin/kubectl"
    PATH="$scratch/bin:$PATH" e2e_bash -ec 'kubectl get nodes' >/dev/null 2>&1
  ) || rc=$?
  rm -f "$scratch/bin/kubectl"
  ((rc != 0 && rc != 127 && $(date +%s) - start < 10))
}
expect "a hung call of a generated script is cut through e2e_bash" bash_bounded
# a bounded script's own function of a CLI's name never counts as the program being installed
function_is_not_installed() { ! ( shopcli() { :; }; e2e_tools_ready shopcli 2>/dev/null ); }
expect "the check never takes a shell function for an installed program" function_is_not_installed
# a stand-in a test defined, or the region wrapper of cluster.sh, is never replaced
keeps_function() { test "$(az() { echo stand-in; }; e2e_bound_clis 2; az)" = stand-in; }
expect "e2e_bound_clis never replaces a function of the same name" keeps_function
# every cleanup bounds its cloud calls, an hour by default, the run's own limit when it set one
cleanup_bounds() {
  test "$(unset -f az aws gcloud eksctl; e2e_cli_limit=""; e2e_cleanup_begins 2>/dev/null; type -t gcloud; echo "$e2e_cli_limit")" = "$(printf 'function\n3600')" &&
    test "$(unset -f az aws gcloud eksctl; e2e_bound_clis 120; e2e_cleanup_begins 2>/dev/null; type -t az; echo "$e2e_cli_limit")" = "$(printf 'function\n120')"
}
expect "a cleanup gives every cloud call a deadline, keeping the run's own limit" cleanup_bounds
# fx_aws, the fixture sweep's aws, runs under the deadline
fx_aws_cut() {
  local rc=0 start
  start=$(date +%s)
  (
    source "$here/fixture-cloud.sh"
    fx_region=us-east-2 fx_profile=""
    ln -sf "$scratch/bin/hungcloud" "$scratch/bin/aws"
    PATH="$scratch/bin:$PATH" E2E_CLI_DEADLINE=2 fx_aws ec2 describe-volumes >/dev/null 2>&1
  ) || rc=$?
  rm -f "$scratch/bin/aws"
  ((rc != 0 && $(date +%s) - start < 10))
}
expect "a hung aws call of the fixture sweep is cut by its deadline" fx_aws_cut
# the fixture sweep's gcloud and az lists run under the deadline too
fx_list_cut() {
  local cli=$1 rc=0 start
  shift
  start=$(date +%s)
  (
    source "$here/fixture-lib.sh"
    source "$here/fixture-cloud.sh"
    : >"$scratch/rec"
    fx_project=shop fx_gcp_kinds=forwarding-rules account=shop fixture_node_rg=MC_shop
    ln -sf "$scratch/bin/hungcloud" "$scratch/bin/$cli"
    PATH="$scratch/bin:$PATH" E2E_CLI_DEADLINE=2 "$@" >/dev/null 2>&1
  ) || rc=$?
  rm -f "$scratch/bin/$cli"
  ((rc != 0 && $(date +%s) - start < 10))
}
expect "a hung gcloud list of the fixture sweep is cut by its deadline" fx_list_cut gcloud fx_gcp_found "$scratch/rec"
expect "a hung az resource list of the fixture inventory is cut by its deadline" fx_list_cut az fx_azure_inventory

# a call the deadline cut is retried once with a fresh deadline, never more, a delete being safe to run again
# cutter counts its tries in scratch/cuts and says what e2e_deadline says on a cut, succeeding on try FAKE_CUT_OK when set
cutter() {
  local n
  n=$(( $(cat "$scratch/cuts" 2>/dev/null || echo 0) + 1 ))
  echo "$n" >"$scratch/cuts"
  [[ $n == "${FAKE_CUT_OK:-}" ]] && return 0
  echo "FAILED: gcloud took over 2s and was stopped: gcloud compute disks delete" >&2
  return 124
}
cut_twice() { rm -f "$scratch/cuts"; ! retry "$1" "${2:-300}" -- cutter 2>/dev/null && test "$(cat "$scratch/cuts")" = 2; }
for c in gcloud aws az kube helm fetch none; do expect "a call of the $c class cut twice is tried twice, then fails" cut_twice "$c"; done
expect "a cut is tried once more even past the retry's own time" cut_twice az 0
cut_then_ok() { rm -f "$scratch/cuts"; FAKE_CUT_OK=2 retry gcloud 300 -- cutter 2>/dev/null && test "$(cat "$scratch/cuts")" = 2; }
expect "a call cut once and then answered passes" cut_then_ok
# the fixture sweep's aws delete, hung, is cut, tried once more and fails, so the leftover stays for the end check to fail loudly
printf '#!/usr/bin/env bash\necho x >>"$FAKE_CALLS"\nsleep 300\n' >"$scratch/bin/countcloud"
chmod +x "$scratch/bin/countcloud"
aws_delete_retried_once() {
  local rc=0
  rm -f "$scratch/aws.calls"
  (
    source "$here/fixture-cloud.sh"
    fx_region=us-east-2 fx_profile=""
    ln -sf "$scratch/bin/countcloud" "$scratch/bin/aws"
    PATH="$scratch/bin:$PATH" FAKE_CALLS="$scratch/aws.calls" E2E_CLI_DEADLINE=2 fx_aws_delete vol-0run >/dev/null 2>&1
  ) || rc=$?
  rm -f "$scratch/bin/aws"
  ((rc != 0)) && test "$(wc -l <"$scratch/aws.calls" | tr -d ' ')" = 2
}
expect "a hung aws delete of the sweep is cut, tried once more, and fails" aws_delete_retried_once
# a run checks for timeout and every program it and its cleanup call before it makes anything
expect "with timeout and the programs installed the check passes" e2e_tools_ready bash sleep
no_deadline_tool() { ! PATH=/nonexistent "$BASH" -c 'source "$1"; e2e_tools_ready' _ "$here/e2e-lib.sh" 2>/dev/null; }
expect "without timeout or gtimeout the check fails" no_deadline_tool
names_missing() { ! e2e_tools_ready bash shop-missing-cli 2>"$scratch/tools.err" && grep -q "shop-missing-cli" "$scratch/tools.err" && ! grep -q "bash" "$scratch/tools.err"; }
expect "the check fails naming each missing program, and only those" names_missing
# every bounded call runs under perl and walks its tree with pgrep, so the check names them too
no_perl() {
  mkdir -p "$scratch/noperl"
  ln -sf "$(command -v timeout || command -v gtimeout)" "$scratch/noperl/timeout"
  ln -sf "$(command -v pgrep)" "$scratch/noperl/pgrep"
  ! PATH="$scratch/noperl" "$BASH" -c 'source "$1"; e2e_tools_ready' _ "$here/e2e-lib.sh" 2>"$scratch/noperl.err" &&
    grep -q "isn't installed.*perl" "$scratch/noperl.err" && ! grep -q pgrep "$scratch/noperl.err"
}
expect "without perl the check fails naming it" no_perl

# the watchdog, past its limit, stops a run hung on a cloud call, and its cleanup still sweeps, then downs
# caffeinate stands in for the Mac's, living while the run it watches does, so a watchdog that stops it is seen
printf '#!/usr/bin/env bash\nwhile (($#)); do [[ $1 == -w ]] && w=$2; shift; done\nwhile kill -0 "$w" 2>/dev/null; do sleep 1; done\n' >"$scratch/bin/caffeinate"
chmod +x "$scratch/bin/caffeinate"
cat >"$scratch/run.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
source "$1"
say() { printf '%s\n' "$*" >&2; }
log=$2
# kill logs what it signals, the watchdog inherits it, so its order and what it spares are seen
kill() { echo "$*" >>"$log.kills"; command kill "$@"; }
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  echo swept >>"$log"
  # the stand-in caffeinate still keeping the Mac awake at the cleanup's end
  if command kill -0 "$e2e_awake_pid" 2>/dev/null; then echo awake >>"$log"; fi
  if command kill -0 "$late" 2>/dev/null; then echo late >>"$log"; command kill "$late"; fi
  [[ -e $e2e_spare_file ]] || echo "spares gone" >>"$log"
  echo down >>"$log"
  exit "$rc"
}
e2e_stay_awake
echo "$$ ${e2e_awake_pid:-}" >"$log.pids"
e2e_traps cleanup
e2e_watchdog "${3:-2}"
echo "$e2e_watchdog_pid" >>"$log.pids"
# a helper started after the watchdog, like the chaos unpause, is spared too
sleep 30 &
late=$!
e2e_spare "$late"
# a hung call whose failure the run goes past, so only the watchdog's signal to the run itself ends it
out=$(stubborncloud) || true
echo "not cut: $out" >>"$log"
e2e_done=1
SH
watchdog_cuts() {
  local start rc=0
  rm -f "$scratch/wd.log" "$scratch/wd.log.kills"
  start=$(date +%s)
  PATH="$scratch/bin:$PATH" E2E_KILL_GRACE=2 "$BASH" "$scratch/run.sh" "$here/e2e-lib.sh" "$scratch/wd.log" 2 2>/dev/null || rc=$?
  ((rc != 0 && $(date +%s) - start < 20)) && test "$(cat "$scratch/wd.log")" = "$(printf 'swept\nawake\nlate\nspares gone\ndown')"
}
expect "past its limit the watchdog stops a hung run, which fails, its cleanup sweeps then downs, and the Mac stays awake through it" watchdog_cuts
# the watchdog signals the run before anything under it, and never signals itself or the stay-awake
# its last line is the cleanup stopping the watchdog, which is how a watchdog ends
watchdog_order() {
  local main awake dog
  read -r main awake <"$scratch/wd.log.pids"
  dog=$(sed -n 2p "$scratch/wd.log.pids")
  test "$(head -1 "$scratch/wd.log.kills")" = "-TERM $main" &&
    test "$(tail -1 "$scratch/wd.log.kills")" = "-TERM $dog" &&
    ! grep -qE -- "-(TERM|KILL) ($awake|$dog)$" <<<"$(sed '$d' "$scratch/wd.log.kills")" &&
    ! grep -qE -- "-(TERM|KILL) $awake$" "$scratch/wd.log.kills"
}
expect "the watchdog signals the run first, and spares itself and the stay-awake" watchdog_order
cat >"$scratch/ok.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
source "$1"
say() { printf '%s\n' "$*" >&2; }
log=$2
cleanup() { local rc=$?; rc=$(e2e_rc "$rc"); e2e_cleanup_begins; echo "cleaned $rc" >>"$log"; sleep 4 && echo "after $rc" >>"$log"; exit "$rc"; }
e2e_traps cleanup
e2e_watchdog "${3:-2}"
e2e_done=1
SH
watchdog_spares_cleanup() {
  local rc=0
  rm -f "$scratch/ok.log"
  # a cleanup's processes ignore TERM, as e2e_cleanup_begins does, so a watchdog left going would KILL its sleep past a grace of 1
  E2E_KILL_GRACE=1 "$BASH" "$scratch/ok.sh" "$here/e2e-lib.sh" "$scratch/ok.log" 2>/dev/null || rc=$?
  ((rc == 0)) && test "$(cat "$scratch/ok.log")" = "$(printf 'cleaned 0\nafter 0')"
}
expect "a run that ends in time passes, and the watchdog never cuts its cleanup" watchdog_spares_cleanup
# the watchdog the cleanup stops leaves no sleep of its own behind
no_orphan_sleep() {
  E2E_KILL_GRACE=1 "$BASH" "$scratch/ok.sh" "$here/e2e-lib.sh" "$scratch/orphan.log" 4321 2>/dev/null || return 1
  sleep 1
  ! pgrep -f "^sleep 4321$" >/dev/null
}
expect "the stopped watchdog leaves no sleep behind" no_orphan_sleep
# e2e_tree spares the ids it is given, one or several
tree_spares() {
  local a b one two
  sleep 30 &
  a=$!
  sleep 30 &
  b=$!
  one=$(e2e_tree $$ "$a")
  two=$(e2e_tree $$ "$a $b")
  command kill "$a" "$b" 2>/dev/null
  grep -qx "$b" <<<"$one" && ! grep -qx "$a" <<<"$one" && ! grep -qxE "$a|$b" <<<"$two"
}
expect "e2e_tree spares the ids it is given" tree_spares
# a TERM in the first lines of a cleanup, before it ignores signals itself, never skips it, on this bash and on /bin/bash, 3.2 on macOS
cat >"$scratch/race.sh" <<'SH'
source "$1"
say() { :; }
log=$2
cleanup() { local rc=$?; rc=$(sleep 2; e2e_rc "$rc"); e2e_cleanup_begins; echo "ran $rc" >>"$log"; exit "$rc"; }
e2e_traps cleanup
e2e_done=1
exit "${3:-0}"
SH
term_race() {
  local bin=$1 want=$2 p rc=0
  rm -f "$scratch/race.log"
  "$bin" "$scratch/race.sh" "$here/e2e-lib.sh" "$scratch/race.log" "$want" &
  p=$!
  sleep 0.5
  command kill -TERM "$p"
  wait "$p" || rc=$?
  ((rc == want)) && test "$(cat "$scratch/race.log" 2>/dev/null)" = "ran $want"
}
for b in "$BASH" /bin/bash; do
  [[ -x $b ]] || continue
  expect "a TERM in a cleanup's first lines doesnt skip it, on $b" term_race "$b" 0
  expect "the cleanup still gets the run's status, on $b" term_race "$b" 3
done
unset -f kubectl


# a cloud read tells a thing that doesnt exist from a read that failed, which is tried again and never passes as gone
export E2E_CLI_DEADLINE=30
ERR='An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id shop does not exist'
rc=0
e2e_read "$e2e_cfn_gone" flaky 5 >/dev/null 2>&1 || rc=$?
expect "a thing that doesnt exist is told apart" test "$rc" = 3
expect "and read once" test "$(tries)" = 1
ERR='An error occurred (InternalFailure): try later'
expect "a failed read is tried again until it works" test "$(e2e_read "$e2e_cfn_gone" flaky 2 2>/dev/null)" = "done"
expect "three reads" test "$(tries)" = 3
rc=0
E2E_CLI_DEADLINE=1 E2E_RETRY_FIRST_PAUSE=1 e2e_read "$e2e_cfn_gone" flaky 99 >/dev/null 2>&1 || rc=$?
expect "a read that keeps failing fails, it isnt gone" test "$rc" = 1
tries >/dev/null
unset E2E_CLI_DEADLINE

# cluster.sh with a fake aws on PATH, where FAKE_STACK is what the cluster's stack read answers, the reaper stack is there
mkdir -p "$scratch/bin"
cat >"$scratch/bin/aws" <<'SH'
#!/usr/bin/env bash
echo "aws $*" >>"$FAKE_AWS_LOG"
case "$*" in
  *"describe-stacks --stack-name setdrift-reaper "*) echo arn:aws:shop ;;
  # the restore cluster's stack is gone
  *"describe-stacks --stack-name shop-restore "*) echo "An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id shop-restore does not exist" >&2; exit 254 ;;
  *describe-stacks*)
    case $FAKE_STACK in
      missing) echo "An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id shop does not exist" >&2; exit 254 ;;
      fail) echo "An error occurred (InternalFailure): try later" >&2; exit 254 ;;
      *) echo "$FAKE_STACK" ;;
    esac ;;
  *"sts get-caller-identity"*) echo arn:aws:iam::000000000000:user/shop ;;
  *describe-volumes*) echo "${FAKE_VOLS:-}" ;;
  *delete-volume*) [[ ${FAKE_DELVOL:-} != fail ]] || { echo "An error occurred (VolumeInUse): vol-1 is in use" >&2; exit 254; } ;;
esac
SH
chmod +x "$scratch/bin/aws"
# cluster takes FAKE_STACK and a command of cluster.sh, and runs it with the fake aws, its output in scratch/cluster.out
cluster() {
  : >"$scratch/aws.log"
  PATH=$scratch/bin:$PATH FAKE_AWS_LOG=$scratch/aws.log FAKE_STACK=$1 XDG_CACHE_HOME=$scratch/cache E2E_CLUSTER=shop E2E_CLI_DEADLINE=2 E2E_RETRY_FIRST_PAUSE=1 \
    bash "$here/cluster.sh" "$2" >"$scratch/cluster.out" 2>&1
}
expect "cluster status says a missing stack is NONE" cluster missing status
expect "as NONE" grep -q '^stack shop: NONE' "$scratch/cluster.out"
cluster fail status || true
expect "cluster status never says NONE for a stack it couldnt read" grep -q "^stack shop: unknown" "$scratch/cluster.out"
expect "cluster down passes when the stack doesnt exist" cluster missing down
down_unread() { ! cluster fail down && grep -q "may be left and billing" "$scratch/cluster.out"; }
expect "cluster down fails when the stack cant be read, and says what may be left" down_unread
up_unread() { ! cluster fail up && grep -q "couldn't read the stack shop" "$scratch/cluster.out" && ! grep -qE "put-parameter|deploy" "$scratch/aws.log"; }
expect "cluster up creates nothing when the stack cant be read" up_unread
down_failed_restore() { ! cluster DELETE_FAILED down && grep -q "Values=shop-restore" "$scratch/aws.log"; }
expect "cluster down fails on a stack left DELETE_FAILED, and still deletes the restore cluster's volumes" down_failed_restore
down_volume_kept() { ! FAKE_VOLS=vol-1 FAKE_DELVOL=fail cluster missing down; }
expect "cluster down fails when a claim volume isnt deleted" down_volume_kept
down_volume_deleted() { FAKE_VOLS=vol-1 cluster missing down && grep -q "delete-volume --volume-id vol-1" "$scratch/aws.log"; }
expect "cluster down deletes a claim volume and passes" down_volume_deleted

# the reads of aks.sh and gke.sh that decide a wait or a delete, taken from the scripts themselves
# take takes a script and a function name and defines that function, the sed program in a variable since bash 3.2 expands its braces inside "$(...)"
take() {
  local prog src
  if grep -q "^$2() {.*}\$" "$here/$1"; then prog="/^$2() {.*}\$/p"; else prog="/^$2() {/,/^}/p"; fi
  src=$(sed -n "$prog" "$here/$1")
  eval "$src"
  # checking if the function came out of the script, if not every case on it would pass or fail for the wrong reason, so the test stops
  declare -F "$2" >/dev/null || { say "FAILED: take found no function $2 in $1"; exit 1; }
}
take aks.sh az_gone
take aks.sh cluster_busy
take gke.sh cluster_gone
take gke.sh cluster_quiet
take gke.sh cluster_ops
# read by the functions taken above
# shellcheck disable=SC2034
account=shop rg=shop-rg name=shop-404 project=shop zone=us-central1-a
# gke.sh names the cluster's location with where and loc, a zone on Standard and a region on Autopilot
# shellcheck disable=SC2034
where=$zone loc=(--zone "$zone")
az() { echo "$ERR" >&2; return 1; }
gcloud() { echo "$ERR" >&2; return 1; }
export E2E_CLI_DEADLINE=1
ERR='ERROR: (ResourceNotFound) The Resource was not found.'
expect "a resource Azure says doesnt exist is gone" az_gone shop-id
ERR="ERROR: (SubscriptionNotFound) The subscription 'shop' could not be found."
expect "a subscription az cant find isnt a resource gone" sh_not az_gone shop-id
expect "a cluster that cant be read counts as busy" cluster_busy
az() { echo Succeeded; }
expect "a cluster that settled isnt busy" sh_not cluster_busy
az() { echo "$ERR" >&2; return 1; }
ERR="ERROR: (gcloud.container.clusters.describe) There was a problem refreshing your auth tokens, the config of shop-404 was not loaded"
expect "a cluster whose name holds 404 isnt gone on another error" sh_not cluster_gone
expect "operations that cant be listed arent quiet" sh_not cluster_quiet
ERR="ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: projects/shop/zones/us-central1-a/clusters/shop-404."
expect "a cluster GKE says isnt in its project and zone is gone" cluster_gone
ERR="ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: projects/shop/locations/us-central1-a/clusters/shop-404. Could not find [shop-404] in [us-central1-a]."
expect "and GKE's locations form of it too" cluster_gone
ERR="ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: projects/shop/zones/us-east1-b/clusters/shop-404."
expect "a cluster not found in another zone isnt gone" sh_not cluster_gone
ERR="ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: projects/acme/zones/us-central1-a/clusters/shop-404."
expect "a cluster not found in another project isnt gone" sh_not cluster_gone
ERR="ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: projects/shop/zones/us-central1-a/clusters/shop-4040."
expect "another cluster not found isnt this one gone" sh_not cluster_gone
ERR="ERROR: (gcloud.container.clusters.describe) NOT_FOUND: Requested entity was not found."
expect "a not found that doesnt name the cluster isnt gone" sh_not cluster_gone
gcloud() { :; }
expect "no running operation is quiet" cluster_quiet
gcloud() { echo operation-1; }
expect "a running operation isnt quiet" sh_not cluster_quiet
unset -f az gcloud take
unset E2E_CLI_DEADLINE

# e2e_none_left, and the cleanup checks of agent.sh, matrix-steps.sh and split-steps.sh that use it, with a kubectl that fails on cue
# FAKE_GET is what a kubectl get prints, or fail for a lost API server, every other kubectl call passes
# the kubeconfig's cluster for any context is FAKE_CLUSTER, none when unset, so the fixture guard refuses it
kubectl() {
  case " $* " in
    " config view "*) printf '%s' "${FAKE_CLUSTER:-}" ;;
    *" get "*) [[ $FAKE_GET != fail ]] || { echo "Unable to connect to the server: dial tcp: i/o timeout" >&2; return 1; }; [[ -z $FAKE_GET ]] || printf '%s\n' "$FAKE_GET" ;;
  esac
}
helm() { :; }
listed() { FAKE_GET=$1 e2e_none_left "$2" kubectl get namespaces -o name >/dev/null 2>&1; }
expect "nothing listed is nothing left" listed "" ""
expect "a list that cant be read isnt nothing left" sh_not listed fail ""
expect "a list with a line is something left" sh_not listed namespace/sd-apps ""
expect "a line the pattern matches is something left" sh_not listed $'namespace/default\nnamespace/sd-apps' '^namespace/sd-'
expect "lines the pattern doesnt match are nothing left" listed namespace/default '^namespace/sd-'
# agent_down, its namespaces checked with a read that must work
agent_gone() (
  # shellcheck source=agent.sh
  source "$here/agent.sh"
  context=shop work=$scratch
  check() { shift; "$@"; }
  FAKE_GET=$1 agent_down >/dev/null 2>&1
)
expect "agent down passes when its namespaces are gone" agent_gone ""
expect "agent down fails when its namespaces cant be read" sh_not agent_gone fail
expect "agent down fails when a namespace is left" sh_not agent_gone namespace/setdrift-agent
# agent_cleanup, its Artifact Registry repository gone only when a list that works leaves it out, FAKE_REPOS what the list prints or fail
repo_gone() (
  # shellcheck source=agent.sh
  source "$here/agent.sh"
  agent_repo=setdrift-e2e-agent-1 project=shop zone=us-central1-a
  agent_pf_stop() { :; }
  gcloud() {
    [[ "$1 $2 $3" == "artifacts repositories list" ]] || return 0
    [[ $FAKE_REPOS != fail ]] || { echo "ERROR: (gcloud.artifacts.repositories.list) UNAVAILABLE: try later" >&2; return 1; }
    [[ -z $FAKE_REPOS ]] || printf '%s\n' "$FAKE_REPOS"
  }
  E2E_CLI_DEADLINE=1 FAKE_REPOS=$1 agent_cleanup >/dev/null 2>&1
)
expect "the agent's repository is gone when the list leaves it out" repo_gone projects/shop/locations/us-central1/repositories/setdrift-e2e-agent-10
expect "the agent's repository isnt gone when the list names it" sh_not repo_gone projects/shop/locations/us-central1/repositories/setdrift-e2e-agent-1
expect "the agent's repository isnt gone when the list fails" sh_not repo_gone fail
# matrix_reset, its wait for the namespaces to go, on a clock that moves 5 minutes a read
reset_done() (
  # shellcheck source=matrix-steps.sh
  source "$here/matrix-steps.sh"
  MATRIX_DIR=$scratch e2e_root=$scratch
  : >"$scratch/baseline-aks.txt"
  ctx_of() { echo shop; }
  sleep() { :; }
  date() { local t; t=$(cat "$scratch/clock" 2>/dev/null || echo 0); echo $((t + 300)) >"$scratch/clock"; echo "$t"; }
  rm -f "$scratch/clock"
  FAKE_CLUSTER=${2:-setdrift-e2e-1229a} FAKE_GET=$1 matrix_reset aks >/dev/null 2>&1
)
expect "matrix reset passes when the namespaces are gone" reset_done namespace/default
expect "matrix reset refuses a fixture" sh_not reset_done namespace/default setdrift-fixture
expect "matrix reset fails when the namespaces cant be read" sh_not reset_done fail
expect "matrix reset fails when a namespace is left" sh_not reset_done namespace/sd-apps
# split_remove, its wait for the volumes of its claim to go
split_gone() (
  # shellcheck source=split-steps.sh
  source "$here/split-steps.sh"
  context=shop
  sleep() { :; }
  FAKE_GET=$1 split_remove >/dev/null 2>&1
)
expect "split remove passes when its volumes are gone" split_gone ""
expect "split remove fails when the volumes cant be read" sh_not split_gone fail
expect "split remove fails when a volume is left" sh_not split_gone pvc-1
# split_remove's order, each step it runs, recorded by kubectl delete calls and the footprint's leftovers checks, whether or not a volume is left
split_steps() (
  # shellcheck source=split-steps.sh
  source "$here/split-steps.sh"
  context=shop
  sleep() { :; }
  kubectl() {
    case " $* " in
      *" delete "*) printf 'delete %s\n' "$(printf '%s\n' "$@" | grep -Ev '^(-.*|shop|delete|[0-9]+s)$' | tr '\n' ' ' | sed 's/ $//')" >>"$scratch/split-steps" ;;
      *" get "*) [[ $FAKE_GET != fail ]] || return 1; [[ -z $FAKE_GET ]] || printf '%s\n' "$FAKE_GET" ;;
    esac
  }
  footprint_leftovers() { echo "leftovers $1 $2" >>"$scratch/split-steps"; }
  rm -f "$scratch/split-steps"
  FAKE_GET=$1 split_remove >/dev/null 2>&1 || true
  cat "$scratch/split-steps"
)
split_want="delete setdrift networkpolicy gatekeeper-stand-in-ingest
delete setdrift pod e2e=crafted
leftovers namespace setdrift
delete setdrift pvc
delete namespace setdrift setdrift-ingest
leftovers cluster setdrift"
split_order() { local got; got=$(split_steps "$1"); [[ $got == "$split_want" ]] || { printf 'got:\n%s\n' "$got" >&2; return 1; }; }
expect "split remove deletes the test's objects, checks the namespace's leftovers, the claim, both namespaces, then the cluster's" split_order ""
expect "and does every step with a volume left, failing after" split_order pvc-1
expect "and with the volumes unread" split_order fail
unset -f kubectl helm

# e2e_kind_create's caps and slots, with stand-ins for docker and kind
expect "e2e_bytes reads 3g" test "$(e2e_bytes 3g)" = 3221225472
expect "e2e_bytes reads 2.75g" test "$(e2e_bytes 2.75g)" = 2952790016
expect "e2e_bytes reads docker stats' 512MiB" test "$(e2e_bytes 512MiB)" = 536870912
expect "e2e_bytes reads 1.5GiB" test "$(e2e_bytes 1.5GiB)" = 1610612736
expect "e2e_bytes refuses a size it cant read" sh_not e2e_bytes 3x
expect "e2e_nanocpus reads 1.75" test "$(e2e_nanocpus 1.75)" = 1750000000
# slots runs a shell with the library, a stand-in docker that lists the clusters in scratch/up, and kind that records its call and makes the cluster
slots() {
  bash -c "say() { echo \"\$*\" >&2; }; source '$here/e2e-lib.sh'
    docker() {
      case \$1 in
        ps) for c in \$(cat '$scratch/up' 2>/dev/null); do [[ \$* == *cluster=\$c ]] && echo \"\$c-node\"; done ;;
        inspect) if [[ \$* == *Labels* ]]; then echo '1000000000 3221225472 control-plane'; else echo '1000000000 3221225472 3221225472'; fi ;;
        update) echo \"\$*\" >>'$scratch/updates' ;;
        info) echo 25147981824 ;;
        exec) echo \"\$2 \${*: -1}\" >>'$scratch/execs' ;;
      esac
    }
    kind() { echo \"\$*\" >>'$scratch/kind'; echo \"\$4\" >>'$scratch/up'; }
    sleep() { :; }
    export XDG_CACHE_HOME='$scratch/slots'
    set -e
    $1"
}
rm -rf "$scratch/slots" "$scratch/up" "$scratch/kind"
expect "a cluster takes a slot and is made" slots "e2e_kind_create --name shop"
expect "and its slot names it" grep -qx shop "$scratch"/slots/setdrift-e2e/locks/kind-slots/slot-1/cluster
# held: slot-1's cluster is up; slot-2 and slot-3 held by live runs (this test's own pid)
for i in 2 3; do mkdir -p "$scratch/slots/setdrift-e2e/locks/kind-slots/slot-$i"; echo $$ >"$scratch/slots/setdrift-e2e/locks/kind-slots/slot-$i/pid"; done
expect "a fourth cluster waits, then fails, with every slot held" sh_not slots "E2E_KIND_ROOM_SECONDS=0 e2e_kind_create --name cart"
says_why() { grep -q 'of 3 slots free' <<<"$(slots "E2E_KIND_ROOM_SECONDS=0 e2e_kind_create --name cart" 2>&1)"; }
expect "it says why it waited" says_why
expect "and never called kind" bash -c "! grep -q cart '$scratch/kind'"
# a slot whose run ended and whose cluster is gone is free again
echo 1999999 >"$scratch/slots/setdrift-e2e/locks/kind-slots/slot-2/pid"
expect "a slot of an ended run is taken over" slots "e2e_kind_create --name cart"
expect "a restore run takes both of its slots at once, or none" sh_not slots "E2E_KIND_ROOM_SECONDS=0 E2E_KIND_RUN_SLOTS=2 e2e_kind_create --name pay"
rm -rf "$scratch/slots/setdrift-e2e/locks/kind-slots/slot-3" "$scratch/slots/setdrift-e2e/locks/kind-slots/slot-1"
: >"$scratch/up"
expect "with two free it takes both, then its second cluster uses the one it kept" slots "E2E_KIND_RUN_SLOTS=2 e2e_kind_create --name pay && E2E_KIND_ROOM_SECONDS=0 e2e_kind_create --name pay-restore"
# groundtruth/fake.sh's three stand-ins: the first takes all three slots, the next two use them, and a fourth cluster has none
rm -rf "$scratch/slots"
: >"$scratch/up"
expect "a run of three clusters takes its slots at its first create" slots "E2E_KIND_RUN_SLOTS=3 e2e_kind_create --name aws && E2E_KIND_ROOM_SECONDS=0 E2E_KIND_RUN_SLOTS=0 e2e_kind_create --name azure && E2E_KIND_ROOM_SECONDS=0 E2E_KIND_RUN_SLOTS=0 e2e_kind_create --name gcp"
expect "and then no slot is left" sh_not slots "E2E_KIND_ROOM_SECONDS=0 e2e_kind_create --name shop"
expect "a cluster that needs more slots than the host has is refused at once" sh_not slots "E2E_KIND_CP_CPUS=8 e2e_kind_create --name big"
# a mutex an ended run left behind, with no pid, older than the grace, is taken over
rm -rf "$scratch/slots" && mkdir -p "$scratch/slots/setdrift-e2e/locks/kind-slots/.mutex" && touch -t 202001010000 "$scratch/slots/setdrift-e2e/locks/kind-slots/.mutex"
expect "a stale mutex doesnt block the next run" slots "E2E_KIND_ROOM_SECONDS=0 e2e_kind_create --name shop"
# two takers of a stale mutex at once: only one wins, every round
cat >"$scratch/mutex-taker.sh" <<SCRIPT
say() { :; }
source "$here/e2e-lib.sh"
export XDG_CACHE_HOME=$scratch/race-slots
e2e_kind_defaults
e2e_kind_mutex || exit 1
echo won >"$scratch/mutex-won.\$\$"
sleep 2
SCRIPT
mutex_race() {
  local d=$scratch/race-slots/setdrift-e2e/locks/kind-slots/.mutex a b r
  for r in 1 2 3; do
    rm -rf "$scratch/race-slots" "$scratch"/mutex-won.*
    mkdir -p "$d"
    bash -c 'echo $$' >"$d/pid"
    # the first takes over at once, the second only after, still sure the holder is dead
    E2E_KIND_MUTEX_PAUSE=0.1 bash "$scratch/mutex-taker.sh" &
    a=$!
    E2E_KIND_MUTEX_PAUSE=1 bash "$scratch/mutex-taker.sh" &
    b=$!
    wait "$a" "$b" 2>/dev/null || true
    [[ $(find "$scratch" -maxdepth 1 -name 'mutex-won.*' | wc -l) -eq 1 ]] || return 1
  done
}
expect "two takers of a stale mutex: exactly one wins, in 3 rounds, the second reading the holder dead before the first took over" mutex_race
# a .takeover a dead taker left is cleared, and the next try takes the lock
stale_takeover() {
  local d=$scratch/race-slots/setdrift-e2e/locks/kind-slots/.mutex
  rm -rf "$scratch/race-slots" "$scratch"/mutex-won.*
  mkdir -p "$d" "$d.takeover"
  bash -c 'echo $$' >"$d/pid"
  bash -c 'echo $$' >"$d.takeover/pid"
  bash "$scratch/mutex-taker.sh" || true
  bash "$scratch/mutex-taker.sh" && [[ -n $(find "$scratch" -maxdepth 1 -name 'mutex-won.*') ]]
}
expect "a takeover folder a dead taker left doesnt block the lock" stale_takeover

# a one-node cluster gets the whole slot, a two-node one splits it
printf 'kind: Cluster\nnodes:\n- role: control-plane\n- role: worker\n' >"$scratch/two.yaml"
expect "two nodes, one slot" slots "e2e_kind_defaults; test \$e2e_kind_cp_cpus = 0.7 -a \$e2e_kind_worker_memory = 2.5g"
expect "one node gets the slot" slots "e2e_kind_defaults one; test \$e2e_kind_cp_cpus = 1.2 -a \$e2e_kind_cp_memory = 4.5g"
# the reserve is the VM's memory less the node's cap, plus 512Mi: (25147981824 - 3221225472 + 536870912) / 1Mi, rounded down
rm -f "$scratch/execs"
echo shop >"$scratch/up"
expect "a made cluster's kubelet reserves all but its cap less 512Mi" slots "e2e_kind_reserve shop"
expect "the reserve is 21422Mi, rounded down" grep -qx "shop-node 21422" "$scratch/execs"
expect "a reserve as big as the cap is refused" sh_not slots "E2E_KIND_NODE_RESERVE=3g e2e_kind_reserve shop"
# e2e_kind_capped, every node capped with no swap past the cap
capped_with() (
  docker() {
    case "$1" in
      ps) printf '%s\n' n1 n2 ;;
      inspect) [[ ${!#} == n1 ]] && echo "1500000000 3221225472 3221225472" || echo "$CAPS" ;;
    esac
  }
  CAPS=$1 e2e_kind_capped shop
)
expect "a cluster with every node capped passes" capped_with "1000000000 2684354560 2684354560"
expect "a node with no CPU cap fails" sh_not capped_with "0 2684354560 2684354560"
expect "a node with no memory cap fails" sh_not capped_with "1000000000 0 0"
expect "a node that can swap past its cap fails" sh_not capped_with "1000000000 2684354560 -1"
expect "a cluster with no nodes fails" sh_not bash -c "say() { :; }; source '$here/e2e-lib.sh'; docker() { :; }; e2e_kind_capped shop"
# e2e_guaranteed reads the QoS class the API server gave each pod
qos() (
  kubectl() { printf '%b' "$PODS"; }
  PODS=$1 e2e_guaranteed shop setdrift
)
expect "pods all Guaranteed pass" qos 'acme Guaranteed\nacme-gatekeeper Guaranteed\n'
expect "a Burstable pod fails" sh_not qos 'acme Guaranteed\nacme-gatekeeper Burstable\n'
expect "a namespace with no pods fails" sh_not qos ''
expect "it names the pod that isnt" bash -c "say() { :; }; source '$here/e2e-lib.sh'; kubectl() { printf 'acme BestEffort\n'; }; e2e_guaranteed shop setdrift | grep -qx 'setdrift/acme is BestEffort'"
# e2e_caps_check warns until E2E_CAPS_STRICT=1, then fails through the caller's check
expect "a failed caps check only warns by default" bash -c "say() { echo \"\$*\"; }; source '$here/e2e-lib.sh'; check() { return 1; }; e2e_caps_check 'pods' false | grep -q WARNING"
expect "with E2E_CAPS_STRICT=1 it goes through check" sh_not bash -c "say() { :; }; E2E_CAPS_STRICT=1; source '$here/e2e-lib.sh'; check() { shift; \"\$@\"; }; e2e_caps_check 'pods' false"
expect "a passing caps check says nothing" bash -c "say() { echo \"\$*\"; }; source '$here/e2e-lib.sh'; test -z \"\$(e2e_caps_check pods true)\""

if ((fails > 0)); then
  say "$fails failed"
  exit 1
fi
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
