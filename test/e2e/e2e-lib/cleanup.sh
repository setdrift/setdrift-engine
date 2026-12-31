#!/usr/bin/env bash
# traps, the cleanup's start, the minimum uptime and the drain, a part of e2e-lib.sh, which sources every part in order, never source it on its own

# e2e_traps sets the traps of a run, an EXIT trap calling the cleanup it names, and INT and TERM recording the signal before exiting
# the cleanup reads e2e_signal, so ctrl-c skips the 15-minute minimum and goes straight to deleting
e2e_traps() {
  e2e_signal=""
  # the EXIT trap ignores INT and TERM first, so a signal in the cleanup's first lines cant end the run with no cleanup,
  # and hands the cleanup the status the run exited with, which local rc=$? reads
  # e2e_shielded tells e2e_timed, here and in the scripts the cleanup runs, that ctrl-c is ignored, and a spare file no watchdog reads goes here
  # shellcheck disable=SC2064
  # the if keeps set -e from ending the trap on a failed status, and in either branch the cleanup starts with that status as its $?
  trap "e2e_exit_rc=\$?; trap '' INT TERM; export e2e_shielded=1; [[ -n \${e2e_watchdog_pid:-} ]] || rm -f \"\$e2e_spare_file\"; if (exit \$e2e_exit_rc); then $1; else $1; fi" EXIT
  trap 'e2e_signal=INT; exit 130' INT
  trap 'e2e_signal=TERM; exit 143' TERM
}

# e2e_rc takes the status an EXIT trap starts with and prints the status the script exits with
# bash 3.2, which macOS ships, starts the EXIT trap with status 0 when set -u stops a script under set -e, so a crashed run would pass
# so every script sets e2e_done=1 as its last line, and a status of 0 without it means the run stopped early and becomes 1
# every cleanup on an EXIT trap starts with local rc=$? and rc=$(e2e_rc "$rc"), and ends with exit "$rc"
e2e_rc() {
  if [[ $1 == 0 && ${e2e_done:-} != 1 ]]; then
    echo "the run stopped before its end, likely on an unset variable" >&2
    echo 1
  else
    echo "$1"
  fi
}

# e2e_cleanup_begins is the first line of every cleanup, it ignores ctrl-c from here on so a second one cant skip the deletes
# it turns set -e off, since one failed step of a cleanup must never stop the deletes after it
e2e_cleanup_begins() {
  set +e
  trap - EXIT
  trap '' INT TERM
  export e2e_shielded=1
  if [[ -n ${e2e_watchdog_pid:-} ]]; then kill -TERM "$e2e_watchdog_pid" 2>/dev/null; e2e_watchdog_pid=""; fi
  rm -f "$e2e_spare_file"
  # the watchdog no longer bounds the run, so every cloud call of the cleanup gets a deadline of its own, see e2e_bound_clis
  e2e_bound_clis "${e2e_cli_limit:-3600}"
  say "cleaning up, ctrl-c is ignored until it ends so nothing is left billing"
}

# e2e_min_uptime keeps a cluster up until 15 minutes after it showed ready (E2E_MIN_UPTIME seconds)
# a cluster that never showed ready, or a run stopped with ctrl-c, has nothing to wait for
e2e_min_uptime() {
  local left
  [[ -n ${e2e_ready_at:-} && -z ${e2e_signal:-} ]] || return 0
  left=$(( e2e_ready_at + ${E2E_MIN_UPTIME:-900} - $(date +%s) ))
  # checking if the minimum hasnt passed, if so the teardown waits it out
  if ((left > 0)); then
    say "keeping the cluster up $((left / 60 + 1)) more minutes, the 15-minute minimum after ready"
    sleep "$left"
  fi
}

# e2e_claims_and_lbs takes a context and prints the PersistentVolumes and LoadBalancer Services still in the cluster, which hold cloud disks and load balancers
e2e_claims_and_lbs() {
  kubectl --context "$1" --request-timeout=20s get pv -o name || return 1
  kubectl --context "$1" --request-timeout=20s get services -A -o json | jq -r '.items[] | select(.spec.type == "LoadBalancer") | "service/\(.metadata.namespace)/\(.metadata.name)"'
}

# e2e_drained takes a context and succeeds when no PersistentVolume or LoadBalancer Service is left
e2e_drained() {
  local left
  left=$(e2e_claims_and_lbs "$1") || return 1
  [[ -z $left ]]
}

# e2e_not_fixture takes a context and succeeds only when the kubeconfig has it and neither it nor the cluster entry it points at names a fixture,
# like setdrift-fixture, sd-aws-fixture-eks or sd-gcp-fixture-gke; anything that deletes namespaces by pattern asks it first, and a context
# it can't read is refused
e2e_not_fixture() {
  local entry
  entry=$(kubectl config view -o jsonpath="{.contexts[?(@.name==\"$1\")].context.cluster}" 2>/dev/null) || return 1
  [[ -n $entry ]] || return 1
  case "$1 $entry" in *fixture*) return 1 ;; esac
}

# e2e_drain takes a context and deletes the fixtures' namespaces and every LoadBalancer Service, then waits up to 5 minutes for their disks and load balancers to go
# the cluster's own controllers delete those cloud resources while it still runs, which a cluster delete doesnt always do (GKE keeps claim disks)
# its best effort and never fails, but when the API server doesnt answer it warns and sets e2e_drain_skipped, so the caller's cloud sweep is required
e2e_drain() {
  local ctx=$1 ns svc
  e2e_drain_skipped=""
  e2e_not_fixture "$ctx" || { say "$ctx is a fixture or isn't in the kubeconfig, it isn't drained"; return 0; }
  # checking if the cluster answers, if not nothing is drained, which is said loudly, and the cloud sweep after the delete must find what it left
  if ! kubectl --context "$ctx" get --raw /readyz --request-timeout=10s >/dev/null 2>&1; then
    # read by the caller, whose cloud sweep it makes required
    # shellcheck disable=SC2034
    e2e_drain_skipped=1
    say "WARNING: the API server of $ctx doesnt answer, so nothing was drained: the fixtures' namespaces, their claims' disks and the LoadBalancer Services' load balancers are left to the cloud sweep"
    return 0
  fi
  say "draining $ctx: the fixtures' namespaces, claims and load balancers"
  # clearing the finalizer the fixtures put on sd-apps/stuck on purpose, which would hold its namespace terminating
  kubectl --context "$ctx" --request-timeout=30s -n sd-apps patch configmap stuck --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null 2>&1 || true
  # stopping Flux and Argo CD first, so they dont make again what the drain deletes
  kubectl --context "$ctx" --request-timeout=60s delete namespace flux-system argocd --ignore-not-found --wait=false >/dev/null 2>&1 || true
  for ns in $(kubectl --context "$ctx" --request-timeout=30s get namespaces -o name 2>/dev/null | sed 's#namespace/##' | grep -E '^(sd-|podinfo)'); do
    kubectl --context "$ctx" --request-timeout=30s delete namespace "$ns" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  done
  for svc in $(kubectl --context "$ctx" --request-timeout=30s get services -A -o json 2>/dev/null | jq -r '.items[] | select(.spec.type == "LoadBalancer") | "\(.metadata.namespace)/\(.metadata.name)"'); do
    kubectl --context "$ctx" --request-timeout=30s -n "${svc%%/*}" delete service "${svc#*/}" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  done
  # checking if the disks and load balancers went within 5 minutes, if not the ones left are named and the cloud sweep after the delete catches them
  e2e_wait_until "${E2E_DRAIN_SECONDS:-300}" "claims and load balancers gone" e2e_drained "$ctx" ||
    say "still there after the drain: $(e2e_claims_and_lbs "$ctx" 2>/dev/null | tr '\n' ' ')"
  return 0
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
