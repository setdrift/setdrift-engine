#!/usr/bin/env bash
# checks for free, before a run spends anything, that the run can pass on its first try
# it reads only, tools, the build, the scripts, the logins and their life, provider registrations, the VM size policy, quota, leftovers and the host
# every problem is listed, and the run stops before creating anything when there is one
#
#   preflight.sh aks|gke|eks|all
#
# aks.sh and gke.sh run it first, matrix.sh runs it for all, and EKS runs it by hand before make e2e-populate
# AZURE_SUBSCRIPTION, GCP_PROJECT and AWS_PROFILE name the accounts as the runs do
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# sourcing cloud-run.sh for say and e2e_build, with e2e-lib.sh for e2e_fetch_inputs
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"
# every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
e2e_bound_clis 600
which=${1:?say which cloud: aks, gke, eks or all}
problems=0

# problem takes a message and records it, the run stops at the end when there is one
problem() {
  say "PROBLEM: $*"
  problems=$((problems + 1))
}
# ok takes a message and prints it as a passed check
ok() { say "ok: $*"; }

# wants takes a cloud and succeeds when this preflight covers it
wants() { [[ $which == all || $which == "$1" ]]; }

# checking the tools every run needs, and those of each cloud asked for
tools=(kubectl helm jq python3 go make curl shasum perl shellcheck)
wants aks && tools+=(az)
wants gke && tools+=(gcloud)
wants eks && tools+=(aws)
for t in "${tools[@]}"; do
  type -P "$t" >/dev/null || problem "$t is not installed"
done
# checking helm is version 3 or later, the post-renderer flags need it
[[ $(helm version --template '{{.Version}}' 2>/dev/null) =~ ^v[34]\. ]] || problem "helm is not version 3 or 4"

# checking every e2e script parses and passes shellcheck, and the guard and library tests pass, so a script bug costs nothing
for f in "$here"/*.sh; do
  bash -n "$f" || problem "$f doesnt parse"
done
(cd "$here" && shellcheck -x -S warning ./*.sh >/dev/null) || problem "shellcheck finds warnings in test/e2e, run: shellcheck -x -S warning test/e2e/*.sh"
"$here/azure-guard-test.sh" >/dev/null 2>&1 || problem "azure-guard-test.sh fails"
"$here/fixture-test.sh" >/dev/null 2>&1 || problem "fixture-test.sh fails"
"$here/testclusters-test.sh" >/dev/null 2>&1 || problem "testclusters-test.sh fails"
"$here/e2e-lib-test.sh" >/dev/null 2>&1 || problem "e2e-lib-test.sh fails"
"$here/footprint-unit-test.sh" >/dev/null 2>&1 || problem "footprint-unit-test.sh fails"
# invoking e2e_build and e2e_fetch_inputs, theyre defined in cloud-run.sh and e2e-lib.sh
e2e_build || problem "the build failed or names another commit"
e2e_fetch_inputs || problem "the pinned manifests or chart couldnt be fetched or dont match inputs.sha256"
ok "tools, scripts, build and inputs"

# checking the host stays up for the run, on AC power, and says when it isnt the Studio, where runs start by default
if command -v pmset >/dev/null; then
  grep -q "AC Power" <<<"$(pmset -g batt)" || problem "the Mac is on battery, a run can outlast it"
fi
[[ $(hostname -s) == studio ]] || say "NOTE: runs start from the Studio by default, this is $(hostname -s)"

# aks checks the Azure side, the login, the e2e group, providers, the VM size policy, quota and leftovers
aks() {
  local sub=${AZURE_SUBSCRIPTION:-} size=${AKS_VM_SIZE:-Standard_D2as_v7} location=${LOCATION:-eastus} nodes=${AKS_NODE_COUNT:-2}
  # an Automatic run needs its NodePool's cap, 2 vCPUs a node, and the 4-vCPU system-surge node AKS runs in the subscription for it
  [[ ${AKS_SKU:-} != automatic ]] || nodes=$(( (${AKS_AUTO_CPU:-6} + 1) / 2 + 2 ))
  local allowed state ns used limit left
  [[ -n $sub ]] || { problem "AZURE_SUBSCRIPTION is not set"; return; }
  az account show --subscription "$sub" --query id -o tsv >/dev/null 2>&1 || { problem "the az login cant read $sub, run az login with AZURE_CONFIG_DIR=~/.azure-mfs"; return; }
  az account get-access-token --subscription "$sub" --query expiresOn -o tsv >/dev/null 2>&1 || problem "az cant get a token, run az login"
  [[ $(az group show --subscription "$sub" --name setdrift-e2e-testing-rg --query 'tags."setdrift-e2e-rg"' -o tsv 2>/dev/null) == true ]] ||
    problem "setdrift-e2e-testing-rg is missing or not tagged setdrift-e2e-rg=true"
  # every provider the engine run needs must be registered, registering one is a subscription change for the owner
  # a split run (split-steps.sh) also pushes this checkout's images to a registry of its own
  local providers=(Microsoft.ContainerService Microsoft.Compute Microsoft.Network Microsoft.Storage Microsoft.ManagedIdentity)
  [[ ${E2E_STEPS:-} != */split-steps.sh ]] || providers+=(Microsoft.ContainerRegistry)
  for ns in "${providers[@]}"; do
    state=$(az provider show --subscription "$sub" --namespace "$ns" --query registrationState -o tsv 2>/dev/null || true)
    [[ $state == Registered ]] || problem "provider $ns is ${state:-unreadable}, the owner registers it: az provider register --namespace $ns"
  done
  # the subscription's policy allows only the sizes in its SetDrift allowed VM sizes assignment, so the run's size must be one of them
  allowed=$(e2e_read '' az policy assignment list --subscription "$sub" --query "[?displayName=='SetDrift allowed VM sizes'].parameters.allowedSizes.value[]" -o tsv) ||
    problem "couldnt read the allowed VM sizes of the subscription"
  if [[ -n $allowed ]] && ! grep -qx "$size" <<<"$allowed"; then
    problem "$size isnt in the subscription's allowed VM sizes: $(tr '\n' ' ' <<<"$allowed")"
  fi
  # the size must be offered in the location without restriction
  [[ $(az vm list-skus --subscription "$sub" -l "$location" --size "$size" --query "length([?restrictions==\`[]\`])" -o tsv 2>/dev/null) -ge 1 ]] ||
    problem "$size is restricted or not offered in $location"
  # quota, the run's vCPUs on top of what the platform and its runner pool use now
  read -r used limit < <(az vm list-usage --subscription "$sub" -l "$location" -o json 2>/dev/null | jq -r '[.[] | select(.name.value == "cores")][0] | "\(.currentValue) \(.limit)"')
  left=$(( ${limit:-0} - ${used:-0} ))
  ((left >= nodes * 2)) || problem "regional vCPU quota has $left left, the run needs $((nodes * 2))"
  ok "Azure: regional vCPUs $used of $limit used, the run needs $((nodes * 2))"
  # leftovers from earlier runs, anything tagged with a run in the group, a run's node group or an article MC_ group
  local tagged groups
  tagged=$(e2e_read '' az resource list --subscription "$sub" -g setdrift-e2e-testing-rg --query "[?tags.\"setdrift-e2e-run\"].name" -o tsv) ||
    problem "couldnt list setdrift-e2e-testing-rg, resources of an earlier run may be left and billing"
  [[ -z $tagged ]] || problem "resources of an earlier run are in setdrift-e2e-testing-rg: $(tr '\n' ' ' <<<"$tagged")"
  groups=$(e2e_read '' az group list --subscription "$sub" --query "[?starts_with(name, 'setdrift-e2e-node-') || starts_with(name, 'MC_setdrift-e2e-testing-rg')].name" -o tsv) ||
    problem "couldnt list the groups, node resource groups of an earlier run may be left and billing"
  [[ -z $groups ]] || problem "node resource groups of an earlier run are left: $(tr '\n' ' ' <<<"$groups")"
  ok "Azure checked"
}

# gke checks the Google side, both logins, the trial's running vCPU cap, quota and leftovers
gke() {
  local project=${GCP_PROJECT:-} zone=${ZONE:-us-central1-a} nodes=${GKE_NODE_COUNT:-2} running left
  # an Autopilot run asks for no nodes, Autopilot makes them for the pods, so only what runs now is checked against the cap
  [[ -z ${GKE_AUTOPILOT:-} ]] || nodes=0
  [[ -n $project ]] || { problem "GCP_PROJECT is not set"; return; }
  gcloud auth print-access-token >/dev/null 2>&1 || problem "gcloud isnt logged in, run gcloud auth login"
  # kubectl and setdrift sign in to GKE through the auth plugin, on PATH or in the bin folder of the SDK
  command -v gke-gcloud-auth-plugin >/dev/null || [[ -x $(gcloud info --format='value(installation.sdk_root)' 2>/dev/null)/bin/gke-gcloud-auth-plugin ]] ||
    problem "the GKE auth plugin isnt installed, run: gcloud components install gke-gcloud-auth-plugin"
  gcloud auth application-default print-access-token >/dev/null 2>&1 || problem "no application default credentials, run gcloud auth application-default login"
  # the trial runs at most 8 vCPUs at once, so the instances running now plus the run's nodes must fit
  running=$(e2e_read '' gcloud compute instances list --project "$project" --filter=status=RUNNING --format='value(machineType.basename())') ||
    problem "couldnt list the running instances of $project"
  running=$(awk '{ n = split($1, p, "-"); s += p[n] } END { print s + 0 }' <<<"$running")
  ((running + nodes * 2 <= 8)) || problem "the trial's 8 running vCPUs: $running run now, the run needs $((nodes * 2))"
  # the regional CPU and address quota
  left=$(gcloud compute regions describe "${zone%-*}" --project "$project" --format=json 2>/dev/null |
    jq -r '[.quotas[] | select(.metric == "CPUS")][0] | (.limit - .usage)')
  [[ ${left%.*} -ge $((nodes * 2)) ]] 2>/dev/null || problem "regional CPU quota has ${left:-unknown} left"
  ok "GCP: $running vCPUs running, the run needs $((nodes * 2))"
  # leftovers, an e2e cluster, an unattached claim disk, an e2e service account or any forwarding rule in the trial project
  local left_over
  left_over=$(e2e_read '' gcloud container clusters list --project "$project" --filter='name~^setdrift-e2e-gke OR name~^sd-gcp-auto-' --format='value(name)') ||
    problem "couldnt list the clusters, GKE e2e clusters may be left and billing"
  [[ -z $left_over ]] || problem "GKE e2e clusters are left: $left_over"
  left_over=$(e2e_read '' gcloud compute disks list --project "$project" --filter='name~^pvc-' --format='value(name,users.len())') ||
    problem "couldnt list the disks, claim disks may be left and billing"
  left_over=$(awk '$1 != "" && ($2 == "" || $2 == 0) {print $1}' <<<"$left_over")
  [[ -z $left_over ]] || problem "unattached claim disks are left: $(tr '\n' ' ' <<<"$left_over")"
  left_over=$(e2e_read '' gcloud iam service-accounts list --project "$project" --filter='email~^sd-e2e-' --format='value(email)') ||
    problem "couldnt list the service accounts, e2e service accounts may be left"
  [[ -z $left_over ]] || problem "e2e service accounts are left: $(tr '\n' ' ' <<<"$left_over")"
  left_over=$(e2e_read '' gcloud compute forwarding-rules list --project "$project" --format='value(name)') ||
    problem "couldnt list the forwarding rules, load balancers may be left and billing"
  [[ -z $left_over ]] || problem "forwarding rules are left: $(tr '\n' ' ' <<<"$left_over")"
  ok "GCP checked"
}

# eks checks the AWS side, the login and its life, the reaper, VPC and address limits and leftovers
eks() {
  local region=${E2E_REGION:-${AWS_REGION:-us-east-2}} expiry vpcs eips left_over
  aws sts get-caller-identity >/dev/null 2>&1 || { problem "the AWS login doesnt work, check AWS_PROFILE"; return; }
  # a session with an expiry must outlast the run, about 2 hours with restore
  # credentials from aws login last minutes and refresh on their own for hours, so only other sessions are checked
  expiry=""
  if ! grep -qE '^ *access_key .* login ' <<<"$(aws configure list 2>/dev/null)"; then
    expiry=$(aws configure export-credentials --format process 2>/dev/null | jq -r '.Expiration // empty' || true)
  fi
  if [[ -n $expiry ]]; then
    local ends
    ends=$(date -u -d "$expiry" +%s 2>/dev/null || date -j -u -f %Y-%m-%dT%H:%M:%S "${expiry%%[+Z.]*}" +%s)
    (( ends - $(date +%s) > 7200 )) || problem "the AWS session ends at $expiry, under 2 hours from now"
  fi
  [[ $(aws cloudformation describe-stacks --region "$region" --stack-name setdrift-reaper --query 'Stacks[0].StackStatus' --output text 2>/dev/null) == *COMPLETE ]] ||
    problem "the EKS reaper isnt deployed in $region, run make e2e-setup"
  # each EKS stack takes a VPC and an Elastic IP, 5 of each per region by default
  vpcs=$(e2e_read '' aws ec2 describe-vpcs --region "$region" --query 'length(Vpcs)' --output text) || { problem "couldnt count the VPCs of $region"; vpcs=0; }
  eips=$(e2e_read '' aws ec2 describe-addresses --region "$region" --query 'length(Addresses)' --output text) || { problem "couldnt count the Elastic IPs of $region"; eips=0; }
  ((vpcs <= 3)) || problem "$vpcs VPCs in $region, a run with restore needs 2 of the 5 allowed"
  ((eips <= 3)) || problem "$eips Elastic IPs in $region, a run with restore needs 2 of the 5 allowed"
  ok "AWS: $vpcs VPCs and $eips Elastic IPs in $region"
  # leftovers, a failed stack, an unattached claim volume of an e2e cluster, or an EKS cluster security group with no cluster
  left_over=$(e2e_read '' aws cloudformation list-stacks --region "$region" --stack-status-filter DELETE_FAILED ROLLBACK_COMPLETE ROLLBACK_FAILED CREATE_FAILED \
    --query "StackSummaries[?starts_with(StackName, 'setdrift-e2e') || starts_with(StackName, 'eksctl-setdrift')].StackName" --output text) ||
    problem "couldnt list the stacks of $region, failed stacks may be left and billing"
  [[ -z $left_over || $left_over == None ]] || problem "failed stacks are left: $left_over"
  left_over=$(e2e_read '' aws ec2 describe-volumes --region "$region" --filters Name=status,Values=available --query 'Volumes[?Tags[?(Key==`KubernetesCluster` || Key==`eks:eks-cluster-name`) && starts_with(Value, `setdrift`)]].VolumeId' --output text) ||
    problem "couldnt list the volumes of $region, claim volumes may be left and billing"
  [[ -z $left_over || $left_over == None ]] || problem "unattached claim volumes are left: $left_over"
  local clusters sg groups_of
  clusters=$(e2e_read '' aws eks list-clusters --region "$region" --query 'clusters' --output text) ||
    problem "couldnt list the EKS clusters of $region, one may be left and billing"
  groups_of=$(e2e_read '' aws ec2 describe-security-groups --region "$region" --filters 'Name=group-name,Values=eks-cluster-sg-setdrift*' --query 'SecurityGroups[].Tags[?Key==`aws:eks:cluster-name`].Value[]' --output text) ||
    problem "couldnt list the security groups of $region, cluster security groups may be left"
  for sg in $groups_of; do
    grep -qw "$sg" <<<"$clusters" || problem "the cluster security group of $sg is left with no cluster"
  done
  ok "AWS checked"
}

wants aks && aks
wants gke && gke
wants eks && eks

# checking if anything was found, if so the run stops before spending
if ((problems > 0)); then
  say "preflight found $problems problems, nothing was created"
  exit 1
fi
say "preflight passed for $which"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
