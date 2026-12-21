# checks the groups the kill switch leaves out of its deny are exactly the guard, the four platform groups, their clusters' node groups and their workspaces' MA_ groups
# it reads Get-KillSwitchNotScopes, $guard and $platformGroups out of kill-switch.ps1 with the PowerShell parser, so nothing in the runbook runs and Azure is never called
#   pwsh test/e2e/guardrails/azure/kill-switch-test.ps1
$ErrorActionPreference = 'Stop'

# reading the function and the two names it uses out of the runbook
$ast = [System.Management.Automation.Language.Parser]::ParseFile("$PSScriptRoot/kill-switch.ps1", [ref] $null, [ref] $null)
$parts = $ast.FindAll({ param($n)
    ($n -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $n.Name -eq 'Get-KillSwitchNotScopes') -or
    ($n -is [System.Management.Automation.Language.AssignmentStatementAst] -and $n.Parent -eq $ast.EndBlock -and "$($n.Left)" -in @('$guard', '$platformGroups'))
  }, $false)
if ($parts.Count -ne 3) { throw "kill-switch.ps1 no longer has Get-KillSwitchNotScopes, `$guard and `$platformGroups at its top level" }
. ([scriptblock]::Create(($parts | ForEach-Object { $_.Extent.Text }) -join "`n"))

$sub = '00000000-0000-0000-0000-000000000001'
$fails = 0
# expect takes a description, what the function was given and the group names it must leave out, and checks the ids match exactly
function Expect([string] $what, [object[]] $clusters, [object[]] $groups, [string[]] $want) {
  $got = @(Get-KillSwitchNotScopes -Sub $sub -Clusters $clusters -Groups $groups)
  $wantIds = @($want | Sort-Object -Unique | ForEach-Object { "/subscriptions/$sub/resourceGroups/$_" })
  if (($got -join ',') -ne ($wantIds -join ',')) {
    Write-Output "FAILED: $what`n  got  $($got -join ', ')`n  want $($wantIds -join ', ')"
    $script:fails++
  } else {
    Write-Output "ok: $what"
  }
}
$base = @('setdrift-guard', 'setdrift-platform-rg', 'setdrift-shared-rg', 'setdrift-fixtures-rg', 'setdrift-tfstate-rg')
$c = { param($g, $n) [pscustomobject]@{ ResourceGroupName = $g; NodeResourceGroup = $n } }
$rg = { param($n, $by) [pscustomobject]@{ ResourceGroupName = $n; ManagedBy = $by } }
$mon = "/subscriptions/$sub/resourcegroups/setdrift-platform-rg/providers/Microsoft.Monitor/accounts/setdrift-amw"

Expect 'with no clusters, only the guard and the four groups' @() @() $base
Expect 'the node groups of the platform and fixture clusters, by their nodeResourceGroup' `
  @((& $c 'setdrift-platform-rg' 'setdrift-platform-nodes-rg'), (& $c 'setdrift-fixtures-rg' 'setdrift-fixture-nodes-rg')) @() `
  ($base + 'setdrift-platform-nodes-rg', 'setdrift-fixture-nodes-rg')
Expect 'an e2e cluster and its node group stay denied' `
  @((& $c 'setdrift-e2e-testing-rg' 'MC_setdrift-e2e-testing-rg_x_eastus')) @((& $rg 'MC_setdrift-e2e-testing-rg_x_eastus' "/subscriptions/$sub/resourceGroups/setdrift-e2e-testing-rg/providers/Microsoft.ContainerService/managedClusters/x")) $base
Expect 'the MA_ group of a platform workspace, by its managedBy' @() @((& $rg 'MA_setdrift-amw_eastus_managed' $mon)) ($base + 'MA_setdrift-amw_eastus_managed')
Expect 'an MA_ group of an e2e workspace stays denied' @() `
  @((& $rg 'MA_a2-run-metrics_eastus_managed' "/subscriptions/$sub/resourceGroups/setdrift-e2e-testing-rg/providers/Microsoft.Monitor/accounts/a2-run-metrics")) $base
Expect 'a group named like a platform group but managed by nothing stays denied' @() @((& $rg 'setdrift-platform-rg-copy' ''), (& $rg 'MA_setdrift-amw_eastus_managed' '')) $base
Expect 'a workspace of the same name in another subscription stays denied' @() `
  @((& $rg 'MA_other' '/subscriptions/11111111-1111-1111-1111-111111111111/resourceGroups/setdrift-platform-rg/providers/Microsoft.Monitor/accounts/x')) $base
Expect 'setdrift-e2e-testing-rg and NetworkWatcherRG stay denied' @() @((& $rg 'setdrift-e2e-testing-rg' ''), (& $rg 'NetworkWatcherRG' '')) $base

if ($fails) { Write-Output "$fails cases failed"; exit 1 }
Write-Output 'all cases passed'

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
