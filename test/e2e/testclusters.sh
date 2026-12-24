#!/usr/bin/env bash
# turns the standing test clusters of fixtures v2 on and off, and empties them between tests
# the clusters are made by OpenTofu in SetDrift's infrastructure repo and stay between tests, only their power state changes here
# Azure only for now, GCP and AWS join when their clusters exist
#
#   testclusters.sh up azure std|auto      turn the cluster on, wait for its nodes, write ~/.kube/setdrift-test-<mode>
#   testclusters.sh empty azure std|auto   delete the test namespaces and what they made, then check no load balancer or volume is left
#   testclusters.sh down azure std|auto    turn the cluster off
#   testclusters.sh status [--tsv]         each cluster's power state and how long its been up
#
# std is setdrift-test-std, AKS Free tier with 3 Standard_D2as_v7 nodes, on and off with az aks start and az aks stop
# auto is setdrift-test-auto, AKS Automatic, which AKS refuses to stop since node auto provisioning makes its nodes
# so for auto, up opens a NodePool of Standard_D2as_v7 capped at 6 vCPU, at most 3 nodes, and down caps it at 0 so its nodes go
# its control plane and the system nodes AKS runs for it stay on either way
#
# a test that uses a cluster holds the lock testcluster-azure-<mode> while it runs, with e2e_lock from e2e-lib.sh
# the Studio's backstop job downs any cluster up over an hour whose lock no live process holds
#
# AZURE_CONFIG_DIR defaults to ~/.azure-mfs, the login of the SetDrift subscription setdrift-mfs-sub
# every az call names the subscription and the group setdrift-testclusters-rg, and the script refuses any other group
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# sourcing e2e-lib.sh for say, retry and e2e_wait_until
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"

export AZURE_CONFIG_DIR=${AZURE_CONFIG_DIR:-$HOME/.azure-mfs}
sub=setdrift-mfs-sub
# the one group this script works in, a different TESTCLUSTERS_RESOURCE_GROUP is refused before any call
rg=setdrift-testclusters-rg
if [[ -n ${TESTCLUSTERS_RESOURCE_GROUP:-} && $TESTCLUSTERS_RESOURCE_GROUP != "$rg" ]]; then
  say "REFUSED: this script works only in $rg, not $TESTCLUSTERS_RESOURCE_GROUP"
  exit 1
fi
state=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/testclusters
locks=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/locks
# the NodePool and node class up makes on auto, and the size the subscription's policy allows
pool=setdrift-test
size=Standard_D2as_v7
cap_cpu=6

usage() {
  sed -n '6,9p' "$0" | sed 's/^# //' >&2
  exit 2
}

# cluster_of takes a mode and prints its cluster name, any other mode fails
cluster_of() {
  case $1 in
    std) echo setdrift-test-std ;;
    auto) echo setdrift-test-auto ;;
    *) say "the mode is std or auto, not $1"; return 1 ;;
  esac
}

# az_aks takes an az aks verb and its flags, and runs it on the subscription and group, refusing any other group or cluster
# every az call on a cluster goes through it, so nothing here reaches past the two test clusters
az_aks() {
  local verb=$1 arg prev=""
  shift
  for arg in "$@"; do
    # checking a group or cluster given in the flags is one of ours, if not the call is refused
    case $prev in
      -g | --resource-group) [[ $arg == "$rg" ]] || { say "REFUSED: resource group $arg is not $rg"; return 1; } ;;
      -n | --name) [[ $arg == setdrift-test-std || $arg == setdrift-test-auto ]] || { say "REFUSED: $arg is not a test cluster"; return 1; } ;;
    esac
    prev=$arg
  done
  az aks "$verb" --subscription "$sub" --resource-group "$rg" "$@"
}

# check_subscription checks the login reaches setdrift-mfs-sub, if not the script stops before touching anything
check_subscription() {
  local got
  got=$(retry az 120 -- az account show --subscription "$sub" --query name -o tsv) ||
    { say "can't read subscription $sub with AZURE_CONFIG_DIR=$AZURE_CONFIG_DIR, sign in with az login"; exit 1; }
  [[ $got == "$sub" ]] || { say "the subscription is $got, not $sub"; exit 1; }
}

# show takes a cluster and prints its power state and provisioning state, or missing when it doesnt exist
show() {
  local out err
  err=$(mktemp)
  if out=$(az_aks show -n "$1" --query '[powerState.code, provisioningState]' -o tsv 2>"$err"); then
    rm -f "$err"
    tr '\t\n' '  ' <<<"$out" | xargs
    return 0
  fi
  # checking if the cluster isnt there, if so its missing, any other failure stops the script
  if grep -qiE 'ResourceNotFound|was not found|could not be found' "$err"; then
    rm -f "$err"
    echo "missing missing"
    return 0
  fi
  cat "$err" >&2
  rm -f "$err"
  return 1
}

# settled takes a cluster and succeeds when no operation runs on it
settled() {
  local s
  s=$(show "$1") || return 1
  [[ ${s#* } == Succeeded || ${s#* } == Failed || ${s#* } == missing ]]
}

# kubeconfig takes a mode and writes the cluster's kubeconfig to ~/.kube/setdrift-test-<mode>, converted for kubelogin with the az login
# it holds no credential, local accounts are off and kubelogin gets an Entra token each time
kubeconfig() {
  local name file
  name=$(cluster_of "$1")
  file=$HOME/.kube/setdrift-test-$1
  mkdir -p "$HOME/.kube"
  retry az 300 -- az_aks get-credentials -n "$name" --file "$file" --context "$name" --overwrite-existing --output none
  kubelogin convert-kubeconfig -l azurecli --kubeconfig "$file"
  chmod 600 "$file"
  echo "$file"
}

# kc takes kubectl arguments and runs them against the mode in $mode, with its kubeconfig
kc() { kubectl --kubeconfig "$HOME/.kube/setdrift-test-$mode" --request-timeout=60s "$@"; }

# nodes_ready takes a count and succeeds when the cluster has at least that many nodes and every node is Ready
nodes_ready() {
  local want=$1 total ready
  total=$(kc get nodes --no-headers 2>/dev/null | wc -l | tr -d ' ')
  ready=$(kc get nodes --no-headers 2>/dev/null | awk '$2 == "Ready"' | wc -l | tr -d ' ')
  ((total >= want && ready == total))
}

# stamp takes a mode and records when it came up, status and the backstop read it
stamp() { mkdir -p "$state" && date +%s >"$state/azure-$1.up"; }
unstamp() { rm -f "$state/azure-$1.up"; }

# up_since takes a mode and prints when the cluster came up, as epoch seconds, or nothing when its not known
# std reads the stamp up wrote, or else the last successful start in the activity log, so a start made elsewhere still counts
# auto reads the annotation up puts on its NodePool, which lives in the cluster, so it counts wherever up ran
up_since() {
  local name id when
  name=$(cluster_of "$1")
  if [[ $1 == auto ]]; then
    kc get nodepool "$pool" -o jsonpath='{.metadata.annotations.setdrift\.io/up-since}' 2>/dev/null || true
    return 0
  fi
  if [[ -s $state/azure-$1.up ]]; then
    cat "$state/azure-$1.up"
    return 0
  fi
  id=$(az_aks show -n "$name" --query id -o tsv 2>/dev/null) || return 0
  when=$(az monitor activity-log list --subscription "$sub" --resource-id "$id" --offset 14d \
    --query "[?operationName.value=='Microsoft.ContainerService/managedClusters/start/action' && status.value=='Succeeded'].eventTimestamp | sort(@) | [-1]" -o tsv 2>/dev/null) || return 0
  [[ -n $when ]] || return 0
  # the log gives UTC with fractions of a second, which BSD date reads once theyre cut
  date -j -u -f '%Y-%m-%dT%H:%M:%S' "${when%%.*}" +%s 2>/dev/null || date -u -d "$when" +%s 2>/dev/null || true
}

# auto_cap prints the vCPU cap of the auto NodePool, nothing when it doesnt exist, and ? when the cluster cant be read
auto_cap() {
  local out
  if out=$(kc get nodepool "$pool" -o jsonpath='{.spec.limits.cpu}' 2>&1); then
    echo "$out"
  elif grep -q NotFound <<<"$out"; then
    echo ""
  else
    echo "?"
  fi
}

# lock_held takes a mode and succeeds when a live process holds its test lock
lock_held() {
  local pid
  pid=$(cat "$locks/testcluster-azure-$1/pid" 2>/dev/null) || return 1
  [[ -n $pid ]] && kill -0 "$pid" 2>/dev/null
}

# the NodePool of auto, Standard_D2as_v7 only and capped at cap_cpu vCPU, on a node class of Ubuntu with 30 GB disks
# the policy of the subscription allows only this size and Standard_D4als_v7, so NAP must never be left to pick
# a cap is a limit, not a count, NAP adds nodes only for pods that need them, and can pass the cap briefly while it replaces a node
auto_pool() {
  cat <<YAML
apiVersion: karpenter.azure.com/v1beta1
kind: AKSNodeClass
metadata:
  name: $pool
spec:
  imageFamily: Ubuntu
  osDiskSizeGB: 30
---
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: $pool
  annotations:
    setdrift.io/up-since: "$1"
spec:
  limits:
    cpu: "$2"
  template:
    spec:
      nodeClassRef:
        group: karpenter.azure.com
        kind: AKSNodeClass
        name: $pool
      requirements:
        - key: karpenter.azure.com/sku-name
          operator: In
          values: [$size]
        - key: karpenter.sh/capacity-type
          operator: In
          values: [on-demand]
YAML
}

# up takes a mode and turns its cluster on, writes its kubeconfig and waits for every node to be Ready
up() {
  local name s
  name=$(cluster_of "$mode")
  check_subscription
  s=$(show "$name")
  [[ $s == "missing missing" ]] && { say "$name doesn't exist, it's made by OpenTofu in SetDrift's infrastructure repo"; exit 1; }
  # waiting out an operation already running, like a stop not yet finished
  e2e_wait_until 1800 "$name settled" settled "$name"
  s=$(show "$name")
  if [[ $mode == std ]]; then
    # checking if its stopped, if so its started, AKS asks for 15 to 30 minutes between a stop and a start
    if [[ ${s%% *} == Stopped ]]; then
      say "starting $name, which takes about 5 to 10 minutes"
      retry az 2400 -- az_aks start -n "$name" --output none
    else
      say "$name is already ${s%% *}"
    fi
  fi
  say "kubeconfig: $(kubeconfig "$mode")"
  if [[ $mode == auto ]]; then
    # opening the NodePool, and capping the default one AKS makes at 0, so every node it adds is one of ours
    say "opening NodePool $pool on $name: $size only, capped at $cap_cpu vCPU"
    auto_pool "$(date +%s)" "$cap_cpu" | retry kube 300 -- kc apply -f - >/dev/null
    if kc get nodepool default >/dev/null 2>&1; then
      retry kube 120 -- kc patch nodepool default --type merge -p '{"spec":{"limits":{"cpu":"0"}}}' >/dev/null
    fi
    # auto starts with only the system nodes, its own come with the first pods that need them
    e2e_wait_until 900 "every node of $name Ready" nodes_ready 1
  else
    e2e_wait_until 900 "3 nodes of $name Ready" nodes_ready 3
    stamp "$mode"
  fi
  say "$name is up, $(kc get nodes --no-headers | wc -l | tr -d ' ') nodes Ready, KUBECONFIG=$HOME/.kube/setdrift-test-$mode"
}

# kept takes a namespace and succeeds when its one the cluster runs on, never a test namespace
kept() {
  case $1 in
    default | kube-* | aks-* | gatekeeper-system | app-routing-system | calico-system | tigera-operator) return 0 ;;
  esac
  return 1
}

# leftovers prints the load balancer services, volume claims and volumes left in the cluster, one per line, nothing when its clean
# kube-system and the aks- namespaces are left out of the services, theyre AKS's own
# it fails when the cluster cant be read, so a failed read never passes as a clean cluster
leftovers() {
  local lbs pvcs pvs
  lbs=$(kc get services -A -o jsonpath='{range .items[?(@.spec.type=="LoadBalancer")]}service {.metadata.namespace}/{.metadata.name}{"\n"}{end}') || return 1
  pvcs=$(kc get pvc -A -o jsonpath='{range .items[*]}pvc {.metadata.namespace}/{.metadata.name}{"\n"}{end}') || return 1
  pvs=$(kc get pv -o jsonpath='{range .items[*]}pv {.metadata.name} {.status.phase}{"\n"}{end}') || return 1
  printf '%s\n%s\n%s\n' "$lbs" "$pvcs" "$pvs" | grep -vE '^$|^service (kube-system|aks-[^/]*)/' || true
}

# no_leftovers succeeds when nothing billable is left in the cluster
no_leftovers() {
  local left
  left=$(leftovers) || return 1
  [[ -z $left ]]
}

# ns_gone succeeds when no namespace but the kept ones is left
ns_gone() {
  local ns all
  all=$(kc get namespaces -o jsonpath='{.items[*].metadata.name}') || return 1
  for ns in $all; do
    kept "$ns" || return 1
  done
}

# empty takes a mode and deletes every test namespace, and in default what a test left there, then checks nothing billable is left
# deleting a namespace deletes its load balancer services and volume claims, and the volumes of a claim go with it under the Delete reclaim policy
empty() {
  local name ns left disks
  name=$(cluster_of "$mode")
  check_subscription
  [[ $(show "$name") == Running* ]] || { say "$name isn't running, up it first"; exit 1; }
  kubeconfig "$mode" >/dev/null
  for ns in $(kc get namespaces -o jsonpath='{.items[*].metadata.name}'); do
    kept "$ns" && continue
    say "deleting namespace $ns"
    retry kube 120 -- kc delete namespace "$ns" --wait=false >/dev/null
  done
  # the default namespace stays, so what a test put there goes one kind at a time, the kubernetes service excepted
  retry kube 120 -- kc delete deployments,statefulsets,daemonsets,jobs,cronjobs,pods,persistentvolumeclaims --all -n default --wait=false >/dev/null
  kc get services -n default -o name | grep -v '^service/kubernetes$' | while read -r s; do
    retry kube 120 -- kc delete -n default "$s" --wait=false >/dev/null
  done
  e2e_wait_until 900 "the test namespaces of $name gone" ns_gone ||
    say "still here: $(kc get namespaces --no-headers | awk '{print $1}' | while read -r n; do kept "$n" || printf '%s ' "$n"; done)"
  # a Retain volume outlives its claim and keeps its disk billing, so any volume left fails the check
  if ! e2e_wait_until 600 "no load balancer, claim or volume left in $name" no_leftovers; then
    left=$(leftovers)
    say "LEFT in $name, still billing:"
    printf '%s\n' "$left" | sed 's/^/    /' >&2
    exit 1
  fi
  # checking the node group for disks no node has, which a volume deleted in the cluster but not in Azure would leave, reads only
  disks=$(az disk list --subscription "$sub" --resource-group "$(az_aks show -n "$name" --query nodeResourceGroup -o tsv)" \
    --query "[?diskState=='Unattached'].name" -o tsv 2>/dev/null || true)
  if [[ -n $disks ]]; then
    say "LEFT in the node group of $name, unattached disks still billing: $(echo "$disks" | tr '\n' ' ')"
    exit 1
  fi
  say "$name is empty: no test namespace, load balancer, claim, volume or loose disk left"
}

# auto_nodes_gone succeeds when no node of the auto NodePool is left
auto_nodes_gone() { [[ -z $(kc get nodes -l "karpenter.sh/nodepool=$pool" -o name 2>/dev/null) ]]; }

# down takes a mode and turns its cluster off
# std stops, control plane and nodes, auto caps its NodePool at 0 and waits for its nodes to go, since AKS cant stop it
down() {
  local name s
  name=$(cluster_of "$mode")
  check_subscription
  s=$(show "$name")
  [[ $s == "missing missing" ]] && { say "$name doesn't exist"; return 0; }
  if [[ $mode == std ]]; then
    e2e_wait_until 1800 "$name settled" settled "$name"
    s=$(show "$name")
    if [[ ${s%% *} == Stopped ]]; then
      say "$name is already stopped"
    else
      say "stopping $name"
      retry az 2400 -- az_aks stop -n "$name" --output none
    fi
    unstamp "$mode"
    say "$name is stopped, its egress IP, load balancer and disks stay"
    return 0
  fi
  kubeconfig "$mode" >/dev/null
  say "capping NodePool $pool on $name at 0, so its nodes go"
  auto_pool "" 0 | retry kube 300 -- kc apply -f - >/dev/null
  # deleting its node claims drains and removes the nodes now, instead of waiting for NAP to find them empty
  retry kube 120 -- kc delete nodeclaims -l "karpenter.sh/nodepool=$pool" --wait=false >/dev/null || true
  e2e_wait_until 900 "the nodes of $pool on $name gone" auto_nodes_gone
  say "$name has none of its own nodes left; its control plane and AKS's system nodes stay on, AKS Automatic can't be stopped"
}

# status prints each cluster's power state and how long its been up, and with --tsv one line per cluster for the backstop
# a tsv line is cloud, mode, up, down or unknown, seconds up (empty when not known) and whether a test holds its lock
status() {
  local tsv=${1:-} m name s since age held power line cap
  check_subscription
  for m in std auto; do
    mode=$m
    name=$(cluster_of "$m")
    s=$(show "$name")
    since=""
    power=down
    if [[ $s == "missing missing" ]]; then
      line="$name  doesn't exist"
    elif [[ $m == std ]]; then
      [[ ${s%% *} == Stopped ]] || power=up
      [[ $power == down ]] || since=$(up_since "$m")
      line="$name  ${s%% *} (${s#* })"
    else
      # auto is on whenever its NodePool is open, so reading it needs the kubeconfig
      kubeconfig "$m" >/dev/null 2>&1 || true
      cap=$(auto_cap)
      case $cap in "" | 0) ;; "?") power=unknown ;; *) power=up ;; esac
      [[ $power != up ]] || since=$(up_since "$m")
      line="$name  control plane ${s%% *} (can't stop), NodePool $pool capped at ${cap:-none} vCPU, $(kc get nodes -l "karpenter.sh/nodepool=$pool" --no-headers 2>/dev/null | wc -l | tr -d ' ') of its nodes"
    fi
    held=no
    lock_held "$m" && held=yes
    age=""
    [[ -n $since ]] && age=$(($(date +%s) - since))
    if [[ $tsv == --tsv ]]; then
      [[ $s == "missing missing" ]] && continue
      printf 'azure\t%s\t%s\t%s\t%s\n' "$m" "$power" "$age" "$held"
    else
      if [[ $power == up ]]; then
        line="$line, up $([[ -n $age ]] && echo "$((age / 3600))h $((age % 3600 / 60))m" || echo "for a time not known")"
      fi
      [[ $held == yes ]] && line="$line, a test is running"
      echo "$line"
    fi
  done
}

cmd=${1:-}
case $cmd in
  up | empty | down)
    [[ ${2:-} == azure ]] || { say "only azure test clusters exist so far"; usage; }
    mode=${3:-}
    cluster_of "$mode" >/dev/null || usage
    "$cmd"
    ;;
  status) status "${2:-}" ;;
  *) usage ;;
esac

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
