#!/usr/bin/env bash
# the fixtures' pinned inputs and namespaces, a part of e2e-lib.sh, which sources every part in order, never source it on its own

# the versions of what populate.sh installs, downloaded and checked by e2e_fetch_inputs before any cluster bills
e2e_argocd_version=v3.6.1
e2e_flux_version=v2.10.0
e2e_eso_chart_version=2.15.0

e2e_inputs=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/inputs

# the namespaces the fixtures make, which a fixture run renames sd-e2e-<run>-<name> so they are its own and easy to tell apart
e2e_fixture_namespaces="sd-apps sd-ssa sd-imperative sd-flux sd-argo sd-helm sd-identity"

# e2e_ns takes a namespace of the fixtures and prints the name it has in this run
# on a fixture run, when E2E_FIXTURE_RUN holds the run's id, sd-apps is sd-e2e-<run>-apps, on any other run its sd-apps
e2e_ns() {
  local n
  if [[ -n ${E2E_FIXTURE_RUN:-} ]]; then
    for n in $e2e_fixture_namespaces; do
      [[ $1 == "$n" ]] && { echo "sd-e2e-$E2E_FIXTURE_RUN-${1#sd-}"; return 0; }
    done
  fi
  echo "$1"
}

# e2e_fetch_inputs downloads the manifests and chart populate.sh installs into the inputs cache and checks each against inputs.sha256
# it runs before any cluster exists, so no install fetches from the internet while a cluster bills, only images and Flux's podinfo source
# each download is retried on the fetch class for up to 10 minutes, so an outage of GitHub or the chart repo waits instead of failing the run
# a download lands in a .part file first, so a cut one never passes for a cached input, and CI keeps the folder in actions/cache
e2e_fetch_inputs() {
  local f
  mkdir -p "$e2e_inputs"
  [[ -s $e2e_inputs/argocd-$e2e_argocd_version.yaml ]] ||
    e2e_fetch_url "https://raw.githubusercontent.com/argoproj/argo-cd/$e2e_argocd_version/manifests/install.yaml" "argocd-$e2e_argocd_version.yaml" || return 1
  [[ -s $e2e_inputs/flux-$e2e_flux_version.yaml ]] ||
    e2e_fetch_url "https://github.com/fluxcd/flux2/releases/download/$e2e_flux_version/install.yaml" "flux-$e2e_flux_version.yaml" || return 1
  if [[ ! -s $e2e_inputs/external-secrets-$e2e_eso_chart_version.tgz ]]; then
    rm -rf "$e2e_inputs/.part.d"
    mkdir -p "$e2e_inputs/.part.d"
    retry fetch "${E2E_FETCH_SECONDS:-600}" -- helm pull external-secrets --repo https://charts.external-secrets.io \
      --version "$e2e_eso_chart_version" -d "$e2e_inputs/.part.d" >/dev/null || { rm -rf "$e2e_inputs/.part.d"; return 1; }
    mv "$e2e_inputs/.part.d/external-secrets-$e2e_eso_chart_version.tgz" "$e2e_inputs/" && rm -rf "$e2e_inputs/.part.d"
  fi
  # checking each file against its pinned digest, a mismatch stops the run before it spends anything
  (cd "$e2e_inputs" && shasum -a 256 -c "$e2e_lib_dir/inputs.sha256" >/dev/null) || {
    say "an input doesnt match test/e2e/inputs.sha256, see $e2e_inputs"
    for f in "$e2e_inputs"/*; do shasum -a 256 "$f" >&2; done
    return 1
  }
}

# e2e_fetch_url takes a URL and a file name, and downloads the URL to that name in the inputs cache, retried on the fetch class
e2e_fetch_url() {
  local fetch_url=$1 fetch_out=$e2e_inputs/$2
  rm -f "$fetch_out.part"
  retry fetch "${E2E_FETCH_SECONDS:-600}" -- curl -fsSL --retry 3 --connect-timeout 20 --max-time 300 -o "$fetch_out.part" "$fetch_url" ||
    { rm -f "$fetch_out.part"; return 1; }
  mv "$fetch_out.part" "$fetch_out"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
