#!/usr/bin/env bash
# runs the AKS e2e, creating a small AKS cluster in a resource group of its own and running the shared checks in cloud-run.sh
# it deletes the resource group when the run ends, however it ends, passed, failed, or stopped with ctrl-c
# Azure bills by the minute and out of pocket, so the run leaves no resource running
# the reaper of the guardrails in guardrails/azure is only a backstop for a run that crashed before it could clean up
#
#   aks.sh            create, test, delete
#
# AZURE_SUBSCRIPTION is required, the setdrift-e2e subscription
# AKS_NETWORK_POLICY is unset by default, cilium, calico or azure turns network policy enforcement on
# E2E_STEPS names a file of steps to run instead of the shared checks, its steps_run is called with the cluster up, see translate.sh
# LOCATION defaults to eastus
# AKS_VM_SIZE defaults to Standard_D2as_v7, 2 vCPUs and 8 GiB, enough for Argo CD, Flux and External Secrets Operator on one node
set -euo pipefail

# reading the settings and naming the resource group, cluster and context of this run
here=$(cd "$(dirname "$0")" && pwd)
sub=${AZURE_SUBSCRIPTION:?set AZURE_SUBSCRIPTION to the setdrift-e2e subscription id}
location=${LOCATION:-eastus}
size=${AKS_VM_SIZE:-Standard_D2as_v7}
stamp=$(date -u +%Y%m%d%H%M%S)
rg=setdrift-e2e-aks-$stamp
name=setdrift-e2e-aks
context=$name
cloud=azure
distribution=aks
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig
# sourcing cloud-run.sh for say, check, field and cloud_run
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"

# selecting the subscription and checking its name contains setdrift, if not the run stops before creating anything
az account set --subscription "$sub"
account=$(az account show --query id -o tsv)
[[ $(az account show --query name -o tsv | tr '[:upper:]' '[:lower:]') == *setdrift* ]] ||
  { say "the subscription is not the SetDrift test subscription"; exit 1; }

# registering the providers AKS uses, a new subscription has them unregistered, and registering is free and a no-op after the first time
for ns in Microsoft.ContainerService Microsoft.Compute Microsoft.Network Microsoft.Storage; do
  az provider register --namespace "$ns" --wait --output none
done

started=$(date +%s)
# cleanup takes the exit status of the run, deletes the resource group, waits for the node resource group AKS made, then exits with that status
# it runs however the run ends, so a failure or ctrl-c still leaves no cluster billing
cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  say "deleting resource group $rg, and with it the cluster and its node resource group"
  az group delete --name "$rg" --yes --output none 2>/dev/null || true
  # AKS deletes the node resource group it made, MC_..., on its own a little after, so this waits up to ten minutes for it
  local node_rg=MC_${rg}_${name}_${location}
  for _ in $(seq 60); do
    [[ $(az group exists --name "$node_rg") == false ]] && break
    sleep 10
  done
  # checking if both groups are gone, if so the run says so, otherwise it warns with the command to delete them
  [[ $(az group exists --name "$rg") == false && $(az group exists --name "$node_rg") == false ]] &&
    say "deleted; nothing is left running" || say "WARNING: $rg or $node_rg still exists, delete it: az group delete --name <it> --yes"
  say "the cluster existed for $(( ($(date +%s) - started) / 60 )) minutes"
  rm -rf "$work"
  exit "$rc"
}
# running cleanup on exit, ctrl-c or termination
trap cleanup EXIT INT TERM

# creating the resource group with the tags the reaper reads, a backstop for when cleanup never runs
say "resource group $rg, tagged for the reaper as a backstop"
az group create --name "$rg" --location "$location" --output none \
  --tags setdrift-e2e=true created-at="$(date -u +%Y-%m-%dT%H:%M:%SZ)" ttl-hours=1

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
az aks create --resource-group "$rg" --name "$name" --location "$location" --tier free \
  --node-count 1 --node-vm-size "$size" --node-osdisk-size 30 \
  --network-plugin azure --network-plugin-mode overlay ${policy[@]+"${policy[@]}"} \
  --enable-oidc-issuer --enable-workload-identity --no-ssh-key --output none

# writing the credentials into the kubeconfig of the run under the context name
az aks get-credentials --resource-group "$rg" --name "$name" --file "$KUBECONFIG" --context "$context" --output none
say "cluster ready"

# running export with --cloud, which reads with the az login and finds the cluster from the context and the nodes, so it needs no other flags
export_flags=(--cloud)
# naming the managed identity before_export creates
identity=sd-e2e-orders

# before_export takes the cluster of the run and makes what --cloud reads about workload identity, all in the resource group of the run so its deleted with it
# it makes a managed identity, a federated credential for the issuer of this cluster, a Reader role on the group, and a ServiceAccount naming it
before_export() {
  say "creating managed identity $identity with a federated credential and a role assignment"
  local issuer client principal
  issuer=$(az aks show -g "$rg" -n "$name" --query oidcIssuerProfile.issuerUrl -o tsv)
  az identity create -g "$rg" -n "$identity" --location "$location" --output none
  client=$(az identity show -g "$rg" -n "$identity" --query clientId -o tsv)
  principal=$(az identity show -g "$rg" -n "$identity" --query principalId -o tsv)
  az identity federated-credential create --name sd-e2e --identity-name "$identity" -g "$rg" \
    --issuer "$issuer" --subject system:serviceaccount:sd-identity:orders --audiences api://AzureADTokenExchange --output none
  az role assignment create --assignee-object-id "$principal" --assignee-principal-type ServicePrincipal --role Reader \
    --scope "$(az group show -n "$rg" --query id -o tsv)" --output none
  kubectl --context "$context" create namespace sd-identity >/dev/null
  kubectl --context "$context" -n sd-identity create serviceaccount orders >/dev/null
  kubectl --context "$context" -n sd-identity annotate serviceaccount orders azure.workload.identity/client-id="$client" >/dev/null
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
