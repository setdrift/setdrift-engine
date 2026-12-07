# stops all spending in the Azure test subscription, an Azure Automation runbook the action group of the budget starts through a webhook
# first it assigns a policy that denies creating or changing any resource, then it deletes every resource group but three kinds
# it keeps the group of the guard (setdrift-guard), so the kill switch and the reaper survive
# it keeps azure-signup-rg, the group of Azure that holds the free services of the account
# it keeps any group tagged setdrift-keep=true
# it runs as the managed identity of the Automation account, and remove-kill-switch in setup.sh undoes it
param([object] $WebhookData)

$ErrorActionPreference = 'Stop'
$guard = 'setdrift-guard'

# signing in as the managed identity and reading the subscription it acts on
Connect-AzAccount -Identity | Out-Null
$sub = (Get-AzContext).Subscription.Id
Write-Output "Kill switch fired for subscription $sub"

# denying every resource creation or change outside the resource group of the guard
# checking if the deny-all policy definition exists, if not its created
$definition = Get-AzPolicyDefinition -Name 'setdrift-deny-all' -ErrorAction SilentlyContinue
if (-not $definition) {
  $rule = '{"if": {"field": "type", "like": "*"}, "then": {"effect": "deny"}}'
  $definition = New-AzPolicyDefinition -Name 'setdrift-deny-all' -DisplayName 'SetDrift kill switch: deny all' -Policy $rule -Mode All
}
# checking if the policy is assigned to the subscription, if not its assigned with the guard group left out
if (-not (Get-AzPolicyAssignment -Name 'setdrift-deny-all' -Scope "/subscriptions/$sub" -ErrorAction SilentlyContinue)) {
  New-AzPolicyAssignment -Name 'setdrift-deny-all' -DisplayName 'SetDrift kill switch: deny all' -Scope "/subscriptions/$sub" `
    -PolicyDefinition $definition -NotScope "/subscriptions/$sub/resourceGroups/$guard" | Out-Null
}
Write-Output 'Denying all new resources'

# deleting every other resource group in parallel, keeping the group of the guard, the signup group of Azure and any tagged setdrift-keep=true
$keep = @($guard, 'azure-signup-rg')
# a group with no tags at all has a null Tags, which cant be indexed
$doomed = Get-AzResourceGroup | Where-Object { $_.ResourceGroupName -notin $keep -and -not ($_.Tags -and $_.Tags['setdrift-keep'] -eq 'true') }
# the jobs go in a list of their own, a message written inside the loop would land in it too
$jobs = @()
foreach ($rg in $doomed) {
  Write-Output "Deleting resource group $($rg.ResourceGroupName)"
  $jobs += Remove-AzResourceGroup -Name $rg.ResourceGroupName -Force -AsJob
}
# checking if any deletion started, if so waiting for all of them and printing their output
if ($jobs.Count -gt 0) {
  $jobs | Wait-Job | Receive-Job
}
Write-Output 'Done'

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
