#!/usr/bin/env bash
# makes the fixed list of changes of the baseline run, sourced by drift-harness.sh between its before and after snapshots
# every change here has an entry of the same id in answer-key.yaml, keep the two in step
# kubectl edit runs for real, with an editor that makes one substitution, so its field manager is kubectl-edit
# the caller sets context, work and e2e_ctx, and has sourced e2e-lib.sh and apps.sh

# dh_editor writes the editor kubectl edit calls, a perl substitution of DH_FROM with DH_TO in the file it is given
dh_editor() {
  # shellcheck disable=SC2016
  printf '#!/bin/sh\nexec perl -pi -e '\''s{\\Q$ENV{DH_FROM}\\E}{$ENV{DH_TO}}'\'' "$@"\n' >"$work/editor.sh"
  chmod +x "$work/editor.sh"
}

# dh_edit takes a namespace, an object, the text to find and its replacement, and runs kubectl edit on the object
dh_edit() {
  DH_FROM=$3 DH_TO=$4 KUBE_EDITOR=$work/editor.sh kubectl --context "$context" -n "$1" edit "$2" >/dev/null
}

# dh_step takes an id and a command, prints the id and runs the command, so the log shows which change failed
dh_step() {
  local id=$1
  shift
  say "change $id"
  "$@"
}

# dh_annotate_as takes a namespace, an object, a manager and an annotation, and writes the annotation as that manager
dh_annotate_as() {
  kc -n "$1" annotate "$2" "$4" --overwrite --field-manager="$3" >/dev/null
}

# dh_drift makes every change of the baseline, in the order answer-key.yaml lists them
dh_drift() {
  local k="kc"
  dh_editor
  # Argo CD guestbook, self-heal on
  dh_step argo-label-held $k -n sd-argo label deployment guestbook-ui team=checkout --overwrite
  dh_step argo-annotate-svc $k -n sd-argo annotate service guestbook-ui owner=ops-oncall --overwrite
  dh_step argo-selfheal-image $k -n sd-argo set image deployment/guestbook-ui guestbook-ui=gcr.io/google-samples/gb-frontend:v4
  dh_step argo-selfheal-scale $k -n sd-argo scale deployment guestbook-ui --replicas=4
  dh_step argo-hand-secret $k -n sd-argo create secret generic hand-token --from-literal=token=fake-harness-token
  # Argo CD helm-guestbook, self-heal off, then a helm upgrade over it
  dh_step argo-helm-upgrade helm --kube-context "$context" upgrade --install helm-guestbook \
    "$work/argocd-example-apps/helm-guestbook" -n sd-argo-helm --take-ownership --force-conflicts --set image.tag=v4 --timeout 5m
  dh_step argo-helm-scale $k -n sd-argo-helm scale deployment helm-guestbook --replicas=3
  dh_step argo-helm-edit dh_edit sd-argo-helm service/helm-guestbook 'type: ClusterIP' 'type: NodePort'
  # Flux podinfo
  dh_step flux-scale $k -n podinfo scale deployment podinfo --replicas=3
  dh_step flux-edit-repo dh_edit podinfo helmrepository/podinfo 'interval: 5m' 'interval: 1m'
  dh_step flux-label-ns $k label namespace podinfo owner=hand --overwrite
  dh_step flux-reconcile-release dh_annotate_as flux-system kustomization/apps flux "reconcile.fluxcd.io/requestedAt=$(date +%s)"
  dh_step flux-reconcile-helm dh_annotate_as podinfo helmrelease/podinfo flux "reconcile.fluxcd.io/requestedAt=$(date +%s)"
  # Bitnami redis, plain helm
  dh_step redis-config-key dh_edit sd-redis configmap/redis-configuration 'appendonly yes' 'appendonly no'
  dh_step redis-secret-value $k -n sd-redis patch secret redis --type merge -p '{"stringData":{"redis-password":"fake-harness-changed"}}'
  dh_step redis-annotate-sts $k -n sd-redis annotate statefulset redis-master backup=nightly --overwrite
  # microservices-demo, kubectl apply
  dh_step shop-set-image $k -n sd-shop set image deployment/frontend server=us-central1-docker.pkg.dev/google-samples/microservices-demo/frontend:v0.10.7
  dh_step shop-scale $k -n sd-shop scale deployment cartservice --replicas=2
  dh_step shop-edit-env dh_edit sd-shop deployment/productcatalogservice 'value: "3550"' 'value: "3551"'
  dh_step shop-delete $k -n sd-shop delete deployment loadgenerator --ignore-not-found
  dh_step shop-hand-configmap $k -n sd-shop create configmap hotfix-flags --from-literal=checkout_v2=true
  dh_step shop-hpa-min $k -n sd-shop patch hpa adservice --type merge -p '{"spec":{"minReplicas":2}}'
  dh_step shop-status-only $k -n sd-shop patch service frontend-external --subresource=status --type merge \
    -p '{"status":{"loadBalancer":{"ingress":[{"ip":"203.0.113.10"}]}}}'
  # OpenTofu
  if command -v tofu >/dev/null; then
    dh_step tofu-set-image $k -n sd-tofu set image deployment/web web=public.ecr.aws/nginx/nginx:1.27.3
    dh_step tofu-reapply dh_tofu_apply
    # after the apply, which takes back annotations it didnt set, so this one stays
    dh_step tofu-annotate $k -n sd-tofu annotate configmap app-settings owner=hand --overwrite
  fi
}

# dh_settled waits for the tools to act on the changes, Argo CD's self-heal, Flux's reconciles and the HPA, before the after snapshot
dh_settled() {
  e2e_wait_until 300 "guestbook healed and synced" dh_guestbook_healed
  e2e_wait_until 300 "adservice scaled by its HPA" dh_hpa_scaled
  e2e_wait_until 300 "the HelmRepository interval taken back by Flux" dh_repo_healed
  # a last pause so the Applications' and releases' status writes after a heal land before the snapshot
  sleep 30
}
dh_guestbook_healed() {
  dh_synced guestbook &&
    [[ $(kubectl --context "$context" -n sd-argo get deployment guestbook-ui -o jsonpath='{.spec.template.spec.containers[0].image}{.spec.replicas}') == gcr.io/google-samples/gb-frontend:v51 ]]
}
dh_hpa_scaled() {
  [[ $(kubectl --context "$context" -n sd-shop get deployment adservice -o jsonpath='{.spec.replicas}') == 2 ]]
}
dh_repo_healed() {
  [[ $(kubectl --context "$context" -n podinfo get helmrepository podinfo -o jsonpath='{.spec.interval}') == 5m ]]
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
