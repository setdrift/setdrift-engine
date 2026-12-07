# deletes forgotten Azure test resource groups, an Azure Automation runbook that runs every hour
# it deletes each resource group tagged setdrift-e2e=true whose created-at tag is older than its ttl-hours tag (default 2)
# that way a test cluster someone forgot never runs past a few hours
# it runs as the managed identity of the Automation account
$ErrorActionPreference = 'Stop'

# signing in as the managed identity
Connect-AzAccount -Identity | Out-Null
$now = [DateTime]::UtcNow
# going through each group tagged setdrift-e2e=true, with its ttl-hours tag or 2 hours
foreach ($rg in Get-AzResourceGroup -Tag @{ 'setdrift-e2e' = 'true' }) {
  $created = $rg.Tags['created-at']
  $ttl = if ($rg.Tags['ttl-hours']) { [double]$rg.Tags['ttl-hours'] } else { 2 }
  # checking if the group has no created-at tag, if so its skipped, since its age is unknown
  if (-not $created) {
    Write-Output "Skipping $($rg.ResourceGroupName): no created-at tag"
    continue
  }
  $age = ($now - [DateTime]::Parse($created).ToUniversalTime()).TotalHours
  # checking if the group is past its ttl, if so its deletion starts in the background
  if ($age -ge $ttl) {
    Write-Output ("Deleting {0}, {1:N1} hours old, ttl {2}" -f $rg.ResourceGroupName, $age, $ttl)
    Remove-AzResourceGroup -Name $rg.ResourceGroupName -Force -AsJob | Out-Null
  }
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
