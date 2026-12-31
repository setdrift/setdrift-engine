#!/usr/bin/env bash
# runs the AKS e2e, creating a two-node Standard tier AKS cluster, or an AKS Automatic one, in the resource group setdrift-e2e-testing-rg and running the shared checks in cloud-run.sh
# the group stays between runs, only what a run makes in it comes and goes, since the SetDrift platform runs in the same subscription
# each run has an id, and everything it makes carries it in the tag setdrift-e2e-run and in its name, with the node resource group setdrift-e2e-node-<id>
# it deletes what it made when the run ends, however it ends, passed, failed, or stopped with ctrl-c
# every delete goes through guard_delete in azure-guard.sh, which refuses anything this run didnt make, so nothing else in the subscription is touched
# Azure bills by the minute, so the run leaves no resource running
# the reaper of the guardrails in guardrails/azure is only a backstop for a run that crashed before it could clean up
#
#   aks.sh            create, test, delete
#
# AZURE_SUBSCRIPTION is required, the SetDrift test subscription setdrift-mfs-sub, by id or name
# the group setdrift-e2e-testing-rg must exist, tagged setdrift-e2e-rg=true, see guardrails/README.md
# AKS_NETWORK_POLICY is unset by default, cilium, calico or azure turns network policy enforcement on
# E2E_STEPS names a file of steps to run instead of the shared checks, its steps_run is called with the cluster up, see translate.sh
# LOCATION defaults to eastus
# AKS_VM_SIZE defaults to Standard_D2as_v7, 2 vCPUs and 8 GiB, the one size the subscription's policy allows, and the shape every cloud uses
# AKS_NODE_COUNT defaults to 2, the same count every cloud uses, AKS_VERSION to the minor 1.36
# AKS_SKU=automatic creates an AKS Automatic cluster instead, sd-azure-auto-<run>-aks, always the Standard tier, with Entra sign-in, Azure RBAC and no local accounts
# node auto provisioning makes its nodes, so the run opens a NodePool of AKS_VM_SIZE only, capped at AKS_AUTO_CPU vCPUs (6, so at most 3 nodes),
# and caps AKS's own default NodePool at 0, since the subscription's policy denies the sizes it would pick
# AKS_NODE_COUNT and AKS_NETWORK_POLICY dont apply there, Automatic runs Cilium, and its lock is aks-automatic, so it can run beside a Standard run
# E2E_SKIP_PREFLIGHT=1 skips preflight.sh, for a run nested in matrix.sh that already ran it
set -euo pipefail

# reading the settings and naming the id, cluster, context, identity and node resource group of this run
# the id is the time and a random suffix, so two runs started in the same second still differ
here=$(cd "$(dirname "$0")" && pwd)
sub=${AZURE_SUBSCRIPTION:?set AZURE_SUBSCRIPTION to the SetDrift subscription id or name}
location=${LOCATION:-eastus}
size=${AKS_VM_SIZE:-Standard_D2as_v7}
nodes=${AKS_NODE_COUNT:-2}
version=${AKS_VERSION:-1.36}
sku=${AKS_SKU:-base}
[[ $sku == base || $sku == automatic ]] || { echo "AKS_SKU is base or automatic, not $sku" >&2; exit 2; }
auto_cpu=${AKS_AUTO_CPU:-6}
[[ $auto_cpu =~ ^[1-9][0-9]?$ ]] && ((auto_cpu <= 6)) || { echo "AKS_AUTO_CPU is a vCPU cap from 1 to 6, not $auto_cpu" >&2; exit 2; }
run=$(date -u +%Y%m%d%H%M%S)$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')
name=setdrift-e2e-aks-$run
kind=aks
# the naming schema of the owner, sd-<platform>-<purpose>-<resource_type>, with the run's id in the purpose so runs never meet
# the guard reads the run's tag and its node resource group setdrift-e2e-node-<run>, never the cluster's name, so both kinds keep those
if [[ $sku == automatic ]]; then
  name=sd-azure-auto-$run-aks
  kind="aks-automatic"
  nodes=0
fi
context=$name
identity=sd-e2e-orders-$run
node_rg=setdrift-e2e-node-$run
cloud=azure
distribution=aks
# sourcing cloud-run.sh for say, check, field and cloud_run, with e2e-lib.sh for retry, the gates and teardown, and azure-guard.sh for e2e_group and guard_delete
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"
# shellcheck source=azure-guard.sh
source "$here/azure-guard.sh"
rg=$e2e_group
e2e_ctx=$context
# the tags of everything the run makes, the run id for the guard and the reaper, and the age the reaper reads
tags=(setdrift-e2e-run="$run" created-at="$(date -u +%Y-%m-%dT%H:%M:%SZ)" ttl-hours="$(e2e_ttl_hours 3)")

# invoking preflight.sh, which checks tools, the build, the login, providers, the VM size policy, quota and leftovers for free, its defined in test/e2e/preflight.sh
[[ -n ${E2E_SKIP_PREFLIGHT:-} ]] || "$here/preflight.sh" aks
# what the run and its cleanup call, checked even when the preflight is skipped, then a deadline on every cloud call, an hour at most, which a create fits in
e2e_tools_ready az jq kubectl helm || exit 1
# Automatic has no local accounts, so kubectl signs in through kubelogin with the az login
[[ $sku == base ]] || e2e_tools_ready kubelogin || exit 1
e2e_bound_clis 3600
e2e_hold_ready
e2e_lock "$kind"
# claiming the cluster for the backstop with a heartbeat, so a held one isnt reported while the run lives, and a crashed run's is
e2e_claim "$run" azure "$name"
e2e_stay_awake
e2e_keep_dir "$kind"
say "run $run, its folder is $e2e_keep"

# reading the subscription and checking its name is setdrift-mfs-sub, if not the run stops before creating anything
# every az call names it with --subscription, so the az login's default subscription is never read or changed
got=$(retry az 120 -- az account show --subscription "$sub" --query '[id, name]' -o tsv)
account=$(sed -n 1p <<<"$got")
[[ $(sed -n 2p <<<"$got") == setdrift-mfs-sub ]] ||
  { say "the subscription is not setdrift-mfs-sub, the SetDrift test subscription"; exit 1; }
# the ids of what the run makes, known before it makes them, so cleanup finds them even when the run stops partway
cluster_id=/subscriptions/$account/resourceGroups/$rg/providers/Microsoft.ContainerService/managedClusters/$name
identity_id=/subscriptions/$account/resourceGroups/$rg/providers/Microsoft.ManagedIdentity/userAssignedIdentities/$identity
# the id of the role assignment before_export makes, recorded so cleanup deletes it
assignment=
# checking the e2e group exists and carries its tag, if not the run stops before creating anything
[[ $(retry az 120 -- az group show --subscription "$account" --name "$rg" --query 'tags."setdrift-e2e-rg"' -o tsv 2>/dev/null) == true ]] ||
  { say "resource group $rg is missing or not tagged setdrift-e2e-rg=true, see test/e2e/guardrails/README.md"; exit 1; }

# invoking e2e_build and e2e_fetch_inputs before the cluster exists, so a broken build or a failed download costs nothing, theyre defined in cloud-run.sh and e2e-lib.sh
e2e_build
e2e_fetch_inputs

# az_gone takes a resource id and succeeds when Azure says no such resource exists, a failed read isnt gone
az_gone() {
  local err
  err=$(az resource show --subscription "$account" --ids "$1" --query id -o tsv 2>&1 >/dev/null) && return 1
  grep -qE "$e2e_az_gone" <<<"$err"
}

# cluster_busy succeeds while the cluster is being created, updated or deleted, when Azure refuses a delete of it
cluster_busy() {
  local state rc=0
  state=$(e2e_read "$e2e_az_gone" az aks show --subscription "$account" -g "$rg" -n "$name" --query provisioningState -o tsv) || rc=$?
  ((rc != 3)) || return 1
  # a cluster that cant be read counts as busy
  ((rc == 0)) || return 0
  [[ $state =~ ^(Creating|Updating|Upgrading|Scaling|Starting|Stopping|Deleting)$ ]]
}

# cluster_idle succeeds when no operation runs on the cluster, or it cant be read
cluster_idle() { ! cluster_busy; }

# node_rg_gone succeeds when Azure says the node resource group of the run doesnt exist
node_rg_gone() { [[ $(az group exists --subscription "$account" --name "$node_rg" 2>/dev/null) == false ]]; }

# deleted takes a kind and a target for guard_delete and deletes it, trying 3 times a minute apart, since a delete can meet an operation still running
deleted() {
  local try
  for try in 1 2 3; do
    guard_delete "$1" "$2" && return 0
    ((try < 3)) && { say "delete of $2 failed (try $try of 3), again in 60s"; sleep 60; }
  done
  return 1
}

# diag_cloud prints the AKS view of the cluster and the activity log of the run's resources, for diag_dump
diag_cloud() {
  az aks show --subscription "$account" -g "$rg" -n "$name" --query '{state:provisioningState,power:powerState.code,version:currentKubernetesVersion,tier:sku.tier,pools:agentPoolProfiles[].{name:name,count:count,size:vmSize,state:provisioningState}}' -o json
  az monitor activity-log list --subscription "$account" --resource-group "$rg" --offset 3h --query "[?contains(resourceId, '$run')].{time:eventTimestamp,op:operationName.value,status:status.value,sub:subStatus.value}" -o table
}

# rbac_in_effect succeeds when the login may create, patch and delete every kind the run writes, cluster-wide
rbac_in_effect() {
  local verb kind
  for verb in create patch delete; do
    for kind in namespaces customresourcedefinitions.apiextensions.k8s.io clusterroles.rbac.authorization.k8s.io clusterrolebindings.rbac.authorization.k8s.io \
      nodepools.karpenter.sh aksnodeclasses.karpenter.azure.com deployments.apps statefulsets.apps daemonsets.apps jobs.batch pods services \
      configmaps secrets serviceaccounts persistentvolumeclaims networkpolicies.networking.k8s.io ingresses.networking.k8s.io; do
      [[ $(kubectl --context "$context" auth can-i "$verb" "$kind" --all-namespaces 2>/dev/null) == yes ]] || return 1
    done
  done
}

# open_pool makes the run's NodePool of Automatic, only $size, capped at auto_cpu vCPUs on a node class of Ubuntu with 30 GB disks,
# and caps AKS's own default NodePool at 0, so every node node auto provisioning adds is one of the run's
# the subscription's policy allows only Standard_D2as_v7 and Standard_D4als_v7, so node auto provisioning is never left to pick
# a cap is a limit, not a count, nodes come only for pods that need them, and the system nodes AKS runs for the cluster are outside it
open_pool() {
  kc apply -f - >/dev/null <<YAML
apiVersion: karpenter.azure.com/v1beta1
kind: AKSNodeClass
metadata:
  name: setdrift-e2e
spec:
  imageFamily: Ubuntu
  osDiskSizeGB: 30
---
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: setdrift-e2e
spec:
  limits:
    cpu: "$auto_cpu"
  template:
    spec:
      nodeClassRef:
        group: karpenter.azure.com
        kind: AKSNodeClass
        name: setdrift-e2e
      requirements:
        - key: karpenter.azure.com/sku-name
          operator: In
          values: [$size]
        - key: karpenter.sh/capacity-type
          operator: In
          values: [on-demand]
YAML
  # checking if AKS made its default NodePool, if so its capped at 0 so it never adds a node
  if kc get nodepool default >/dev/null 2>&1; then
    kc patch nodepool default --type merge -p '{"spec":{"limits":{"cpu":"0"}}}' >/dev/null
  fi
}

started=$(date +%s)
created=""
# set once the footprint begins, so cleanup ends it only then
footprint_ready=""
# cleanup takes the exit status of the run, deletes what the run made through guard_delete, then exits with that status
# it writes diagnostics when a phase failed, keeps a cluster that showed ready up 15 minutes, and snapshots it before deleting anything
# the order is the role assignment, the identity with its federated credential, then the cluster, whose node resource group AKS deletes after it
# it runs however the run ends, so a failure or ctrl-c still leaves no cluster billing
cleanup() {
  local rc=$? principal ids found unread="" a left="" id
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  e2e_unhold
  # checking if a phase failed on a live cluster, if so its diagnostics are written before anything changes
  if ((rc != 0)) && [[ -n ${e2e_phase:-} ]]; then diag_dump "$e2e_phase"; fi
  # checking if the footprint began, if so its measured before the minimum uptime and teardown, and a budget breach fails a run that passed
  if [[ -n $footprint_ready ]]; then footprint_end || { ((rc != 0)) || rc=1; }; fi
  # checking if the cluster was asked for, if so it gets its minimum uptime and teardown snapshot
  if [[ -n $created ]]; then
    e2e_min_uptime
    e2e_snapshot
  fi
  say "deleting what run $run made in $rg"
  # checking if the steps made something of their own, like split-steps.sh's registry, if so it goes first, while the cluster that uses it is still there
  if declare -F steps_cleanup >/dev/null; then steps_cleanup || left="$left"$'\n'"what the steps of $E2E_STEPS made, see the warnings above"; fi
  # finding the role assignments of the identity on the cluster, the recorded one and any made before a stop cut the recording short
  ids=$assignment
  # a failed read isnt no assignments, the identity then stays so they can still be found by it, and the run fails
  if ! az_gone "$identity_id"; then
    if principal=$(retry az 120 -- az identity show --subscription "$account" --ids "$identity_id" --query principalId -o tsv) && [[ -n $principal ]] &&
      found=$(retry az 120 -- az role assignment list --subscription "$account" --scope "$cluster_id" --query "[?principalId=='$principal'].id" -o tsv); then
      ids="$ids"$'\n'"$found"
    else
      say "WARNING: couldn't list the role assignments of identity $identity, so it stays"
      unread=1
    fi
  fi
  # splitting the ids on newlines only, never on spaces
  while IFS= read -r a; do
    [[ -n $a ]] || continue
    deleted role-assignment "$a" || say "WARNING: role assignment $a was not deleted"
  done < <(printf '%s\n' "$ids" | sort -u)
  [[ -n $unread ]] || deleted resource "$identity_id" || say "WARNING: identity $identity was not deleted"
  # checking if the cluster was asked for, if so its delete waits out any operation still running on it, up to 15 minutes
  if [[ -n $created ]]; then
    e2e_wait_until 900 "the cluster's running operation ending" cluster_idle ||
      say "the cluster is still busy, deleting anyway"
    deleted resource "$cluster_id" || say "WARNING: cluster $name was not deleted"
    # deleting the node resource group only once the cluster is confirmed gone, since a live cluster still uses it
    if e2e_wait_until 600 "the cluster gone" az_gone "$cluster_id"; then
      # AKS deletes the node resource group on its own as the cluster goes, so this waits up to ten minutes for it
      e2e_wait_until 600 "the node resource group gone" node_rg_gone ||
        deleted node-group "$node_rg" || say "WARNING: node resource group $node_rg was not deleted"
    fi
  fi
  # proving each id the run knows is gone, read by id for up to 3 minutes, since the tag index lags a delete by minutes
  for id in "$cluster_id" "$identity_id"; do
    e2e_wait_until 180 "$id gone" az_gone "$id" || left="$left"$'\n'"$id"
  done
  node_rg_gone || left="$left"$'\n'"$node_rg"
  # checking if anything of the run is left, if so the run warns with each id, the reaper deletes them once their 3-hour time to live is up
  if [[ -n ${left//[[:space:]]/} ]]; then
    say "WARNING: still left from run $run, the reaper deletes these once their 3-hour time to live is up:"
    printf '%s\n' "$left" | sed '/^$/d; s/^/    /' >&2
    ((rc != 0)) || rc=1
  else
    say "deleted; nothing of run $run is left, and $rg stays"
  fi
  say "the run took $(( ($(date +%s) - started) / 60 )) minutes, its folder is $e2e_keep"
  e2e_unclaim
  e2e_unlock
  rm -rf "$work"
  exit "$rc"
}
# running cleanup on exit, ctrl-c or termination
e2e_traps cleanup
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig

if [[ $sku == automatic ]]; then
  [[ -z ${AKS_NETWORK_POLICY:-} ]] || { say "AKS_NETWORK_POLICY doesnt apply to Automatic, which runs Cilium"; exit 1; }
  say "creating AKS Automatic cluster $name: Standard tier, Kubernetes $version, nodes by node auto provisioning, $size only up to $auto_cpu vCPUs"
  # Automatic sets the rest itself, Entra sign-in with Azure RBAC, workload identity and the OIDC issuer, CNI overlay with Cilium, and the stable upgrade channel
  # its tagged with the run, and its node resource group gets a name of the run, as on Standard, so the guard and cleanup find it
  # a failed create isnt retried, and cleanup deletes the half-made cluster through the guard
  created=1
  phase create az aks create --subscription "$account" --resource-group "$rg" --name "$name" --location "$location" --sku automatic \
    --kubernetes-version "$version" --tags "${tags[@]}" --node-resource-group "$node_rg" --no-ssh-key --output none
else
  policy=()
  # checking if a network policy engine was asked for, if so its turned on, cilium needs the cilium dataplane of Azure
  case ${AKS_NETWORK_POLICY:-} in
    "") ;;
    cilium) policy=(--network-dataplane cilium --network-policy cilium) ;;
    calico | azure) policy=(--network-policy "$AKS_NETWORK_POLICY") ;;
    *) say "AKS_NETWORK_POLICY must be cilium, calico or azure"; exit 1 ;;
  esac
  say "creating AKS cluster $name: Standard tier, Kubernetes $version, $nodes $size nodes, Azure CNI overlay${AKS_NETWORK_POLICY:+, network policy $AKS_NETWORK_POLICY}"
  # creating the cluster on the Standard tier, whose control plane scales with load, with the same node shape as every other cloud
  # it has Azure CNI overlay, the OIDC issuer and workload identity before_export uses, and no upgrades of either kind during its short life
  # its tagged with the run, and its node resource group gets a name of the run instead of the MC_... AKS would pick
  # a failed create isnt retried, quota, policy and stockout dont pass on a second try, and cleanup deletes the half-made cluster through the guard
  created=1
  phase create az aks create --subscription "$account" --resource-group "$rg" --name "$name" --location "$location" --tier standard \
    --kubernetes-version "$version" --auto-upgrade-channel none --node-os-upgrade-channel None \
    --tags "${tags[@]}" --node-resource-group "$node_rg" \
    --node-count "$nodes" --node-vm-size "$size" --node-osdisk-size 30 \
    --network-plugin azure --network-plugin-mode overlay ${policy[@]+"${policy[@]}"} \
    --enable-oidc-issuer --enable-workload-identity --no-ssh-key --output none
fi

# writing the credentials into the kubeconfig of the run under the context name
retry az 300 -- az aks get-credentials --subscription "$account" --resource-group "$rg" --name "$name" --file "$KUBECONFIG" --context "$context" --output none
if [[ $sku == automatic ]]; then
  # local accounts are off, so the kubeconfig gets its Entra token from the az login through kubelogin each time
  kubelogin convert-kubeconfig -l azurecli --kubeconfig "$KUBECONFIG"
  # the cluster admin role az gives the creator reaches the API unevenly, one kind can be allowed minutes before another (article 2, 2026-12-28)
  phase rbac e2e_wait_until 600 "the cluster admin role in effect for every kind the run writes" rbac_in_effect
  phase pool open_pool
fi
phase ready gate_cluster_ready "$context" "$nodes"
# measuring SetDrift's footprint from here to the end of the run, see footprint.sh
# set first, so a begin stopped partway still gets its end, which passes with no footprint and stops any sampler it started
footprint_ready=1
footprint_begin

# running export with --cloud, which reads with the az login
# it finds the cluster from the nodes only when their group is AKS's MC_<group>_<cluster>_<location>, and this run names its own, so the cluster, group and location are given here
export_flags=(--cloud --cloud-cluster "$name" --cloud-resource-group "$rg" --cloud-location "$location")

# grant_visible succeeds when Azure shows the identity's role assignment on the cluster and its federated credential, which export --cloud reads
grant_visible() {
  [[ -n $(az role assignment list --subscription "$account" --scope "$cluster_id" --assignee-object-id "$1" --query '[0].id' -o tsv 2>/dev/null) ]] &&
    az identity federated-credential show --subscription "$account" --name sd-e2e --identity-name "$identity" -g "$rg" --query name -o tsv >/dev/null 2>&1
}

# before_export takes the cluster of the run and makes what --cloud reads about workload identity, tagged with the run so cleanup and the reaper find it
# it makes a managed identity, a federated credential for the issuer of this cluster, a Reader role on the cluster, and a ServiceAccount naming it
# the role is scoped to the cluster, not the group, and its id is recorded for cleanup
# every step is repeatable, and it waits until Azure shows the grant, since reads lag writes
before_export() {
  say "creating managed identity $identity with a federated credential and a role assignment"
  local issuer client principal
  issuer=$(retry az 300 -- az aks show --subscription "$account" -g "$rg" -n "$name" --query oidcIssuerProfile.issuerUrl -o tsv)
  retry az 300 -- az identity create --subscription "$account" -g "$rg" -n "$identity" --location "$location" --tags "${tags[@]}" --output none
  client=$(retry az 300 -- az identity show --subscription "$account" -g "$rg" -n "$identity" --query clientId -o tsv)
  principal=$(retry az 300 -- az identity show --subscription "$account" -g "$rg" -n "$identity" --query principalId -o tsv)
  retry az 300 -- az identity federated-credential create --subscription "$account" --name sd-e2e --identity-name "$identity" -g "$rg" \
    --issuer "$issuer" --subject system:serviceaccount:sd-identity:orders --audiences api://AzureADTokenExchange --output none
  # reading the assignment first and making it only when missing, since a create that timed out after it worked fails as a conflict when made again
  assignment=$(retry az 300 -- az role assignment list --subscription "$account" --scope "$cluster_id" --assignee-object-id "$principal" --role Reader --query '[0].id' -o tsv)
  if [[ -z $assignment ]]; then
    assignment=$(retry az 300 -- az role assignment create --subscription "$account" --assignee-object-id "$principal" --assignee-principal-type ServicePrincipal --role Reader \
      --scope "$cluster_id" --query id -o tsv)
  fi
  e2e_wait_until 300 "the role assignment and federated credential visible to Azure reads" grant_visible "$principal"
  # applied, not created, and retried on transient API errors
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
    azure.workload.identity/client-id: "$client"
YAML
}

# cloud_checks takes the snapshot through field and checks what --cloud read from Azure and the AKS playbook it wrote, so a regression in either fails the run
cloud_checks() {
  local az='d["inventory"]["azure"]' mi='d["inventory"]["azure"]["managedIdentities"][0]' aks
  check "--cloud read the AKS cluster" test "$(field "$az[\"clusterName\"]")" = "$name"
  # checking if the run is on Automatic, if so the cluster must be on the Standard tier, which Automatic always is
  [[ $sku == base ]] || check "--cloud read the Standard tier" test "$(field "$az.get(\"skuTier\", \"\")")" = Standard
  check "--cloud read workload identity on" test "$(field "$az.get(\"workloadIdentity\", False)")" = True
  # the shared fixtures give sd-apps/reports a placeholder client id, which --cloud rightly says no identity has
  check "--cloud said the placeholder identity isn't in the subscription" test "$(field "len([e for e in $az.get(\"errors\", []) if \"named by sd-apps/reports): not found\" in e])")" = 1
  check "--cloud read no other errors" test "$(field "len([e for e in $az.get(\"errors\", []) if \"named by sd-apps/reports)\" not in e])")" = 0
  check "--cloud found the identity the ServiceAccount names" test "$(field "$mi[\"name\"]")" = "$identity"
  check "--cloud read its federated credential" test "$(field "$mi[\"federatedCredentials\"][0][\"subject\"]")" = system:serviceaccount:sd-identity:orders
  check "--cloud read its role" test "$(field "$mi[\"roleAssignments\"][0][\"role\"]")" = Reader
  aks=$(first_of "$work/export/clusters/*/platform/azure/aks")/RESTORE.md
  check "the AKS playbook adds a federated credential" grep -q "az identity federated-credential create --name sd-e2e-\"\$DST_CLUSTER\" --identity-name $identity" "$aks"
}

# checking if steps were given in place of the shared checks, if so theyre run, the cleanup above deletes the cluster either way
if [[ -n ${E2E_STEPS:-} ]]; then
  # shellcheck source=/dev/null
  source "$E2E_STEPS"
  steps_run
else
  # cloud_run runs as a plain command, so set -e stays on inside it and a failed phase ends the run, and a failed run is never held
  cloud_run
  # only the Automatic cluster is held, its kubeconfig holds no credential, a Standard one's holds a client key
  [[ $sku == base ]] || e2e_hold AZURE_AKS_AUTOMATIC
fi
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
