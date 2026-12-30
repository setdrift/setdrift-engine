#!/usr/bin/env bash
# sets up the cost guardrails for the Azure subscription of SetDrift, see ../README.md
# the SetDrift platform runs in the same subscription, so nothing here deletes anything outside setdrift-e2e-testing-rg and the node groups of its runs
# an hourly reaper in reaper.ps1 deletes e2e resources in setdrift-e2e-testing-rg past their time to live, and orphaned setdrift-e2e-node-* groups
# the kill switch in kill-switch.ps1 denies all new or changed resources in the subscription except the guard group, the four platform groups and their node and MA_ groups, and deletes nothing
# a budget alert fires the kill switch through the action group setdrift-kill, the budgets themselves are set outside this script
#
#   setup.sh setup                create or update the guard group, the Automation account, its runbooks and schedule, the webhook and the action group (safe to run again)
#   setup.sh status               the budgets, the state of the kill switch, and what the e2e left in setdrift-e2e-testing-rg
#   setup.sh test                 check the kill switch deletes nothing and leaves out only the platform groups, and the published reaper goes on past a failed delete
#   setup.sh remove-kill-switch   lift the deny-all policy after it fired
#
# AZURE_SUBSCRIPTION is required, and its name must contain "setdrift"
# the group setdrift-e2e-testing-rg must exist, tagged setdrift-e2e-rg=true, see ../README.md
# ALERT_EMAIL is required for setup, the action group emails it when the kill switch fires
# LOCATION (eastus) is optional
set -euo pipefail

# reading the settings, and naming the guard group, the e2e group and the Azure Resource Manager endpoint
here=$(cd "$(dirname "$0")" && pwd)
sub=${AZURE_SUBSCRIPTION:?set AZURE_SUBSCRIPTION to the SetDrift subscription id or name}
email=${ALERT_EMAIL:-}
location=${LOCATION:-eastus}
guard=setdrift-guard
e2e=setdrift-e2e-testing-rg
arm=https://management.azure.com

# e2e-lib.sh gives every az call a deadline, a runbook publish takes minutes, so 900s
# shellcheck source=../../e2e-lib.sh
source "$here/../../e2e-lib.sh"
e2e_bound_clis 900

# say takes a message and prints it to stderr as a step
say() { printf '==> %s\n' "$*" >&2; }
# die takes a message, prints it as an error and exits 1
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
# sourcing e2e-lib.sh for e2e_read, its say yields to the one above
# shellcheck source=../../e2e-lib.sh
source "$here/../../e2e-lib.sh"

# deny_assigned succeeds when the deny-all policy is assigned, fails when Azure says it isnt, and stops when it cant be read
deny_assigned() {
  local rc=0
  e2e_read 'PolicyAssignmentNotFound' az policy assignment show --name setdrift-deny-all --scope "/subscriptions/$sub" --output none || rc=$?
  ((rc != 3)) || return 1
  ((rc == 0)) || die "couldnt read the deny-all policy assignment, so whether new resources are denied isnt known"
}

# checking the subscription before anything changes, since the kill switch freezes all of it, so it must be the SetDrift subscription
az account set --subscription "$sub"
name=$(az account show --query name -o tsv)
sub=$(az account show --query id -o tsv)
[[ $(printf %s "$name" | tr "[:upper:]" "[:lower:]") == *setdrift* ]] || die "subscription \"$name\" is not named for SetDrift; the kill switch freezes the subscription it guards, so give the SetDrift subscription a name containing setdrift"
# the URLs of the guard group and its Automation account
rg=$arm/subscriptions/$sub/resourceGroups/$guard
aa=$rg/providers/Microsoft.Automation/automationAccounts/$guard

# put takes a URL and a JSON body and creates or replaces that Azure resource
put() { az rest --method put --url "$1" --body "$2" --output none; }

# runbook takes a name and a file, creates or updates a PowerShell 7.2 runbook with that content and publishes it
runbook() {
  put "$aa/runbooks/$1?api-version=2023-11-01" \
    "{\"location\": \"$location\", \"properties\": {\"runbookType\": \"PowerShell72\", \"logProgress\": false, \"logVerbose\": false}}"
  az rest --method put --url "$aa/runbooks/$1/draft/content?api-version=2023-11-01" \
    --headers Content-Type=text/powershell --body @"$2" --output none
  az rest --method post --url "$aa/runbooks/$1/publish?api-version=2023-11-01" --output none
}

# setup creates or updates the guard group, the Automation account with its runbooks and schedule, the webhook and the action group
setup() {
  [[ -n $email ]] || die "set ALERT_EMAIL to the address the action group emails when the kill switch fires"
  say "subscription $name ($sub)"
  # checking the e2e group exists and carries its tag, since the reaper looks in it and gets its role assignment rights there
  [[ $(az group show --name "$e2e" --query 'tags."setdrift-e2e-rg"' -o tsv 2>/dev/null) == true ]] ||
    die "resource group $e2e is missing or not tagged setdrift-e2e-rg=true; see ../README.md"

  # a new subscription has these resource providers unregistered
  for ns in Microsoft.Automation Microsoft.Insights; do
    say "resource provider $ns"
    az provider register --namespace "$ns" --wait --output none
  done

  say "resource group $guard"
  az group create --name "$guard" --location "$location" --tags setdrift-guard=true --output none

  say "Automation account $guard, with a managed identity"
  put "$aa?api-version=2023-11-01" \
    "{\"location\": \"$location\", \"identity\": {\"type\": \"SystemAssigned\"}, \"properties\": {\"sku\": {\"name\": \"Basic\"}}}"
  principal=$(az rest --method get --url "$aa?api-version=2023-11-01" --query identity.principalId -o tsv)

  # Contributor lets the reaper delete e2e resources and orphaned node groups, whose names arent known ahead, so its on the subscription
  # Resource Policy Contributor assigns the deny-all policy, which Contributor alone may not
  # a role already assigned fails, which is ignored
  for role in Contributor "Resource Policy Contributor"; do
    say "role $role for the Automation account"
    az role assignment create --assignee-object-id "$principal" --assignee-principal-type ServicePrincipal \
      --role "$role" --scope "/subscriptions/$sub" --output none 2>/dev/null || true
  done
  # Role Based Access Control Administrator lets the reaper delete the role assignments of e2e runs, only inside the e2e group
  say "role Role Based Access Control Administrator for the Automation account, on $e2e"
  az role assignment create --assignee-object-id "$principal" --assignee-principal-type ServicePrincipal \
    --role "Role Based Access Control Administrator" --scope "/subscriptions/$sub/resourceGroups/$e2e" --output none 2>/dev/null || true

  say "runbooks kill-switch and reaper"
  runbook kill-switch "$here/kill-switch.ps1"
  runbook reaper "$here/reaper.ps1"

  say "the reaper, every hour"
  start=$(date -u -d '+10 minutes' +%Y-%m-%dT%H:%M:00Z 2>/dev/null || date -u -v+10M +%Y-%m-%dT%H:%M:00Z)
  put "$aa/schedules/hourly?api-version=2023-11-01" \
    "{\"name\": \"hourly\", \"properties\": {\"startTime\": \"$start\", \"frequency\": \"Hour\", \"interval\": 1, \"timeZone\": \"UTC\"}}"
  # checking if the reaper is already on the schedule, if not its linked to it
  existing=$(az rest --method get --url "$aa/jobSchedules?api-version=2023-11-01" \
    --query "value[?properties.runbook.name=='reaper'] | length(@)" -o tsv)
  if [[ $existing == 0 ]]; then
    put "$aa/jobSchedules/$(uuidgen | tr 'A-Z' 'a-z')?api-version=2023-11-01" \
      '{"properties": {"schedule": {"name": "hourly"}, "runbook": {"name": "reaper"}}}'
  fi

  # the URL of the webhook is its secret, it goes straight into the action group and is never printed
  # Azure shows it only once, so each run of setup makes a new one, replacing the old webhook, and the action group gets it
  say "webhook for the kill switch"
  # the URL of a webhook cant be changed, so one from an earlier run is deleted first
  az rest --method delete --url "$aa/webhooks/budget?api-version=2015-10-31" --output none 2>/dev/null || true
  url=$(az rest --method post --url "$aa/webhooks/generateUri?api-version=2015-10-31" -o tsv)
  put "$aa/webhooks/budget?api-version=2015-10-31" \
    "{\"name\": \"budget\", \"properties\": {\"isEnabled\": true, \"uri\": \"$url\", \"expiryTime\": \"2036-01-01T00:00:00Z\", \"runbook\": {\"name\": \"kill-switch\"}}}"

  # the budgets of the subscription are set outside this script, and the one that freezes it names this action group
  say "action group setdrift-kill, emailing $email and calling the kill switch"
  az monitor action-group create --resource-group "$guard" --name setdrift-kill --short-name sdkill \
    --action email alert "$email" --action webhook kill-switch "$url" --output none
  unset url
  say "done; a budget alert that names the action group setdrift-kill fires the kill switch, run setup.sh test to check it deletes nothing"
}

# status prints the budgets and spend this month, whether the kill switch has fired, and what the e2e left in its group
status() {
  say "subscription $name"
  az rest --method get --url "$arm/subscriptions/$sub/providers/Microsoft.Consumption/budgets?api-version=2023-05-01" \
    --query 'value[].{budget: name, amount: properties.amount, spentThisMonth: properties.currentSpend.amount, currency: properties.currentSpend.unit}' -o table
  # checking if the deny-all policy is assigned, if so the kill switch has fired
  if deny_assigned; then
    say "the kill switch has fired: new resources are denied (setup.sh remove-kill-switch lifts it)"
  else
    say "the kill switch has not fired"
  fi
  say "e2e resources in $e2e:"
  az resource list --resource-group "$e2e" \
    --query '[?tags."setdrift-e2e-run"].{resource: name, run: tags."setdrift-e2e-run", created: tags."created-at", ttlHours: tags."ttl-hours"}' -o table
  say "e2e node resource groups:"
  az group list --query "[?starts_with(name, 'setdrift-e2e-node-')].{group: name, managedBy: managedBy}" -o table
}

# deletes takes a PowerShell script on stdin and prints each line of code in it that deletes something, comments left out
deletes() { grep -v '^[[:space:]]*#' | grep -iE 'Remove-Az|-Method[[:space:]]+.?delete|az[[:space:]].*[[:space:]]delete' || true; }

# test_kill checks the kill switch deletes nothing, both as published in the Automation account and as in this checkout, and fires nothing
test_kill() {
  local published found
  found=$(deletes <"$here/kill-switch.ps1")
  [[ -z $found ]] || die "kill-switch.ps1 in this checkout deletes something: $found"
  say "ok: kill-switch.ps1 in this checkout deletes nothing"
  published=$(az rest --method get --url "$aa/runbooks/kill-switch/content?api-version=2023-11-01" 2>/dev/null) ||
    die "could not read the published kill-switch runbook in Automation account $guard"
  found=$(printf '%s\n' "$published" | deletes)
  [[ -z $found ]] || die "the published kill-switch runbook deletes something, run setup.sh setup to publish this checkout's: $found"
  # checking each published runbook is this checkout's, byte for byte, apart from the trailing newline
  [[ $published == "$(cat "$here/kill-switch.ps1")" ]] ||
    die "the published kill-switch runbook isnt this checkout's, run setup.sh setup to publish it"
  say "ok: the published kill-switch runbook is this checkout's, it only denies new resources, leaves out the platform groups, and deletes nothing"
  published=$(az rest --method get --url "$aa/runbooks/reaper/content?api-version=2023-11-01" 2>/dev/null) ||
    die "could not read the published reaper runbook in Automation account $guard"
  [[ $published == "$(cat "$here/reaper.ps1")" ]] ||
    die "the published reaper runbook isnt this checkout's, run setup.sh setup to publish it"
  say "ok: the published reaper runbook is this checkout's"
  # checking the groups the kill switch leaves out and its fallbacks, with kill-switch-test.ps1 when pwsh is installed
  if command -v pwsh >/dev/null; then
    pwsh -NoProfile -File "$here/kill-switch-test.ps1" >/dev/null || die "kill-switch-test.ps1 failed, the groups left out of the deny are wrong"
    say "ok: the kill switch leaves out only the guard, the four platform groups and their node and MA_ groups, and falls back to fewer"
  fi
}

# remove_kill_switch deletes the deny-all policy assignment, so new resources are allowed again
remove_kill_switch() {
  # checking if the deny-all policy is assigned at all, if not it says new resources are allowed and returns
  if ! deny_assigned; then
    say "the deny-all policy is not assigned; new resources are allowed"
    return
  fi
  az policy assignment delete --name setdrift-deny-all --scope "/subscriptions/$sub" --output none
  ! deny_assigned || die "the deny-all policy is still assigned"
  say "new resources are allowed again"
}

# running the command given, or printing the usage at the top of this file
case ${1:-} in
setup) setup ;;
status) status ;;
test) test_kill ;;
remove-kill-switch) remove_kill_switch ;;
*) sed -n '2,16p' "$0" >&2; exit 2 ;;
esac

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
