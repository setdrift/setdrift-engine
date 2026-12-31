#!/usr/bin/env bash
# diagnostics, the teardown snapshot, masking and whether a session measures the footprint, a part of e2e-lib.sh, which sources every part in order, never source it on its own

# diag_dump takes a phase and writes what explains a failure into diag/<phase> of the run's folder, never a Secret or Helm values
# nodes, pods everywhere, the describe of every Pod not Ready, events, Helm releases by name, webhooks and their endpoints, node use, the API probes
# a script can define diag_cloud to add the cloud's view of its cluster, its output goes to cloud.txt
diag_dump() {
  local dir=${e2e_keep:-/tmp}/diag/${1:-unnamed} ctx=${e2e_ctx:-}
  [[ -n $ctx ]] || return 0
  mkdir -p "$dir"
  say "writing diagnostics of ${1:-run} into $dir"
  {
    kubectl --context "$ctx" --request-timeout=20s get nodes -o wide
    kubectl --context "$ctx" --request-timeout=20s describe nodes
  } >"$dir/nodes.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=20s get pods -A -o wide >"$dir/pods.txt" 2>&1 || true
  # describing each Pod not Running and Ready, which says why it isnt, its env shows references to Secrets, never their values
  kubectl --context "$ctx" --request-timeout=20s get pods -A --no-headers 2>/dev/null | awk '{split($3, r, "/"); if (r[1] != r[2] || ($4 != "Running" && $4 != "Completed")) print $1, $2}' |
    while read -r ns pod; do kubectl --context "$ctx" --request-timeout=20s -n "$ns" describe pod "$pod"; done >"$dir/pods-not-ready.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=20s get events -A --sort-by=.lastTimestamp >"$dir/events.txt" 2>&1 || true
  helm --kube-context "$ctx" list -A -a >"$dir/helm-releases.txt" 2>&1 || true
  {
    kubectl --context "$ctx" --request-timeout=20s get validatingwebhookconfigurations,mutatingwebhookconfigurations
    echo "webhooks down:"
    e2e_webhooks_down "$ctx"
    kubectl --context "$ctx" --request-timeout=20s get endpointslices -A
  } >"$dir/webhooks.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=20s top nodes >"$dir/top-nodes.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=20s get deployments,statefulsets,daemonsets -A -o wide >"$dir/workloads.txt" 2>&1 || true
  cp "${e2e_keep:-/tmp}/api-probes.txt" "$dir/" 2>/dev/null || true
  declare -F diag_cloud >/dev/null && { diag_cloud >"$dir/cloud.txt" 2>&1 || true; }
  say "diagnostics: $(grep -c . "$dir/pods-not-ready.txt" 2>/dev/null || echo 0) lines on Pods not Ready, events in $dir/events.txt"
}

# e2e_snapshot is the first step of every teardown, keeping what the cluster held before anything is deleted
# it exports every object with setdrift export, which never keeps a secret value, plus the nodes, pods and events, capped by request timeouts
e2e_snapshot() {
  local ctx=${e2e_ctx:-} dir=${e2e_keep:-/tmp}/teardown bin
  [[ -n $ctx ]] || return 0
  mkdir -p "$dir"
  # checking if the cluster answers, if not there is nothing to keep and the teardown goes on
  kubectl --context "$ctx" get --raw /readyz --request-timeout=10s >/dev/null 2>&1 || { say "the cluster doesnt answer, no teardown snapshot"; return 0; }
  say "teardown snapshot into $dir"
  bin=${E2E_SETDRIFT_BIN:-$e2e_lib_dir/../../bin/setdrift}
  # with a deadline, E2E_SNAPSHOT_DEADLINE seconds, 900 by default, since it runs in the cleanup, which a hung export would hold
  [[ -x $bin ]] && { E2E_CLI_DEADLINE=${E2E_SNAPSHOT_DEADLINE:-900} e2e_timed "$bin" export --context "$ctx" -o "$dir/export" >"$dir/export.log" 2>&1 || true; }
  kubectl --context "$ctx" --request-timeout=30s get nodes -o wide >"$dir/nodes.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=30s get pods -A -o wide >"$dir/pods.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=30s get events -A --sort-by=.lastTimestamp >"$dir/events.txt" 2>&1 || true
}

# e2e_installs_setdrift takes a distribution and succeeds when the session means to install SetDrift there, the only session the footprint measures:
# split steps (E2E_STEPS naming split-steps.sh), the agent step (E2E_AGENT, which only gke.sh runs), or E2E_FOOTPRINT=1 for an install by hand
# it reads what the session asked for, never the cluster, so a read that fails can't skip the measurement
e2e_installs_setdrift() {
  [[ ${E2E_STEPS:-} == *split-steps.sh || ${E2E_FOOTPRINT:-} == 1 ]] && return 0
  [[ -n ${E2E_AGENT:-} && $1 == gke ]]
}

# mask takes lines on stdin and prints them with subscription, tenant and account ids and IP addresses masked, line by line, for anything shown outside the run's folder
mask() {
  perl -pe 'BEGIN { $| = 1 } s/\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/<id>/gi; s/\b\d{12}\b/<account>/g; s/\b(?:\d{1,3}\.){3}\d{1,3}\b/<ip>/g'
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
