#!/usr/bin/env bash
# holds the steps of the translation matrix, sourced by aks.sh and then by gke.sh, as matrix.sh nests them
# in aks.sh it records the AKS cluster and runs gke.sh, in gke.sh, with all three clusters up, it runs the matrix
# the caller has set context, KUBECONFIG and distribution, and sourced cloud-run.sh for say and check
# MATRIX_DIR is where every export and direction's results go

# the namespaces the fixtures, Argo CD, Flux and External Secrets Operator use, which a reset deletes
matrix_namespaces=(argocd flux-system external-secrets)

# the cluster-scoped kinds populate.sh or a translation can add, which deleting namespaces leaves behind
matrix_classes=storageclasses,ingressclasses,priorityclasses

# matrix_baseline takes a cloud and its context and records the classes the cluster came with, before populate.sh adds its own
matrix_baseline() {
  kubectl --context "$2" get "$matrix_classes" -o name >"$MATRIX_DIR/baseline-$1.txt"
}

# matrix_reset takes a cloud and deletes what populate.sh or an earlier restore put in its cluster, so the next restore starts from a fresh cluster
# the GitOps objects go first while their controllers still run their finalizers, then the namespaces, waiting up to 10 minutes
matrix_reset() {
  local cloud=$1 ctx ns obj
  ctx=$(ctx_of "$cloud")
  # a reset deletes namespaces by pattern, so never on a fixture
  e2e_not_fixture "$ctx" || { say "$ctx is a fixture or isn't in the kubeconfig, it isn't reset"; return 1; }
  say "resetting $ctx"
  # deleting the classes the cluster didn't come with, like populate.sh's gp3 on EKS or one an earlier translation wrote
  for obj in $(kubectl --context "$ctx" get "$matrix_classes" -o name); do
    grep -qx "$obj" "$MATRIX_DIR/baseline-$cloud.txt" || kubectl --context "$ctx" delete "$obj" --ignore-not-found >/dev/null 2>&1 || true
  done
  kubectl --context "$ctx" delete applications.argoproj.io,kustomizations.kustomize.toolkit.fluxcd.io,gitrepositories.source.toolkit.fluxcd.io \
    -A --all --ignore-not-found --timeout=180s >/dev/null 2>&1 || true
  helm --kube-context "$ctx" uninstall sd-chart -n sd-helm >/dev/null 2>&1 || true
  helm --kube-context "$ctx" uninstall external-secrets -n external-secrets >/dev/null 2>&1 || true
  kubectl --context "$ctx" delete -f "$e2e_root/test/e2e/fixtures/10-cluster.yaml" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  # clearing the finalizer the fixtures put on sd-apps/stuck on purpose, which would hold its namespace terminating forever
  kubectl --context "$ctx" -n sd-apps patch configmap stuck --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null 2>&1 || true
  # deleting the fixtures' namespaces, the sd- ones, and the tools' namespaces
  for ns in $(kubectl --context "$ctx" get namespaces -o name | sed 's#namespace/##' | grep '^sd-') "${matrix_namespaces[@]}"; do
    kubectl --context "$ctx" delete namespace "$ns" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  done
  # waiting until they're gone, a restore into a namespace still terminating fails
  # a namespace list that cant be read is never read as none left
  local deadline=$(( $(date +%s) + 600 )) left
  until left=$(e2e_none_left 'namespace/(sd-|argocd$|flux-system$|external-secrets$)' kubectl --context "$ctx" get namespaces -o name 2>/dev/null); do
    # checking if 10 minutes have passed, if so the reset is said to have failed, the restore after it would collide
    if (( $(date +%s) > deadline )); then
      say "FAILED: resetting $ctx, namespaces still terminating: ${left:-the namespaces could not be read}"
      return 1
    fi
    sleep 15
  done
}

# matrix_export takes a cloud, its context and its kubeconfig, populates the cluster and exports it with --cloud into MATRIX_DIR/<cloud>
matrix_export() {
  local cloud=$1 ctx=$2
  say "populating and exporting $cloud ($ctx)"
  # invoking matrix_baseline before populate.sh adds anything, its defined above
  matrix_baseline "$cloud" "$ctx"
  # invoking populate.sh to fill the cluster, with E2E_NO_TOUCH except on EKS, whose reaper counts it as use, its defined in test/e2e/populate.sh
  E2E_CONTEXT=$ctx E2E_NO_TOUCH=$([[ $cloud == eks ]] || echo 1) E2E_PLATFORM=$cloud "$e2e_root/test/e2e/populate.sh" >&2
  # invoking setdrift export with --cloud, so a GKE ServiceAccount's direct grants are read instead of asked about
  # AKS gets the flags aks.sh handed on, since its node resource group isnt the MC_... default export derives the cluster from
  local flags=(--cloud)
  # shellcheck disable=SC2206
  [[ $cloud == aks ]] && flags=(${MATRIX_AKS_EXPORT_FLAGS:?aks.sh hands on its export flags})
  e2e_sd e2e_fresh "$MATRIX_DIR/$cloud" "$setdrift" export --context "$ctx" "${flags[@]}" -o "$MATRIX_DIR/$cloud" >&2
}

# ctx_of takes a cloud and prints its cluster's context, set by steps_run below
ctx_of() {
  case $1 in
    eks) echo "$matrix_eks" ;;
    aks) echo "$MATRIX_AKS_CONTEXT" ;;
    gke) echo "$matrix_gke" ;;
  esac
}

# matrix_direction takes a source cloud, a target cloud and optionally a mode, resets the target and runs translate-steps.sh's steps for the source's export into it
# it runs in a subshell so one direction's failure doesn't stop the others, and records the result
matrix_direction() {
  local from=$1 to=$2 mode=${3:-} rc=0 name=$1-to-$2
  [[ -n $mode ]] && name=$name-$mode
  matrix_reset "$to" || { echo "$from -> $to: FAILED (reset)" >>"$MATRIX_DIR/results.txt"; return 0; }
  say "translating $from into $to${mode:+ with --mode $mode}"
  (
    export E2E_EXPORT=$MATRIX_DIR/$from E2E_TO=$to E2E_KEEP_DIR=$MATRIX_DIR/$name E2E_MODE=$mode
    context=$(ctx_of "$to")
    fails=0
    # shellcheck source=translate-steps.sh
    source "$e2e_root/test/e2e/translate-steps.sh"
    # invoking steps_run for the direction, its defined in translate-steps.sh
    steps_run && (( fails == 0 ))
  ) || rc=$?
  # checking if the direction passed, its line says so either way
  if (( rc == 0 )); then
    echo "$from -> $to${mode:+ ($mode)}: passed" >>"$MATRIX_DIR/results.txt"
  else
    echo "$from -> $to${mode:+ ($mode)}: FAILED" >>"$MATRIX_DIR/results.txt"
  fi
}

# steps_run takes the cluster of the script that sourced it
# in aks.sh it records the AKS context and kubeconfig and runs gke.sh, in gke.sh it runs the matrix with all three up
steps_run() {
  # checking which cluster this is, AKS hands on to gke.sh with its own cluster recorded
  if [[ $distribution == aks ]]; then
    export MATRIX_AKS_CONTEXT=$context MATRIX_AKS_KUBECONFIG=$KUBECONFIG MATRIX_AKS_EXPORT_FLAGS="${export_flags[*]}"
    # invoking gke.sh, which deletes its cluster when the matrix ends, its defined in test/e2e/gke.sh
    "$e2e_root/test/e2e/gke.sh"
    return
  fi
  say "building setdrift"
  # invoking make to build setdrift from this checkout, the target is defined in the Makefile
  make -C "$e2e_root" build >/dev/null
  say "waiting for EKS cluster $E2E_CLUSTER"
  # invoking cluster.sh ensure to wait until the EKS cluster is ready and in the default kubeconfig, its defined in test/e2e/cluster.sh
  KUBECONFIG=$HOME/.kube/config "$e2e_root/test/e2e/cluster.sh" ensure >&2
  matrix_gke=$context
  matrix_eks=$(KUBECONFIG=$HOME/.kube/config "$e2e_root/test/e2e/cluster.sh" context)
  # joining the three kubeconfigs, so each context reaches its cluster from here on
  export KUBECONFIG=$MATRIX_AKS_KUBECONFIG:$KUBECONFIG:$HOME/.kube/config
  : >"$MATRIX_DIR/results.txt"
  local c from to
  for c in eks aks gke; do
    matrix_export "$c" "$(ctx_of "$c")"
  done
  # translating every export into every other cloud, a target at a time, reset before each restore
  for to in eks aks gke; do
    for from in eks aks gke; do
      [[ $from == "$to" ]] || matrix_direction "$from" "$to"
    done
  done
  # one direction in each of the other modes, MATRIX_MODES=0 to leave them out
  if [[ ${MATRIX_MODES:-1} == 1 ]]; then
    matrix_direction eks aks source-floor
    matrix_direction gke eks target-defaults
  fi
  say "the matrix"
  cat "$MATRIX_DIR/results.txt" >&2
  # checking if any direction failed, if so the run fails
  ! grep -q FAILED "$MATRIX_DIR/results.txt"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
