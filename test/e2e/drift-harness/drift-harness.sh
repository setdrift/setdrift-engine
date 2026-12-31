#!/usr/bin/env bash
# the drift harness, a free kind cluster with real apps, a recorded list of changes and an answer key to score SetDrift against
# it takes a snapshot, makes the changes, takes a second snapshot, and scores setdrift diff of the two against the key
#
#   drift-harness.sh                         the baseline, the fixed changes of drift.sh scored against answer-key.yaml
#   drift-harness.sh --seed N [--count K]    K sets picked at random from test/corpus with seed N, changes and key made per object
#
# DH_KEEP=1 keeps the cluster at the end, DH_REUSE=1 runs on a kept cluster without installing again
# DH_FINDINGS_CMD names a command that takes the two snapshots and prints findings as JSON (see README.md), scored beside the diff
# the cluster is setdrift-drift on kind, nothing here reaches a cloud
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
name="setdrift-drift"
context=kind-$name
seed=""
count=3
while (($#)); do
  case $1 in
    --seed) seed=$2; shift 2 ;;
    --count) count=$2; shift 2 ;;
    *) echo "usage: drift-harness.sh [--seed N [--count K]]" >&2; exit 2 ;;
  esac
done
# the state of a kept cluster, its kubeconfig, the OpenTofu state and the clones, so DH_REUSE=1 finds them
work=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/drift-harness-state
mkdir -p "$work"
export KUBECONFIG=$work/kubeconfig
# sourcing cloud-run.sh for say, check, e2e_build and the library
# shellcheck source=../cloud-run.sh
source "$here/../cloud-run.sh"
# every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
e2e_bound_clis 120
# shellcheck source=apps.sh
source "$here/apps.sh"
# shellcheck source=drift.sh
source "$here/drift.sh"
# shellcheck source=seed.sh
source "$here/seed.sh"
# shellcheck disable=SC2034 # read by kc in e2e-lib.sh
e2e_ctx=$context
e2e_keep_dir "drift-harness${seed:+-seed$seed}"
say "drift harness, ${seed:+seed $seed with $count sets, }its folder is $e2e_keep"
[[ -z $seed ]] || echo "$seed $count" >"$e2e_keep/seed"
e2e_build
e2e_fetch_inputs

started=$(date +%s)
# cleanup takes the exit status of the run, writes diagnostics when a phase failed and deletes the cluster unless DH_KEEP is set
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  if ((rc != 0)) && [[ -n ${e2e_phase:-} ]]; then diag_dump "$e2e_phase"; fi
  if [[ -n ${DH_KEEP:-} ]]; then
    say "DH_KEEP is set, kind cluster $name is kept, delete it with kind delete cluster --name $name"
  else
    kind delete cluster --name "$name" >/dev/null 2>&1 || say "WARNING: kind cluster $name was not deleted"
    rm -rf "$work"
  fi
  [[ -z $seed ]] || say "replay this run with drift-harness.sh --seed $seed --count $count"
  say "the run took $(( ($(date +%s) - started) / 60 )) minutes, its folder is $e2e_keep"
  exit "$rc"
}
e2e_traps cleanup

# dh_create creates the kind cluster, one control plane and one worker, unless DH_REUSE finds it
dh_create() {
  if [[ -n ${DH_REUSE:-} ]] && grep -qx "$name" <<<"$(kind get clusters 2>/dev/null)"; then
    kind export kubeconfig --name "$name" --kubeconfig "$KUBECONFIG" >/dev/null 2>&1
    # a cluster made before e2e_kind_create capped nodes gets its caps now
    e2e_kind_defaults
    e2e_kind_cap "$name"
    return 0
  fi
  printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n- role: control-plane\n- role: worker\n' >"$work/kind.yaml"
  e2e_kind_create --name "$name" --config "$work/kind.yaml" --kubeconfig "$KUBECONFIG" ${KIND_NODE_IMAGE:+--image "$KIND_NODE_IMAGE"} --wait 120s
}

# dh_snapshot takes a label and exports the cluster, keeping the export's protobuf snapshot as <label>.pb in the run's folder
dh_snapshot() {
  e2e_export "$work/export-$1"
  cp "$(first_of "$work/export-$1/snapshots/*.pb")" "$e2e_keep/$1.pb"
}

# dh_score diffs the two snapshots and scores the diff, and the findings when DH_FINDINGS_CMD is set, against the key
dh_score() {
  local key=$1 args=()
  "$setdrift" diff "$e2e_keep/before.pb" "$e2e_keep/after.pb" --format json >"$e2e_keep/diff.json" || true
  "$setdrift" diff "$e2e_keep/before.pb" "$e2e_keep/after.pb" --max-fields 50 >"$e2e_keep/diff.txt" || true
  if [[ -n ${DH_FINDINGS_CMD:-} ]]; then
    $DH_FINDINGS_CMD "$e2e_keep/before.pb" "$e2e_keep/after.pb" >"$e2e_keep/findings.json"
    args=(--findings "$e2e_keep/findings.json")
  fi
  (cd "$e2e_root" && go run ./test/e2e/drift-harness/score score --key "$key" --diff "$e2e_keep/diff.json" --skip "$e2e_keep/failed-changes.txt" "${args[@]+"${args[@]}"}") | tee "$e2e_keep/score.txt"
}

say "creating kind cluster $name"
phase create dh_create
phase ready gate_cluster_ready "$context" 2
if [[ -z $seed ]]; then
  [[ -n ${DH_REUSE:-} ]] || phase apps dh_apps
  phase before dh_snapshot before
  phase drift dh_drift
  phase settle dh_settled
  phase after dh_snapshot after
  cp "$here/answer-key.yaml" "$e2e_keep/answer-key.yaml"
else
  [[ -n ${DH_REUSE:-} ]] || phase tools dh_tools
  phase corpus dh_seed_apply "$seed" "$count"
  phase before dh_snapshot before
  phase plan dh_seed_plan "$seed"
  phase drift dh_seed_drift
  phase settle sleep 30
  phase after dh_snapshot after
fi
phase score dh_score "$e2e_keep/answer-key.yaml"
# shellcheck disable=SC2034 # read by e2e_rc in e2e-lib.sh
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
