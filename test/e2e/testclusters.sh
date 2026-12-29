#!/usr/bin/env bash
# turns the standing test clusters of fixtures v2 on and off, and empties them between tests
# the clusters are made by OpenTofu in SetDrift's infrastructure repo and stay between tests, only their power state changes here
# status and the backstop read Azure only for now
#
#   testclusters.sh up azure|aws|gcp std|auto      turn the cluster on, wait for its nodes, write its kubeconfig in ~/.kube
#   testclusters.sh empty azure|aws|gcp std|auto   delete the test namespaces and what they made, then check no load balancer or volume is left
#   testclusters.sh down azure|aws|gcp std|auto    turn the cluster off
#   testclusters.sh status [--tsv]                 each Azure cluster's power state and how long its been up
#
# std is setdrift-test-std, AKS Free tier with 3 Standard_D2as_v7 nodes, on and off with az aks start and az aks stop
# auto is setdrift-test-auto, AKS Automatic, which AKS refuses to stop since node auto provisioning makes its nodes
# so for auto, up opens a NodePool of Standard_D2as_v7 capped at 6 vCPU, at most 3 nodes, and down caps it at 0 so its nodes go
# its control plane and the system nodes AKS runs for it stay on either way
# the kubeconfig of an Azure cluster is ~/.kube/setdrift-test-<mode>, of the others ~/.kube/setdrift-test-<cloud>-<mode>
#
# on aws and gcp only std stands, their automatic clusters are made and deleted per test outside this script
# aws std is setdrift-test-std on EKS in us-east-2, its managed node group std scaled between 0 and 3 x m6a.large
# gcp std is setdrift-test-std on zonal GKE Standard in us-central1-a, its node pool std resized between 0 and 3 x e2-standard-2
# OpenTofu leaves the size of both to this script, and their control planes stay on, EKS's bills at 0 nodes too
# TESTCLUSTERS_STD_NODES sets the nodes up scales them to, 1 to 3, 3 like the std_node_count output of the infrastructure repo, any other value is refused before any call
# aws calls use the profile setdrift, gcp calls only the project TESTCLUSTERS_GCP_PROJECT names exactly, the project the infrastructure repo makes them in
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
# the region, zone and node group or pool of the aws and gcp std clusters, as the infrastructure repo makes them
aws_profile=setdrift
aws_region=us-east-2
gcp_zone=us-central1-a
np=std
# the most nodes the infrastructure repo lets the std node group or pool have
std_max=3
std_nodes=${TESTCLUSTERS_STD_NODES:-3}
# the cloud of the command, status reads azure
cloud=azure
project=""

usage() {
  sed -n '6,9p' "$0" | sed 's/^# //' >&2
  exit 2
}

# cluster_of takes a mode and prints its cluster name, any other mode fails
cluster_of() {
  case $1 in
    std) echo setdrift-test-std ;;
    auto)
      [[ $cloud == azure ]] || { say "$cloud has only std here, its automatic cluster is made per test"; return 1; }
      echo setdrift-test-auto ;;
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

# aws_eks takes an aws eks verb and its flags, and runs it with the profile setdrift in the test region, refusing any cluster or node group but std's
aws_eks() {
  local verb=$1 arg prev=""
  shift
  for arg in "$@"; do
    case $prev in
      --name | --cluster-name) [[ $arg == setdrift-test-std ]] || { say "REFUSED: $arg is not a test cluster"; return 1; } ;;
      --nodegroup-name) [[ $arg == "$np" ]] || { say "REFUSED: node group $arg is not $np"; return 1; } ;;
    esac
    prev=$arg
  done
  aws eks "$verb" --profile "$aws_profile" --region "$aws_region" "$@"
}

# gke takes a gcloud container clusters verb, the cluster and flags, and runs it in the project and zone, refusing any cluster but std
gke() {
  local verb=$1 name=$2
  shift 2
  [[ $name == setdrift-test-std ]] || { say "REFUSED: $name is not a test cluster"; return 1; }
  gcloud container clusters "$verb" "$name" --project "$project" --zone "$gcp_zone" "$@"
}

# check_login checks the login of the cloud reaches its account, if not the script stops before touching anything
check_login() {
  case $cloud in
    azure) check_subscription ;;
    aws)
      retry aws 120 -- aws sts get-caller-identity --profile "$aws_profile" --query Arn --output text >/dev/null ||
        { say "can't sign in with the AWS profile $aws_profile, sign in with aws sso login --profile $aws_profile"; exit 1; } ;;
    gcp)
      [[ $(retry gcloud 120 -- gcloud projects describe "$project" --format='value(projectId)') == "$project" ]] ||
        { say "can't read the project $project, sign in with gcloud auth login"; exit 1; } ;;
  esac
}

# check_subscription checks the login reaches setdrift-mfs-sub, if not the script stops before touching anything
check_subscription() {
  local got
  got=$(retry az 120 -- az account show --subscription "$sub" --query name -o tsv) ||
    { say "can't read subscription $sub with AZURE_CONFIG_DIR=$AZURE_CONFIG_DIR, sign in with az login"; exit 1; }
  [[ $got == "$sub" ]] || { say "the subscription is $got, not $sub"; exit 1; }
}

# read_state takes a cluster and prints the cloud's two fields for show, failing as the cloud's cli does
read_state() {
  case $cloud in
    aws) aws_eks describe-nodegroup --cluster-name "$1" --nodegroup-name "$np" --query 'nodegroup.[status, scalingConfig.desiredSize]' --output text ;;
    gcp) gke describe "$1" --format='value(status, currentNodeCount)' ;;
    *) az_aks show -n "$1" --query '[powerState.code, provisioningState]' -o tsv ;;
  esac
}

# show takes a cluster and prints two words, missing missing when it doesnt exist
# on azure its power state and provisioning state, on aws and gcp its state and how many nodes its node group or pool has
show() {
  local out err a b
  err=$(mktemp)
  if out=$(read_state "$1" 2>"$err"); then
    rm -f "$err"
    # on azure the fields as az gives them, so a missing power state leaves only the provisioning state, as before
    if [[ $cloud == azure ]]; then
      tr '\t\n' '  ' <<<"$out" | xargs
      return 0
    fi
    read -r a b <<<"$(tr '\t\n' '  ' <<<"$out")"
    # gcloud leaves a count of 0 out
    echo "$a ${b:-0}"
    return 0
  fi
  # checking if the cluster isnt there, if so its missing, any other failure stops the script
  if grep -qiE 'ResourceNotFound|was not found|could not be found|No cluster found|No node group found|NOT_FOUND' "$err"; then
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
  case $cloud in
    aws) [[ ${s%% *} == ACTIVE || ${s%% *} == DEGRADED || ${s%% *} == CREATE_FAILED || ${s%% *} == missing ]] ;;
    gcp) [[ ${s%% *} == RUNNING || ${s%% *} == ERROR || ${s%% *} == DEGRADED || ${s%% *} == missing ]] ;;
    *) [[ ${s#* } == Succeeded || ${s#* } == Failed || ${s#* } == missing ]] ;;
  esac
}

# running takes a cluster and succeeds when its on, on aws and gcp when it has nodes
running() {
  local s
  s=$(show "$1") || return 1
  case $cloud in
    azure) [[ $s == Running* ]] ;;
    *) [[ ${s#* } != missing && ${s#* } -gt 0 ]] ;;
  esac
}

# kubefile takes a mode and prints the path of its kubeconfig, Azure's without the cloud as before aws and gcp joined
kubefile() {
  if [[ $cloud == azure ]]; then echo "$HOME/.kube/setdrift-test-$1"; else echo "$HOME/.kube/setdrift-test-$cloud-$1"; fi
}

# kubeconfig takes a mode and writes the cluster's kubeconfig, its context named for the cluster
# it holds no credential, on azure local accounts are off and kubelogin gets an Entra token each time
# on aws the aws cli gets a token with the profile setdrift each time, on gcp gke-gcloud-auth-plugin with the gcloud login
kubeconfig() {
  local name file
  name=$(cluster_of "$1")
  file=$(kubefile "$1")
  mkdir -p "$HOME/.kube"
  case $cloud in
    azure)
      retry az 300 -- az_aks get-credentials -n "$name" --file "$file" --context "$name" --overwrite-existing --output none
      kubelogin convert-kubeconfig -l azurecli --kubeconfig "$file" ;;
    aws)
      rm -f "$file"
      retry aws 300 -- aws_eks update-kubeconfig --name "$name" --kubeconfig "$file" --alias "$name" >/dev/null ;;
    gcp)
      # gcloud names the context gke_<project>_<zone>_<cluster>, so a fresh file is renamed to the cluster
      rm -f "$file"
      (export KUBECONFIG=$file && retry gcloud 300 -- gke get-credentials "$name" >/dev/null)
      kubectl --kubeconfig "$file" config rename-context "gke_${project}_${gcp_zone}_$name" "$name" >/dev/null ;;
  esac
  chmod 600 "$file"
  echo "$file"
}

# kc takes kubectl arguments and runs them against the mode in $mode, with its kubeconfig
kc() { kubectl --kubeconfig "$(kubefile "$mode")" --request-timeout=60s "$@"; }

# nodes_ready takes a count and succeeds when the cluster has at least that many nodes and every node is Ready
nodes_ready() {
  local want=$1 total ready
  total=$(kc get nodes --no-headers 2>/dev/null | wc -l | tr -d ' ')
  ready=$(kc get nodes --no-headers 2>/dev/null | awk '$2 == "Ready"' | wc -l | tr -d ' ')
  ((total >= want && ready == total))
}

# stamp takes a mode and records when it came up, status and the backstop read it
stamp() { mkdir -p "$state" && date +%s >"$state/$cloud-$1.up"; }
unstamp() { rm -f "$state/$cloud-$1.up"; }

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

# nodes_gone succeeds when the cluster has no node left
nodes_gone() {
  local all
  all=$(kc get nodes --no-headers 2>/dev/null) || return 1
  [[ -z $all ]]
}

# scale takes a cluster and a node count, and sets its node group or pool on aws or gcp to that many nodes
# gcloud waits for the resize, EKS takes the size at once and nodes_ready or nodes_gone wait for the nodes
scale() {
  case $cloud in
    aws) retry aws 300 -- aws_eks update-nodegroup-config --cluster-name "$1" --nodegroup-name "$np" --scaling-config "desiredSize=$2" --output text >/dev/null ;;
    gcp) retry gcloud 1800 -- gke resize "$1" --node-pool "$np" --num-nodes "$2" --quiet >/dev/null ;;
  esac
}

# up_scaled takes the mode in $mode and turns its aws or gcp cluster on, scaling its nodes to std_nodes and waiting for them to be Ready
up_scaled() {
  local name s
  name=$(cluster_of "$mode")
  check_login
  s=$(show "$name")
  [[ $s == "missing missing" ]] && { say "$name doesn't exist on $cloud yet, it's made by OpenTofu in SetDrift's infrastructure repo"; exit 1; }
  e2e_wait_until 1800 "$name settled" settled "$name"
  s=$(show "$name")
  if ((${s#* } < std_nodes)); then
    say "scaling $np of $name to $std_nodes nodes, which takes about 3 to 5 minutes"
    scale "$name" "$std_nodes"
  else
    say "$np of $name already has ${s#* } nodes"
  fi
  say "kubeconfig: $(kubeconfig "$mode")"
  e2e_wait_until 900 "$std_nodes nodes of $name Ready" nodes_ready "$std_nodes"
  stamp "$mode"
  say "$name is up, $(kc get nodes --no-headers | wc -l | tr -d ' ') nodes Ready, KUBECONFIG=$(kubefile "$mode")"
}

# down_scaled takes the mode in $mode and turns its aws or gcp cluster off, scaling its nodes to 0 and waiting for them to go
down_scaled() {
  local name s
  name=$(cluster_of "$mode")
  check_login
  s=$(show "$name")
  [[ $s == "missing missing" ]] && { say "$name doesn't exist on $cloud"; return 0; }
  e2e_wait_until 1800 "$name settled" settled "$name"
  s=$(show "$name")
  if ((${s#* } == 0)); then
    say "$np of $name is already at 0 nodes"
  else
    say "scaling $np of $name to 0 nodes"
    scale "$name" 0
  fi
  kubeconfig "$mode" >/dev/null
  e2e_wait_until 900 "every node of $name gone" nodes_gone
  unstamp "$mode"
  say "$name has 0 nodes, its control plane stays on"
}

# up takes a mode and turns its cluster on, writes its kubeconfig and waits for every node to be Ready
up() {
  local name s
  [[ $cloud == azure ]] || { up_scaled; return; }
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
  say "$name is up, $(kc get nodes --no-headers | wc -l | tr -d ' ') nodes Ready, KUBECONFIG=$(kubefile "$mode")"
}

# kept takes a namespace and succeeds when its one the cluster runs on, never a test namespace
kept() {
  case $1 in
    default | kube-* | aks-* | gatekeeper-system | app-routing-system | calico-system | tigera-operator) return 0 ;;
    amazon-* | gke-* | gmp-*) return 0 ;;
  esac
  return 1
}

# leftovers prints the load balancer services, volume claims and volumes left in the cluster, one per line, nothing when its clean
# kube-system and the aks-, gke- and gmp- namespaces are left out of the services, theyre the cloud's own
# it fails when the cluster cant be read, so a failed read never passes as a clean cluster
leftovers() {
  local lbs pvcs pvs
  lbs=$(kc get services -A -o jsonpath='{range .items[?(@.spec.type=="LoadBalancer")]}service {.metadata.namespace}/{.metadata.name}{"\n"}{end}') || return 1
  pvcs=$(kc get pvc -A -o jsonpath='{range .items[*]}pvc {.metadata.namespace}/{.metadata.name}{"\n"}{end}') || return 1
  pvs=$(kc get pv -o jsonpath='{range .items[*]}pv {.metadata.name} {.status.phase}{"\n"}{end}') || return 1
  printf '%s\n%s\n%s\n' "$lbs" "$pvcs" "$pvs" | grep -vE '^$|^service (kube-system|aks-[^/]*|gke-[^/]*|gmp-[^/]*)/' || true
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

# loose_disks takes a cluster and prints the disks of its claims that no node has, which a volume deleted in the cluster but not in the cloud would leave, reads only
# on azure the unattached disks of its node group, on aws available EBS volumes tagged for the cluster, on gcp unused disks GKE labeled with its id
loose_disks() {
  local label
  case $cloud in
    azure)
      az disk list --subscription "$sub" --resource-group "$(az_aks show -n "$1" --query nodeResourceGroup -o tsv)" \
        --query "[?diskState=='Unattached'].name" -o tsv 2>/dev/null || true ;;
    aws)
      aws ec2 describe-volumes --profile "$aws_profile" --region "$aws_region" \
        --filters Name=status,Values=available "Name=tag-key,Values=kubernetes.io/cluster/$1" \
        --query 'Volumes[].VolumeId' --output text 2>/dev/null || true ;;
    gcp)
      # GKE puts the cluster's id, in base32, on the disks of its claims as cluster-id-gke-io, as gke.sh reads it
      label=$(gke describe "$1" --format='value(id)' 2>/dev/null |
        python3 -I -c 'import base64,sys; print(base64.b32encode(bytes.fromhex(sys.stdin.read().strip())).decode().lower().rstrip("="))' 2>/dev/null) || return 0
      [[ -n $label ]] || return 0
      gcloud compute disks list --project "$project" --filter="zone:$gcp_zone AND labels.cluster-id-gke-io=$label AND -users:*" \
        --format='value(name)' 2>/dev/null || true ;;
  esac
}

# empty takes a mode and deletes every test namespace, and in default what a test left there, then checks nothing billable is left
# deleting a namespace deletes its load balancer services and volume claims, and the volumes of a claim go with it under the Delete reclaim policy
empty() {
  local name ns left disks
  name=$(cluster_of "$mode")
  check_login
  running "$name" || { say "$name isn't running, up it first"; exit 1; }
  kubeconfig "$mode" >/dev/null
  for ns in $(kc get namespaces -o jsonpath='{.items[*].metadata.name}'); do
    kept "$ns" && continue
    say "deleting namespace $ns"
    retry kube 120 -- kc delete namespace "$ns" --wait=false >/dev/null
  done
  # the default namespace stays, so what a test put there goes one kind at a time, the kubernetes service excepted
  retry kube 120 -- kc delete deployments,statefulsets,daemonsets,jobs,cronjobs,pods,persistentvolumeclaims --all -n default --wait=false >/dev/null
  kc get services -n default -o name | { grep -v '^service/kubernetes$' || true; } | while read -r s; do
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
  disks=$(loose_disks "$name")
  if [[ -n ${disks//[[:space:]]/} ]]; then
    say "LEFT by $name, unattached disks still billing: $(echo "$disks" | tr '\n\t' '  ')"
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
  [[ $cloud == azure ]] || { down_scaled; return; }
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
    # checking the node count is a whole number from 1 to std_max, if not the script stops before any call
    [[ $std_nodes =~ ^[1-9][0-9]*$ && ${#std_nodes} -le 2 ]] && ((std_nodes <= std_max)) ||
      { say "REFUSED: TESTCLUSTERS_STD_NODES is $std_nodes, it must be a whole number from 1 to $std_max"; exit 2; }
    cloud=${2:-}
    case $cloud in
      azure | aws) ;;
      gcp)
        # the project is the exact id TESTCLUSTERS_GCP_PROJECT names, a malformed id is refused before any call
        project=${TESTCLUSTERS_GCP_PROJECT:-}
        [[ -n $project ]] || { say "set TESTCLUSTERS_GCP_PROJECT to the exact project id of the test clusters"; exit 2; }
        [[ $project =~ ^[a-z][a-z0-9-]{4,28}[a-z0-9]$ ]] || { say "REFUSED: $project is not a GCP project id"; exit 1; } ;;
      *) say "the cloud is azure, aws or gcp, not ${cloud:-none}"; usage ;;
    esac
    mode=${3:-}
    cluster_of "$mode" >/dev/null || usage
    "$cmd"
    ;;
  status) status "${2:-}" ;;
  *) usage ;;
esac

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
