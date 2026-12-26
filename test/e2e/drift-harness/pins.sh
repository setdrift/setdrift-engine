#!/usr/bin/env bash
# shellcheck disable=SC2034 # read by apps.sh, which sources this file
# holds the pinned sources of the apps the drift harness installs, sourced by apps.sh
# each app is pinned by commit or chart version, so a run today and a run next month install the same objects

# argoproj/argocd-example-apps, guestbook (self-heal on) and helm-guestbook (auto sync, self-heal off)
dh_argo_apps_repo=https://github.com/argoproj/argocd-example-apps.git
dh_argo_apps_rev=8088f4c0d970abb09e250248cc97e35623447cb5
# fluxcd/flux2-kustomize-helm-example, apps/staging (podinfo through a HelmRelease)
dh_flux_example_repo=https://github.com/fluxcd/flux2-kustomize-helm-example
dh_flux_example_rev=4f1a5b1051b469108d1bdf0ebec6c814427e3834
# the podinfo chart the example's HelmRelease leaves unpinned, pinned here by a patch of the Flux Kustomization
dh_podinfo_chart_version=6.17.0
# the Gateway API CRDs podinfo's HTTPRoute needs
dh_gateway_api_version=v1.2.1
# Bitnami redis, a plain helm install
dh_redis_chart=oci://registry-1.docker.io/bitnamicharts/redis
dh_redis_chart_version=28.3.20
# GoogleCloudPlatform/microservices-demo, release v0.10.8, applied with kubectl apply
dh_shop_rev=bcd27649343f6282bdf18deb3c4ede339ace7e4e
dh_shop_manifests=https://raw.githubusercontent.com/GoogleCloudPlatform/microservices-demo/$dh_shop_rev/release/kubernetes-manifests.yaml
# the OpenTofu kubernetes provider is pinned in tofu/main.tf

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
