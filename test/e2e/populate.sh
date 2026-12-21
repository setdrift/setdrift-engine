#!/usr/bin/env bash
# fills the e2e cluster with what the export has to handle
# that is Argo CD, Flux and External Secrets Operator with real apps, a Helm release, and objects written by client-side apply, server-side apply and imperative kubectl
# it adds a CRD with a custom resource, finished and running Jobs, bare Pods, and an object stuck in deletion
# its safe to run again
set -euo pipefail

# reading the context and region, the EKS cluster of cluster.sh by default
here=$(cd "$(dirname "$0")" && pwd)
context=${E2E_CONTEXT:-$("$here/cluster.sh" context)}
region=${E2E_REGION:-${AWS_REGION:-us-east-2}}
# platform picks which fixtures of a cloud apply, eks, aks or gke, cloud-run.sh sets it
platform=${E2E_PLATFORM:-eks}
# k takes kubectl arguments and runs them against the context of the cluster
k() { kubectl --context "$context" "$@"; }
# touch_cluster records use of the EKS cluster for its reaper
# the AKS and GKE runs in aks.sh and gke.sh delete their cluster themselves and set E2E_NO_TOUCH, so it skips them
touch_cluster() { [[ -n ${E2E_NO_TOUCH:-} ]] || "$here/cluster.sh" touch; }

# the versions of the tools populate.sh installs
ARGOCD_VERSION=v3.6.1
FLUX_VERSION=v2.10.0
ESO_CHART_VERSION=2.15.0

# invoking touch_cluster so the reaper counts the run as use, its defined above
touch_cluster

# installing the GitOps tools and External Secrets Operator
k create namespace argocd --dry-run=client -o yaml | k apply -f -
k apply -n argocd --server-side --force-conflicts \
  -f "https://raw.githubusercontent.com/argoproj/argo-cd/$ARGOCD_VERSION/manifests/install.yaml" >/dev/null
k apply --server-side --force-conflicts \
  -f "https://github.com/fluxcd/flux2/releases/download/$FLUX_VERSION/install.yaml" >/dev/null
# building setdrift if its missing and installing the setdrift-chart-repo plugin if helm doesnt have it
export PATH="$here/../../bin:$PATH"
[[ -x $here/../../bin/setdrift ]] || make -C "$here/../.." build >/dev/null
helm plugin list 2>/dev/null | grep -q '^setdrift-chart-repo' ||
  helm plugin install "$here/../../contrib/helm/setdrift-chart-repo" >/dev/null
# waiting until every node is Ready and the system deployments are up, since a cluster reported ready can still be starting them
k wait --for=condition=Ready nodes --all --timeout=300s >/dev/null
k -n kube-system wait --for=condition=Available deployment --all --timeout=300s >/dev/null
# streaming what the nodes and the operator's pods are doing while it installs, to stderr with a diag prefix, so a slow start shows its cause in the run's log
diag() {
  while :; do
    echo "diag $(date +%H:%M:%S)"
    {
      k get nodes --no-headers
      k top nodes --no-headers 2>/dev/null || true
      k -n external-secrets get pods -o wide --no-headers 2>/dev/null || true
      k -n external-secrets get events --sort-by=.lastTimestamp --no-headers 2>/dev/null | tail -5 || true
    } 2>&1 | sed 's/^/diag   /'
    sleep 15
  done >&2
}
diag &
diag_pid=$!
trap 'kill "$diag_pid" 2>/dev/null || true' EXIT
# installing External Secrets Operator through the setdrift-chart-repo post-renderer, so the export can name the chart repository
# sd-chart below isnt installed that way, so RESTORE.md shows the hints of its chart instead
helm --kube-context "$context" upgrade --install external-secrets external-secrets \
  --repo https://charts.external-secrets.io --version "$ESO_CHART_VERSION" \
  --post-renderer setdrift-chart-repo --post-renderer-args --chart-repo=https://charts.external-secrets.io \
  -n external-secrets --create-namespace --wait --timeout 10m >/dev/null || {
  # showing why the operator didnt come up, a fresh one node cluster is sometimes slow to pull or schedule it
  k -n external-secrets get pods -o wide || true
  k -n external-secrets describe pods | tail -40 || true
  k -n external-secrets get events --sort-by=.lastTimestamp | tail -20 || true
  exit 1
}
kill "$diag_pid" 2>/dev/null || true
# waiting until the CRDs of the tools are established, so the fixtures that use them apply
k wait --for condition=established --timeout=120s \
  crd/applications.argoproj.io crd/gitrepositories.source.toolkit.fluxcd.io \
  crd/kustomizations.kustomize.toolkit.fluxcd.io crd/clustersecretstores.external-secrets.io

# applying the fixtures, the StorageClass and the external secrets store only on EKS
[[ $platform == eks ]] && k apply -f "$here/fixtures/05-storage-eks.yaml"
k apply -f "$here/fixtures/10-cluster.yaml"
# waiting for the CRDs from 10-cluster.yaml before the objects that use them
k wait --for condition=established --timeout=60s crd/widgets.example.com crd/buckets.s3.services.k8s.aws
k apply -f "$here/fixtures/20-apps.yaml"
k apply -f "$here/fixtures/20-apps-$platform.yaml"
k apply -f "$here/fixtures/25-cloud-resources.yaml"
k apply --server-side -f "$here/fixtures/30-ssa.yaml"
k apply -f "$here/fixtures/40-argocd.yaml"
k apply -f "$here/fixtures/50-flux.yaml"
[[ $platform == eks ]] && sed "s/REGION/$region/" "$here/fixtures/60-external-secrets.yaml" | k apply -f -
# checking if Cilium serves its own policy kind, if so its fixture is applied
k get crd ciliumnetworkpolicies.cilium.io >/dev/null 2>&1 && k apply -f "$here/fixtures/70-cilium.yaml"

# imperative objects, with no last-applied annotation and one field manager per command
ns=sd-imperative
# checking if the hello deployment is missing, if so the imperative objects are made
if ! k -n $ns get deployment hello >/dev/null 2>&1; then
  k -n $ns create deployment hello --image=public.ecr.aws/nginx/nginx:1.27 --replicas=2
  k -n $ns expose deployment hello --port 80
  k -n $ns create configmap flags --from-literal=beta=true
  k -n $ns create secret generic api-key --from-literal=key=imperative-test-value
  k -n $ns run toolbox --image=public.ecr.aws/docker/library/busybox:1.36 --restart=Never -- sleep infinity
  k -n $ns scale deployment hello --replicas=3
  k -n $ns set image deployment/hello nginx=public.ecr.aws/nginx/nginx:1.27.3
  k -n $ns label deployment hello tier=frontend
  k -n $ns annotate deployment hello owner=team-a
  k -n $ns set env deployment/hello MODE=prod
  k -n $ns rollout restart deployment/hello
  # editing a client-side-applied object afterwards
  k -n sd-apps scale deployment web --replicas=3
  k -n sd-apps rollout restart deployment/web
fi

# deleting the stuck ConfigMap without waiting, so it stays in deletion behind its finalizer
k -n sd-apps delete configmap stuck --wait=false --ignore-not-found

# checking if the sd-chart Helm release is missing, if so its installed from a local chart with no repository
if ! helm --kube-context "$context" status sd-chart -n sd-helm >/dev/null 2>&1; then
  chart=$(mktemp -d)
  helm create "$chart/chart" >/dev/null
  sed -i.bak 's#repository: nginx#repository: public.ecr.aws/nginx/nginx#; s#tag: ""#tag: "1.27"#' "$chart/chart/values.yaml"
  helm --kube-context "$context" install sd-chart "$chart/chart" -n sd-helm --create-namespace >/dev/null
  rm -rf "$chart"
fi

# waiting until Flux has applied podinfo, so the export holds what Flux will make on the target
k -n flux-system wait kustomization/podinfo --for=condition=Ready --timeout=300s >/dev/null

# invoking touch_cluster again, so the end of the run counts as use
touch_cluster
echo "Populated $context"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
