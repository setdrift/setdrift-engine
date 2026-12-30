#!/usr/bin/env bash
# holds the Azure steps of fixture.sh, sourced once fx_config azure has named the fixture, setdrift-fixture in setdrift-fixtures-rg
# the fixture is only read, every az aks call on it passes guard_aks_op, so a run never stops, changes or deletes it
# what --cloud reads about workload identity is made for the run in setdrift-e2e-testing-rg, tagged with the run, as aks.sh does,
# with its Reader role scoped to the test identity itself, so the run writes nothing in the fixture's group
# every delete goes through guard_delete in azure-guard.sh
#
# fixture.sh sets run, name and context first

# shellcheck source=azure-guard.sh
source "$here/azure-guard.sh"
# the fixture as the guard names it, the node resource group read from the cluster in fixture_login
fixture_name=$fx_cluster
fixture_rg=$fx_rg
fixture_node_rg=""
identity=sd-e2e-orders-$run
tags=(setdrift-e2e-run="$run" created-at="$(date -u +%Y-%m-%dT%H:%M:%SZ)" ttl-hours=3)
account=""
identity_id=""

# fx_aks takes an az aks verb and its flags and runs it on the fixture, refused by guard_aks_op unless its a read
fx_aks() {
  local verb=$1
  shift
  guard_aks_op "$verb" "$fx_cluster" "$fx_rg" || return 1
  az aks "$verb" --subscription "$account" --resource-group "$fx_rg" --name "$fx_cluster" "$@"
}

# fixture_login reads the subscription and checks its setdrift-mfs-sub, checks the e2e group, and reads the fixture's location and node resource group
fixture_login() {
  local got location proof
  got=$(retry az 120 -- az account show --subscription "$fx_sub" --query '[id, name]' -o tsv)
  account=$(sed -n 1p <<<"$got")
  [[ $(sed -n 2p <<<"$got") == setdrift-mfs-sub ]] || { say "the subscription is not setdrift-mfs-sub, the SetDrift subscription"; return 1; }
  [[ $(retry az 120 -- az group show --subscription "$account" --name "$e2e_group" --query 'tags."setdrift-e2e-rg"' -o tsv 2>/dev/null) == true ]] ||
    { say "resource group $e2e_group is missing or not tagged setdrift-e2e-rg=true, see test/e2e/guardrails/README.md"; return 1; }
  location=$(retry az 120 -- fx_aks show --query location -o tsv)
  # the node resource group is read from the cluster and proven to be the one AKS manages for it, never guessed from a pattern
  proof=$(retry az 120 -- guard_node_rg_proof "$account" "$fx_rg" "$fx_cluster" refuse) || { say "couldn't prove the node resource group of $fx_cluster"; return 1; }
  fixture_node_rg=$(sed -n 2p <<<"$proof")
  identity_id=/subscriptions/$account/resourceGroups/$e2e_group/providers/Microsoft.ManagedIdentity/userAssignedIdentities/$identity
  # export_flags is read by cloud_run in cloud-run.sh
  # shellcheck disable=SC2034
  export_flags=(--cloud --cloud-cluster "$fx_cluster" --cloud-resource-group "$fx_rg" --cloud-location "$location")
  say "the fixture's node resource group is $fixture_node_rg, the run's resources there are deleted only through the guard"
}

# grant_visible succeeds when Azure shows the identity's role assignment and its federated credential, which export --cloud reads
grant_visible() {
  [[ -n $(az role assignment list --subscription "$account" --scope "$identity_id" --assignee-object-id "$1" --query '[0].id' -o tsv 2>/dev/null) ]] &&
    az identity federated-credential show --subscription "$account" --name sd-e2e --identity-name "$identity" -g "$e2e_group" --query name -o tsv >/dev/null 2>&1
}

# before_export makes what --cloud reads about workload identity, a managed identity with a federated credential for the fixture's issuer
# and a Reader role on the identity itself, and a ServiceAccount of the run naming it, every step repeatable
before_export() {
  local issuer client principal assignment ns
  ns=$(e2e_ns sd-identity)
  say "creating managed identity $identity in $e2e_group with a federated credential and a role assignment"
  issuer=$(retry az 300 -- fx_aks show --query oidcIssuerProfile.issuerUrl -o tsv)
  retry az 300 -- az identity create --subscription "$account" -g "$e2e_group" -n "$identity" --location "$(retry az 120 -- fx_aks show --query location -o tsv)" --tags "${tags[@]}" --output none
  client=$(retry az 300 -- az identity show --subscription "$account" -g "$e2e_group" -n "$identity" --query clientId -o tsv)
  principal=$(retry az 300 -- az identity show --subscription "$account" -g "$e2e_group" -n "$identity" --query principalId -o tsv)
  retry az 300 -- az identity federated-credential create --subscription "$account" --name sd-e2e --identity-name "$identity" -g "$e2e_group" \
    --issuer "$issuer" --subject "system:serviceaccount:$ns:orders" --audiences api://AzureADTokenExchange --output none
  assignment=$(retry az 300 -- az role assignment list --subscription "$account" --scope "$identity_id" --assignee-object-id "$principal" --role Reader --query '[0].id' -o tsv)
  if [[ -z $assignment ]]; then
    retry az 300 -- az role assignment create --subscription "$account" --assignee-object-id "$principal" --assignee-principal-type ServicePrincipal --role Reader \
      --scope "$identity_id" --output none
  fi
  e2e_wait_until 300 "the role assignment and federated credential visible to Azure reads" grant_visible "$principal"
  fx_render - <<YAML | kc apply -f - >/dev/null
apiVersion: v1
kind: Namespace
metadata:
  name: $ns
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: $ns
  annotations:
    azure.workload.identity/client-id: "$client"
YAML
}

# cloud_checks checks what --cloud read from Azure about the fixture and the run's identity, and the AKS playbook it wrote
cloud_checks() {
  local az='d["inventory"]["azure"]' mi aks reports
  reports="$(e2e_ns sd-apps)/reports"
  mi="[x for x in d[\"inventory\"][\"azure\"][\"managedIdentities\"] if x[\"name\"] == \"$identity\"][0]"
  check "--cloud read the AKS cluster" test "$(field "$az[\"clusterName\"]")" = "$fx_cluster"
  check "--cloud read workload identity on" test "$(field "$az.get(\"workloadIdentity\", False)")" = True
  check "--cloud said the placeholder identity isn't in the subscription" test "$(field "len([e for e in $az.get(\"errors\", []) if \"named by $reports): not found\" in e])")" = 1
  check "--cloud read no other errors" test "$(field "len([e for e in $az.get(\"errors\", []) if \"named by $reports)\" not in e])")" = 0
  check "--cloud found the identity the ServiceAccount names" test "$(field "$mi[\"name\"]")" = "$identity"
  check "--cloud read its federated credential" test "$(field "$mi[\"federatedCredentials\"][0][\"subject\"]")" = "system:serviceaccount:$(e2e_ns sd-identity):orders"
  check "--cloud read its role" test "$(field "$mi[\"roleAssignments\"][0][\"role\"]")" = Reader
  aks=$(first_of "$work/export/clusters/*/platform/azure/aks")/RESTORE.md
  check "the AKS playbook adds a federated credential" grep -q "az identity federated-credential create --name sd-e2e-\"\$DST_CLUSTER\" --identity-name $identity" "$aks"
}

# az_gone takes a resource id and succeeds when Azure says no such resource exists, a failed read isnt gone
az_gone() {
  local err
  err=$(az resource show --subscription "$account" --ids "$1" --query id -o tsv 2>&1 >/dev/null) && return 1
  grep -qiE 'notfound|not found|could not be found' <<<"$err"
}

# fixture_cleanup deletes the run's identity and its role assignments through the guard, and checks theyre gone
fixture_cleanup() {
  local principal found a
  [[ -n $account && -n $identity_id ]] || return 0
  # a failed read isnt no assignments, the identity then stays so they can still be found by it, and the run fails
  if ! az_gone "$identity_id"; then
    principal=$(retry az 120 -- az identity show --subscription "$account" --ids "$identity_id" --query principalId -o tsv) && [[ -n $principal ]] &&
      found=$(retry az 120 -- az role assignment list --subscription "$account" --scope "$identity_id" --query "[?principalId=='$principal'].id" -o tsv) ||
      { say "FAILED: couldn't list the role assignments of identity $identity, so it stays, the reaper deletes it once its 3-hour time to live is up"; return 1; }
    while IFS= read -r a; do
      [[ -n $a ]] || continue
      guard_delete role-assignment "$a" || say "WARNING: role assignment $a was not deleted"
    done <<<"$found"
  fi
  guard_delete resource "$identity_id" || say "WARNING: identity $identity was not deleted"
  e2e_wait_until 180 "$identity gone" az_gone "$identity_id" || { say "FAILED: $identity_id is still there, the reaper deletes it once its 3-hour time to live is up"; return 1; }
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
