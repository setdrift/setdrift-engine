#!/usr/bin/env bash
# runs the AKS e2e, creating a small AKS cluster in the resource group setdrift-e2e-testing-rg and running the shared checks in cloud-run.sh
# the group stays between runs, only what a run makes in it comes and goes, since the SetDrift platform runs in the same subscription
# each run has an id, and everything it makes carries it in the tag setdrift-e2e-run and in its name, with the node resource group setdrift-e2e-node-<id>
# it deletes what it made when the run ends, however it ends, passed, failed, or stopped with ctrl-c
# every delete goes through guard_delete in azure-guard.sh, which refuses anything this run didnt make, so nothing else in the subscription is touched
# Azure bills by the minute, so the run leaves no resource running
# the reaper of the guardrails in guardrails/azure is only a backstop for a run that crashed before it could clean up
#
#   aks.sh            create, test, delete
#
# AZURE_SUBSCRIPTION is required, the SetDrift subscription, whose name must contain setdrift
# the group setdrift-e2e-testing-rg must exist, tagged setdrift-e2e-rg=true, see guardrails/README.md
# AKS_NETWORK_POLICY is unset by default, cilium, calico or azure turns network policy enforcement on
# E2E_STEPS names a file of steps to run instead of the shared checks, its steps_run is called with the cluster up, see translate.sh
# LOCATION defaults to eastus
# AKS_VM_SIZE defaults to Standard_D2as_v7, 2 vCPUs and 8 GiB, enough for Argo CD, Flux and External Secrets Operator on one node
set -euo pipefail

# reading the settings and naming the id, cluster, context, identity and node resource group of this run
# the id is the time and a random suffix, so two runs started in the same second still differ
here=$(cd "$(dirname "$0")" && pwd)
sub=${AZURE_SUBSCRIPTION:?set AZURE_SUBSCRIPTION to the SetDrift subscription id or name}
location=${LOCATION:-eastus}
size=${AKS_VM_SIZE:-Standard_D2as_v7}
run=$(date -u +%Y%m%d%H%M%S)$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')
name=setdrift-e2e-aks-$run
context=$name
identity=sd-e2e-orders-$run
node_rg=setdrift-e2e-node-$run
cloud=azure
distribution=aks
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig
# sourcing cloud-run.sh for say, check, field and cloud_run, and azure-guard.sh for e2e_group and guard_delete
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"
# shellcheck source=azure-guard.sh
source "$here/azure-guard.sh"
rg=$e2e_group
# the tags of everything the run makes, the run id for the guard and the reaper, and the age the reaper reads
tags=(setdrift-e2e-run="$run" created-at="$(date -u +%Y-%m-%dT%H:%M:%SZ)" ttl-hours=1)

# selecting the subscription and checking its name contains setdrift, if not the run stops before creating anything
az account set --subscription "$sub"
account=$(az account show --query id -o tsv)
[[ $(az account show --query name -o tsv | tr '[:upper:]' '[:lower:]') == *setdrift* ]] ||
  { say "the subscription is not the SetDrift test subscription"; exit 1; }
# the ids of what the run makes, known before it makes them, so cleanup finds them even when the run stops partway
cluster_id=/subscriptions/$account/resourceGroups/$rg/providers/Microsoft.ContainerService/managedClusters/$name
identity_id=/subscriptions/$account/resourceGroups/$rg/providers/Microsoft.ManagedIdentity/userAssignedIdentities/$identity
# the id of the role assignment before_export makes, recorded so cleanup deletes it
assignment=
# checking the e2e group exists and carries its tag, if not the run stops before creating anything
[[ $(az group show --name "$rg" --query 'tags."setdrift-e2e-rg"' -o tsv 2>/dev/null) == true ]] ||
  { say "resource group $rg is missing or not tagged setdrift-e2e-rg=true, see test/e2e/guardrails/README.md"; exit 1; }

# registering the providers AKS uses, a new subscription has them unregistered, and registering is free and a no-op after the first time
for ns in Microsoft.ContainerService Microsoft.Compute Microsoft.Network Microsoft.Storage; do
  az provider register --namespace "$ns" --wait --output none
done

started=$(date +%s)
# cleanup takes the exit status of the run, deletes what the run made through guard_delete, then exits with that status
# the order is the role assignment, the identity with its federated credential, then the cluster, whose node resource group AKS deletes after it
# it runs however the run ends, so a failure or ctrl-c still leaves no cluster billing
cleanup() {
  local rc=$? principal ids a left
  trap - EXIT INT TERM
  say "deleting what run $run made in $rg"
  # finding the role assignments of the identity on the cluster, the recorded one and any made before a stop cut the recording short
  ids=$assignment
  principal=$(az identity show --ids "$identity_id" --query principalId -o tsv 2>/dev/null || true)
  if [[ -n $principal ]]; then
    ids="$ids $(az role assignment list --scope "$cluster_id" --query "[?principalId=='$principal'].id" -o tsv 2>/dev/null || true)"
  fi
  # the ids hold no spaces, so splitting them on whitespace is safe
  # shellcheck disable=SC2086
  for a in $(printf '%s\n' $ids | sort -u); do
    guard_delete role-assignment "$a" || say "WARNING: role assignment $a was not deleted"
  done
  guard_delete resource "$identity_id" || say "WARNING: identity $identity was not deleted"
  guard_delete resource "$cluster_id" || say "WARNING: cluster $name was not deleted"
  # AKS deletes the node resource group on its own as the cluster goes, so this waits up to ten minutes for it
  for _ in $(seq 60); do
    [[ $(az group exists --name "$node_rg") == false ]] && break
    sleep 10
  done
  # checking if the node resource group is still there, if so guard_delete deletes it, since the cluster of this run manages it
  if [[ $(az group exists --name "$node_rg") == true ]]; then
    guard_delete node-group "$node_rg" || say "WARNING: node resource group $node_rg was not deleted"
  fi
  # checking if anything still carries the run id, if so the run warns with each id, the reaper deletes them within the hour
  left=$(az resource list --tag "setdrift-e2e-run=$run" --query '[].id' -o tsv 2>/dev/null || true)
  [[ $(az group exists --name "$node_rg") == true ]] && left="$left $node_rg"
  if [[ -n ${left//[[:space:]]/} ]]; then
    say "WARNING: still left from run $run, the reaper deletes these within the hour:"
    # shellcheck disable=SC2086
    printf '    %s\n' $left >&2
  else
    say "deleted; nothing of run $run is left, and $rg stays"
  fi
  say "the cluster existed for $(( ($(date +%s) - started) / 60 )) minutes"
  rm -rf "$work"
  exit "$rc"
}
# running cleanup on exit, ctrl-c or termination
trap cleanup EXIT INT TERM

policy=()
# checking if a network policy engine was asked for, if so its turned on, cilium needs the cilium dataplane of Azure
case ${AKS_NETWORK_POLICY:-} in
  "") ;;
  cilium) policy=(--network-dataplane cilium --network-policy cilium) ;;
  calico | azure) policy=(--network-policy "$AKS_NETWORK_POLICY") ;;
  *) say "AKS_NETWORK_POLICY must be cilium, calico or azure"; exit 1 ;;
esac
say "creating AKS cluster $name: free tier, one $size node, Azure CNI overlay${AKS_NETWORK_POLICY:+, network policy $AKS_NETWORK_POLICY}"
# creating the cluster on the free tier with one node and Azure CNI overlay, with the OIDC issuer and workload identity before_export uses
# its tagged with the run, and its node resource group gets a name of the run instead of the MC_... AKS would pick
az aks create --resource-group "$rg" --name "$name" --location "$location" --tier free \
  --tags "${tags[@]}" --node-resource-group "$node_rg" \
  --node-count 1 --node-vm-size "$size" --node-osdisk-size 30 \
  --network-plugin azure --network-plugin-mode overlay ${policy[@]+"${policy[@]}"} \
  --enable-oidc-issuer --enable-workload-identity --no-ssh-key --output none

# writing the credentials into the kubeconfig of the run under the context name
az aks get-credentials --resource-group "$rg" --name "$name" --file "$KUBECONFIG" --context "$context" --output none
say "cluster ready"

# running export with --cloud, which reads with the az login
# it finds the cluster from the nodes only when their group is AKS's MC_<group>_<cluster>_<location>, and this run names its own, so the cluster, group and location are given here
export_flags=(--cloud --cloud-cluster "$name" --cloud-resource-group "$rg" --cloud-location "$location")

# before_export takes the cluster of the run and makes what --cloud reads about workload identity, tagged with the run so cleanup and the reaper find it
# it makes a managed identity, a federated credential for the issuer of this cluster, a Reader role on the cluster, and a ServiceAccount naming it
# the role is scoped to the cluster, not the group, and its id is recorded for cleanup
before_export() {
  say "creating managed identity $identity with a federated credential and a role assignment"
  local issuer client principal
  issuer=$(az aks show -g "$rg" -n "$name" --query oidcIssuerProfile.issuerUrl -o tsv)
  az identity create -g "$rg" -n "$identity" --location "$location" --tags "${tags[@]}" --output none
  client=$(az identity show -g "$rg" -n "$identity" --query clientId -o tsv)
  principal=$(az identity show -g "$rg" -n "$identity" --query principalId -o tsv)
  az identity federated-credential create --name sd-e2e --identity-name "$identity" -g "$rg" \
    --issuer "$issuer" --subject system:serviceaccount:sd-identity:orders --audiences api://AzureADTokenExchange --output none
  assignment=$(az role assignment create --assignee-object-id "$principal" --assignee-principal-type ServicePrincipal --role Reader \
    --scope "$cluster_id" --query id -o tsv)
  # applied, not created, and retried: a fresh AKS Free tier api server sometimes times out a TLS handshake for a few seconds
  local try
  for try in 1 2 3 4 5; do
    kubectl --context "$context" apply -f - >/dev/null <<YAML && return 0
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
    echo "api server not answering (try $try of 5), retrying in 15s" >&2
    sleep 15
  done
  return 1
}

# cloud_checks takes the snapshot through field and checks what --cloud read from Azure and the AKS playbook it wrote, so a regression in either fails the run
cloud_checks() {
  local az='d["inventory"]["azure"]' mi='d["inventory"]["azure"]["managedIdentities"][0]' aks
  check "--cloud read the AKS cluster" test "$(field "$az[\"clusterName\"]")" = "$name"
  check "--cloud read workload identity on" test "$(field "$az.get(\"workloadIdentity\", False)")" = True
  # the shared fixtures give sd-apps/reports a placeholder client id, which --cloud rightly says no identity has
  check "--cloud said the placeholder identity isn't in the subscription" test "$(field "len([e for e in $az.get(\"errors\", []) if \"named by sd-apps/reports): not found\" in e])")" = 1
  check "--cloud read no other errors" test "$(field "len([e for e in $az.get(\"errors\", []) if \"named by sd-apps/reports)\" not in e])")" = 0
  check "--cloud found the identity the ServiceAccount names" test "$(field "$mi[\"name\"]")" = "$identity"
  check "--cloud read its federated credential" test "$(field "$mi[\"federatedCredentials\"][0][\"subject\"]")" = system:serviceaccount:sd-identity:orders
  check "--cloud read its role" test "$(field "$mi[\"roleAssignments\"][0][\"role\"]")" = Reader
  aks=$(ls -d "$work"/export/clusters/*/platform/azure/aks)/RESTORE.md
  check "the AKS playbook adds a federated credential" grep -q "az identity federated-credential create --name sd-e2e-\"\$DST_CLUSTER\" --identity-name $identity" "$aks"
}

# checking if steps were given in place of the shared checks, if so theyre run, the cleanup above deletes the cluster either way
if [[ -n ${E2E_STEPS:-} ]]; then
  # shellcheck source=/dev/null
  source "$E2E_STEPS"
  steps_run
else
  cloud_run
fi

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
