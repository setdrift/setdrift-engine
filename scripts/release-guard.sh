#!/usr/bin/env bash
# the release lock: release.yaml and chart.yaml run these before they publish anything
#
#   release-guard.sh ref [prefix]         this run is for a version tag of setdrift/setdrift-engine on main: v* for the engine,
#                                         <prefix>v* for something released apart from it, like gatekeeper- for the gatekeeper
#   release-guard.sh absent <repo> <tag>  ghcr.io/<repo>:<tag> isn't published yet, so a re-run can't overwrite it;
#                                         set GHCR_TOKEN for a package that's private or not published yet
#
# ref reads GITHUB_REPOSITORY, GITHUB_REF and GITHUB_SHA, and needs main's history (checkout with fetch-depth: 0)
# absent fails closed: anything but a clear not-found from the registry refuses the publish
set -euo pipefail

semver='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$'

refuse() {
  echo "::error::$*" >&2
  exit 1
}

check_ref() {
  prefix=${1:-}
  # a public repo's reusable workflow can be called from another repo, where the signature would still name this file
  [ "${GITHUB_REPOSITORY:-}" = setdrift/setdrift-engine ] ||
    refuse "releases run only in setdrift/setdrift-engine, not ${GITHUB_REPOSITORY:-unknown}"

  case "${GITHUB_REF:-}" in
    refs/tags/*) ;;
    *) refuse "releases run only from a version tag, not ${GITHUB_REF:-unknown}" ;;
  esac
  tag=${GITHUB_REF#refs/tags/}
  # the engine's releases and a prefixed release never answer to each other's tags
  [ -z "$prefix" ] || [ "${tag#"$prefix"}" != "$tag" ] || refuse "$tag isn't a version tag like ${prefix}v0.1.0"
  [[ "${tag#"$prefix"}" =~ $semver ]] || refuse "$tag isn't a version tag like ${prefix}v0.5.0"

  [ -n "${GITHUB_SHA:-}" ] || refuse "GITHUB_SHA isn't set"
  git fetch --quiet --no-tags origin +refs/heads/main:refs/remotes/origin/main
  git merge-base --is-ancestor "$GITHUB_SHA" origin/main ||
    refuse "$tag points at $GITHUB_SHA, which isn't on main"

  echo "release lock: $tag is a version tag on main"
}

check_absent() {
  repo=$1 tag=$2
  # anonymous first, which a public package answers; ghcr.io denies an anonymous token for a private package and for one never published,
  # so with GHCR_TOKEN set (the workflow's own token, packages: read) it asks again as the workflow, which tells those two apart.
  # the token goes to curl on stdin, never on its command line
  token=$(curl -sS "https://ghcr.io/token?scope=repository:$repo:pull" | jq -r '.token // empty') ||
    refuse "can't ask ghcr.io whether $repo:$tag exists"
  if [ -z "$token" ] && [ -n "${GHCR_TOKEN:-}" ]; then
    token=$(printf 'user = "%s:%s"\n' "${GITHUB_ACTOR:-setdrift}" "$GHCR_TOKEN" |
      curl -fsS -K - "https://ghcr.io/token?scope=repository:$repo:pull" | jq -r '.token // empty') ||
      refuse "can't ask ghcr.io whether $repo:$tag exists"
  fi
  [ -n "$token" ] || refuse "ghcr.io gave no token for $repo"
  code=$(curl -sS -o /dev/null -w '%{http_code}' -I \
    -H "Authorization: Bearer $token" \
    -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
    "https://ghcr.io/v2/$repo/manifests/$tag") || code=error
  case "$code" in
    404) echo "release lock: ghcr.io/$repo:$tag isn't published yet" ;;
    200) refuse "ghcr.io/$repo:$tag is already published, and a version is never published twice. Release a new version" ;;
    *) refuse "ghcr.io answered $code for $repo:$tag, so the publish stops rather than risk an overwrite" ;;
  esac
}

case "${1:-}" in
  ref)
    [ $# -le 2 ] || refuse "usage: release-guard.sh ref [prefix]"
    check_ref "${2:-}"
    ;;
  absent)
    [ $# -eq 3 ] || refuse "usage: release-guard.sh absent <repo> <tag>"
    check_absent "$2" "$3"
    ;;
  *) refuse "usage: release-guard.sh ref [prefix] | absent <repo> <tag>" ;;
esac

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
