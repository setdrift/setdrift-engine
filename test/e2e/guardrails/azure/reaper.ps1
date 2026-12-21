# deletes forgotten Azure e2e resources, an Azure Automation runbook that runs every hour
# it looks only inside setdrift-e2e-testing-rg, the one group the e2e works in, since the SetDrift platform runs in the same subscription
# it deletes each resource there tagged setdrift-e2e-run whose created-at tag is older than its ttl-hours tag (default 2), and the role assignments scoped to it
# it deletes a role assignment scoped inside setdrift-e2e-testing-rg whose resource is gone
# it deletes an orphaned node resource group setdrift-e2e-node-<run> whose managedBy cluster no longer exists in setdrift-e2e-testing-rg
# it never deletes setdrift-e2e-testing-rg itself or any other group
# that way a test cluster someone forgot never runs past a few hours
# it runs as the managed identity of the Automation account
# Stop makes every failed call throw, each item is wrapped in try and catch so one failure is written and the rest still run
$ErrorActionPreference = 'Stop'

$e2e = 'setdrift-e2e-testing-rg'

# signing in as the managed identity and naming the e2e group by its id, which every id the reaper acts on must start with
Connect-AzAccount -Identity | Out-Null
$sub = (Get-AzContext).Subscription.Id
$prefix = "/subscriptions/$sub/resourceGroups/$e2e/providers/"
$now = [DateTime]::UtcNow
Write-Output "Reaper looking only in $e2e"

# inside takes an id and says whether its under the providers of the e2e group, so the group itself and every other group are outside
function Inside([string] $id) { return $id.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase) }

# gone takes an id and says whether Azure answers not found for it now, any other error counts as present so nothing is deleted on a guess
function Gone([string] $id) {
  try {
    Get-AzResource -ResourceId $id | Out-Null
    return $false
  } catch {
    return ("$_" -match 'ResourceNotFound|NotFound|could not be found|was not found')
  }
}

# going through each resource in the e2e group tagged setdrift-e2e-run, with its ttl-hours tag or 2 hours
foreach ($r in Get-AzResource -ResourceGroupName $e2e | Where-Object { $_.Tags -and $_.Tags['setdrift-e2e-run'] }) {
  # checking the resource is in the e2e group, a second check on what the query returned
  if (-not (Inside $r.ResourceId)) {
    Write-Output "Skipping $($r.ResourceId): not in $e2e"
    continue
  }
  $created = $r.Tags['created-at']
  # checking the created-at and ttl-hours tags parse, if not the resource is skipped, since its age is unknown
  $when = [DateTime]::MinValue
  if (-not $created -or -not [DateTime]::TryParse($created, [Globalization.CultureInfo]::InvariantCulture, [Globalization.DateTimeStyles]::AdjustToUniversal, [ref] $when)) {
    Write-Output "Skipping $($r.ResourceId): no created-at tag it can read"
    continue
  }
  $ttl = 2.0
  if ($r.Tags['ttl-hours'] -and -not [double]::TryParse($r.Tags['ttl-hours'], [Globalization.NumberStyles]::Float, [Globalization.CultureInfo]::InvariantCulture, [ref] $ttl)) {
    Write-Output "Skipping $($r.ResourceId): a ttl-hours tag it cant read"
    continue
  }
  $age = ($now - $when).TotalHours
  # checking if the resource is past its ttl, if not its left
  if ($age -lt $ttl) {
    continue
  }
  try {
    # deleting the role assignments scoped to the resource itself first, inherited ones from above it are left
    foreach ($a in Get-AzRoleAssignment -Scope $r.ResourceId | Where-Object { $_.Scope -eq $r.ResourceId }) {
      Write-Output "Deleting role assignment $($a.RoleAssignmentId) on $($r.Name)"
      Remove-AzRoleAssignment -InputObject $a | Out-Null
    }
    Write-Output ("Deleting {0}, {1:N1} hours old, ttl {2}, run {3}" -f $r.ResourceId, $age, $ttl, $r.Tags['setdrift-e2e-run'])
    Remove-AzResource -ResourceId $r.ResourceId -Force | Out-Null
  } catch {
    Write-Error "Couldnt delete $($r.ResourceId), going on with the rest: $_" -ErrorAction Continue
  }
}

# going through the role assignments scoped inside the e2e group, deleting each whose resource is gone, as a run that crashed can leave
$present = @(Get-AzResource -ResourceGroupName $e2e | ForEach-Object { $_.ResourceId.ToLowerInvariant() })
foreach ($a in Get-AzRoleAssignment | Where-Object { Inside $_.Scope }) {
  # checking if the resource of the assignment, or the one it sits under, still exists, if so its left
  $scope = $a.Scope.ToLowerInvariant()
  if ($present | Where-Object { $scope -eq $_ -or $scope.StartsWith("$_/") }) {
    continue
  }
  try {
    # checking the scope is gone now, not only from the list read above, a resource made since is left
    if (-not (Gone $a.Scope)) {
      continue
    }
    Write-Output "Deleting role assignment $($a.RoleAssignmentId), its scope $($a.Scope) is gone"
    Remove-AzRoleAssignment -InputObject $a | Out-Null
  } catch {
    Write-Error "Couldnt delete role assignment $($a.RoleAssignmentId), going on with the rest: $_" -ErrorAction Continue
  }
}

# going through the node resource groups the e2e makes, deleting each whose cluster is gone from the e2e group
$clusters = @(Get-AzResource -ResourceGroupName $e2e -ResourceType 'Microsoft.ContainerService/managedClusters' | ForEach-Object { $_.ResourceId.ToLowerInvariant() })
foreach ($g in Get-AzResourceGroup | Where-Object { $_.ResourceGroupName -like 'setdrift-e2e-node-*' }) {
  $owner = "$($g.ManagedBy)"
  # checking the group is managed by a cluster of the e2e group, if not it isnt the e2e's and is left
  if (-not (Inside $owner) -or $owner -notlike '*/providers/Microsoft.ContainerService/managedClusters/*') {
    Write-Output "Skipping $($g.ResourceGroupName): managed by '$owner', not a cluster of $e2e"
    continue
  }
  # checking if its cluster still exists, if so the cluster owns it and AKS deletes it with the cluster
  if ($clusters -contains $owner.ToLowerInvariant()) {
    continue
  }
  try {
    # checking the cluster is gone now, not only from the list read above, a cluster made since keeps its group
    if (-not (Gone $owner)) {
      continue
    }
    Write-Output "Deleting orphaned node resource group $($g.ResourceGroupName), its cluster $owner is gone"
    Remove-AzResourceGroup -Name $g.ResourceGroupName -Force | Out-Null
  } catch {
    Write-Error "Couldnt delete $($g.ResourceGroupName), going on with the rest: $_" -ErrorAction Continue
  }
}
Write-Output 'Done'

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
