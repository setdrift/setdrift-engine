#!/usr/bin/env bash
# runs the e2e on a two-node kind cluster for free, the stage every change passes before a cloud run spends anything
# it uses the same library, gates, populate, export and teardown as aks.sh and gke.sh, with the shared fixtures and no --cloud
# E2E_CHAOS=1 pauses the kind control plane for 20 seconds three times, during the CRD applies, the fixtures and the export, and the run must still pass
#
#   kind.sh             create, populate, export, verify, delete
#
# KIND_NODE_IMAGE picks the kind node image, the default of the kind binary when unset
# E2E_MIN_UPTIME defaults to 0 here, a kind cluster has nothing to measure after ready
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-e2e-kind-$run
context=kind-$name
cloud=""
distribution=kind
account=""
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig
export E2E_MIN_UPTIME=${E2E_MIN_UPTIME:-0}
# sourcing cloud-run.sh for say, check, e2e_build, e2e_export and the library
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"
e2e_ctx=$context
e2e_keep_dir kind
say "run $run, its folder is $e2e_keep${E2E_CHAOS:+, with chaos}"
e2e_build
e2e_fetch_inputs

started=$(date +%s)
# cleanup takes the exit status of the run, unpauses the control plane, snapshots and deletes the cluster, then exits with that status
cleanup() {
  local rc=$?
  e2e_cleanup_begins
  docker unpause "$name-control-plane" >/dev/null 2>&1 || true
  if ((rc != 0)) && [[ -n ${e2e_phase:-} ]]; then diag_dump "$e2e_phase"; fi
  e2e_min_uptime
  e2e_snapshot
  kind delete cluster --name "$name" >/dev/null 2>&1 || say "WARNING: kind cluster $name was not deleted"
  say "the run took $(( ($(date +%s) - started) / 60 )) minutes, its folder is $e2e_keep"
  rm -rf "$work"
  exit "$rc"
}
e2e_traps cleanup

say "creating kind cluster $name, one control plane and one worker"
kind_config=$work/kind.yaml
printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n- role: control-plane\n- role: worker\n' >"$kind_config"
phase create kind create cluster --name "$name" --config "$kind_config" --kubeconfig "$KUBECONFIG" ${KIND_NODE_IMAGE:+--image "$KIND_NODE_IMAGE"} --wait 120s
phase ready gate_cluster_ready "$context" 2

# identity stands in for the identity phase of aks.sh and gke.sh, run as a phase that reads the script's own name and context
# a library local that hid either would label the ServiceAccount wrongly, which the check below catches
identity() {
  kc apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Namespace
metadata:
  name: sd-identity
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: sd-identity
  annotations:
    setdrift.io/e2e-cluster: "$name"
YAML
}
phase identity identity
check "the identity phase saw the run's cluster name" \
  test "$(kubectl --context "$context" -n sd-identity get serviceaccount orders -o jsonpath='{.metadata.annotations.setdrift\.io/e2e-cluster}')" = "$name"

# checking if chaos is on, if so populate pauses the control plane before the CRD applies and the fixtures, and this script before the export
[[ -z ${E2E_CHAOS:-} ]] || export E2E_CHAOS_CONTAINER=$name-control-plane
phase populate env E2E_CONTEXT="$context" E2E_NO_TOUCH=1 E2E_PLATFORM=kind E2E_RUN_DIR="$e2e_keep" "$here/populate.sh" >&2
phase gate-before-export gate_api "$context"
export_flags=()
e2e_chaos_point export
phase export e2e_export "$work/export"
snap=$(first_of "$work/export/snapshots/*.json")
check "the export wrote a snapshot" test -s "$snap"
check "the export wrote cluster_profile/" test -s "$(first_of "$work/export/clusters/*/cluster_profile")/README.md"
check "the snapshot holds the imperative Deployment" grep -q '"hello"' "$snap"
check "the snapshot holds the Flux podinfo Kustomization" grep -q '"podinfo"' "$snap"
check "the snapshot holds the External Secrets Operator release" grep -q 'external-secrets' "$snap"
cp -R "$work/export" "$e2e_keep/export"
# verify is printed and not counted, a kind cluster has no platform rule pack
"$setdrift" verify --context "$context" -o "$e2e_keep/verify" "$work/export" >&2 && say "ok: verify passes" || say "NOTE: verify did not pass (report in $e2e_keep/verify)"
[[ $fails == 0 ]] || { say "$fails checks failed"; exit 1; }
say "all checks passed, $checks_ok of $checks_ok"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
