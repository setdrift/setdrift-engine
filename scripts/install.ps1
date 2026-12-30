# installs the setdrift cli from the latest GitHub release, or the release $env:SETDRIFT_VERSION names
# run it in PowerShell on Windows with irm https://raw.githubusercontent.com/setdrift/setdrift-engine/main/scripts/install.ps1 | iex
# it downloads the archive for this OS and CPU and checks it against the release's checksums.txt
# then, when gh is installed and signed in, it checks GitHub's attestation that the release workflow built the archive from the release's tag
# $env:SETDRIFT_REQUIRE_ATTESTATION = 1 (any value but empty, 0 or false, in any case) makes an unchecked attestation stop the install instead of skipping that check
# then it installs setdrift to $env:SETDRIFT_INSTALL_DIR, else %LOCALAPPDATA%\Programs\setdrift, or ~/.local/bin outside Windows
# it adds that directory to your user PATH
# it works in Windows PowerShell 5.1, and in PowerShell 7 on Windows, macOS and Linux

# irm | iex runs a script in the caller's session, so the script block keeps its variables and preferences out of it
# only PATH changes outlive it
# errors are caught and printed, not thrown, since a throw out of iex can crash a non-interactive PowerShell instead of showing the message
& {
try {
$ErrorActionPreference = 'Stop'
# Windows PowerShell 5.1 defaults to TLS 1.0, which GitHub refuses, so TLS 1.2 is turned on
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
# turning off Invoke-WebRequest's progress bar, it makes downloads many times slower in 5.1
$ProgressPreference = 'SilentlyContinue'

$repo = 'setdrift/setdrift-engine'

# Fail throws the message prefixed with setdrift install, the catch at the end prints it
function Fail([string]$msg) { throw "setdrift install: $msg" }

# $IsWindows exists from PowerShell 6, and Windows PowerShell 5.1 only runs on Windows
$onWindows = ($PSVersionTable.PSEdition -eq 'Desktop') -or $IsWindows
# checking which OS this is, each has an archive
if ($onWindows) { $os = 'windows' }
elseif ($IsMacOS) { $os = 'darwin' }
elseif ($IsLinux) { $os = 'linux' }
else { Fail "unsupported OS: download a release from https://github.com/$repo/releases" }

# checking if its Windows, where the environment names the CPU, elsewhere uname does
if ($onWindows) {
  # PROCESSOR_ARCHITEW6432 is the real CPU when 32-bit PowerShell runs on 64-bit Windows
  $cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
} else {
  $cpu = (uname -m)
}
# checking which CPU this is, amd64 and arm64 have an archive
switch -regex ($cpu) {
  '^(AMD64|x86_64|amd64)$' { $arch = 'amd64' }
  '^(ARM64|arm64|aarch64)$' { $arch = 'arm64' }
  default { Fail "unsupported CPU ${cpu}: download a release from https://github.com/$repo/releases" }
}

$version = $env:SETDRIFT_VERSION
# checking if no version was given, if so the latest release is installed
if (-not $version) {
  # reading the latest release's tag from the API, which needs no redirect handling in 5.1
  try {
    $version = (Invoke-RestMethod -UseBasicParsing "https://api.github.com/repos/$repo/releases/latest").tag_name
  } catch {
    Fail "no release found at https://github.com/$repo/releases ($($_.Exception.Message))"
  }
}
# putting the v in front of a version given without it
if (-not $version.StartsWith('v')) { $version = "v$version" }

# Windows archives are zip, the others tar.gz
$ext = if ($os -eq 'windows') { 'zip' } else { 'tar.gz' }
$archive = "setdrift_$($version.Substring(1))_${os}_${arch}.$ext"
# SETDRIFT_DOWNLOAD_URL points at a mirror of the release assets, tests use it too
$base = if ($env:SETDRIFT_DOWNLOAD_URL) { $env:SETDRIFT_DOWNLOAD_URL } else { "https://github.com/$repo/releases/download/$version" }

# downloading into a temporary directory, removed when the install ends
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("setdrift-" + [Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  Write-Host "Downloading setdrift $version for $os/$arch"
  # using WebClient rather than Invoke-WebRequest -OutFile
  # a failed -OutFile download can crash PowerShell 7.4 from a background thread, past any catch
  $web = New-Object Net.WebClient
  try {
    $web.DownloadFile("$base/$archive", (Join-Path $tmp $archive))
    $web.DownloadFile("$base/checksums.txt", (Join-Path $tmp 'checksums.txt'))
  } catch {
    $e = $_.Exception
    # finding the innermost error, which names the real cause
    while ($e.InnerException) { $e = $e.InnerException }
    Fail "download failed from ${base}: $($e.Message)"
  } finally {
    $web.Dispose()
  }

  # reading the archive's checksum from checksums.txt
  $want = $null
  foreach ($line in Get-Content (Join-Path $tmp 'checksums.txt')) {
    $fields = $line -split '\s+'
    # checking if this line is the archive's
    if ($fields.Count -ge 2 -and $fields[1] -eq $archive) { $want = $fields[0].ToLower() }
  }
  # checking if the archive isnt listed
  if (-not $want) { Fail "$archive is not in checksums.txt" }
  $got = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $archive)).Hash.ToLower()
  # checking if the archive matches its checksum, if not the install stops
  if ($got -ne $want) { Fail "checksum mismatch for ${archive}: got $got, want $want" }

  # reading SETDRIFT_REQUIRE_ATTESTATION, unset, empty, 0 or false leave the check optional, any other value requires it
  $require = -not (@('', '0', 'false', 'False', 'FALSE') -ccontains "$env:SETDRIFT_REQUIRE_ATTESTATION")
  # the checksum shows the download is whole, the attestation shows where it came from
  # Invoke-Gh runs the gh program with the arguments and nothing on its input, and gives back its output, with $LASTEXITCODE set
  # Windows PowerShell 5.1 turns a native command's stderr into an error that Stop would throw, so errors only continue while it runs
  $gh = Get-Command gh -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
  function Invoke-Gh([string[]]$ghArgs) {
    $prev = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try { $null | & $gh.Source @ghArgs 2>$null } finally { $ErrorActionPreference = $prev }
  }
  # checking if gh can check the attestation, if not $skip says why
  $skip = $null
  if (-not $gh) {
    $skip = "gh isn't installed"
  } else {
    Invoke-Gh @('auth', 'status', '--hostname', 'github.com') | Out-Null
    if ($LASTEXITCODE -ne 0) {
      $skip = "gh isn't signed in to github.com or can't reach it (gh auth status fails, gh auth login signs in)"
    } elseif (-not ((Invoke-Gh @('attestation', 'verify', '--help')) -join "`n").Contains('--source-ref')) {
      $skip = 'this gh is too old to check the tag an archive was built from (upgrade gh)'
    }
  }
  # checking if gh can check it, if so the archive's attestation must name the release workflow and this version's tag
  if (-not $skip) {
    Invoke-Gh @('attestation', 'verify', (Join-Path $tmp $archive), '--repo', $repo,
      '--signer-workflow', "$repo/.github/workflows/release.yaml", '--source-ref', "refs/tags/$version") | Out-Null
    if ($LASTEXITCODE -ne 0) { Fail "attestation check failed for $archive. GitHub doesn't attest that SetDrift's release workflow built it from $version" }
    Write-Host "Checked the attestation. SetDrift's release workflow built $archive from $version"
  } elseif ($require) {
    Fail "SETDRIFT_REQUIRE_ATTESTATION is set, and the attestation can't be checked, as $skip"
  } else {
    Write-Host "Attestation not checked, as $skip. Set SETDRIFT_REQUIRE_ATTESTATION=1 to require the check"
  }

  $exe = if ($os -eq 'windows') { 'setdrift.exe' } else { 'setdrift' }
  # checking if its a zip, if so Expand-Archive takes it out, otherwise tar takes only the setdrift binary out
  if ($ext -eq 'zip') {
    Expand-Archive -Path (Join-Path $tmp $archive) -DestinationPath (Join-Path $tmp 'x')
  } else {
    New-Item -ItemType Directory -Path (Join-Path $tmp 'x') | Out-Null
    tar -xzf (Join-Path $tmp $archive) -C (Join-Path $tmp 'x') setdrift
    # checking if tar failed
    if ($LASTEXITCODE -ne 0) { Fail "could not extract $archive" }
  }

  $dir = $env:SETDRIFT_INSTALL_DIR
  # checking if no directory was given, if so the default for this OS is used
  if (-not $dir) {
    $dir = if ($onWindows) { Join-Path $env:LOCALAPPDATA 'Programs\setdrift' } else { Join-Path $HOME '.local/bin' }
  }
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  $dest = Join-Path $dir $exe
  Copy-Item -Force (Join-Path (Join-Path $tmp 'x') $exe) $dest
  # checking if its not Windows, if so the binary is made executable
  if (-not $onWindows) { chmod 0755 $dest }

  Write-Host "Installed $(& $dest version) to $dest"

  $sep = [IO.Path]::PathSeparator
  # checking if the directory is missing from this session's PATH
  if (-not (($env:PATH -split [regex]::Escape($sep)) -contains $dir)) {
    # checking if its Windows, if so the user PATH gets it, otherwise the user is told how to add it
    if ($onWindows) {
      # the user's PATH, for new terminals, and this session's
      $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
      # checking if the user PATH lacks it, if so its added
      if (-not (($userPath -split ';') -contains $dir)) {
        [Environment]::SetEnvironmentVariable('Path', ($(if ($userPath) { "$userPath;" } else { '' }) + $dir), 'User')
      }
      $env:PATH = "$env:PATH;$dir"
      Write-Host "Added $dir to your user PATH (open a new terminal for other windows)."
    } else {
      Write-Host "Add $dir to your PATH, e.g.: export PATH=`"${dir}:`$PATH`""
    }
  }
  Write-Host 'Next: setdrift export   (reads your current kubeconfig context; changes nothing)'
} finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
} catch {
  $msg = $_.Exception.Message
  # prefixing the message with setdrift install when it doesnt have it yet
  if (-not $msg.StartsWith('setdrift install:')) { $msg = "setdrift install: $msg" }
  Write-Host $msg -ForegroundColor Red
  # setting LASTEXITCODE so a script that runs irm | iex can check it afterwards
  $global:LASTEXITCODE = 1
}
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
