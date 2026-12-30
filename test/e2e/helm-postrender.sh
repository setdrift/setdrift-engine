#!/usr/bin/env bash
# checks the Helm post-renderer on a one-node kind cluster, for free, with Helm 3 and Helm 4
# Helm 3 runs contrib/helm's postrender.sh as --post-renderer, Helm 4 the plugin installed from its folder and from make helm-plugin's archive
# each install must leave setdrift.io/chart-repo on every object of a small shop chart, with only kubectl-setdrift on PATH
#
#   HELM3=/path/to/helm3 HELM4=/path/to/helm4 helm-postrender.sh
#
# HELM4 defaults to helm on PATH, and either check is skipped when its Helm is missing or the wrong major version
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
e2e_bound_clis 120
root=$(cd "$here/../.." && pwd)
name=sd-helm-post-$(date -u +%m%d%H%M%S)
helm3=${HELM3:-}
helm4=${HELM4:-$(type -P helm || true)}

# cleanup deletes the cluster and the run's folder however the run ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  kind delete cluster --name "$name" >/dev/null 2>&1 || true
  rm -rf "$work"
  exit "$rc"
}
e2e_traps cleanup
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig

# major prints a Helm binary's major version, 3 or 4, or nothing when there is no binary
major() {
  [ -n "$1" ] && [ -x "$1" ] || return 0
  HELM_DATA_HOME=$work/empty "$1" version --short 2>/dev/null | sed -n 's/^v\([0-9]*\)\..*/\1/p'
}

# helm_in runs one Helm with its own config, data and cache folders, so it never reads or changes your plugins and repositories
helm_in() {
  local home=$work/$1 bin=$2
  shift 2
  HELM_CONFIG_HOME=$home/config HELM_DATA_HOME=$home/data HELM_CACHE_HOME=$home/cache \
    PATH=$work/bin:/usr/bin:/bin e2e_deadline "$bin" "$@"
}

# check fails unless the shop chart's objects in namespace $1 carry the chart-repo annotation $2
check() {
  local kind got
  for kind in configmap/shop-config service/shop; do
    got=$(kubectl -n "$1" get "$kind" -o jsonpath='{.metadata.annotations.setdrift\.io/chart-repo}')
    if [ "$got" != "$2" ]; then
      echo "FAIL $1 $kind has setdrift.io/chart-repo=\"$got\", want \"$2\"" >&2
      exit 1
    fi
  done
  echo "ok   $1 carries setdrift.io/chart-repo=$2"
}

v3=$(major "$helm3")
v4=$(major "$helm4")
[ "$v3" = 3 ] || { echo "skip Helm 3, set HELM3 to a Helm 3.10 or later binary"; helm3=; }
[ "$v4" = 4 ] || { echo "skip Helm 4, set HELM4 to a Helm 4 binary"; helm4=; }
[ -n "$helm3$helm4" ] || { echo "no Helm to check" >&2; exit 1; }

# building kubectl-setdrift and the plugin archive, and putting only kubectl-setdrift on the Helms' PATH
make -C "$root" -s plugin helm-plugin
mkdir -p "$work/bin"
cp "$root/bin/kubectl-setdrift" "$work/bin/"

# writing the shop chart, a ConfigMap and a Service so nothing needs an image
mkdir -p "$work/shop/templates"
printf 'apiVersion: v2\nname: shop\nversion: 0.1.0\n' >"$work/shop/Chart.yaml"
cat >"$work/shop/templates/shop.yaml" <<'EOF'
apiVersion: v1
kind: ConfigMap
metadata:
  name: shop-config
data:
  greeting: hello
---
apiVersion: v1
kind: Service
metadata:
  name: shop
spec:
  selector:
    app: shop
  ports:
    - port: 80
EOF

kind create cluster --name "$name" --wait 120s

if [ -n "$helm3" ]; then
  helm_in h3 "$helm3" version --short
  post=$root/contrib/helm/setdrift-chart-repo/postrender.sh
  helm_in h3 "$helm3" install shop "$work/shop" -n acme3 --create-namespace \
    --post-renderer "$post" --post-renderer-args --chart-repo=oci://registry.example.com/charts >/dev/null
  check acme3 oci://registry.example.com/charts
  helm_in h3 "$helm3" upgrade shop "$work/shop" -n acme3 \
    --post-renderer "$post" --post-renderer-args --chart-repo=https://charts.example.com >/dev/null
  check acme3 https://charts.example.com
fi

if [ -n "$helm4" ]; then
  helm_in h4 "$helm4" version --short
  helm_in h4 "$helm4" plugin install "$root/contrib/helm/setdrift-chart-repo" >/dev/null
  helm_in h4 "$helm4" install shop "$work/shop" -n acme4 --create-namespace \
    --post-renderer setdrift-chart-repo --post-renderer-args --chart-repo=oci://registry.example.com/charts >/dev/null
  check acme4 oci://registry.example.com/charts
  # the archive is unsigned until releases sign it, so Helm 4 installs it only with --verify=false
  helm_in h4 "$helm4" plugin uninstall setdrift-chart-repo >/dev/null
  helm_in h4 "$helm4" plugin install --verify=false "$root/bin/setdrift-chart-repo.tgz" >/dev/null 2>&1
  helm_in h4 "$helm4" upgrade shop "$work/shop" -n acme4 \
    --post-renderer setdrift-chart-repo --post-renderer-args --chart-repo=https://charts.example.com >/dev/null
  check acme4 https://charts.example.com
fi

echo "pass"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
