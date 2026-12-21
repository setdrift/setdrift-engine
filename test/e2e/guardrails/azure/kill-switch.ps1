# freezes the SetDrift Azure subscription, an Azure Automation runbook a budget alert starts through the webhook of its action group
# it assigns a policy that denies creating or changing any resource in the subscription, and deletes nothing
# left out of the deny, so the long-lived platform keeps working, are only
#   the group of the guard (setdrift-guard)
#   setdrift-platform-rg, setdrift-shared-rg, setdrift-fixtures-rg and setdrift-tfstate-rg
#   the node resource group of each cluster in those four groups, read from the cluster's nodeResourceGroup when it fires
#   the MA_ group of each Azure Monitor workspace in those four groups, read from the group's managedBy when it fires
# everything else stays denied, setdrift-e2e-testing-rg, any new resource group, and anything outside the groups above
# no group is left out by a prefix of its name, and a name of the e2e is never left out, whatever the lookup returns
# it fails closed, when a lookup or the assignment with the looked-up groups fails, it falls back to the guard and the four platform groups, which denies more, never less
# an assignment already there, such as one an older runbook made, gets its groups updated to these
# what runs keeps running, so a person decides what to stop
# it runs as the managed identity of the Automation account, and remove-kill-switch in setup.sh lifts it
# kill-switch-test.ps1 reads the functions and the names at the top out of this file, with stand-ins for the Az commands, so it never reaches Azure
param([object] $WebhookData)

$ErrorActionPreference = 'Stop'
$guard = 'setdrift-guard'
$platformGroups = @('setdrift-platform-rg', 'setdrift-shared-rg', 'setdrift-fixtures-rg', 'setdrift-tfstate-rg')
$policyName = 'setdrift-deny-all'

# Get-KillSwitchFixedScopes takes the subscription id and returns the ids of the guard and the four platform groups, the list it falls back to
function Get-KillSwitchFixedScopes([string] $Sub) {
  return @(@($guard) + $platformGroups | Sort-Object -Unique | ForEach-Object { "/subscriptions/$Sub/resourceGroups/$_" })
}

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
  # dropping any name of the e2e, the e2e group, its run groups and the node groups of its clusters always stay denied
  $kept = $names | Where-Object {
    $_ -ne 'setdrift-e2e-testing-rg' -and -not $_.StartsWith('setdrift-e2e-', [StringComparison]::OrdinalIgnoreCase) -and
    -not $_.StartsWith('MC_setdrift-e2e-testing-rg', [StringComparison]::OrdinalIgnoreCase)
  }
  return @($kept | Sort-Object -Unique | ForEach-Object { "/subscriptions/$Sub/resourceGroups/$_" })
}

# Find-KillSwitchNotScopes takes the subscription id, reads the clusters of the platform groups and every resource group, and returns the groups to leave out
# a failed read falls back to the fixed list with a warning, so a throttled or failing lookup freezes more, never less
function Find-KillSwitchNotScopes([string] $Sub) {
  try {
    $clusters = @(foreach ($g in $platformGroups) {
        Get-AzResource -ResourceGroupName $g -ResourceType 'Microsoft.ContainerService/managedClusters' -ExpandProperties -ErrorAction Stop |
          ForEach-Object { [pscustomobject]@{ ResourceGroupName = $_.ResourceGroupName; NodeResourceGroup = $_.Properties.nodeResourceGroup } }
      })
    $groups = @(Get-AzResourceGroup -ErrorAction Stop | ForEach-Object { [pscustomobject]@{ ResourceGroupName = $_.ResourceGroupName; ManagedBy = $_.ManagedBy } })
  } catch {
    Write-Warning "Couldnt read the platform's clusters and groups, leaving out only the guard and the four platform groups: $_"
    return Get-KillSwitchFixedScopes $Sub
  }
  return Get-KillSwitchNotScopes -Sub $Sub -Clusters $clusters -Groups $groups
}

# Set-KillSwitchAssignment takes the subscription id, the policy definition and the groups to leave out, and assigns the deny to the subscription
# an assignment already there gets its groups updated, and when Azure refuses the looked-up groups it assigns again with the fixed list
function Set-KillSwitchAssignment([string] $Sub, [object] $Definition, [string[]] $NotScopes) {
  $scope = "/subscriptions/$Sub"
  $fixed = Get-KillSwitchFixedScopes $Sub
  foreach ($attempt in @($NotScopes, $fixed)) {
    try {
      # checking if the policy is assigned already, if so its groups are updated, if not its assigned
      $existing = Get-AzPolicyAssignment -Name $policyName -Scope $scope -ErrorAction SilentlyContinue
      if ($existing) {
        Set-AzPolicyAssignment -Name $policyName -Scope $scope -NotScope $attempt | Out-Null
      } else {
        New-AzPolicyAssignment -Name $policyName -DisplayName 'SetDrift kill switch: deny all' -Scope $scope -PolicyDefinition $Definition -NotScope $attempt | Out-Null
      }
      return $attempt
    } catch {
      # checking if this was already the fixed list, if so nothing narrower is left to try and the failure goes up
      if (($attempt -join ',') -eq ($fixed -join ',')) { throw }
      Write-Warning "Azure refused the deny with the looked-up groups, assigning it with only the guard and the four platform groups: $_"
    }
  }
}

# signing in as the managed identity and reading the subscription it acts on
Connect-AzAccount -Identity | Out-Null
$sub = (Get-AzContext).Subscription.Id
Write-Output "Kill switch fired for subscription $sub"
$notScopes = Find-KillSwitchNotScopes $sub

# denying every resource creation or change outside the groups left out
# checking if the deny-all policy definition exists, if not its created
$definition = Get-AzPolicyDefinition -Name $policyName -ErrorAction SilentlyContinue
if (-not $definition) {
  $rule = '{"if": {"field": "type", "like": "*"}, "then": {"effect": "deny"}}'
  $definition = New-AzPolicyDefinition -Name $policyName -DisplayName 'SetDrift kill switch: deny all' -Policy $rule -Mode All
}
$assigned = Set-KillSwitchAssignment -Sub $sub -Definition $definition -NotScopes $notScopes
Write-Output "Left out of the deny: $(($assigned | ForEach-Object { $_.Split('/')[-1] }) -join ', ')"
Write-Output 'Done: new resources denied, nothing deleted'

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
