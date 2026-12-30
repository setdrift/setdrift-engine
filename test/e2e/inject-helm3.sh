#!/usr/bin/env bash
# sourced by the inject-*.sh scripts after they set work and context, adds a fourth way of creating the Pods, helm install with Helm 3
# Helm 4 creates with Apply, Helm 3 with Update and the field manager helm, the same path as kubectl create
# set HELM3 to a Helm 3 binary to add it, without HELM3 the scripts make their Pods the three usual ways
#
#   HELM3=/path/to/helm3 inject-dapr.sh

helm3=${HELM3:-}
hows=(create apply helm)
# checking if a Helm 3 was given, if so its version must be 3
if [[ -n $helm3 ]]; then
  if [[ $(HELM_DATA_HOME=$work/helm3/data e2e_deadline "$helm3" version --short 2>/dev/null) != v3.* ]]; then
    echo "HELM3 must name a Helm 3 binary, $helm3 isnt one" >&2
    exit 1
  fi
  hows+=(helm3)
fi

# helm3_install takes the Pods' files and any helm args after --, and installs them with Helm 3 as the release shop-pods3, doing nothing without HELM3
helm3_install() {
  [[ -n $helm3 ]] || return 0
  local files=() chart=$work/chart3
  while (($#)) && [[ $1 != -- ]]; do
    files+=("$1")
    shift
  done
  [[ ${1:-} != -- ]] || shift
  mkdir -p "$chart/templates"
  printf 'apiVersion: v2\nname: shop-pods3\nversion: 0.1.0\n' >"$chart/Chart.yaml"
  local f
  for f in "${files[@]}"; do cat "$f" && echo ---; done >"$chart/templates/pods.yaml"
  HELM_CONFIG_HOME=$work/helm3/config HELM_DATA_HOME=$work/helm3/data HELM_CACHE_HOME=$work/helm3/cache \
    e2e_deadline "$helm3" --kube-context "$context" install shop-pods3 "$chart" -n shop "$@" >/dev/null
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
