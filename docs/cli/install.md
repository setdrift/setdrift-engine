# Install

One command for each tool, for Intel/AMD and ARM:

| Tool | Command |
|---|---|
| Homebrew (macOS, Linux) | `brew install setdrift/tap/setdrift` |
| curl (macOS, Linux, WSL) | `curl -fsSL https://setdrift.io/install.sh \| sh` |
| PowerShell (Windows) | `irm https://setdrift.io/install.ps1 \| iex` |
| Go 1.27+ (any OS) | `go install setdrift.io/setdrift-engine/cmd/setdrift@latest` |

## The install scripts

The curl and PowerShell scripts download the latest release for your OS and CPU, check it against the release's `checksums.txt`, and install `setdrift`. The checksum shows the download is whole, not where it came from, since `checksums.txt` comes from the same release. From v0.7.0, the release after v0.6.1, `install.sh` also checks GitHub's attestation that SetDrift's release workflow built the archive from the release's tag, when `gh` is installed, signed in and new enough. Without that, it says why the attestation wasn't checked and installs anyway, unless you set `SETDRIFT_REQUIRE_ATTESTATION=1` (any value but empty, `0` or `false`, in any case). Until v0.7.0 is out, the script checks the checksum only, so check the attestation by hand as [Checking a release](#checking-a-release) shows. `install.ps1` checks the checksum only.

- `install.sh` installs to `/usr/local/bin` when it can write there, else `~/.local/bin`.
- `install.ps1` installs to `%LOCALAPPDATA%\Programs\setdrift` and adds it to your user PATH.

`SETDRIFT_VERSION=v0.6.1` installs a given release, and `SETDRIFT_INSTALL_DIR` sets the directory. Neither script needs administrator rights.

From v0.7.0, `https://setdrift.io/install.sh` and `install.ps1` redirect to the scripts attached to the latest release, not the main branch. To read a script before you run it, download it first.

```sh
curl -fsSLo install.sh https://setdrift.io/install.sh
less install.sh
sh install.sh
```

## Manual installation

Every archive is on the [releases](https://github.com/setdrift/setdrift-engine/releases) page, a `.tar.gz` for macOS and Linux and a `.zip` for Windows. Unpack it and put `setdrift` on your PATH.

On a machine without internet access, download the archive and `checksums.txt` elsewhere, check them as below, and copy the archive over. `setdrift` itself needs no internet access, only your cluster's API server, and your cloud's API with `--cloud`.

## Checking a release

GitHub attests where each archive was built. To check one by hand, with its checksum too:

```sh
gh attestation verify setdrift_0.6.1_linux_amd64.tar.gz --repo setdrift/setdrift-engine \
  --signer-workflow setdrift/setdrift-engine/.github/workflows/release.yaml --source-ref refs/tags/v0.6.1
grep setdrift_0.6.1_linux_amd64.tar.gz checksums.txt | sha256sum -c        # Linux
grep setdrift_0.6.1_linux_amd64.tar.gz checksums.txt | shasum -a 256 -c    # macOS
```

## As a kubectl plugin

`setdrift` also runs as `kubectl setdrift` when it's on the PATH as `kubectl-setdrift`. It isn't in krew yet, so either copy or link the installed binary under that name, or build it from source with `make plugin`.

```sh
ln -s "$(command -v setdrift)" ~/.local/bin/kubectl-setdrift
```

## Check it works

```sh
setdrift version
```

To upgrade later, see [Upgrade](upgrade.md).

## Uninstall

| Installed with | Uninstall |
|---|---|
| Homebrew | `brew uninstall setdrift` |
| curl | Delete `setdrift` from where the script said it installed it, `/usr/local/bin` or `~/.local/bin` |
| PowerShell | Delete `%LOCALAPPDATA%\Programs\setdrift`, and remove it from your user PATH |
| Go | Delete `setdrift` from `$(go env GOPATH)/bin` |

`setdrift` keeps no settings or cache of its own. Exports and snapshots are wherever you wrote them.
