# checks the groups the kill switch leaves out of its deny, and that it fails closed
# it reads the functions and the names at the top of kill-switch.ps1 with the PowerShell parser, so nothing in the runbook runs
# the Az commands are stand-ins defined here, so it never reaches Azure
#   pwsh test/e2e/guardrails/azure/kill-switch-test.ps1
$ErrorActionPreference = 'Stop'

# reading the functions and the names they use out of the runbook
$ast = [System.Management.Automation.Language.Parser]::ParseFile("$PSScriptRoot/kill-switch.ps1", [ref] $null, [ref] $null)
$parts = @($ast.FindAll({ param($n)
      ($n -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $n.Parent.Parent -eq $ast) -or
      ($n -is [System.Management.Automation.Language.AssignmentStatementAst] -and $n.Parent -eq $ast.EndBlock -and "$($n.Left)" -in @('$guard', '$platformGroups', '$policyName'))
    }, $true))
$functions = @($parts | Where-Object { $_ -is [System.Management.Automation.Language.FunctionDefinitionAst] } | ForEach-Object { $_.Name })
foreach ($f in 'Get-KillSwitchFixedScopes', 'Get-KillSwitchNotScopes', 'Find-KillSwitchNotScopes', 'Set-KillSwitchAssignment') {
  if ($functions -notcontains $f) { throw "kill-switch.ps1 no longer defines $f at its top level" }
}
. ([scriptblock]::Create(($parts | ForEach-Object { $_.Extent.Text }) -join "`n"))

$sub = '00000000-0000-0000-0000-000000000001'
$fails = 0
# check takes a description and whether it held, and counts a failure
function Check([string] $what, [bool] $held, [string] $detail = '') {
  if ($held) { Write-Output "ok: $what" } else { Write-Output "FAILED: $what $detail"; $script:fails++ }
}
# ids takes group names and returns their ids, sorted as the runbook sorts them
function Ids([string[]] $names) { return @($names | Sort-Object -Unique | ForEach-Object { "/subscriptions/$sub/resourceGroups/$_" }) }
# same takes two lists and says whether they hold the same ids in the same order
function Same([object[]] $a, [object[]] $b) { return (($a -join ',') -eq ($b -join ',')) }

$base = @('setdrift-guard', 'setdrift-platform-rg', 'setdrift-shared-rg', 'setdrift-fixtures-rg', 'setdrift-tfstate-rg')
$c = { param($g, $n) [pscustomobject]@{ ResourceGroupName = $g; NodeResourceGroup = $n } }
$rg = { param($n, $by) [pscustomobject]@{ ResourceGroupName = $n; ManagedBy = $by } }
$mon = "/subscriptions/$sub/resourcegroups/setdrift-platform-rg/providers/Microsoft.Monitor/accounts/setdrift-amw"
# expect takes a description, clusters, groups and the names Get-KillSwitchNotScopes must return, exactly
function Expect([string] $what, [object[]] $clusters, [object[]] $groups, [string[]] $want) {
  $got = @(Get-KillSwitchNotScopes -Sub $sub -Clusters $clusters -Groups $groups)
  Check $what (Same $got (Ids $want)) "`n  got  $($got -join ', ')`n  want $((Ids $want) -join ', ')"
}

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
Expect 'a platform cluster whose node group has an e2e name stays denied' `
  @((& $c 'setdrift-platform-rg' 'setdrift-e2e-node-x'), (& $c 'setdrift-fixtures-rg' 'MC_setdrift-e2e-testing-rg_y_eastus'), (& $c 'setdrift-shared-rg' 'setdrift-e2e-testing-rg')) @() $base

# the stand-ins of the Az commands, each set by the case below, every assignment they make is recorded in $made
$script:clusterRead = { @() }
$script:groupRead = { @() }
$script:exists = $false
$script:refuse = { param($n) $false }
$script:made = @()
function Get-AzResource { & $script:clusterRead }
function Get-AzResourceGroup { & $script:groupRead }
function Get-AzPolicyAssignment { if ($script:exists) { return [pscustomobject]@{ Name = 'setdrift-deny-all' } } }
function New-AzPolicyAssignment { param($Name, $DisplayName, $Scope, $PolicyDefinition, [string[]] $NotScope)
  if (& $script:refuse $NotScope) { throw 'InvalidNotScopes' }; $script:made += , @('new', $NotScope) }
function Set-AzPolicyAssignment { param($Name, $Scope, [string[]] $NotScope)
  if (& $script:refuse $NotScope) { throw 'InvalidNotScopes' }; $script:made += , @('set', $NotScope) }

$fixed = Ids $base
$script:clusterRead = { [pscustomobject]@{ ResourceGroupName = 'setdrift-platform-rg'; Properties = [pscustomobject]@{ nodeResourceGroup = 'setdrift-platform-nodes-rg' } } }
$got = Find-KillSwitchNotScopes $sub 3>$null
Check 'the lookup finds the platform node group' (Same $got (Ids ($base + 'setdrift-platform-nodes-rg')))
$script:groupRead = { throw 'TooManyRequests' }
$got = Find-KillSwitchNotScopes $sub 3>$null
Check 'a failed group read falls back to the fixed groups' (Same $got $fixed) "got $($got -join ', ')"
$script:groupRead = { @() }
$script:clusterRead = { throw 'ResourceGroupNotFound' }
$got = Find-KillSwitchNotScopes $sub 3>$null
Check 'a failed cluster read falls back to the fixed groups' (Same $got $fixed) "got $($got -join ', ')"

$looked = Ids ($base + 'setdrift-platform-nodes-rg')
$script:made = @(); $script:exists = $false; $script:refuse = { param($n) $false }
$got = Set-KillSwitchAssignment -Sub $sub -Definition 'd' -NotScopes $looked 3>$null
Check 'a new assignment leaves out the looked-up groups' ($script:made.Count -eq 1 -and $script:made[0][0] -eq 'new' -and (Same $script:made[0][1] $looked))
$script:made = @(); $script:exists = $true
$got = Set-KillSwitchAssignment -Sub $sub -Definition 'd' -NotScopes $looked 3>$null
Check 'an assignment already there gets its groups updated' ($script:made.Count -eq 1 -and $script:made[0][0] -eq 'set' -and (Same $script:made[0][1] $looked))
$script:made = @(); $script:exists = $false; $script:refuse = { param($n) $n.Count -gt 5 }
$got = Set-KillSwitchAssignment -Sub $sub -Definition 'd' -NotScopes $looked 3>$null
Check 'a refused assignment is made again with the fixed groups' ($script:made.Count -eq 1 -and (Same $script:made[0][1] $fixed) -and (Same $got $fixed))
$script:made = @(); $script:refuse = { param($n) $true }
$threw = $false
try { Set-KillSwitchAssignment -Sub $sub -Definition 'd' -NotScopes $looked 3>$null | Out-Null } catch { $threw = $true }
Check 'an assignment refused even with the fixed groups fails the runbook' $threw

if ($fails) { Write-Output "$fails cases failed"; exit 1 }
Write-Output 'all cases passed'

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
