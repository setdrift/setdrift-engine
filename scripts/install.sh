#!/bin/sh
# installs the setdrift cli from the latest GitHub release, or the release SETDRIFT_VERSION names
# run it with curl -fsSL https://setdrift.io/install.sh | sh
# it downloads the archive for this OS and CPU and checks it against the release's checksums.txt
# then, when gh is installed and signed in, it checks GitHub's attestation that the release workflow built the archive from the release's tag
# SETDRIFT_REQUIRE_ATTESTATION=1 (any value but empty, 0 or false, in any case) makes an unchecked attestation stop the install instead of skipping that check
# then it installs the binary to SETDRIFT_INSTALL_DIR, else /usr/local/bin when writable, else ~/.local/bin
# it runs on macOS and Linux, on Windows scripts/install.ps1 installs from PowerShell
set -eu

repo=setdrift/setdrift-engine

# say prints a message to stderr, so a piped install still shows it
say() { printf '%s\n' "$*" >&2; }
# fail prints the message, prefixed with setdrift install, and exits with 1, a terminal error
fail() { say "setdrift install: $*"; exit 1; }
# need checks that a command is installed, and fails naming it when it isnt
need() { command -v "$1" >/dev/null 2>&1 || fail "needs $1"; }

need uname
# checking which OS this is, macOS and Linux have an archive, Windows is pointed at install.ps1
case $(uname -s) in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  MINGW* | MSYS* | CYGWIN*)
    fail "on Windows, install from PowerShell: irm https://setdrift.io/install.ps1 | iex" ;;
  *) fail "unsupported OS $(uname -s): download a release from https://github.com/$repo/releases" ;;
esac
# checking which CPU this is, amd64 and arm64 have an archive
case $(uname -m) in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) fail "unsupported CPU $(uname -m): download a release from https://github.com/$repo/releases" ;;
esac
need curl
need tar

version=${SETDRIFT_VERSION:-}
# checking if no version was given, if so the latest release is installed
if [ -z "$version" ]; then
  # reading the latest release's tag from where /releases/latest redirects
  version=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest" | sed 's#.*/tag/##')
  # checking if the redirect named a tag, if not theres no release
  case $version in v*) ;; *) fail "no release found at https://github.com/$repo/releases" ;; esac
fi
# putting the v in front of a version given without it
case $version in v*) ;; *) version=v$version ;; esac

archive="setdrift_${version#v}_${os}_${arch}.tar.gz"
# SETDRIFT_DOWNLOAD_URL points at a mirror of the release assets, tests use it too
base=${SETDRIFT_DOWNLOAD_URL:-"https://github.com/$repo/releases/download/$version"}
# downloading into a temporary directory, removed when the script exits
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

say "Downloading setdrift $version for $os/$arch"
curl -fsSL -o "$tmp/$archive" "$base/$archive" || fail "download failed: $base/$archive"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" || fail "download failed: $base/checksums.txt"

# reading the archive's checksum from checksums.txt and failing when its not listed
want=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")
[ -n "$want" ] || fail "$archive is not in checksums.txt"
# checking if sha256sum is installed, as on Linux, if not shasum takes its place, as on macOS
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
else
  need shasum
  got=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
fi
# checking if the archive matches its checksum, if not the install stops
[ "$got" = "$want" ] || fail "checksum mismatch for $archive: got $got, want $want"

# reading SETDRIFT_REQUIRE_ATTESTATION, unset, empty, 0 or false in any case leave the check optional, any other value requires it
case $(printf %s "${SETDRIFT_REQUIRE_ATTESTATION:-}" | tr '[:upper:]' '[:lower:]') in
  "" | 0 | false) require= ;;
  *) require=1 ;;
esac
# the checksum shows the download is whole, the attestation shows where it came from
# checking if gh can check the attestation, if not skip says why, every gh call reads nothing from the terminal
skip=
if ! command -v gh >/dev/null 2>&1; then
  skip="gh isn't installed"
elif ! gh auth status --hostname github.com </dev/null >/dev/null 2>&1; then
  skip="gh isn't signed in to github.com or can't reach it (gh auth status fails, gh auth login signs in)"
elif ! gh attestation verify --help </dev/null 2>/dev/null | grep -q -- --source-ref; then
  skip="this gh is too old to check the tag an archive was built from (upgrade gh)"
fi
# checking if gh can check it, if so the archive's attestation must name the release workflow and this version's tag
if [ -z "$skip" ]; then
  gh attestation verify "$tmp/$archive" --repo "$repo" \
    --signer-workflow "$repo/.github/workflows/release.yaml" --source-ref "refs/tags/$version" </dev/null >/dev/null ||
    fail "attestation check failed for $archive. GitHub doesn't attest that SetDrift's release workflow built it from $version"
  say "Checked the attestation. SetDrift's release workflow built $archive from $version"
elif [ -n "$require" ]; then
  fail "SETDRIFT_REQUIRE_ATTESTATION is set, and the attestation can't be checked, as $skip"
else
  say "Attestation not checked, as $skip. Set SETDRIFT_REQUIRE_ATTESTATION=1 to require the check"
fi

# taking only the setdrift binary out of the archive
tar -xzf "$tmp/$archive" -C "$tmp" setdrift

dir=${SETDRIFT_INSTALL_DIR:-}
# checking if no directory was given, if so /usr/local/bin is used when writable, else ~/.local/bin
if [ -z "$dir" ]; then
  if [ -w /usr/local/bin ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
fi
mkdir -p "$dir"
# installing with install, or with cp and chmod where install isnt there
install -m 0755 "$tmp/setdrift" "$dir/setdrift" 2>/dev/null || { cp "$tmp/setdrift" "$dir/setdrift" && chmod 0755 "$dir/setdrift"; }

say "Installed $("$dir/setdrift" version) to $dir/setdrift"
# checking if the directory is on the PATH, if not the user is told to add it
case ":$PATH:" in
  *":$dir:"*) ;;
  *) say "Add $dir to your PATH, e.g.: export PATH=\"$dir:\$PATH\"" ;;
esac
say "Next: setdrift export   (reads your current kubeconfig context; changes nothing)"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
