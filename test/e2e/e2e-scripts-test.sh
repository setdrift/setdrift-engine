#!/usr/bin/env bash
# tests how gke.sh, aks.sh and eks-auto.sh end, with gcloud, az, aws, kubectl and cluster.sh replaced by stubs, so no call reaches a cloud
# each runs as itself, with only the build and the input downloads made no-ops, and for some cases its phases, see the wrapper below
# gke.sh's Autopilot is deleted however the run ends, since the GCP fixture's project, where a 6-way run makes it, has no reaper
# a failed phase ends every script's run with its diagnostics kept, and a failed run is never held
# a hold ends with a done file, a stale one is refused before anything is made, and a shared project's other load balancers aren't the run's
#
#   e2e-scripts-test.sh   prints ok or FAILED for each case, and exits 1 when any failed
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
fails=0
expect() {
  local what=$1
  shift
  if "$@"; then say "ok: $what"; return 0; fi
  say "FAILED: $what, the run's last lines:"
  tail -n 15 "$scratch/log" 2>/dev/null | sed 's/^/    /' >&2 || true
  fails=$((fails + 1))
}
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
scratch=$(mktemp -d)
# cleanup deletes the test's scratch folder however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -rf "$scratch"
  exit "$rc"
}
trap cleanup EXIT
mkdir -p "$scratch/bin" "$scratch/run"

# the scripts run from a copy of their folder, whose cloud-run.sh sources the real one and then makes the build and the downloads no-ops
# with FAKE_FAIL_PHASE every phase is a no-op but that one, which fails, so the test sees whether the run goes on past it
# with FAKE_MODE=hold the shared checks pass at once, so the run reaches its hold
# e2e_claim and e2e_unclaim stand in for the backstop's run claim when FAKE_CLAIM is set and this checkout doesnt have them yet
cp "$here/gke.sh" "$here/aks.sh" "$here/eks-auto.sh" "$here/azure-guard.sh" "$scratch/run/"
cat >"$scratch/run/cloud-run.sh" <<SH
source $(printf %q "$here/cloud-run.sh")
e2e_build() { :; }
e2e_fetch_inputs() { :; }
if [[ -n \${FAKE_FAIL_PHASE:-} || \${FAKE_MODE:-} == hold ]]; then
  eval "real_\$(declare -f phase)"
  phase() {
    echo "phase \$1" >>"\$FAKE_CALLS"
    if [[ \$1 == "\${FAKE_FAIL_PHASE:-}" ]]; then real_phase "\$1" false; else real_phase "\$1" true; fi
  }
fi
[[ \${FAKE_MODE:-} != hold ]] || cloud_run() { echo "cloud_run" >>"\$FAKE_CALLS"; }
if [[ -n \${FAKE_CLAIM:-} ]] && ! declare -F e2e_claim >/dev/null; then
  e2e_claim() { echo "claim \$*" >>"\$FAKE_CALLS"; }
  e2e_unclaim() { echo "unclaim" >>"\$FAKE_CALLS"; }
fi
SH

# the gcloud stub logs each call, answers from the state files the delete stubs write, and hangs or fails as FAKE_MODE says
# its forwarding rules are always one of ground truth's on the fixture's subnet, which a run in that project must not count as its own
cat >"$scratch/bin/gcloud" <<'SH'
#!/usr/bin/env bash
echo "gcloud $*" >>"$FAKE_CALLS"
args=" $* "
case $args in
  *" container clusters create-auto "*)
    [[ $FAKE_MODE != hang-create ]] || exec sleep 300
    : >"$FAKE_STATE/created" ;;
  *" container clusters describe "*)
    if [[ -e $FAKE_STATE/deleted ]]; then
      echo "ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: projects/setdrift-e2e-test/locations/us-central1/clusters/$4." >&2
      exit 1
    fi
    if [[ $FAKE_MODE == crash ]]; then echo "not-an-id"; else echo "0123456789abcdef"; fi ;;
  *" container clusters get-credentials "*)
    printf 'apiVersion: v1\nkind: Config\nusers:\n- name: gke\n  user:\n    exec:\n      command: gke-gcloud-auth-plugin\n' >"$KUBECONFIG" ;;
  *" container clusters delete "*) : >"$FAKE_STATE/deleted" ;;
  *" compute networks subnets describe "*)
    [[ ! -e $FAKE_STATE/subnet-deleted ]] || { echo "ERROR: not found" >&2; exit 1; }
    echo "$5" ;;
  *" compute networks subnets delete "*) : >"$FAKE_STATE/subnet-deleted" ;;
  *" compute forwarding-rules list "*) printf 'gt-shop-lb\t10.80.0.50\tsd-gcp-fixture-subnet\n' ;;
  *) ;;
esac
SH
# az answers for one run in a made-up subscription, the cluster tagged with the run of its own name, the identity never made, and logs each call
cat >"$scratch/bin/az" <<'SH'
#!/usr/bin/env bash
echo "az $*" >>"$FAKE_CALLS"
args=" $* "
ids=""
prev=""
for a in "$@"; do [[ $prev == --ids ]] && ids=$a; prev=$a; done
key=$(printf %s "$ids" | tr '/' '_')
case $args in
  *" account show "*) printf '00000000-0000-0000-0000-000000000001\nsetdrift-mfs-sub\n' ;;
  *" group show "*"setdrift-e2e-rg"*) echo true ;;
  *" group exists "*) echo false ;;
  *" aks show "*) echo Succeeded ;;
  *" resource show "*)
    if [[ $ids == *userAssignedIdentities* || -e $FAKE_STATE/az$key ]]; then echo "ERROR: (ResourceNotFound) not found" >&2; exit 3; fi
    sed -nE 's#.*managedClusters/(sd-azure-auto-|setdrift-e2e-aks-)([0-9a-f]+).*#\2#p' <<<"$ids" ;;
  *" resource delete "*) : >"$FAKE_STATE/az$key" ;;
  *) ;;
esac
SH
cat >"$scratch/bin/aws" <<'SH'
#!/usr/bin/env bash
echo "aws $*" >>"$FAKE_CALLS"
[[ " $* " != *" sts get-caller-identity "* ]] || echo 000000000000
SH
# cluster.sh stands in for the EKS stack, its status NONE once down ran
cat >"$scratch/run/cluster.sh" <<'SH'
#!/usr/bin/env bash
echo "cluster.sh $*" >>"$FAKE_CALLS"
case $1 in
  down) : >"$FAKE_STATE/stack-down" ;;
  status) if [[ -e $FAKE_STATE/stack-down ]]; then echo "stack $E2E_CLUSTER: NONE"; else echo "stack $E2E_CLUSTER: CREATE_COMPLETE"; fi ;;
esac
SH
# kubectl hangs on its first call when FAKE_MODE says, as the run waits on the cluster, and otherwise answers nothing, so the snapshot and drain find no cluster to read
# only the first call hangs, since the cleanup's own calls carry a request timeout a stub can't keep
cat >"$scratch/bin/kubectl" <<'SH'
#!/usr/bin/env bash
echo "kubectl $*" >>"$FAKE_CALLS"
if [[ $FAKE_MODE == hang-ready && ! -e $FAKE_STATE/kube-hung ]]; then : >"$FAKE_STATE/kube-hung"; exec sleep 300; fi
exit 1
SH
for b in helm gke-gcloud-auth-plugin kubelogin caffeinate; do printf '#!/usr/bin/env bash\nexit 0\n' >"$scratch/bin/$b"; done
chmod +x "$scratch/bin/"* "$scratch/run/"*.sh

# run_script takes a script, a signal, INT or TERM sent to the run's group 4 seconds in, or none, and the settings as name=value,
# runs it with the stubs, and prints its exit status, or hung past 120 seconds
run_script() {
  local script=$1 sig=$2
  shift 2
  rm -rf "$scratch/state" "$scratch/keep" "$scratch/cache" && mkdir -p "$scratch/state" "$scratch/cache"
  : >"$scratch/calls"
  env FAKE_MODE= FAKE_FAIL_PHASE= FAKE_CLAIM= "$@" FAKE_CALLS="$scratch/calls" FAKE_STATE="$scratch/state" PATH="$scratch/bin:$PATH" \
    XDG_CACHE_HOME="$scratch/cache" E2E_KEEP_DIR="$scratch/keep" E2E_SKIP_PREFLIGHT=1 E2E_MIN_UPTIME=0 \
    GCP_PROJECT=setdrift-e2e-test AZURE_SUBSCRIPTION=setdrift-mfs-sub \
    python3 -I - "$BASH" "$scratch/run/$script" "$sig" "$scratch" <<'PY'
import os, signal, subprocess, sys, time
p = subprocess.Popen(sys.argv[1:3], start_new_session=True,
                     preexec_fn=lambda: signal.signal(signal.SIGINT, signal.SIG_DFL),
                     stdout=subprocess.DEVNULL, stderr=open(os.path.join(sys.argv[4], "log"), "w"))
sig = sys.argv[3]
if sig.startswith("done:"):
    # waiting for the hold's env file, then ending the hold as a ground-truth run does
    hold = sig[5:]
    for _ in range(60):
        if any(f.endswith(".env") for f in os.listdir(hold)) if os.path.isdir(hold) else False:
            break
        time.sleep(1)
    open(os.path.join(hold, "envs"), "w").write(" ".join(sorted(f for f in os.listdir(hold) if f.endswith(".env"))))
    open(os.path.join(hold, "done"), "w").close()
elif sig != "none":
    time.sleep(4)
    os.killpg(p.pid, getattr(signal, "SIG" + sig))
try:
    print(p.wait(timeout=120))
except subprocess.TimeoutExpired:
    os.killpg(p.pid, signal.SIGKILL)
    print("hung")
PY
}
called() { grep -qE "$1" "$scratch/calls"; }
# deleted succeeds when the run asked GKE to delete its Autopilot cluster and its subnet, and nothing of the fixture
deleted() {
  called '^gcloud container clusters delete sd-gcp-auto-[0-9]{10}[0-9a-f]{4}-gke --project setdrift-e2e-test --region us-central1 ' &&
    called '^gcloud compute networks subnets delete sd-gcp-auto-[0-9]{10}[0-9a-f]{4}-gke-subnet ' &&
    ! called ' delete .*sd-gcp-fixture-gke'
}
failed() { [[ $1 != 0 && $1 != hung ]]; }
# kept_diag takes a phase and succeeds when the run wrote its diagnostics
kept_diag() { compgen -G "$scratch/keep/*/diag/$1/nodes.txt" >/dev/null; }
autopilot=(GKE_AUTOPILOT=1 GKE_NETWORK=sd-gcp-fixture-vpc)

# the Autopilot cluster is deleted however the run ends
rc=$(run_script gke.sh INT "${autopilot[@]}" FAKE_MODE=hang-create)
expect "a ctrl-c while the create runs deletes the cluster and its subnet, and fails the run (rc $rc)" eval 'deleted && failed "$rc"'
rc=$(run_script gke.sh none "${autopilot[@]}" FAKE_MODE=crash)
expect "a crash right after the create deletes the cluster and its subnet, and fails the run (rc $rc)" eval 'deleted && failed "$rc"'
rc=$(run_script gke.sh TERM "${autopilot[@]}" FAKE_MODE=hang-ready)
expect "a TERM while the run waits on the cluster deletes it and its subnet, and fails the run (rc $rc)" eval 'deleted && failed "$rc"'
expect "the run's lock is let go" test -z "$(ls -A "$scratch/cache/setdrift-e2e/locks" 2>/dev/null)"

# a failed phase inside the shared checks ends the run, with its diagnostics, on every script and kind, and no hold starts
for c in "gke.sh" "gke.sh GKE_AUTOPILOT=1" "aks.sh" "aks.sh AKS_SKU=automatic" "eks-auto.sh"; do
  read -r -a words <<<"$c"
  rm -rf "$scratch/hold"
  rc=$(run_script "${words[@]:0:1}" none ${words[1]+"${words[1]}"} FAKE_FAIL_PHASE=populate FAKE_CLAIM=1 E2E_HOLD="$scratch/hold")
  expect "$c: a failed populate fails the run (rc $rc) and nothing after it runs" eval 'failed "$rc" && called "^phase populate" && ! called "^phase (gate-before-export|export)"'
  expect "$c: the failed populate's diagnostics are kept" kept_diag populate
  expect "$c: a failed run isn't held" test -z "$(ls "$scratch/hold" 2>/dev/null)"
done

# a hold ends when ground truth writes done, and the cluster is then deleted, ground truth's own load balancer on the fixture's subnet isn't counted as the run's
rm -rf "$scratch/hold" && mkdir -p "$scratch/hold"
rc=$(run_script gke.sh "done:$scratch/hold" "${autopilot[@]}" FAKE_MODE=hold FAKE_CLAIM=1 E2E_HOLD="$scratch/hold" E2E_HOLD_MINUTES=5)
expect "a hold writes the env for ground truth, ends on done and passes (rc $rc)" eval '[[ $rc == 0 ]] && grep -qx GCP_AUTOPILOT.env "$scratch/hold/envs"'
expect "after the hold the cluster and subnet are deleted, and its env and kubeconfig removed" eval 'deleted && ! compgen -G "$scratch/hold/GCP_AUTOPILOT.*" >/dev/null'
expect "the run claimed its cluster for the backstop and gave the claim back" eval 'called "^claim [0-9a-f]+ gcp sd-gcp-auto-" && called "^unclaim"'
rc=$(run_script gke.sh none "${autopilot[@]}" FAKE_MODE=hold FAKE_CLAIM=1 E2E_HOLD="$scratch/hold")
expect "a done file left from an earlier hold is refused before anything is made (rc $rc)" eval 'failed "$rc" && ! called "create-auto"'
if ! declare -F e2e_claim >/dev/null; then
  rm -rf "$scratch/hold"
  rc=$(run_script gke.sh none "${autopilot[@]}" FAKE_MODE=hold E2E_HOLD="$scratch/hold")
  expect "a hold without the backstop's run claim is refused before anything is made (rc $rc)" eval 'failed "$rc" && ! called "create-auto"'
fi

if ((fails)); then
  say "$fails failed"
  exit 1
fi
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
