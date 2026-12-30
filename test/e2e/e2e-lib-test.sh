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
    grep -vE '^[^:]+:[0-9]+:[[:space:]]*#' | grep -vE '(^|[^_[:alnum:]-])mkdir +-p( |$)' || true
}
expect "no e2e script takes a lock with a bare mkdir" test -z "$(bare_mkdirs)"
# the check sees a bare mkdir, so it would catch one
bare_seen() { printf 'gt_locked() {\n  mkdir "$lock" || return 2\n}\n' >"$scratch/bare-lock.sh"; [[ $(here=$scratch bare_mkdirs) == *bare-lock.sh* ]]; }
expect "the bare mkdir check finds a lock taken with mkdir" bare_seen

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
# the EBS provisioner is the one whose CSIDriver the cluster has, never a guess
expect "a cluster with the EBS CSI driver's CSIDriver gets its provisioner" test "$(FAKE_CRDS=ebs.csi.aws.com e2e_eks_ebs_provisioner shop)" = ebs.csi.aws.com
expect "a cluster with Auto Mode's CSIDriver gets Auto Mode's provisioner" test "$(FAKE_CRDS=ebs.csi.eks.amazonaws.com e2e_eks_ebs_provisioner shop)" = ebs.csi.eks.amazonaws.com
ebs_none() { ! FAKE_CRDS=nodeclasses.eks.amazonaws.com e2e_eks_ebs_provisioner shop >/dev/null 2>&1; }
expect "a cluster with neither CSIDriver fails the pick, even with Auto Mode's NodeClass CRD, it never falls back" ebs_none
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
no_timeout() {
  local out
  out=$(PATH=/nonexistent "$BASH" -c 'source "$1"; e2e_deadline true' _ "$here/e2e-lib.sh" 2>&1) && return 1
  grep -q "neither timeout nor gtimeout is installed" <<<"$out"
}
expect "without timeout or gtimeout a cloud call fails, never runs without a deadline" no_timeout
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

# the watchdog, past its limit, stops a run hung on a cloud call, and its cleanup still sweeps, then downs
cat >"$scratch/run.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
source "$1"
say() { printf '%s\n' "$*" >&2; }
log=$2
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  echo swept >>"$log"
  echo down >>"$log"
  exit "$rc"
}
e2e_traps cleanup
e2e_watchdog "${3:-2}"
# a hung call whose failure the run goes past, so only the watchdog's signal to the run itself ends it
out=$(stubborncloud) || true
echo "not cut: $out" >>"$log"
e2e_done=1
SH
watchdog_cuts() {
  local start rc=0
  start=$(date +%s)
  PATH="$scratch/bin:$PATH" E2E_KILL_GRACE=2 bash "$scratch/run.sh" "$here/e2e-lib.sh" "$scratch/wd.log" 2 2>/dev/null || rc=$?
  ((rc != 0 && $(date +%s) - start < 20)) && test "$(cat "$scratch/wd.log")" = "$(printf 'swept\ndown')"
}
expect "past its limit the watchdog stops a hung run, which fails, and its cleanup sweeps then downs" watchdog_cuts
cat >"$scratch/ok.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
source "$1"
say() { printf '%s\n' "$*" >&2; }
log=$2
cleanup() { local rc=$?; rc=$(e2e_rc "$rc"); e2e_cleanup_begins; echo "cleaned $rc" >>"$log"; sleep 4 && echo "after $rc" >>"$log"; exit "$rc"; }
e2e_traps cleanup
e2e_watchdog 2
e2e_done=1
SH
watchdog_spares_cleanup() {
  local rc=0
  # a cleanup's processes ignore TERM, as e2e_cleanup_begins does, so a watchdog left going would KILL its sleep past a grace of 1
  E2E_KILL_GRACE=1 bash "$scratch/ok.sh" "$here/e2e-lib.sh" "$scratch/ok.log" 2>/dev/null || rc=$?
  ((rc == 0)) && test "$(cat "$scratch/ok.log")" = "$(printf 'cleaned 0\nafter 0')"
}
expect "a run that ends in time passes, and the watchdog never cuts its cleanup" watchdog_spares_cleanup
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
kubectl() {
  case " $* " in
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
  FAKE_GET=$1 matrix_reset aks >/dev/null 2>&1
)
expect "matrix reset passes when the namespaces are gone" reset_done namespace/default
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
unset -f kubectl helm

if ((fails > 0)); then
  say "$fails failed"
  exit 1
fi
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
