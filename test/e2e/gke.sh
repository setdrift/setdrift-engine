#!/usr/bin/env bash
# The GKE e2e run: creates a small zonal GKE cluster, runs the shared checks
# (cloud-run.sh), and deletes the cluster when it ends, however it ends:
# passed, failed, or stopped with ctrl-c. The guardrails' reaper
# (guardrails/gcp) is only a backstop for a run that crashed before it could
# clean up.
#
#   gke.sh            create, test, delete
#
# export runs with --cloud, so Google's application default credentials must
# be set (gcloud auth application-default login).
#
# Settings: GCP_PROJECT (required, the setdrift-e2e project), ZONE
# (us-central1-a), GKE_MACHINE_TYPE (e2-standard-2: 2 vCPUs and 8 GiB). One
# zonal cluster's management fee is covered by GKE's free tier.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
project=${GCP_PROJECT:?set GCP_PROJECT to the setdrift-e2e project id}
zone=${ZONE:-us-central1-a}
machine=${GKE_MACHINE_TYPE:-e2-standard-2}
name=setdrift-e2e-gke
context=gke_${project}_${zone}_${name}
cloud=gcp
distribution=gke
account=$project
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"

[[ $project == *setdrift* ]] || { say "the project is not the SetDrift test project"; exit 1; }
# kubectl and setdrift sign in to GKE through gke-gcloud-auth-plugin, found on
# PATH; a Homebrew install keeps it in the SDK's own bin, off PATH
if ! command -v gke-gcloud-auth-plugin >/dev/null; then
  PATH=$(gcloud info --format='value(installation.sdk_root)')/bin:$PATH
  export PATH
fi
command -v gke-gcloud-auth-plugin >/dev/null || { say "install the GKE auth plugin: gcloud components install gke-gcloud-auth-plugin"; exit 1; }

# GKE needs Compute Engine's API besides its own; on once, a no-op after
gcloud services enable compute.googleapis.com container.googleapis.com --project "$project" >/dev/null

started=$(date +%s)
since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  # the disks the claims made outlive the cluster, GKE doesnt delete them with it, so theyre listed while the cluster can still say which
  local disks
  disks=$(kubectl get pv -o jsonpath='{range .items[*]}{.spec.csi.volumeHandle}{"\n"}{end}' 2>/dev/null | sed -n 's#^projects/[^/]*/zones/[^/]*/disks/##p' || true)
  say "deleting cluster $name"
  gcloud container clusters delete "$name" --project "$project" --zone "$zone" --quiet 2>/dev/null || true
  if gcloud container clusters describe "$name" --project "$project" --zone "$zone" >/dev/null 2>&1; then
    say "WARNING: $name still exists, delete it: gcloud container clusters delete $name --zone $zone --project $project"
  else
    say "deleted; nothing is left running"
  fi
  # then the claims' disks, those the cluster named and any other unattached claim disk made during the run, for a cluster that couldnt be read at the end
  disks=$(printf '%s\n%s\n' "$disks" "$(gcloud compute disks list --project "$project" --filter="zone:$zone AND name~^pvc- AND creationTimestamp>=$since" --format='value(name,users.len())' 2>/dev/null | awk '$2 == "" || $2 == 0 {print $1}')" | sort -u | sed '/^$/d')
  if [[ -n $disks ]]; then
    say "deleting the claims' disks: $(echo "$disks" | tr '\n' ' ')"
    echo "$disks" | xargs gcloud compute disks delete --project "$project" --zone "$zone" --quiet >/dev/null 2>&1 || true
  fi
  if [[ -n $(gcloud compute disks list --project "$project" --filter="zone:$zone AND name~^pvc-" --format='value(name)' 2>/dev/null) ]]; then
    say "WARNING: claim disks are left, delete them: gcloud compute disks list --project $project --filter='name~^pvc-'"
  fi
  # the test identity's project bindings and Google service account outlive the cluster, so theyre removed here
  if [[ -n ${gsa:-} ]]; then
    say "removing the test identity $gsa and its project bindings"
    gcloud projects remove-iam-policy-binding "$project" --member "serviceAccount:$gsa" --role roles/logging.logWriter --condition None --quiet >/dev/null 2>&1 || true
    [[ -n ${direct:-} ]] && gcloud projects remove-iam-policy-binding "$project" --member "$direct" --role roles/logging.logWriter --condition None --quiet >/dev/null 2>&1 || true
    gcloud iam service-accounts delete "$gsa" --project "$project" --quiet >/dev/null 2>&1 || true
    if gcloud iam service-accounts describe "$gsa" --project "$project" >/dev/null 2>&1; then
      say "WARNING: $gsa is left, delete it: gcloud iam service-accounts delete $gsa --project $project"
    fi
  fi
  say "the cluster existed for $(( ($(date +%s) - started) / 60 )) minutes"
  rm -rf "$work"
  exit "$rc"
}
trap cleanup EXIT INT TERM

say "creating GKE cluster $name: zonal, one $machine node, labeled for the reaper as a backstop"
gcloud container clusters create "$name" --project "$project" --zone "$zone" \
  --num-nodes 1 --machine-type "$machine" --disk-size 30 --disk-type pd-standard \
  --labels setdrift-e2e=true,ttl-hours=1 --release-channel regular --workload-pool "$project.svc.id.goog" --quiet >/dev/null

gcloud container clusters get-credentials "$name" --project "$project" --zone "$zone" >/dev/null
say "cluster ready"

# export --cloud, read with Google's application default credentials, no flags, so the cluster is found from the context
export_flags=(--cloud)
gsa=""
direct=""

# before_export makes what --cloud reads about workload identity, removed by the cleanup above
# a Google service account the ServiceAccount orders may act as, with a role on the project, and a role granted to the ServiceAccount cart directly
before_export() {
  local id number
  id=sd-e2e-$(date +%H%M%S)
  gsa=$id@$project.iam.gserviceaccount.com
  number=$(gcloud projects describe "$project" --format 'value(projectNumber)')
  direct=principal://iam.googleapis.com/projects/$number/locations/global/workloadIdentityPools/$project.svc.id.goog/subject/ns/sd-identity/sa/cart
  say "creating Google service account $id with a workload identity binding and project roles"
  gcloud iam service-accounts create "$id" --project "$project" --display-name "setdrift e2e, deleted after the run" >/dev/null
  # a new account takes a few seconds to show to IAM, so the bindings are retried
  for _ in 1 2 3 4 5 6; do
    gcloud iam service-accounts add-iam-policy-binding "$gsa" --project "$project" --role roles/iam.workloadIdentityUser \
      --member "serviceAccount:$project.svc.id.goog[sd-identity/orders]" >/dev/null 2>&1 && break
    sleep 5
  done
  gcloud projects add-iam-policy-binding "$project" --member "serviceAccount:$gsa" --role roles/logging.logWriter --condition None >/dev/null
  gcloud projects add-iam-policy-binding "$project" --member "$direct" --role roles/logging.logWriter --condition None >/dev/null
  kubectl --context "$context" create namespace sd-identity >/dev/null
  kubectl --context "$context" -n sd-identity create serviceaccount orders >/dev/null
  kubectl --context "$context" -n sd-identity create serviceaccount cart >/dev/null
  kubectl --context "$context" -n sd-identity annotate serviceaccount orders iam.gke.io/gcp-service-account="$gsa" >/dev/null
}

# cloud_checks checks what --cloud read from Google Cloud, and the GKE playbook it wrote
cloud_checks() {
  # the test's account, picked by email, since the shared fixtures' placeholder account sorts before it
  local g='d["inventory"]["gcp"]' ga="[x for x in d[\"inventory\"][\"gcp\"][\"googleServiceAccounts\"] if x[\"email\"] == \"$gsa\"][0]" gke
  check "--cloud read the GKE cluster" test "$(field "$g[\"clusterName\"]")" = "$name"
  check "--cloud read the workload pool" test "$(field "$g[\"workloadPool\"]")" = "$project.svc.id.goog"
  # the shared fixtures give sd-apps/reports a placeholder account, which --cloud rightly says doesn't exist
  check "--cloud said the placeholder account doesn't exist" test "$(field "len([e for e in $g.get(\"errors\", []) if \"reports@iam.gserviceaccount.com: NOT_FOUND\" in e])")" = 1
  check "--cloud read no other errors" test "$(field "len([e for e in $g.get(\"errors\", []) if \"reports@iam.gserviceaccount.com\" not in e])")" = 0
  check "--cloud found the account the ServiceAccount names" test "$(field "$ga[\"serviceAccounts\"][0]")" = sd-identity/orders
  check "--cloud read who may act as it" test "$(field "$ga[\"workloadIdentityUsers\"][0]")" = sd-identity/orders
  check "--cloud read its project role" test "$(field "$ga[\"projectRoles\"][0]")" = roles/logging.logWriter
  check "--cloud read the direct grant" test "$(field "[x[\"serviceAccount\"] for x in $g[\"directGrants\"]]")" = "['sd-identity/cart']"
  gke=$(ls -d "$work"/export/clusters/*/platform/gcp/gke)/RESTORE.md
  check "the GKE playbook binds the new pool" grep -q "gcloud iam service-accounts add-iam-policy-binding $gsa --role roles/iam.workloadIdentityUser" "$gke"
}

# checking if steps were given in place of the shared checks (E2E_STEPS, see translate.sh), if so theyre run, the cleanup above deletes the cluster either way
if [[ -n ${E2E_STEPS:-} ]]; then
  # shellcheck source=/dev/null
  source "$E2E_STEPS"
  steps_run
else
  cloud_run
fi

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
