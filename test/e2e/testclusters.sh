#!/usr/bin/env bash
# turns the standing test clusters on and off, and empties them between tests
# the clusters are made by OpenTofu in SetDrift's infrastructure repo and stay between tests, only their power state changes here
#
#   testclusters.sh up azure|aws|gcp <mode>      turn the cluster on, wait for its nodes, write its kubeconfig in ~/.kube
#   testclusters.sh empty azure|aws|gcp <mode>   delete what the test made, then check no load balancer or volume is left
#   testclusters.sh down azure|aws|gcp <mode>    turn the cluster off
#   testclusters.sh status [--tsv]               each cluster's power state and how long its been up
#   testclusters.sh backstop [--dry-run] [cloud] down each cluster up past TESTCLUSTERS_IDLE_MINUTES (60) with no test holding its lock
#
# the mode is fixture on every cloud, the standing cluster e2e runs on, enrolled in the SetDrift fixture org (fixture.sh runs it)
# on azure also std or auto, the fixtures v2 clusters of setdrift-testclusters-rg
#
# fixture on azure is setdrift-fixture in setdrift-fixtures-rg, which always runs: up checks its running, down leaves it on,
# and no az aks call here can stop, start, change or delete it (guard_aks_op in azure-guard.sh)
# fixture on aws is sd-aws-fixture-eks in us-east-2, its node group sd-aws-fixture-ng scaled between 0 and 3 x m6a.large
# fixture on gcp is sd-gcp-fixture-gke in us-central1-a, its node pool sd-gcp-fixture-pool resized between 0 and 3 x e2-standard-2
# on both, a fixture is off only when its node group or pool wants 0 nodes and its own Auto Scaling or instance groups hold no instance
# that still bills, every read clean: a count that isnt a whole number, an empty state or a group not found is unknown, never 0
# the FIXTURE_ variables of fixture-lib.sh name them otherwise, the project of gcp comes only from FIXTURE_GCP_PROJECT or TESTCLUSTERS_GCP_PROJECT
# empty on a fixture deletes only what the run in E2E_FIXTURE_RUN made, in the cluster and in the cloud, see fixture-lib.sh and fixture-cloud.sh
# the kubeconfig of a fixture is ~/.kube/<cluster>, its context named for the cluster
#
# std is setdrift-test-std, AKS Free tier with 3 Standard_D2as_v7 nodes, on and off with az aks start and az aks stop
# auto is setdrift-test-auto, AKS Automatic, which AKS refuses to stop since node auto provisioning makes its nodes
# so for auto, up opens a NodePool of Standard_D2as_v7 capped at 6 vCPU, at most 3 nodes, and down caps it at 0 so its nodes go
# its control plane and the system nodes AKS runs for it stay on either way
# the kubeconfig of an Azure cluster is ~/.kube/setdrift-test-<mode>, of the others ~/.kube/setdrift-test-<cloud>-<mode>
#
# on aws and gcp only the fixture stands, their automatic clusters are made and deleted per test outside this script
# OpenTofu leaves the size of both to this script, and their control planes stay on, EKS's bills at 0 nodes too
# FIXTURE_NODES (or TESTCLUSTERS_STD_NODES) sets the nodes up scales them to, 1 to 3, 3 like the std_node_count output of the infrastructure repo, any other value is refused before any call
# aws calls use the profile setdrift, FIXTURE_AWS_PROFILE names another and an empty one leaves the AWS CLI to its own chain, for a headless run
#
# a test that uses a cluster holds the lock testcluster-<cloud>-<mode> while it runs, with e2e_lock from e2e-lib.sh
# backstop downs any cluster up past the idle time whose lock no live process holds, the Studio's backstop job runs it every 15 minutes
# it reads every cluster of the inventory, std, auto and the fixture on azure and the fixture on aws and gcp, and fails when it can't read one,
# can't confirm one off, or read fewer than all of them, like gcp with no project set, so no cluster is ever skipped quietly
# and fixture.sh runs it as its last step, it never downs the Azure fixture, which always runs
#
# the backstop also needs the e2e runs' GCP project, TESTCLUSTERS_GCP_E2E_PROJECT, which its job sets in backstop.env, and fails without it
#
# a run claims the cluster it makes with e2e_claim, and the backstop leaves a claimed one past the idle time unreported
# while the run lives and the claim's heartbeat is younger than the idle time, at most 120 minutes
#
# AZURE_CONFIG_DIR defaults to ~/.azure-mfs, the login of the SetDrift subscription setdrift-mfs-sub
# every az call names the subscription and the group, setdrift-testclusters-rg or the fixture's, and the script refuses any other group
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# sourcing e2e-lib.sh for say, retry and e2e_wait_until, fixture-lib.sh and fixture-cloud.sh for the fixture's names and its run-scoped empty
# and azure-guard.sh for guard_aks_op and guard_delete
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# shellcheck source=fixture-lib.sh
source "$here/fixture-lib.sh"
# shellcheck source=fixture-cloud.sh
source "$here/fixture-cloud.sh"
# shellcheck source=azure-guard.sh
source "$here/azure-guard.sh"
# every az, aws and gcloud call has a deadline, 120 seconds unless the call sets a longer one, like a stop or a resize, so a hung call
# never holds a down with the nodes billing, see e2e_bound_clis
e2e_bound_clis 120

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
# the region, zone and node group or pool of the aws and gcp fixtures, set by use_cloud from fixture-lib.sh's fx_config
aws_profile=""
aws_region=""
gcp_zone=""
np=""
# the most nodes the infrastructure repo lets the node group or pool have
std_max=3
std_nodes=${FIXTURE_NODES:-${TESTCLUSTERS_STD_NODES:-3}}
# how long down waits for the nodes of aws or gcp to go, 1800s by default, twice the 15 minutes EKS gives a node group's pods to drain on a scale in
down_wait=${TESTCLUSTERS_DOWN_WAIT:-1800}
# the clusters status and the backstop must read, each as cloud:mode
inventory="azure:std azure:auto azure:fixture aws:fixture gcp:fixture"
# the cloud of the command
cloud=azure
project=""
# the Azure fixture, its group and the subscription, set by use_cloud azure
fixture_name=""
fixture_rg=""
fixture_node_rg=""

# use_cloud takes a cloud and sets the names of its fixture, failing before any call when a FIXTURE_ variable is malformed
use_cloud() {
  cloud=$1
  fx_config "$cloud" || return 1
  case $cloud in
    azure) fixture_name=$fx_cluster fixture_rg=$fx_rg ;;
    aws) aws_profile=$fx_profile aws_region=$fx_region np=$fx_pool ;;
    gcp) project=$fx_project gcp_zone=$fx_zone np=$fx_pool ;;
  esac
}

usage() {
  sed -n '5,9p' "$0" | sed 's/^# //' >&2
  exit 2
}

# cluster_of takes a mode and prints its cluster name, any other mode fails
cluster_of() {
  case $1 in
    fixture) echo "$fx_cluster" ;;
    std | auto)
      [[ $cloud == azure ]] || { say "$cloud has only fixture here, its standing cluster, its automatic cluster is made per test"; return 1; }
      [[ $1 == std ]] && echo setdrift-test-std || echo setdrift-test-auto ;;
    *) say "the mode is fixture, or on azure std or auto, not $1"; return 1 ;;
  esac
}

# group_of takes a mode and prints the resource group of its Azure cluster
group_of() { if [[ $1 == fixture ]]; then echo "$fixture_rg"; else echo "$rg"; fi; }

# az_aks takes an az aks verb and its flags, and runs it on the subscription and group, refusing any other group or cluster
# every az call on a cluster goes through it, so nothing here reaches past the two test clusters
# the group is the fixture's for the fixture and setdrift-testclusters-rg for the others, and on the fixture only reads pass guard_aks_op
# nodepool takes its own verb next, az aks nodepool list, checked as nodepool-list, so on the fixture only that read passes
az_aks() {
  local verb=$1 arg prev="" group cluster="" op=$1 sub_verb=()
  shift
  if [[ $verb == nodepool ]]; then op=nodepool-${1:-} sub_verb=("${1:-}"); shift; fi
  group=$(group_of "$mode")
  for arg in "$@"; do
    # checking a group or cluster given in the flags is one of ours, if not the call is refused
    case $prev in
      -g | --resource-group) [[ $arg == "$group" ]] || { say "REFUSED: resource group $arg is not $group"; return 1; } ;;
      -n | --name | --cluster-name)
        # on a nodepool verb -n and --name name the pool, only --cluster-name the cluster
        if [[ $op == nodepool-* && $prev != --cluster-name ]]; then prev=$arg; continue; fi
        cluster=$arg
        if [[ $mode == fixture ]]; then
          [[ $arg == "$fixture_name" ]] || { say "REFUSED: $arg is not the fixture cluster"; return 1; }
        else
          [[ $arg == setdrift-test-std || $arg == setdrift-test-auto ]] || { say "REFUSED: $arg is not a test cluster"; return 1; }
        fi ;;
    esac
    prev=$arg
  done
  guard_aks_op "$op" "${cluster:-$fixture_name}" "$group" || return 1
  az aks "$verb" ${sub_verb[@]+"${sub_verb[@]}"} --subscription "$sub" --resource-group "$group" "$@"
}

# e2e_aks_list lists the clusters of the group an e2e run makes its AKS cluster in, a read, with when the run said it made each
e2e_aks_list() {
  az aks list --subscription "$sub" --resource-group "$e2e_group" --query '[].[name, tags."created-at"]' -o tsv
}

# aws_eks takes an aws eks verb and its flags, and runs it with the profile setdrift in the test region, refusing any cluster or node group but std's
aws_eks() {
  local verb=$1 arg prev=""
  shift
  for arg in "$@"; do
    case $prev in
      --name | --cluster-name) [[ $arg == "$fx_cluster" ]] || { say "REFUSED: $arg is not the fixture cluster"; return 1; } ;;
      --nodegroup-name) [[ $arg == "$np" ]] || { say "REFUSED: node group $arg is not $np"; return 1; } ;;
    esac
    prev=$arg
  done
  if [[ -n $aws_profile ]]; then
    aws eks "$verb" --profile "$aws_profile" --region "$aws_region" "$@"
  else
    aws eks "$verb" --region "$aws_region" "$@"
  fi
}

# gke takes a gcloud container clusters verb, the cluster and flags, and runs it in the project and zone, refusing any cluster but the fixture
gke() {
  local verb=$1 name=$2
  shift 2
  [[ $name == "$fx_cluster" ]] || { say "REFUSED: $name is not the fixture cluster"; return 1; }
  gcloud container clusters "$verb" "$name" --project "$project" --zone "$gcp_zone" "$@"
}

# gke_pools takes a gcloud container node-pools verb and its flags, and runs it on the fixture in the project and zone, a read only
gke_pools() {
  local verb=$1
  shift
  case $verb in describe | list) ;; *) say "REFUSED: node-pools $verb, only describe and list"; return 1 ;; esac
  gcloud container node-pools "$verb" "$@" --cluster "$fx_cluster" --project "$project" --zone "$gcp_zone"
}

# check_login checks the login of the cloud reaches its account, if not it fails, and the commands stop before touching anything
check_login() {
  case $cloud in
    azure) check_subscription ;;
    aws)
      retry aws 120 -- fx_aws sts get-caller-identity --query Arn --output text >/dev/null ||
        { say "can't sign in to AWS${aws_profile:+ with the profile $aws_profile}, sign in with aws sso login${aws_profile:+ --profile $aws_profile}"; return 1; } ;;
    gcp)
      [[ $(retry gcloud 120 -- gcloud projects describe "$project" --format='value(projectId)') == "$project" ]] ||
        { say "can't read the project $project, sign in with gcloud auth login"; return 1; } ;;
  esac
}

# check_subscription checks the login reaches setdrift-mfs-sub, if not it fails
check_subscription() {
  local got
  got=$(retry az 120 -- az account show --subscription "$sub" --query name -o tsv) ||
    { say "can't read subscription $sub with AZURE_CONFIG_DIR=$AZURE_CONFIG_DIR, sign in with az login"; return 1; }
  [[ $got == "$sub" ]] || { say "the subscription is $got, not $sub"; return 1; }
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
  local out err a b gone
  err=$(mktemp)
  if out=$(read_state "$1" 2>"$err"); then
    rm -f "$err"
    # on azure the fields as az gives them, so a missing power state leaves only the provisioning state, as before
    if [[ $cloud == azure ]]; then
      tr '\t\n' '  ' <<<"$out" | xargs
      return 0
    fi
    # the two fields by tab, so an empty state never takes the count's place, and one line only, with no third field
    a=$(awk -F'\t' 'NR == 1 { print $1 }' <<<"$out") b=$(awk -F'\t' 'NR == 1 { print $2 }' <<<"$out")
    if [[ $(grep -c . <<<"$out") != 1 ]] || awk -F'\t' 'NF > 2 { x = 1 } END { exit !x }' <<<"$out"; then a=""; fi
    # gcloud leaves a count of 0 out, aws never does
    [[ $cloud != gcp ]] || b=${b:-0}
    # a state that's empty or None, or a count that isn't a whole number, is a read that isn't clean, never a count of 0
    if [[ -z $a || $a == None || ! $b =~ ^[0-9]{1,4}$ ]]; then
      say "FAILED: $1 read as state '$a' and node count '$b', not a state and a whole number" >&2
      return 1
    fi
    echo "$a $b"
    return 0
  fi
  # checking if the cluster isnt there, if so its missing, any other failure stops the script
  # on gcp only GKE's not found of the fixture in its own project and zone, never one of another zone or project
  gone="$e2e_az_gone|\(ResourceNotFoundException\)|No cluster found|No node group found"
  [[ $cloud != gcp ]] || gone=$(e2e_gcp_gone_of "$project" "$gcp_zone" "clusters/$1")
  if grep -qE "$gone" "$err"; then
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
# a fixture's is named for its cluster
kubefile() {
  if [[ $1 == fixture ]]; then echo "$HOME/.kube/$fx_cluster"; else echo "$HOME/.kube/setdrift-test-$1"; fi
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
# the context is the cluster's, so fixture-lib.sh's kc, which reads e2e_ctx, reaches the same cluster through KUBECONFIG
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
  when=$(E2E_CLI_DEADLINE=300 az monitor activity-log list --subscription "$sub" --resource-id "$id" --offset 14d \
    --query "[?operationName.value=='Microsoft.ContainerService/managedClusters/start/action' && status.value=='Succeeded'].eventTimestamp | sort(@) | [-1]" -o tsv 2>/dev/null) || return 0
  [[ -n $when ]] || return 0
  # the log gives UTC with fractions of a second, which GNU date reads and BSD date reads once theyre cut, GNU first since GNU and uutils take some BSD flags with another meaning
  date -u -d "$when" +%s 2>/dev/null || date -j -u -f '%Y-%m-%dT%H:%M:%S' "${when%%.*}" +%s 2>/dev/null || true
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

# lock_held takes a mode and succeeds when a live process other than the one in its second argument holds the test lock of the cloud's cluster of that mode
# a lock folder, or its .takeover, with no pid yet is a run between its e2e_lock mkdir and its pid, so one younger than e2e_lock_grace is held too,
# read by e2e_lock_holder in e2e-lib.sh, as e2e_lock reads it
lock_held() {
  local dir=$locks/testcluster-$cloud-$1 not=${2:-} d
  for d in "$dir" "$dir.takeover"; do
    [[ -d $d ]] || continue
    e2e_lock_alive "$(e2e_lock_holder "$d")" "$not" && return 0
  done
  return 1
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

# live_instances takes a cluster and prints how many instances of its node group or pool still bill, failing when that can't be read cleanly
# the instances come from the group the node group or pool names as its own, so an empty list means none, never a filter that matched nothing
live_instances() {
  case $cloud in
    aws) aws_live "$1" ;;
    gcp) gcp_live "$1" ;;
    *) return 1 ;;
  esac
}

# aws_live takes a cluster and counts the instances of its node group's Auto Scaling groups that EC2 says aren't shutting-down or terminated
# EC2 stops billing an instance once it's shutting down, so those are gone; every group must be read and every instance found
aws_live() {
  local asgs g out iids="" id n=0 st
  asgs=$(aws_eks describe-nodegroup --cluster-name "$1" --nodegroup-name "$np" --query 'nodegroup.resources.autoScalingGroups[].name' --output text) || return 1
  [[ -n ${asgs//[[:space:]]/} && $asgs != None ]] || { say "FAILED: $np names no Auto Scaling group" >&2; return 1; }
  for g in $asgs; do [[ $g =~ ^[A-Za-z0-9._-]{1,255}$ ]] || { say "FAILED: $g is not an Auto Scaling group name" >&2; return 1; }; done
  # shellcheck disable=SC2086
  out=$(fx_aws autoscaling describe-auto-scaling-groups --auto-scaling-group-names $asgs \
    --query 'AutoScalingGroups[].[AutoScalingGroupName, join(`,`, Instances[].InstanceId)]' --output text) || return 1
  for g in $asgs; do
    awk -F'\t' -v g="$g" '$1 == g { f = 1 } END { exit !f }' <<<"$out" || { say "FAILED: the Auto Scaling group $g of $np wasn't found" >&2; return 1; }
  done
  iids=$(awk -F'\t' '{ n = split($2, a, ","); for (i = 1; i <= n; i++) if (a[i] != "" && a[i] != "None") print a[i] }' <<<"$out")
  [[ -n $iids ]] || { echo 0; return 0; }
  for id in $iids; do [[ $id =~ ^i-[0-9a-f]{8,17}$ ]] || { say "FAILED: $id is not an instance id" >&2; return 1; }; done
  # shellcheck disable=SC2086
  out=$(fx_aws ec2 describe-instances --instance-ids $iids --query 'Reservations[].Instances[].[InstanceId, State.Name]' --output text) || return 1
  for id in $iids; do
    st=$(awk -F'\t' -v i="$id" '$1 == i { print $2 }' <<<"$out")
    case $st in
      shutting-down | terminated) ;;
      "") say "FAILED: EC2 has no state for $id of $np" >&2; return 1 ;;
      *) n=$((n + 1)) ;;
    esac
  done
  echo "$n"
}

# gcp_live takes a cluster and counts the instances of its pool's managed instance groups that aren't TERMINATED or STOPPED
# each group must be one of the project's, read by its own name, so an empty list is a group with no instances
gcp_live() {
  local urls u z g out n=0 re
  urls=$(gke_pools describe "$np" --format='value(instanceGroupUrls)') || return 1
  urls=${urls//;/ }
  [[ -n ${urls//[[:space:]]/} ]] || { say "FAILED: $np names no instance group" >&2; return 1; }
  re="^https://www\.googleapis\.com/compute/v1/projects/$project/zones/([a-z0-9-]+)/instanceGroupManagers/([a-z0-9-]+)\$"
  for u in $urls; do
    [[ $u =~ $re ]] || { say "FAILED: $u is not an instance group of $project" >&2; return 1; }
    z=${BASH_REMATCH[1]} g=${BASH_REMATCH[2]}
    out=$(gcloud compute instance-groups managed list-instances "$g" --zone "$z" --project "$project" --format='value(instance.basename(), instanceStatus)') || return 1
    n=$((n + $(awk 'NF && $2 != "TERMINATED" && $2 != "STOPPED" { c++ } END { print c + 0 }' <<<"$out")))
  done
  echo "$n"
}

# instances_gone takes a cluster and succeeds when its node group or pool has no instance billing, a failed read is never gone
instances_gone() {
  local n
  n=$(live_instances "$1") || return 1
  ((n == 0))
}

# scale takes a cluster and a node count, and sets its node group or pool on aws or gcp to that many nodes
# gcloud waits for the resize, EKS takes the size at once and nodes_ready or instances_gone wait for the nodes
scale() {
  case $cloud in
    aws) retry aws 300 -- aws_eks update-nodegroup-config --cluster-name "$1" --nodegroup-name "$np" --scaling-config "desiredSize=$2" --output text >/dev/null ;;
    gcp) E2E_CLI_DEADLINE=1800 retry gcloud 1800 -- gke resize "$1" --node-pool "$np" --num-nodes "$2" --quiet >/dev/null ;;
  esac
}

# up_scaled takes the mode in $mode and turns its aws or gcp cluster on, scaling its nodes to std_nodes and waiting for them to be Ready
up_scaled() {
  local name s
  name=$(cluster_of "$mode")
  check_login || exit 1
  s=$(show "$name")
  [[ $s == "missing missing" ]] && { say "$name doesn't exist on $cloud yet, it's made by OpenTofu in SetDrift's infrastructure repo"; exit 1; }
  e2e_wait_until 1800 "$name settled" settled "$name"
  s=$(show "$name")
  if ((${s#* } < std_nodes)); then
    say "scaling $np of $name to $std_nodes nodes, which takes about 3 to 5 minutes"
    # stamped before it bills, so the backstop never reads a cluster coming up as up for a time not known
    stamp "$mode"
    scale "$name" "$std_nodes"
  else
    say "$np of $name already has ${s#* } nodes"
  fi
  say "kubeconfig: $(kubeconfig "$mode")"
  e2e_wait_until 900 "$std_nodes nodes of $name Ready" nodes_ready "$std_nodes"
  say "$name is up, $(kc get nodes --no-headers | wc -l | tr -d ' ') nodes Ready, KUBECONFIG=$(kubefile "$mode")"
}

# still_billing takes a cluster and says it couldnt be turned off or confirmed off
still_billing() { say "FAILED: $1 isn't confirmed off, its nodes may still be billing"; }

# down_scaled takes the mode in $mode and turns its aws or gcp cluster off, scaling its nodes to 0 and waiting for them to go
down_scaled() {
  local name s
  name=$(cluster_of "$mode")
  check_login || exit 1
  s=$(show "$name") || { still_billing "$name"; return 1; }
  [[ $s == "missing missing" ]] && { say "$name doesn't exist on $cloud"; return 0; }
  # each step returns on a failure itself, since the backstop calls down with set -e off
  e2e_wait_until 1800 "$name settled" settled "$name" || { still_billing "$name"; return 1; }
  s=$(show "$name") || { still_billing "$name"; return 1; }
  if ((${s#* } == 0)); then
    say "$np of $name is already at 0 nodes"
  else
    say "scaling $np of $name to 0 nodes"
    scale "$name" 0 || { still_billing "$name"; return 1; }
  fi
  check_down_wait || { still_billing "$name"; return 1; }
  e2e_wait_until "$down_wait" "every instance of $np shutting down or gone" instances_gone "$name" || { still_billing "$name"; return 1; }
  unstamp "$mode"
  say "$name has 0 nodes, its control plane stays on"
}

# up takes a mode and turns its cluster on, writes its kubeconfig and waits for every node to be Ready
up() {
  local name s
  [[ $cloud == azure ]] || { up_scaled; return; }
  [[ $mode == fixture ]] && { up_fixture; return; }
  name=$(cluster_of "$mode")
  check_subscription || exit 1
  s=$(show "$name")
  [[ $s == "missing missing" ]] && { say "$name doesn't exist, it's made by OpenTofu in SetDrift's infrastructure repo"; exit 1; }
  # waiting out an operation already running, like a stop not yet finished
  e2e_wait_until 1800 "$name settled" settled "$name"
  s=$(show "$name")
  if [[ $mode == std ]]; then
    # checking if its stopped, if so its started, AKS asks for 15 to 30 minutes between a stop and a start
    if [[ ${s%% *} == Stopped ]]; then
      say "starting $name, which takes about 5 to 10 minutes"
      # stamped before it bills, so the backstop never reads a cluster coming up as up for a time not known
      stamp "$mode"
      E2E_CLI_DEADLINE=2400 retry az 2400 -- az_aks start -n "$name" --output none
    else
      say "$name is already ${s%% *}"
    fi
  fi
  say "kubeconfig: $(kubeconfig "$mode")"
  if [[ $mode == auto ]]; then
    # opening the NodePool, and capping the default one AKS makes at 0, so every node it adds is one of ours
    say "opening NodePool $pool on $name: $size only, capped at $cap_cpu vCPU"
    stamp "$mode"
    auto_pool "$(date +%s)" "$cap_cpu" | retry kube 300 -- kc apply -f - >/dev/null
    if kc get nodepool default >/dev/null 2>&1; then
      retry kube 120 -- kc patch nodepool default --type merge -p '{"spec":{"limits":{"cpu":"0"}}}' >/dev/null
    fi
    # auto starts with only the system nodes, its own come with the first pods that need them
    e2e_wait_until 900 "every node of $name Ready" nodes_ready 1
  else
    e2e_wait_until 900 "3 nodes of $name Ready" nodes_ready 3
  fi
  say "$name is up, $(kc get nodes --no-headers | wc -l | tr -d ' ') nodes Ready, KUBECONFIG=$(kubefile "$mode")"
}

# up_fixture checks the Azure fixture runs, writes its kubeconfig and waits for its nodes, it never starts it
# the fixture always runs, a stopped or busy one is a problem for its owner, not for a test to fix
up_fixture() {
  local name=$fixture_name s
  check_subscription || exit 1
  s=$(show "$name")
  [[ $s == "missing missing" ]] && { say "$name doesn't exist in $fixture_rg, it's made by OpenTofu in SetDrift's infrastructure repo"; exit 1; }
  [[ ${s%% *} == Running ]] || { say "$name is ${s%% *} (${s#* }), the fixture always runs and a test never starts it, see its owner"; exit 1; }
  say "kubeconfig: $(kubeconfig "$mode")"
  e2e_wait_until 900 "every node of $name Ready" nodes_ready 1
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
# it fails when a read fails, so a failed list never passes as no loose disks
loose_disks() {
  local label node
  case $cloud in
    azure)
      # the node resource group the cluster names, proven to be the one AKS manages for it, see guard_node_rg_proof
      node=$(guard_node_rg_proof "$sub" "$(group_of "$mode")" "$1" refuse) || { say "FAILED: couldn't prove the node resource group of $1, so its loose disks can't be checked"; return 1; }
      az disk list --subscription "$sub" --resource-group "$(sed -n 2p <<<"$node")" \
        --query "[?diskState=='Unattached'].name" -o tsv ||
        { say "FAILED: couldn't list the disks of $1's node resource group, so its loose disks can't be checked"; return 1; } ;;
    aws)
      aws ec2 describe-volumes --profile "$aws_profile" --region "$aws_region" \
        --filters Name=status,Values=available "Name=tag-key,Values=kubernetes.io/cluster/$1" \
        --query 'Volumes[].VolumeId' --output text ||
        { say "FAILED: couldn't list the volumes of $1, so its loose disks can't be checked"; return 1; } ;;
    gcp)
      # GKE puts the cluster's id, in base32, on the disks of its claims as cluster-id-gke-io, as gke.sh reads it
      label=$(gke describe "$1" --format='value(id)' |
        python3 -I -c 'import base64,sys; print(base64.b32encode(bytes.fromhex(sys.stdin.read().strip())).decode().lower().rstrip("="))') && [[ -n $label ]] ||
        { say "FAILED: couldn't read the id of $1, so its loose disks can't be checked"; return 1; }
      gcloud compute disks list --project "$project" --filter="zone:$gcp_zone AND labels.cluster-id-gke-io=$label AND -users:*" \
        --format='value(name)' ||
        { say "FAILED: couldn't list the disks of $1, so its loose disks can't be checked"; return 1; } ;;
  esac
}

# empty takes a mode and deletes every test namespace, and in default what a test left there, then checks nothing billable is left
# deleting a namespace deletes its load balancer services and volume claims, and the volumes of a claim go with it under the Delete reclaim policy
empty() {
  local name ns left disks
  [[ $mode == fixture ]] && { empty_fixture; return; }
  name=$(cluster_of "$mode")
  check_login || exit 1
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
  disks=$(loose_disks "$name") || exit 1
  if [[ -n ${disks//[[:space:]]/} ]]; then
    say "LEFT by $name, unattached disks still billing: $(echo "$disks" | tr '\n\t' '  ')"
    exit 1
  fi
  say "$name is empty: no test namespace, load balancer, claim, volume or loose disk left"
}

# empty_fixture_done gives back the fixture's lock as empty_fixture exits, however it ends, with its status
empty_fixture_done() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  e2e_unlock
  exit "$rc"
}

# empty_fixture deletes what the run in E2E_FIXTURE_RUN made in the fixture and in the cloud, then checks nothing of it is left
# it never deletes by a namespace list as empty does on the std clusters, since the fixture runs the agent, acme/shop and on Azure CI runners
# the record of what the run made is $E2E_FIXTURE_RECORD, which fixture.sh keeps in the run's folder, or a new one
# it starts only on the Studio and holds the fixture's lock testcluster-<cloud>-fixture, so it never cleans under a run, and gives it back as it exits
empty_fixture() {
  local name rec left
  fx_check_run || exit 2
  e2e_studio_only "empty $cloud fixture" || exit 1
  e2e_lock "testcluster-$cloud-fixture" || { say "REFUSED: a run holds the fixture's lock, empty $cloud fixture waits for it to end"; exit 1; }
  e2e_traps empty_fixture_done
  name=$(cluster_of "$mode")
  check_login || exit 1
  running "$name" || { say "$name isn't running, up it first"; exit 1; }
  kubeconfig "$mode" >/dev/null
  export KUBECONFIG
  KUBECONFIG=$(kubefile "$mode")
  e2e_ctx=$name
  rec=${E2E_FIXTURE_RECORD:-$state/run-$E2E_FIXTURE_RUN.txt}
  mkdir -p "$(dirname "$rec")"
  touch "$rec"
  if [[ $cloud == azure ]]; then
    account=$(az account show --subscription "$sub" --query id -o tsv) || exit 1
    run=$E2E_FIXTURE_RUN
    # guard_delete wants a cluster name, the fixture's, which it never deletes
    # shellcheck disable=SC2034
    name=$fixture_name
    # the node resource group the fixture names, proven to be the one AKS manages for it, see guard_node_rg_proof
    fixture_node_rg=$(guard_node_rg_proof "$sub" "$fixture_rg" "$fixture_name" refuse) || exit 1
    fixture_node_rg=$(sed -n 2p <<<"$fixture_node_rg")
    fixture_uids=$(fx_uids "$rec" | tr '\n' ' ')
    fixture_ips=$(fx_ips "$rec" | tr '\n' ' ')
    # the list of the node resource group fixture.sh made at the start of the run, without it nothing there is deleted
    fixture_start=$(fx_start_file "$rec")
  fi
  local crc=0
  fx_clean_cluster "$rec" || crc=$?
  # 2 is a cleanup that deleted nothing, or no namespace, without a record of what the run made
  ((crc != 2)) || { say "FAILED: run $E2E_FIXTURE_RUN couldn't be recorded, so its namespaces stay, see above"; exit 1; }
  ((crc == 0)) || say "WARNING: some namespaces of run $E2E_FIXTURE_RUN are still going"
  local unrecorded=0
  e2e_wait_until 120 "a record of what run $E2E_FIXTURE_RUN made" fx_record "$rec" || unrecorded=1
  if [[ $cloud == azure ]]; then
    fixture_uids=$(fx_uids "$rec" | tr '\n' ' ')
    fixture_ips=$(fx_ips "$rec" | tr '\n' ' ')
    fixture_disks=$(fx_disks "$rec" | tr '\n' ' ')
    # without the start list nothing in the node resource group can be told the run's, so the cluster is cleaned and the cloud left to the owner
    if [[ ! -f $fixture_start ]]; then
      say "FAILED: there's no start inventory of run $E2E_FIXTURE_RUN, $fixture_start, so nothing in $fixture_node_rg is deleted or checked"
      say "set E2E_FIXTURE_RECORD to the made.txt in the run's folder, beside its made.azure-start.jsonl, or check $fixture_node_rg by hand"
      exit 1
    fi
  fi
  # on AWS without the start list of the VPC's security groups what the run added to the shared ones cant be told, so the cloud is left to the owner
  if [[ $cloud == aws && ! -f $(fx_aws_start_file "$rec") ]]; then
    say "FAILED: there's no start list of the security groups of run $E2E_FIXTURE_RUN, $(fx_aws_start_file "$rec"), so nothing in the cloud is deleted or checked"
    say "set E2E_FIXTURE_RECORD to the made.txt in the run's folder, beside its made.aws-start.json, or check the VPC of $name by hand"
    exit 1
  fi
  # the cloud deletes a Service's load balancer within minutes of the Service, so the sweep waits for that before deleting any itself
  e2e_wait_until 300 "the cloud resources of run $E2E_FIXTURE_RUN gone" fx_cloud_clean "$rec" || fx_cloud_sweep "$rec" || true
  if ! e2e_wait_until 600 "nothing of run $E2E_FIXTURE_RUN left in $name" fx_cluster_clean "$rec"; then
    left=$(fx_cluster_left "$rec" 2>&1 || true)
    say "LEFT in $name by run $E2E_FIXTURE_RUN:"
    printf '%s\n' "$left" | sed 's/^/    /' >&2
    exit 1
  fi
  if ! e2e_wait_until 600 "no cloud resource of run $E2E_FIXTURE_RUN left" fx_cloud_clean "$rec"; then
    left=$(fx_cloud_left "$rec" 2>&1 || true)
    say "LEFT in $cloud by run $E2E_FIXTURE_RUN, still billing:"
    printf '%s\n' "$left" | sed 's/^/    /' >&2
    exit 1
  fi
  # on Azure the fixture's node resource group must match what the run found at its start, nothing gone, changed or left over
  if [[ $cloud == azure ]]; then fx_azure_verify "$rec" || exit 1; fi
  ((unrecorded == 0)) || { say "FAILED: couldn't record again what run $E2E_FIXTURE_RUN made, so a cloud resource made since the first record may be left and billing"; exit 1; }
  say "$name is empty of run $E2E_FIXTURE_RUN: none of its namespaces, objects, volumes or cloud resources left"
}

# auto_nodes_gone succeeds when no node of the auto NodePool is left
auto_nodes_gone() {
  local out
  out=$(kc get nodes -l "karpenter.sh/nodepool=$pool" -o name 2>/dev/null) || return 1
  [[ -z $out ]]
}

# down takes a mode and turns its cluster off
# std stops, control plane and nodes, auto caps its NodePool at 0 and waits for its nodes to go, since AKS cant stop it
down() {
  local name s
  [[ $cloud == azure ]] || { down_scaled; return; }
  [[ $mode == fixture ]] && { say "$fixture_name always runs, down leaves it on"; return 0; }
  name=$(cluster_of "$mode")
  check_subscription || exit 1
  s=$(show "$name") || { still_billing "$name"; return 1; }
  [[ $s == "missing missing" ]] && { say "$name doesn't exist"; return 0; }
  if [[ $mode == std ]]; then
    e2e_wait_until 1800 "$name settled" settled "$name" || { still_billing "$name"; return 1; }
    s=$(show "$name") || { still_billing "$name"; return 1; }
    if [[ ${s%% *} == Stopped ]]; then
      say "$name is already stopped"
    else
      say "stopping $name"
      E2E_CLI_DEADLINE=2400 retry az 2400 -- az_aks stop -n "$name" --output none || { still_billing "$name"; return 1; }
    fi
    unstamp "$mode"
    say "$name is stopped, its egress IP, load balancer and disks stay"
    return 0
  fi
  kubeconfig "$mode" >/dev/null || { still_billing "$name"; return 1; }
  say "capping NodePool $pool on $name at 0, so its nodes go"
  auto_pool "" 0 | retry kube 300 -- kc apply -f - >/dev/null || { still_billing "$name"; return 1; }
  # deleting its node claims drains and removes the nodes now, instead of waiting for NAP to find them empty
  retry kube 120 -- kc delete nodeclaims -l "karpenter.sh/nodepool=$pool" --wait=false >/dev/null || true
  e2e_wait_until 900 "the nodes of $pool on $name gone" auto_nodes_gone || { still_billing "$name"; return 1; }
  say "$name has none of its own nodes left; its control plane and AKS's system nodes stay on, AKS Automatic can't be stopped"
}

# status_line takes a mode of the cloud in $cloud and prints its line, for status, or with --tsv its tsv line, none for a missing cluster
# a tsv line is cloud, mode, up, down, standing, missing or unknown, seconds up (empty when not known) and whether a test holds its lock
# standing is the Azure fixture, which always runs and which the backstop never downs, missing a cluster that doesnt exist, so it bills nothing
status_line() {
  local m=$1 tsv=${2:-} name s since="" age="" held=no power=down line cap live
  mode=$m
  name=$(cluster_of "$m")
  if ! s=$(show "$name" 2>/dev/null); then
    power=unknown
    line="$name  its state can't be read"
  elif [[ $s == "missing missing" ]]; then
    line="$name  doesn't exist"
    [[ $m != fixture ]] || line="$line, a standing fixture always does, it may be renamed and billing"
  elif [[ $cloud == azure && $m == fixture ]]; then
    power=standing
    line="$name  ${s%% *} (${s#* }), always on"
  elif [[ $cloud != azure ]]; then
    # on aws and gcp the fixture is on while its node group or pool wants nodes or any of its instances still bills, both read cleanly
    if ! live=$(live_instances "$name" 2>/dev/null); then
      power=unknown
      line="$name  ${s%% *}, $np at ${s#* } nodes, its instances can't be read"
    else
      if ((${s#* } > 0 || live > 0)); then power=up; fi
      [[ $power == down ]] || since=$(cat "$state/$cloud-$m.up" 2>/dev/null || true)
      line="$name  ${s%% *}, $np at ${s#* } nodes, $live instances billing"
    fi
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
  lock_held "$m" && held=yes
  [[ -n $since ]] && age=$(($(date +%s) - since))
  if [[ $tsv == --tsv ]]; then
    [[ $s != "missing missing" ]] || power=missing
    printf '%s\t%s\t%s\t%s\t%s\n' "$cloud" "$m" "$power" "$age" "$held"
    return 0
  fi
  if [[ $power == up ]]; then
    line="$line, up $([[ -n $age ]] && echo "$((age / 3600))h $((age % 3600 / 60))m" || echo "for a time not known")"
  fi
  [[ $held == yes ]] && line="$line, a test is running"
  echo "$line"
}

# status prints each cluster's power state and how long its been up, and with --tsv one line per cluster for the backstop
# a cloud whose login fails, or whose fixture cant be named, like gcp with no project set, gets an unknown line and the others are still read
status() {
  local tsv=${1:-} c m modes why out tsv_line
  tsv_line="^(azure|aws|gcp)"$'\t'"(std|auto|fixture)"$'\t'"(up|down|standing|missing|unknown)"$'\t'"[0-9]{0,10}"$'\t'"(yes|no)\$"
  for c in azure aws gcp; do
    modes=fixture
    [[ $c == azure ]] && modes="std auto fixture"
    if ! use_cloud "$c" 2>/dev/null; then
      why=$(use_cloud "$c" 2>&1 | sed 's/^==> [0-9:]*  //' | head -1 || true)
      for m in $modes; do
        mode=$m
        if [[ $tsv == --tsv ]]; then printf '%s\t%s\tunknown\t\t%s\n' "$c" "$m" "$(lock_held "$m" && echo yes || echo no)"
        else echo "$c $m  can't be read, $why"; fi
      done
      [[ $tsv != --tsv ]] || say "$c: can't be read, $why" >&2
      continue
    fi
    if ! check_login 2>/dev/null; then
      for m in $modes; do
        mode=$m
        if [[ $tsv == --tsv ]]; then printf '%s\t%s\tunknown\t\t%s\n' "$c" "$m" "$(lock_held "$m" && echo yes || echo no)"
        else echo "$(cluster_of "$m")  can't sign in to $c"; fi
      done
      continue
    fi
    # each cluster is read on its own, so one read that fails or prints a bad line is that cluster's unknown, and the others are still read
    for m in $modes; do
      mode=$m
      if out=$(status_line "$m" "$tsv") && { [[ $tsv != --tsv ]] || [[ $out =~ $tsv_line ]]; }; then
        echo "$out"
      elif [[ $tsv == --tsv ]]; then
        printf '%s\t%s\tunknown\t\t%s\n' "$c" "$m" "$(lock_held "$m" && echo yes || echo no)"
      else
        echo "$(cluster_of "$m")  its read failed"
      fi
    done
  done
}

# check_down_wait fails when TESTCLUSTERS_DOWN_WAIT isnt a whole number of seconds, before any call
check_down_wait() {
  [[ $down_wait =~ ^[0-9]{1,5}$ ]] || { say "REFUSED: TESTCLUSTERS_DOWN_WAIT is $down_wait, it must be a whole number of seconds"; return 1; }
}

# iso_epoch takes a time like 2026-12-30T18:00:00.123-05:00 or ...Z and prints its epoch seconds, failing on any other text
iso_epoch() {
  python3 -I -c 'import datetime, re, sys
t = re.sub(r"\.[0-9]+", "", sys.argv[1].strip()).replace("Z", "+00:00")
d = datetime.datetime.fromisoformat(t)
if d.tzinfo is None:
    sys.exit(1)
print(int(d.timestamp()))' "$1" 2>/dev/null
}

# the node pools each Azure cluster may have, as the infrastructure repo makes them: the system pool, and on the fixture its two runner pools
# auto has none listed here, its nodes come from NAP's NodePools, which status reads and down caps at 0
azure_pools_std="system"
azure_pools_fixture="system platformci infra"

# extras takes a cloud or none, and reads (never changes) the places the inventory and the e2e runs live: setdrift-testclusters-rg, the Azure
# fixture's group and the e2e group, the EKS clusters of every region of the account, the GKE clusters of the fixture's project and of the e2e
# project in every location, and the node groups or pools of std and each fixture,
# adding to xfails one per cluster, node group or pool not in the inventory
# a cluster is the inventory's only by its name and where it lives: on azure its group, on aws the fixture's region, on gcp its project and zone,
# so a cluster with a fixture's name anywhere else is an extra, and never a test's own
# a cluster a test made that a crash left bills unseen, so one older than the idle time, at most 120 minutes, fails, a younger one is noted as a test's
# a list that leaves out a cluster or pool of the inventory status found isnt clean, so it fails too, the clusters status found missing (the second argument) excepted
# a cloud whose fixture can't be named or signed in to here fails too, even when status read it, since a login can end mid-run
extras() {
  local only=${1:-} gone=${2:- } c n k names old cn ct
  old=$((${TESTCLUSTERS_IDLE_MINUTES:-60} * 60))
  ((old <= 7200)) || old=7200
  for c in azure aws gcp; do
    [[ -z $only || $c == "$only" ]] || continue
    if ! use_cloud "$c" 2>/dev/null; then
      say "FAILED: $c extra: its fixture can't be named, so its clusters and pools weren't listed, one may be billing"; xfails=$((xfails + 1)); continue
    fi
    if ! check_login 2>/dev/null; then
      say "FAILED: $c extra: couldn't sign in to list its clusters and pools, one may be billing"; xfails=$((xfails + 1)); continue
    fi
    case $c in
      azure)
        mode=std
        if names=$(az_aks list --query '[].name' -o tsv 2>/dev/null); then
          for n in $names; do
            [[ $n == setdrift-test-std || $n == setdrift-test-auto ]] && continue
            say "FAILED: azure extra: $n in $rg isn't in the inventory, it may be billing"; xfails=$((xfails + 1))
          done
          for k in std auto; do
            [[ $gone == *" azure:$k "* || " $names " == *[[:space:]]setdrift-test-$k[[:space:]]* ]] && continue
            say "FAILED: azure extra: the list of $rg left out setdrift-test-$k, which status found, so it isn't clean"; xfails=$((xfails + 1))
          done
        else
          say "FAILED: azure extra: couldn't list the clusters of $rg, one may be billing"; xfails=$((xfails + 1))
        fi
        [[ $gone == *" azure:std "* ]] ||
          extra_pools azure setdrift-test-std "$azure_pools_std" az_aks nodepool list --cluster-name setdrift-test-std --query '[].name' -o tsv
        mode=fixture
        if names=$(az_aks list --query '[].name' -o tsv 2>/dev/null); then
          for n in $names; do
            [[ $n == "$fixture_name" ]] && continue
            say "FAILED: azure extra: $n in $fixture_rg isn't in the inventory, it may be billing"; xfails=$((xfails + 1))
          done
          [[ $gone == *" azure:fixture "* || " $names " == *[[:space:]]"$fixture_name"[[:space:]]* ]] ||
            { say "FAILED: azure extra: the list of $fixture_rg left out $fixture_name, which status found, so it isn't clean"; xfails=$((xfails + 1)); }
        else
          say "FAILED: azure extra: couldn't list the clusters of $fixture_rg, one may be billing"; xfails=$((xfails + 1))
        fi
        [[ $gone == *" azure:fixture "* ]] ||
          extra_pools azure "$fixture_name" "$azure_pools_fixture" az_aks nodepool list --cluster-name "$fixture_name" --query '[].name' -o tsv
        if names=$(e2e_aks_list 2>/dev/null); then
          while IFS=$'\t' read -r cn ct; do
            [[ -n $cn ]] || continue
            # a test never names its cluster as one of the inventory
            if [[ $cn == setdrift-test-std || $cn == setdrift-test-auto || $cn == "$fixture_name" ]]; then
              say "FAILED: azure extra: $cn in $e2e_group isn't in the inventory, it may be billing"; xfails=$((xfails + 1))
              continue
            fi
            extra_cluster azure "$cn in $e2e_group" "$ct" "$old"
          done <<<"$names"
        else
          say "FAILED: azure extra: couldn't list the clusters of $e2e_group, one may be billing"; xfails=$((xfails + 1))
        fi ;;
      aws) extra_eks "$gone" "$old" ;;
      gcp)
        extra_gke "$project" "$gone" "$old"
        # the e2e runs make their clusters in a project of their own, never named in the repository
        n=${TESTCLUSTERS_GCP_E2E_PROJECT:-}
        if [[ ! $n =~ ^[a-z][a-z0-9-]{4,28}[a-z0-9]$ ]]; then
          say "FAILED: gcp extra: no e2e project set (TESTCLUSTERS_GCP_E2E_PROJECT, in the backstop job's backstop.env), so its clusters weren't listed, one may be billing"
          xfails=$((xfails + 1))
        elif [[ $n != "$project" ]]; then
          extra_gke "$n" "$gone" "$old"
        fi ;;
    esac
  done
}

# extra_eks takes the clusters status found missing and the age that fails, and lists the EKS clusters of every region the account has on
extra_eks() {
  local gone=$1 old=$2 regions r n names created
  if ! regions=$(fx_aws ec2 describe-regions --query 'Regions[].RegionName' --output text 2>/dev/null) ||
    [[ " $(tr -s '[:space:]' ' ' <<<"$regions") " != *" $aws_region "* ]]; then
    say "FAILED: aws extra: couldn't list the regions of the account, one may be billing"; xfails=$((xfails + 1))
    regions=$aws_region
  fi
  for r in $regions; do
    if ! names=$(fx_region=$r; fx_aws eks list-clusters --query clusters --output text 2>/dev/null); then
      say "FAILED: aws extra: couldn't list the EKS clusters of $r, one may be billing"; xfails=$((xfails + 1)); continue
    fi
    # the text output of an empty list is None, a cluster named None is still read
    [[ $names != None ]] || names=""
    if [[ $r == "$aws_region" && $gone != *" aws:fixture "* && " $names " != *[[:space:]]"$fx_cluster"[[:space:]]* ]]; then
      say "FAILED: aws extra: the list of $aws_region left out $fx_cluster, which status found, so it isn't clean"; xfails=$((xfails + 1))
    fi
    for n in $names; do
      if [[ $n == "$fx_cluster" ]]; then
        if [[ $r == "$aws_region" ]]; then
          extra_pools aws "$n" "$np" aws_eks list-nodegroups --cluster-name "$n" --query nodegroups --output text
        else
          say "FAILED: aws extra: $n in $r isn't the fixture, which is in $aws_region, it may be billing"; xfails=$((xfails + 1))
        fi
        continue
      fi
      created=$(fx_region=$r; fx_aws eks describe-cluster --name "$n" --query cluster.createdAt --output text 2>/dev/null) || created=""
      if [[ $r != "$aws_region" ]]; then n="$n in $r"; fi
      extra_cluster aws "$n" "$created" "$old"
    done
  done
}

# extra_gke takes a project, the clusters status found missing and the age that fails, and lists its GKE clusters in every location
# gcloud still exits 0 when some locations dont answer and only warns of it, so a list with that warning isnt clean
extra_gke() {
  local p=$1 gone=$2 old=$3 names n cn cl ct found="" err rc=0 of=""
  [[ $p == "$project" ]] || of=" of $p"
  err=$(mktemp) || { say "FAILED: gcp extra: couldn't list the GKE clusters of $p, one may be billing"; xfails=$((xfails + 1)); return 0; }
  names=$(gcloud container clusters list --project "$p" --format='value(name, location, createTime)' 2>"$err" | tr '\t' '|') || rc=$?
  if ((rc != 0)); then
    say "FAILED: gcp extra: couldn't list the GKE clusters of $p, one may be billing"; xfails=$((xfails + 1))
    rm -f "$err"
    return 0
  fi
  if grep -qiE 'did not respond|may be incomplete' "$err"; then
    say "FAILED: gcp extra: some locations of $p didn't answer, so its list isn't clean, one may be billing"; xfails=$((xfails + 1))
  fi
  rm -f "$err"
  for n in $names; do
    IFS='|' read -r cn cl ct <<<"$n"
    if [[ $p == "$project" && $cn == "$fx_cluster" && $cl == "$gcp_zone" && -z $found ]]; then
      found=1
      extra_pools gcp "$fx_cluster" "$np" gke_pools list --format='value(name)'
      continue
    fi
    # a test never names its cluster as the fixture, so the fixture's name anywhere else is never a test's own
    if [[ $cn == "$fx_cluster" ]]; then
      say "FAILED: gcp extra: $cn in ${cl:-a location not known}$of isn't the fixture, which is in $gcp_zone, it may be billing"
      xfails=$((xfails + 1))
      continue
    fi
    extra_cluster gcp "$cn in ${cl:-a location not known}$of" "$ct" "$old"
  done
  [[ $p != "$project" || $gone == *" gcp:fixture "* || -n $found ]] ||
    { say "FAILED: gcp extra: the list of $project left out $fx_cluster in $gcp_zone, which status found, so it isn't clean"; xfails=$((xfails + 1)); }
}

# extra_cluster takes a cloud, a cluster not in the inventory, when it was made and the age that fails, and says which
# a time more than 5 minutes ahead of the clock is no age at all, so it fails
# past the age, or of an age not known, it still passes while a run claims it with a heartbeat younger than that age, see e2e_claim
extra_cluster() {
  local made age
  made=$(iso_epoch "$3") || made=""
  age=""
  [[ -z $made ]] || age=$(($(date +%s) - made))
  # a cluster a live run claims is that run's own however old, the name is the first word of the label
  if [[ -z $age ]] || ((age >= $4)); then
    if e2e_claimed_by_run "$1" "${2%% *}" "$4"; then
      say "$1 extra: $2 isn't in the inventory, claimed by a run still going, left on"
      return 0
    fi
  fi
  if [[ -n $age ]]; then
    if ((age < -300)); then
      say "FAILED: $1 extra: $2 isn't in the inventory, made $((-age / 60)) minutes from now, a time that can't be, it may be billing"
    elif ((age < $4)); then
      say "$1 extra: $2 isn't in the inventory, made $((age > 0 ? age / 60 : 0)) minutes ago, taken as a test's own"
      return 0
    else
      say "FAILED: $1 extra: $2 isn't in the inventory, up $((age / 60)) minutes, it may be billing"
    fi
  else
    say "FAILED: $1 extra: $2 isn't in the inventory, made at a time not known, it may be billing"
  fi
  xfails=$((xfails + 1))
}

# extra_pools takes a cloud, a cluster, the node groups or pools it has in the inventory and the command that lists them,
# and fails on a list that can't be read, is empty, leaves one of them out, or has any other
extra_pools() {
  local c=$1 cl=$2 want=$3 got p
  shift 3
  if ! got=$("$@" 2>/dev/null) || [[ -z ${got//[[:space:]]/} || $got == None ]]; then
    say "FAILED: $c extra: couldn't list the node groups or pools of $cl, one may be billing"; xfails=$((xfails + 1)); return 0
  fi
  for p in $got; do
    [[ " $want " == *" $p "* ]] && continue
    say "FAILED: $c extra: $p of $cl isn't $want, the inventory's own, it may be billing"; xfails=$((xfails + 1))
  done
  for p in $want; do
    [[ " $(tr -s '[:space:]' ' ' <<<"$got") " == *" $p "* ]] && continue
    say "FAILED: $c extra: the list of $cl's node groups or pools left out $p, so it isn't clean"; xfails=$((xfails + 1))
  done
}

# backstop downs each cluster up past TESTCLUSTERS_IDLE_MINUTES, 60 by default, whose lock no live process holds, and with --dry-run only says which
# a cluster up for a time not known counts as past it, one whose state cant be read is left alone, and the Azure fixture is never downed
# its run by the Studio's backstop job every 15 minutes, and by fixture.sh right after a run, so a run that crashed leaves no nodes billing
# a cloud given reads and downs only that cloud's clusters, as fixture.sh does for its own
# it fails when a cluster of the inventory has no line, so every cluster is read or the run fails, and it ends saying how many it read
# each failure about a cluster starts FAILED: <cloud> <mode>:, which the Studio's backstop job reads to alert on that cluster
backstop() {
  local dry="" only="" arg limit lines c m power age held why fails=0 want="" seen=" " k read_n=0 gone=" "
  for arg in "$@"; do
    case $arg in
      --dry-run) dry=1 ;;
      azure | aws | gcp) only=$arg ;;
      *) usage ;;
    esac
  done
  limit=${TESTCLUSTERS_IDLE_MINUTES:-60}
  [[ $limit =~ ^[0-9]{1,4}$ ]] || { say "REFUSED: TESTCLUSTERS_IDLE_MINUTES is $limit, it must be a whole number of minutes"; exit 2; }
  check_down_wait || exit 2
  # an empty field, like the age of a cluster up for a time not known, becomes -, since read joins runs of tabs and would shift the fields
  # a status that stops part way leaves the clusters it didnt reach without a line, and the inventory check below fails each of them
  lines=$(status --tsv | awk -F'\t' -v OFS='|' '{ $1 = $1; for (i = 1; i <= 5; i++) if ($i == "") $i = "-"; print }') || true
  while IFS='|' read -r c m power age held; do
    [[ -n $c ]] || continue
    [[ $age != - ]] || age=""
    [[ -z $only || $c == "$only" ]] || continue
    if [[ " $inventory " != *" $c:$m "* ]] || [[ ! $age =~ ^[0-9]{0,10}$ ]] || [[ $held != yes && $held != no ]]; then
      say "FAILED: ${c//[^a-z]/?} ${m//[^a-z]/?}: status gave a line that isn't clean, it may be on and billing"
      fails=$((fails + 1))
      continue
    fi
    seen="$seen$c:$m "
    case $power in
      up) ;;
      unknown) say "FAILED: $c $m: its state can't be read, left alone, it may be on and billing"; fails=$((fails + 1)); continue ;;
      # a standing fixture always exists, one not found is renamed or misnamed, and may bill under its other name
      missing)
        gone="$gone$c:$m "
        if [[ $m == fixture ]]; then say "FAILED: $c fixture: not found, a standing fixture always exists, it may be renamed and billing"; fails=$((fails + 1)); fi
        continue ;;
      down | standing) continue ;;
      *) say "FAILED: $c $m: status read its power as ${power//[^a-z]/?}, it may be on and billing"; fails=$((fails + 1)); continue ;;
    esac
    if [[ -z $age ]]; then
      why="up for a time not known"
    elif ((age > limit * 60)); then
      why="up $((age / 60)) minutes"
    else
      continue
    fi
    if [[ $held == yes ]]; then
      say "$c $m: $why, a test is running, left on"
      continue
    fi
    if [[ -n $dry ]]; then
      say "$c $m: $why with no test running, would down it"
      continue
    fi
    say "$c $m: $why with no test running, downing it"
    # the lock is read again and taken around down, so a test that took it since status read it keeps its cluster
    (
      use_cloud "$c" || exit 1
      mode=$m
      lock_held "$m" && { say "$c $m: a test took its lock, left on"; exit 0; }
      e2e_lock "testcluster-$c-$m" 2>/dev/null || { say "$c $m: a test is taking its lock, left on"; exit 0; }
      rc=0
      down || rc=$?
      e2e_unlock
      exit "$rc"
    ) </dev/null || { say "FAILED: $c $m: down isn't confirmed, it may still be billing"; fails=$((fails + 1)); }
  done <<<"$lines"
  # every cluster of the inventory must have had a line, one that didnt was never read
  for k in $inventory; do
    [[ -z $only || ${k%%:*} == "$only" ]] || continue
    want="$want$k "
    if [[ $seen == *" $k "* ]]; then read_n=$((read_n + 1)); continue; fi
    say "FAILED: ${k%%:*} ${k#*:}: not read by status, it may be on and billing"
    fails=$((fails + 1))
  done
  # any cluster, node group or pool of the places the inventory lives in that isnt in it
  xfails=0
  extras "$only" "$gone"
  fails=$((fails + xfails))
  say "checked $read_n of $(wc -w <<<"$want" | tr -d ' ') test clusters, $fails failed"
  ((fails == 0))
}

cmd=${1:-}
case $cmd in
  up | empty | down)
    # checking the node count is a whole number from 1 to std_max, if not the script stops before any call
    [[ $std_nodes =~ ^[1-9][0-9]*$ && ${#std_nodes} -le 2 ]] && ((std_nodes <= std_max)) ||
      { say "REFUSED: TESTCLUSTERS_STD_NODES is $std_nodes, it must be a whole number from 1 to $std_max"; exit 2; }
    case ${2:-} in
      azure | aws | gcp) use_cloud "$2" || exit 2 ;;
      *) say "the cloud is azure, aws or gcp, not ${2:-none}"; usage ;;
    esac
    mode=${3:-}
    cluster_of "$mode" >/dev/null || usage
    if [[ $cmd == down ]]; then check_down_wait || exit 2; fi
    # a run's lock and a cluster's .up stamp are files on the machine it runs on, so up starts only on the Studio, whose backstop reads them
    if [[ $cmd == up ]]; then e2e_studio_only "up $cloud $mode" || exit 1; fi
    # down by hand refuses while a test holds the lock, the test that called it, its parent, excepted
    if [[ $cmd == down ]] && lock_held "$mode" "$PPID"; then
      say "REFUSED: a test holds the lock $locks/testcluster-$cloud-$mode, down $cloud $mode would take its cluster mid-run"
      exit 1
    fi
    case $cmd in up) up ;; empty) empty ;; down) down ;; esac
    ;;
  status) status "${2:-}" ;;
  backstop)
    shift
    # the backstop reads the locks and .up stamps on this machine, so it downs only from the Studio, where the runs start
    [[ " $* " == *" --dry-run "* ]] || e2e_studio_only backstop || exit 1
    backstop "$@"
    ;;
  *) usage ;;
esac
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
