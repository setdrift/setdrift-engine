# freezes the SetDrift Azure subscription, an Azure Automation runbook a budget alert starts through the webhook of its action group
# it assigns a policy that denies creating or changing any resource in the subscription, and deletes nothing
# left out of the deny, so the long-lived platform keeps working, are only
#   the group of the guard (setdrift-guard)
#   setdrift-platform-rg, setdrift-shared-rg, setdrift-fixtures-rg and setdrift-tfstate-rg
#   the node resource group of each cluster in those four groups, read from the cluster's nodeResourceGroup when it fires
#   the MA_ group of each Azure Monitor workspace in those four groups, read from the group's managedBy when it fires
# everything else stays denied, setdrift-e2e-testing-rg, any new resource group, and anything outside the groups above
# no group is left out by a prefix of its name
# what runs keeps running, so a person decides what to stop
# it runs as the managed identity of the Automation account, and remove-kill-switch in setup.sh lifts it
# kill-switch-test.ps1 reads Get-KillSwitchNotScopes and the two names above it out of this file to check the groups it leaves out, with no Azure
param([object] $WebhookData)

$ErrorActionPreference = 'Stop'
$guard = 'setdrift-guard'
$platformGroups = @('setdrift-platform-rg', 'setdrift-shared-rg', 'setdrift-fixtures-rg', 'setdrift-tfstate-rg')

# Get-KillSwitchNotScopes takes the subscription id, the clusters (ResourceGroupName, NodeResourceGroup) and the resource groups (ResourceGroupName, ManagedBy)
# and returns the ids of the groups the deny leaves out, the guard, the four platform groups, their clusters' node groups and their monitoring workspaces' MA_ groups
function Get-KillSwitchNotScopes([string] $Sub, [object[]] $Clusters, [object[]] $Groups) {
  $names = [System.Collections.Generic.List[string]]::new()
  $names.Add($guard)
  foreach ($g in $platformGroups) { $names.Add($g) }
  # the node resource group of each cluster in a platform group, by the name the cluster reports
  foreach ($c in $Clusters) {
    if ($platformGroups -contains $c.ResourceGroupName -and $c.NodeResourceGroup) { $names.Add($c.NodeResourceGroup) }
  }
  # the MA_ group of each Azure Monitor workspace in a platform group, the group Azure made names the workspace as its managedBy
  foreach ($g in $Groups) {
    $by = "$($g.ManagedBy)"
    foreach ($p in $platformGroups) {
      if ($by.StartsWith("/subscriptions/$Sub/resourceGroups/$p/providers/Microsoft.Monitor/accounts/", [StringComparison]::OrdinalIgnoreCase)) {
        $names.Add($g.ResourceGroupName)
      }
    }
  }
  return @($names | Sort-Object -Unique | ForEach-Object { "/subscriptions/$Sub/resourceGroups/$_" })
}

# signing in as the managed identity and reading the subscription it acts on
Connect-AzAccount -Identity | Out-Null
$sub = (Get-AzContext).Subscription.Id
Write-Output "Kill switch fired for subscription $sub"

# reading the clusters of the platform groups and every resource group, to find the groups Azure made for them
$clusters = @(foreach ($g in $platformGroups) {
    Get-AzResource -ResourceGroupName $g -ResourceType 'Microsoft.ContainerService/managedClusters' -ExpandProperties -ErrorAction SilentlyContinue |
      ForEach-Object { [pscustomobject]@{ ResourceGroupName = $_.ResourceGroupName; NodeResourceGroup = $_.Properties.nodeResourceGroup } }
  })
$groups = @(Get-AzResourceGroup | ForEach-Object { [pscustomobject]@{ ResourceGroupName = $_.ResourceGroupName; ManagedBy = $_.ManagedBy } })
$notScopes = Get-KillSwitchNotScopes -Sub $sub -Clusters $clusters -Groups $groups
Write-Output "Left out of the deny: $(($notScopes | ForEach-Object { $_.Split('/')[-1] }) -join ', ')"

# denying every resource creation or change outside the groups left out
# checking if the deny-all policy definition exists, if not its created
$definition = Get-AzPolicyDefinition -Name 'setdrift-deny-all' -ErrorAction SilentlyContinue
if (-not $definition) {
  $rule = '{"if": {"field": "type", "like": "*"}, "then": {"effect": "deny"}}'
  $definition = New-AzPolicyDefinition -Name 'setdrift-deny-all' -DisplayName 'SetDrift kill switch: deny all' -Policy $rule -Mode All
}
# checking if the policy is assigned to the subscription, if not its assigned with the groups above left out
if (-not (Get-AzPolicyAssignment -Name 'setdrift-deny-all' -Scope "/subscriptions/$sub" -ErrorAction SilentlyContinue)) {
  New-AzPolicyAssignment -Name 'setdrift-deny-all' -DisplayName 'SetDrift kill switch: deny all' -Scope "/subscriptions/$sub" `
    -PolicyDefinition $definition -NotScope $notScopes | Out-Null
}
Write-Output 'Done: new resources denied, nothing deleted'

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
