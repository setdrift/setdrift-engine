#!/usr/bin/env bash
# tests that gke.sh deletes its Autopilot cluster and subnet however the run ends, with gcloud and kubectl replaced by stubs on PATH, so no call reaches a cloud
# the GCP fixture's project, where a 6-way run makes Autopilot, has no reaper, so the run's own EXIT trap is what deletes it, and the backstop is the only net for a kill -9
# it runs the real gke.sh, with only the build and the input downloads made no-ops, and stops it three ways after the create is asked for:
# a ctrl-c while the create runs, a crash right after it, and a TERM while the run waits on the cluster
#
#   gke-trap-test.sh   prints ok or FAILED for each case, and exits 1 when any failed
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
fails=0
expect() {
  local what=$1
  shift
  if "$@"; then say "ok: $what"; else say "FAILED: $what"; fails=$((fails + 1)); fi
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
mkdir -p "$scratch/bin" "$scratch/run" "$scratch/cache"

# the run's copy of gke.sh sources this cloud-run.sh, the real one with the build and the downloads made no-ops, since neither reaches a cloud
cp "$here/gke.sh" "$scratch/run/gke.sh"
printf 'source %q\ne2e_build() { :; }\ne2e_fetch_inputs() { :; }\n' "$here/cloud-run.sh" >"$scratch/run/cloud-run.sh"

# the gcloud stub logs each call, answers from the state files the delete stubs write, and hangs or fails as FAKE_MODE says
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
  *" container clusters delete "*) : >"$FAKE_STATE/deleted" ;;
  *" container operations list "*) ;;
  *" compute networks subnets describe "*)
    [[ ! -e $FAKE_STATE/subnet-deleted ]] || { echo "ERROR: not found" >&2; exit 1; }
    echo "$5" ;;
  *" compute networks subnets delete "*) : >"$FAKE_STATE/subnet-deleted" ;;
  *" compute disks list "* | *" compute forwarding-rules list "* | *" iam service-accounts list "*) ;;
  *) ;;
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
printf '#!/usr/bin/env bash\nexit 0\n' >"$scratch/bin/helm"
printf '#!/usr/bin/env bash\nexit 0\n' >"$scratch/bin/gke-gcloud-auth-plugin"
printf '#!/usr/bin/env bash\nexit 0\n' >"$scratch/bin/caffeinate"
chmod +x "$scratch/bin/"* "$scratch/run/gke.sh"

# run_gke takes a mode and a signal, INT or TERM sent to the run's group 4 seconds in, or none, and prints the run's exit status
run_gke() {
  rm -rf "$scratch/state" && mkdir -p "$scratch/state"
  : >"$scratch/calls"
  FAKE_MODE=$1 FAKE_CALLS=$scratch/calls FAKE_STATE=$scratch/state PATH=$scratch/bin:$PATH \
    XDG_CACHE_HOME=$scratch/cache E2E_KEEP_DIR=$scratch/keep E2E_SKIP_PREFLIGHT=1 \
    GCP_PROJECT=setdrift-e2e-test GKE_AUTOPILOT=1 GKE_NETWORK=sd-gcp-fixture-vpc \
    python3 -I - "$BASH" "$scratch/run/gke.sh" "$2" <<'PY'
import os, signal, subprocess, sys, time
p = subprocess.Popen(sys.argv[1:3], start_new_session=True,
                     preexec_fn=lambda: signal.signal(signal.SIGINT, signal.SIG_DFL),
                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
if sys.argv[3] != "none":
    time.sleep(4)
    os.killpg(p.pid, getattr(signal, "SIG" + sys.argv[3]))
try:
    print(p.wait(timeout=120))
except subprocess.TimeoutExpired:
    os.killpg(p.pid, signal.SIGKILL)
    print("hung")
PY
}
# deleted succeeds when the run asked GKE to delete its cluster and its subnet, and nothing of the fixture
deleted() {
  grep -qE '^gcloud container clusters delete sd-gcp-auto-[0-9]{10}[0-9a-f]{4}-gke --project setdrift-e2e-test --region us-central1 ' "$scratch/calls" &&
    grep -qE '^gcloud compute networks subnets delete sd-gcp-auto-[0-9]{10}[0-9a-f]{4}-gke-subnet ' "$scratch/calls" &&
    ! grep -E ' delete .*sd-gcp-fixture-gke' "$scratch/calls" >/dev/null
}

rc=$(run_gke hang-create INT)
expect "a ctrl-c while the create runs deletes the cluster and its subnet (rc $rc)" deleted
expect "a ctrl-c while the create runs fails the run" test "$rc" != 0 -a "$rc" != hung
rc=$(run_gke crash none)
expect "a crash right after the create deletes the cluster and its subnet (rc $rc)" deleted
expect "a crash right after the create fails the run" test "$rc" != 0 -a "$rc" != hung
rc=$(run_gke hang-ready TERM)
expect "a TERM while the run waits on the cluster deletes it and its subnet (rc $rc)" deleted
expect "a TERM while the run waits on the cluster fails the run" test "$rc" != 0 -a "$rc" != hung
expect "the run's lock is let go" test -z "$(ls -A "$scratch/cache/setdrift-e2e/locks" 2>/dev/null)"

if ((fails)); then
  say "$fails failed"
  exit 1
fi
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
