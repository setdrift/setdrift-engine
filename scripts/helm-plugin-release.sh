#!/usr/bin/env bash
# packages the Helm post-renderer plugin for a release, GoReleaser runs it as a before hook (.goreleaser.yaml)
#
#   helm-plugin-release.sh <version>    writes bin/helm-plugin/setdrift-chart-repo-<version>.tgz, and its .prov when signing is set up
#
# plugin.yaml's version is set to <version>, the release's version without the v, so the plugin and the release always match
# Helm 4 checks the .prov against the archive's own file name, so the asset keeps the name helm plugin package gives it
#
# signing is set up when HELM_PLUGIN_SIGNING_KEY_FILE names an ASCII-armored PGP secret key, release.yaml writes it from a secret
#   HELM_PLUGIN_SIGNING_KEY_ID          the key's user ID, or a part of it, defaults to "SetDrift Helm plugin"
#   HELM_PLUGIN_SIGNING_PASSPHRASE      the key's passphrase, passed to Helm on standard input, never as an argument
# signing needs Helm 4 (helm plugin package), the unsigned archive needs only tar
# without the key the archive is unsigned, and Helm 4 installs it only with --verify=false
set -euo pipefail

version=${1:?usage: helm-plugin-release.sh <version>}
name=setdrift-chart-repo
root=$(cd "$(dirname "$0")/.." && pwd)
out=$root/bin/helm-plugin
key_file=${HELM_PLUGIN_SIGNING_KEY_FILE:-}
key_id=${HELM_PLUGIN_SIGNING_KEY_ID:-SetDrift Helm plugin}

# a stale archive from an earlier run must never reach a release
rm -rf "$out"
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

cp -R "$root/contrib/helm/$name" "$work/$name"
# the one version line, at the start of a line, so a comment can't match
sed "s/^version: .*/version: $version/" "$root/contrib/helm/$name/plugin.yaml" >"$work/$name/plugin.yaml"
grep -qx "version: $version" "$work/$name/plugin.yaml" || {
  echo "plugin.yaml has no version line to set" >&2
  exit 1
}

if [ -z "$key_file" ]; then
  echo "HELM_PLUGIN_SIGNING_KEY_FILE is not set: the Helm plugin is published unsigned"
  COPYFILE_DISABLE=1 tar -C "$work" -czf "$out/$name-$version.tgz" "$name"
  exit 0
fi

[ -f "$key_file" ] || {
  echo "HELM_PLUGIN_SIGNING_KEY_FILE names a file that isn't there" >&2
  exit 1
}
printf '%s' "${HELM_PLUGIN_SIGNING_PASSPHRASE:-}" |
  helm plugin package "$work/$name" --sign --keyring "$key_file" --key "$key_id" --passphrase-file - -d "$out"
# checks the signature as a user's Helm will, against the public half of the same key
helm plugin verify "$out/$name-$version.tgz" --keyring "$key_file"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
