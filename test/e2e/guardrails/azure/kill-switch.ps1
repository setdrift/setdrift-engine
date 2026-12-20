# freezes the SetDrift Azure subscription, an Azure Automation runbook a budget alert starts through the webhook of its action group
# it assigns a policy that denies creating or changing any resource outside the group of the guard (setdrift-guard), and deletes nothing
# what runs keeps running, the SetDrift platform included, so a person decides what to stop
# it runs as the managed identity of the Automation account, and remove-kill-switch in setup.sh lifts it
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
Write-Output 'Done: new resources denied, nothing deleted'

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
