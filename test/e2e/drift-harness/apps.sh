#!/usr/bin/env bash
# installs the apps of the drift harness the way real teams do, sourced by drift-harness.sh once the cluster is gated ready
# Argo CD and Flux come from the pinned inputs of e2e-lib.sh, the apps from the pins in pins.sh
# the caller sets context, work and e2e_ctx, and has sourced e2e-lib.sh

# shellcheck source=pins.sh
source "$(dirname "${BASH_SOURCE[0]}")/pins.sh"

# dh_tools installs Argo CD and Flux from the checked inputs, server-side and retried, then waits for both
dh_tools() {
  kc create namespace argocd --dry-run=client -o yaml | kc apply -f - >/dev/null
  kc apply -n argocd --server-side --force-conflicts -f "$e2e_inputs/argocd-$e2e_argocd_version.yaml" >/dev/null
  kc apply --server-side --force-conflicts -f "$e2e_inputs/flux-$e2e_flux_version.yaml" >/dev/null
  kc apply --server-side -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/$dh_gateway_api_version/standard-install.yaml" >/dev/null
  e2e_wait_until 600 "Argo CD available" e2e_all_available "$context" argocd
  e2e_wait_until 600 "Flux available" e2e_all_available "$context" flux-system
}

# dh_argo_clone clones argocd-example-apps at its pin, for the helm upgrade the drift makes over helm-guestbook
dh_argo_clone() {
  [[ -d $work/argocd-example-apps ]] && return 0
  git clone -q "$dh_argo_apps_repo" "$work/argocd-example-apps"
  git -C "$work/argocd-example-apps" checkout -q "$dh_argo_apps_rev"
}

# dh_argo applies the two Argo CD Applications, guestbook with self-heal and helm-guestbook without it, as many teams run
dh_argo() {
  kc apply -f - >/dev/null <<YAML
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: guestbook
  namespace: argocd
spec:
  project: default
  source:
    repoURL: $dh_argo_apps_repo
    targetRevision: $dh_argo_apps_rev
    path: guestbook
  destination:
    server: https://kubernetes.default.svc
    namespace: sd-argo
  syncPolicy:
    automated: {prune: true, selfHeal: true}
    syncOptions: [CreateNamespace=true]
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: helm-guestbook
  namespace: argocd
spec:
  project: default
  source:
    repoURL: $dh_argo_apps_repo
    targetRevision: $dh_argo_apps_rev
    path: helm-guestbook
  destination:
    server: https://kubernetes.default.svc
    namespace: sd-argo-helm
  syncPolicy:
    automated: {prune: true}
    syncOptions: [CreateNamespace=true]
YAML
}

# dh_flux points Flux at the example repository's apps/staging, pinned by commit, with the podinfo chart pinned by a patch
dh_flux() {
  kc apply -f - >/dev/null <<YAML
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata:
  name: flux-example
  namespace: flux-system
spec:
  interval: 10m
  url: $dh_flux_example_repo
  ref:
    commit: $dh_flux_example_rev
---
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: apps
  namespace: flux-system
spec:
  interval: 10m
  sourceRef:
    kind: GitRepository
    name: flux-example
  path: ./apps/staging
  prune: true
  wait: false
  patches:
  - target: {kind: HelmRelease, name: podinfo}
    patch: |
      - op: add
        path: /spec/chart/spec/version
        value: "$dh_podinfo_chart_version"
YAML
}

# dh_redis installs Bitnami redis with plain helm, a fake password set at install so the Secret has a value to change
dh_redis() {
  helm --kube-context "$context" upgrade --install redis "$dh_redis_chart" --version "$dh_redis_chart_version" \
    -n sd-redis --create-namespace --set architecture=standalone --set auth.password=fake-harness-password \
    --set master.persistence.enabled=false --timeout 5m >/dev/null
}

# dh_shop applies microservices-demo with kubectl apply, as a pipeline would, plus an HPA on adservice
dh_shop() {
  kc create namespace sd-shop --dry-run=client -o yaml | kc apply -f - >/dev/null
  [[ -s $work/shop.yaml ]] || curl -fsSL --retry 3 -o "$work/shop.yaml" "$dh_shop_manifests"
  kc -n sd-shop apply -f "$work/shop.yaml" >/dev/null
  kc -n sd-shop apply -f - >/dev/null <<YAML
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: adservice
spec:
  scaleTargetRef: {apiVersion: apps/v1, kind: Deployment, name: adservice}
  minReplicas: 1
  maxReplicas: 4
  metrics:
  - type: Resource
    resource: {name: cpu, target: {type: Utilization, averageUtilization: 80}}
YAML
}

# dh_tofu applies the OpenTofu app in tofu/, skipped with a note when tofu isnt installed
dh_tofu() {
  if ! command -v tofu >/dev/null; then
    say "NOTE: tofu isnt installed, the OpenTofu app and its changes are skipped"
    return 0
  fi
  cp "$(dirname "${BASH_SOURCE[0]}")/tofu/main.tf" "$work/tofu/main.tf"
  (cd "$work/tofu" && tofu init -input=false >/dev/null && dh_tofu_apply)
}

# dh_tofu_apply runs tofu apply in the copied app folder against the harness cluster
dh_tofu_apply() {
  (cd "$work/tofu" && tofu apply -input=false -auto-approve -var "config_path=$KUBECONFIG" -var "config_context=$context" >/dev/null)
}

# dh_synced takes an Argo CD Application and succeeds when it is Synced
dh_synced() {
  [[ $(kubectl --context "$context" --request-timeout=20s -n argocd get application "$1" -o jsonpath='{.status.sync.status}') == Synced ]]
}

# dh_flux_ready takes a Flux kind and name in flux-system or a namespace and succeeds when it is Ready
dh_flux_ready() {
  [[ $(kubectl --context "$context" --request-timeout=20s -n "$1" get "$2" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}') == True ]]
}

# dh_apps installs every app and waits until the tools say each is in place
dh_apps() {
  mkdir -p "$work/tofu"
  dh_tools
  dh_argo_clone
  dh_argo
  dh_flux
  retry helm 600 -- dh_redis
  dh_shop
  dh_tofu
  e2e_wait_until 600 "guestbook synced" dh_synced guestbook
  e2e_wait_until 600 "helm-guestbook synced" dh_synced helm-guestbook
  e2e_wait_until 600 "Flux apps applied" dh_flux_ready flux-system kustomization/apps
  e2e_wait_until 600 "podinfo released" dh_flux_ready podinfo helmrelease/podinfo
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
