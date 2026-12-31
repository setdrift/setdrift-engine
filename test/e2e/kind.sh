#!/usr/bin/env bash
# runs the e2e on a two-node kind cluster for free, the stage every change passes before a cloud run spends anything
# it uses the same library, gates, populate, export and teardown as aks.sh and gke.sh, with the shared fixtures and no --cloud
# E2E_CHAOS=1 pauses the kind control plane for 20 seconds three times, during the CRD applies, the fixtures and the export, and the run must still pass
#
#   kind.sh             create, populate, export, verify, delete
#   E2E_RESTORE=1 kind.sh   the same, then follows the export's RESTORE.md into a second, fresh kind cluster and verifies it there, see kind-restore-steps.sh
#
#   E2E_FIXTURE=1 kind.sh  the same as a fixture run, see fixture.sh: a stand-in fixture with its own argocd namespace and agent namespace,
#                          populate in the run's namespaces only, then the run's cleanup, which must leave nothing of the run and all of the stand-in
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
export E2E_MIN_UPTIME=${E2E_MIN_UPTIME:-0}
# sourcing cloud-run.sh for say, check, e2e_build, e2e_export and the library
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"
# every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
e2e_bound_clis 120
e2e_ctx=$context
e2e_keep_dir kind
say "run $run, its folder is $e2e_keep${E2E_CHAOS:+, with chaos}"
e2e_build
e2e_fetch_inputs

started=$(date +%s)
# cleanup takes the exit status of the run, unpauses the control plane, snapshots and deletes the cluster, then exits with that status
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  docker unpause "$name-control-plane" >/dev/null 2>&1 || true
  if ((rc != 0)) && [[ -n ${e2e_phase:-} ]]; then diag_dump "$e2e_phase"; fi
  # checking if a restore run failed with its target up, if so the target's diagnostics are written too
  if ((rc != 0)) && [[ -n $restore_up ]]; then e2e_ctx=$restore_context diag_dump restore-target; fi
  fp_stop 2>/dev/null || true
  e2e_min_uptime
  e2e_snapshot
  kind delete cluster --name "$name" >/dev/null 2>&1 || say "WARNING: kind cluster $name was not deleted"
  # checking if the run made a restore target, if so its create is waited out and the cluster deleted too
  if [[ -n ${E2E_RESTORE:-} ]]; then
    [[ -z $restore_pid ]] || wait "$restore_pid" 2>/dev/null
    kind delete cluster --name "$restore_name" >/dev/null 2>&1 || say "WARNING: kind cluster $restore_name was not deleted"
  fi
  say "the run took $(( ($(date +%s) - started) / 60 )) minutes, its folder is $e2e_keep"
  rm -rf "$work"
  exit "$rc"
}
e2e_traps cleanup
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig
# the target of E2E_RESTORE=1, a cluster of its own with its own kubeconfig file, so the two creates never write one file at once
restore_name=$name-restore
restore_context=kind-$restore_name
restore_pid=""
restore_up=""
[[ -z ${E2E_RESTORE:-} ]] || export KUBECONFIG=$work/kubeconfig:$work/kubeconfig-restore

# the images the probe and the fixtures run, pulled once on the host and loaded into the nodes, so the nodes never pull them
# public.ecr.aws answers 429 to anonymous pulls from shared addresses such as GitHub's runners, so each pull is tried again with a growing pause
kind_images=("$e2e_probe_image" public.ecr.aws/docker/library/busybox:1.36 public.ecr.aws/docker/library/redis:7 public.ecr.aws/nginx/nginx:1.27 public.ecr.aws/nginx/nginx:1.27.3)
# and the public.ecr.aws images the fetched manifests name, such as Argo CD's redis, which populate.sh sets to IfNotPresent so the nodes use this copy
while read -r image; do kind_images+=("$image"); done < <(grep -ho 'image: public\.ecr\.aws/[^ "]*' "$e2e_inputs"/*.yaml | sed 's/^image: //' | sort -u)
kind_platform=linux/$(docker version -f '{{.Server.Arch}}')
mkdir -p "$work/images"
# mirror_of takes an image of public.ecr.aws and prints the same official image on Docker Hub, or nothing when it has none
# Docker Hub doesnt rate limit GitHub's runners the way public.ecr.aws does, so a pull it refuses is tried there before any pause
mirror_of() {
  case $1 in
    public.ecr.aws/docker/library/*) echo "docker.io/library/${1#public.ecr.aws/docker/library/}" ;;
    public.ecr.aws/nginx/nginx:*) echo "docker.io/library/nginx:${1#public.ecr.aws/nginx/nginx:}" ;;
  esac
}
# pulled takes an image and pulls it for the platform of the nodes, or its Docker Hub mirror tagged with its own name, so the nodes find it by that name
pulled() {
  local mirror
  docker pull -q --platform "$kind_platform" "$1" >/dev/null 2>&1 && return 0
  mirror=$(mirror_of "$1")
  [[ -n $mirror ]] && docker pull -q --platform "$kind_platform" "$mirror" >/dev/null 2>&1 && docker tag "$mirror" "$1"
}
# pull_image takes an image and pulls it for the platform of the nodes, then saves it for kind load, and warns when it cant, the nodes then pull it themselves
pull_image() {
  local i file
  file=$work/images/$(printf %s "$1" | tr '/:' '__').tar
  for i in 1 2 3 4 5 6; do
    if pulled "$1"; then
      # saving only the platform of the nodes, kind load of a multi-platform image fails with content digest not found
      docker save --platform "$kind_platform" "$1" -o "$file" && return 0
    fi
    sleep $((i * 15))
  done
  rm -f "$file"
  say "WARNING: couldnt pull $1, the nodes pull it themselves"
}
for image in "${kind_images[@]}"; do pull_image "$image"; done

say "creating kind cluster $name, one control plane and one worker"
kind_config=$work/kind.yaml
printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n- role: control-plane\n- role: worker\n' >"$kind_config"
# a restore run takes the slots of both clusters at once, so two restore runs never each hold one and wait for another
E2E_KIND_RUN_SLOTS=${E2E_RESTORE:+2} phase create e2e_kind_create --name "$name" --config "$kind_config" --kubeconfig "$work/kubeconfig" ${KIND_NODE_IMAGE:+--image "$KIND_NODE_IMAGE"} --wait 120s
# checking if the run restores, if so the target is created now in the background, while the source is populated
if [[ -n ${E2E_RESTORE:-} ]]; then
  say "creating kind cluster $restore_name in the background, the restore target"
  e2e_kind_create --name "$restore_name" --config "$kind_config" --kubeconfig "$work/kubeconfig-restore" \
    ${KIND_NODE_IMAGE:+--image "$KIND_NODE_IMAGE"} --wait 120s >"$e2e_keep/create-restore.log" 2>&1 &
  restore_pid=$!
fi
# loading the saved images into both nodes, before anything runs that needs them
for file in "$work"/images/*.tar; do
  [[ -e $file ]] && kind load image-archive "$file" --name "$name" >/dev/null
done
phase ready gate_cluster_ready "$context" 2

# checking if this is a fixture run, if so the cluster gets a stand-in of what a fixture runs, and the run its id
if [[ -n ${E2E_FIXTURE:-} ]]; then
  # sourcing fixture-lib.sh for the run's id, rendering and cleanup
  # shellcheck source=fixture-lib.sh
  source "$here/fixture-lib.sh"
  fx_new_run
  rec=$e2e_keep/made.txt
  : >"$rec"
  say "fixture run $E2E_FIXTURE_RUN, its namespaces start with $(fx_prefix)"
  # the stand-in, an Argo CD namespace and an agent namespace the fixture runs itself, and a cluster-wide object of its own
  kc apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Namespace
metadata: {name: argocd}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: fixture-owned, namespace: argocd}
data: {owner: fixture}
---
apiVersion: v1
kind: Namespace
metadata: {name: setdrift}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: agent, namespace: setdrift}
data: {owner: fixture}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: shop-reader}
rules: []
YAML
fi

# identity stands in for the identity phase of aks.sh and gke.sh, run as a phase that reads the script's own name and context
# a library local that hid either would label the ServiceAccount wrongly, which the check below catches
# on a fixture run its namespace is the run's, renamed and labeled by fx_render
identity() {
  if [[ -z ${E2E_FIXTURE_RUN:-} ]]; then cat; else fx_render -; fi <<YAML | kc apply -f - >/dev/null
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
  test "$(kubectl --context "$context" -n "$(e2e_ns sd-identity)" get serviceaccount orders -o jsonpath='{.metadata.annotations.setdrift\.io/e2e-cluster}')" = "$name"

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
# fixture_checks checks a fixture run kept to its own namespaces and left the stand-in alone, then cleans up and checks nothing of the run is left
fixture_checks() {
  local ns
  check "the fixtures' namespaces are the run's" kubectl --context "$context" get namespace "$(e2e_ns sd-apps)" "$(e2e_ns sd-imperative)" "$(e2e_ns sd-helm)"
  check "no fixture namespace has its plain name" e2e_none_left '^namespace/sd-(apps|ssa|imperative|flux|argo|helm|identity)$' kubectl --context "$context" get namespaces -o name
  check "the namespaces of the run carry its label" test "$(kubectl --context "$context" get namespace "$(e2e_ns sd-apps)" -o jsonpath='{.metadata.labels.setdrift\.io/e2e-run}')" = "$E2E_FIXTURE_RUN"
  check "the run's cluster-wide objects carry its label" test "$(kubectl --context "$context" get clusterrole sd-reader -o jsonpath='{.metadata.labels.setdrift\.io/e2e-run}')" = "$E2E_FIXTURE_RUN"
  check "Argo CD, which the stand-in runs, was left alone" grep -qx "Argo CD" "$e2e_keep/skipped.txt"
  check "the stand-in's argocd namespace has no object of the run" e2e_none_left '' kubectl --context "$context" -n argocd get all,configmaps -l "$fx_label" -o name
  phase cleanup fx_clean_cluster "$rec"
  check "nothing of the run is left" e2e_wait_until 300 "nothing of the run left" fx_cluster_clean "$rec"
  for ns in argocd setdrift; do
    check "the stand-in's $ns is still there" kubectl --context "$context" -n "$ns" get configmap -o name
  done
  check "the stand-in's ClusterRole is still there" kubectl --context "$context" get clusterrole shop-reader
  check "kube-system and default are still there" kubectl --context "$context" get namespace kube-system default
}
cp -R "$work/export" "$e2e_keep/export"
# verify is printed and not counted, a kind cluster has no platform rule pack
e2e_sd e2e_fresh "$e2e_keep/verify" "$setdrift" verify --context "$context" -o "$e2e_keep/verify" "$work/export" >&2 && say "ok: verify passes" || say "NOTE: verify did not pass (report in $e2e_keep/verify)"
# checking if this is a fixture run, if so it cleans up as one, after verify read the cluster
[[ -z ${E2E_FIXTURE_RUN:-} ]] || fixture_checks

# restore_target waits for the background create of the target, loads the images into its nodes and gates it, its own phase
restore_target() {
  wait "$restore_pid" || { cat "$e2e_keep/create-restore.log" >&2; return 1; }
  restore_pid=""
  restore_up=1
  for file in "$work"/images/*.tar; do
    [[ -e $file ]] && kind load image-archive "$file" --name "$restore_name" >/dev/null
  done
  gate_cluster_ready "$restore_context" 2
}
# SetDrift's own footprint, its agent installed only now so no export above holds it, see footprint-kind.sh
if [[ ${E2E_FOOTPRINT:-} != off ]]; then
  # shellcheck source=footprint-watch.sh
  source "$here/footprint-watch.sh"
  # shellcheck source=footprint-kind.sh
  source "$here/footprint-kind.sh"
  phase footprint fpk_run
fi

# checking if the run restores, if so the export goes into the second cluster and is checked there
if [[ -n ${E2E_RESTORE:-} ]]; then
  phase restore-ready restore_target
  # sourcing kind-restore-steps.sh for kind_restore
  # shellcheck source=kind-restore-steps.sh
  source "$here/kind-restore-steps.sh"
  phase restore kind_restore "$work/export"
fi
[[ $fails == 0 ]] || { say "$fails checks failed"; exit 1; }
say "all checks passed, $checks_ok of $checks_ok"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
