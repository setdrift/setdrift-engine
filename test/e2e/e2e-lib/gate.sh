#!/usr/bin/env bash
# the readiness gates of a fresh cluster and the API, and the chaos points that test them, a part of e2e-lib.sh, which sources every part in order, never source it on its own

# the image of the DNS probe Pod, from registry.k8s.io, which every cloud reaches and which rate limits anonymous pulls far less than public.ecr.aws
e2e_probe_image=registry.k8s.io/e2e-test-images/busybox:1.36.1-1

# e2e_resolves takes a host name and succeeds when it resolves, through the system resolver kubectl uses
e2e_resolves() { python3 -I -c 'import socket,sys; socket.getaddrinfo(sys.argv[1], 443)' "$1" >/dev/null 2>&1; }

# e2e_api_steady takes a context, a count and a deadline in seconds, and waits until /readyz answers that many times in a row, 5 seconds apart
# every probe goes into api-probes.txt of the run, for the diagnostics
e2e_api_steady() {
  local ctx=$1 want=$2 end streak=0
  end=$(( $(date +%s) + $3 ))
  while ((streak < want)); do
    if kubectl --context "$ctx" get --raw /readyz --request-timeout=10s >/dev/null 2>"${e2e_keep:-/tmp}/.probe"; then
      streak=$((streak + 1))
      echo "$(date -u +%H:%M:%S) ok $streak" >>"${e2e_keep:-/tmp}/api-probes.txt"
    else
      streak=0
      echo "$(date -u +%H:%M:%S) fail $(head -1 "${e2e_keep:-/tmp}/.probe")" >>"${e2e_keep:-/tmp}/api-probes.txt"
    fi
    # checking if the deadline passed, if so the API never held steady
    if ((streak < want)) && (( $(date +%s) >= end )); then
      say "FAILED: the API of $ctx did not answer $want times in a row within $3s"
      return 1
    fi
    ((streak < want)) && sleep 5
  done
  rm -f "${e2e_keep:-/tmp}/.probe"
}

# e2e_nodes_ready takes a context and a count and succeeds when at least that many nodes are Ready
e2e_nodes_ready() {
  local n
  n=$(kubectl --context "$1" get nodes --request-timeout=20s -o jsonpath='{range .items[*]}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}' | grep -c '^True$')
  ((n >= $2))
}

# e2e_unavailable takes a context and a namespace and prints each Deployment with fewer available replicas than wanted, skipping those scaled to 0
# it fails when the API doesnt answer, so a wait on it counts a blip as not ready yet
e2e_unavailable() {
  kubectl --context "$1" -n "$2" get deployments --request-timeout=20s \
    -o jsonpath='{range .items[*]}{.metadata.name} {.spec.replicas} {.status.availableReplicas}{"\n"}{end}' |
    awk '$2 != 0 && $2 != ($3 == "" ? 0 : $3) { print $1 }'
}

# e2e_all_available takes a context and a namespace and succeeds when every Deployment in it is available
e2e_all_available() {
  local out
  out=$(e2e_unavailable "$1" "$2") || return 1
  [[ -z $out ]]
}

# e2e_dns_probe takes a context and runs the probe below up to three times, 20 seconds apart, since a node seconds old
# may not answer DNS yet (EKS Auto Mode's node-local CoreDNS, seen 2026-12-23); a third failure fails the gate
e2e_dns_probe() {
  local try
  for try in 1 2 3; do
    e2e_dns_probe_once "$1" && return 0
    ((try < 3)) || return 1
    say "the DNS probe failed on try $try, trying again in 20s"
    sleep 20
  done
}

# e2e_dns_probe_once takes a context and runs a short Pod that resolves the cluster's own API service and github.com, then deletes it
# the Pod runs in default, or in the namespace E2E_PROBE_NS names, which a fixture run sets to one of its own
# it shows in-cluster DNS and egress work before anything installs, and it is gone before any export
e2e_dns_probe_once() {
  local ctx=$1 state="" pns=${E2E_PROBE_NS:-default}
  kubectl --context "$ctx" -n "$pns" delete pod sd-e2e-dns-probe --ignore-not-found --request-timeout=60s >/dev/null 2>&1 || true
  retry kube 180 -- kubectl --context "$ctx" --request-timeout=60s apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: sd-e2e-dns-probe
  namespace: $pns
spec:
  restartPolicy: Never
  containers:
  - name: probe
    image: $e2e_probe_image
    command: [sh, -c, 'nslookup kubernetes.default.svc.cluster.local && nslookup github.com']
    resources:
      requests: {cpu: 10m, memory: 16Mi}
YAML
  e2e_dns_probe_done() {
    state=$(kubectl --context "$ctx" -n "$pns" get pod sd-e2e-dns-probe --request-timeout=20s -o jsonpath='{.status.phase}')
    [[ $state == Succeeded || $state == Failed ]]
  }
  e2e_wait_until 300 "the DNS probe Pod finishing" e2e_dns_probe_done || true
  # checking if the probe resolved both names, if not its log goes to the run's folder and the gate fails
  if [[ $state != Succeeded ]]; then
    # the log and the describe of the Pod, whose events say why one is still Pending, such as an image pull or no node to run on
    { kubectl --context "$ctx" -n "$pns" logs sd-e2e-dns-probe 2>&1; echo "--- describe"
      kubectl --context "$ctx" -n "$pns" describe pod sd-e2e-dns-probe 2>&1; } >"${e2e_keep:-/tmp}/dns-probe.log" || true
    say "FAILED: in-cluster DNS or egress (pod $state), its log and describe are in ${e2e_keep:-/tmp}/dns-probe.log, its events:"
    sed -n '/^Events:/,$p' "${e2e_keep:-/tmp}/dns-probe.log" >&2
    kubectl --context "$ctx" -n "$pns" delete pod sd-e2e-dns-probe --ignore-not-found --request-timeout=60s >/dev/null 2>&1 || true
    return 1
  fi
  retry kube 120 -- kubectl --context "$ctx" --request-timeout=60s -n "$pns" delete pod sd-e2e-dns-probe --ignore-not-found >/dev/null
}

# gate_cluster_ready takes a context and the node count to expect, 0 for modes that start without nodes, and gates a fresh cluster
# it runs once, after credentials and before any load, the API name resolving, /readyz 12 times in a row, the nodes Ready,
# every kube-system Deployment available and in-cluster DNS and egress working, then records when the cluster showed ready
gate_cluster_ready() {
  local ctx=$1 want_nodes=$2 host gate_t0
  gate_t0=$(date +%s)
  say "gating $ctx: DNS, API steady, $want_nodes nodes Ready, kube-system available, in-cluster DNS"
  host=$(e2e_api_host "$ctx")
  e2e_wait_until 180 "the API name $host resolving" e2e_resolves "$host"
  e2e_api_steady "$ctx" 12 600
  # checking if nodes are expected at create, if so the gate waits for them, a mode that starts with none skips it
  if ((want_nodes > 0)); then
    e2e_wait_until 600 "$want_nodes nodes Ready" e2e_nodes_ready "$ctx" "$want_nodes"
  fi
  # checking if kube-system settles, if not its unavailable Deployments are named
  if ! e2e_wait_until 600 "every kube-system Deployment available" e2e_all_available "$ctx" kube-system; then
    say "not available in kube-system: $(e2e_unavailable "$ctx" kube-system 2>/dev/null | tr '\n' ' ')"
    return 1
  fi
  e2e_dns_probe "$ctx"
  e2e_ready_at=$(date +%s)
  say "$ctx is ready, gated in $(( e2e_ready_at - gate_t0 ))s"
}

# e2e_webhooks_down takes a context and prints each admission webhook that fails closed and has no ready endpoint or no CA bundle
# a webhook that ignores its failures, or calls a URL instead of a Service, cant block an apply, so it isnt checked
e2e_webhooks_down() {
  local ctx=$1 json svc ca ns nm ready
  json=$(kubectl --context "$ctx" get validatingwebhookconfigurations,mutatingwebhookconfigurations -o json --request-timeout=20s) || return 1
  jq -r '.items[].webhooks[]? | select(.clientConfig.service != null and (.failurePolicy // "Fail") == "Fail")
    | "\(.clientConfig.service.namespace)/\(.clientConfig.service.name) \((.clientConfig.caBundle // "") | length)"' <<<"$json" | sort -u |
    while read -r svc ca; do
      ns=${svc%%/*} nm=${svc#*/}
      ready=$(kubectl --context "$ctx" -n "$ns" get endpointslices -l "kubernetes.io/service-name=$nm" --request-timeout=20s \
        -o jsonpath='{range .items[*]}{range .endpoints[?(@.conditions.ready==true)]}{.addresses[0]}{"\n"}{end}{end}' 2>/dev/null | head -1)
      [[ -n $ready && $ca != 0 ]] || echo "$svc"
    done
}

# e2e_webhooks_ready takes a context and succeeds when no webhook that fails closed is down
e2e_webhooks_ready() {
  local down
  down=$(e2e_webhooks_down "$1") || return 1
  [[ -z $down ]]
}

# gate_api takes a context and is the light check after heavy applies and before an export, /readyz 3 times in a row and every webhook serving
gate_api() {
  local ctx=$1
  e2e_api_steady "$ctx" 3 300
  # checking if every webhook that fails closed serves, if not the ones down are named
  if ! e2e_wait_until 300 "every admission webhook serving" e2e_webhooks_ready "$ctx"; then
    say "webhooks with no ready endpoint or CA bundle: $(e2e_webhooks_down "$ctx" 2>/dev/null | tr '\n' ' ')"
    return 1
  fi
}

# e2e_chaos_point takes a point of the run and, when E2E_CHAOS_CONTAINER names the kind control plane, pauses it for 20 seconds from here
# the call after it meets a control plane that doesnt answer, so the chaos pass of kind.sh proves the retries and gates hold
e2e_chaos_point() {
  [[ -n ${E2E_CHAOS_CONTAINER:-} ]] || return 0
  say "chaos at $1: pausing the control plane for 20s"
  docker pause "$E2E_CHAOS_CONTAINER" >/dev/null
  { sleep 20; docker unpause "$E2E_CHAOS_CONTAINER" >/dev/null 2>&1; } &
  # the watchdog spares it, so a stop of the run never leaves the control plane paused
  e2e_spare "$!"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
