#!/usr/bin/env bash
# holds the GCP steps of fixture.sh, sourced once fx_config gcp has named the fixture, sd-gcp-fixture-gke in FIXTURE_GCP_PROJECT
# what --cloud reads about workload identity is made for the run as gke.sh does, a Google service account named for the run,
# its workload identity binding and a project role, and a direct grant to a ServiceAccount of the run, all removed by fixture_cleanup
# export runs with --cloud, so the application default credentials of Google must be set with gcloud auth application-default login
#
# fixture.sh sets run, name and context first

project=$fx_project
# account is the project the cluster profile must find, read by cloud_run
# shellcheck disable=SC2034
account=$fx_project
gsa=""
direct=""

# fixture_login checks the project can be read and finds gke-gcloud-auth-plugin, which kubectl and setdrift sign in to GKE through
fixture_login() {
  [[ $(retry gcloud 120 -- gcloud projects describe "$project" --format='value(projectId)') == "$project" ]] ||
    { say "can't read the project $project, sign in with gcloud auth login"; return 1; }
  if ! command -v gke-gcloud-auth-plugin >/dev/null; then
    PATH=$(gcloud info --format='value(installation.sdk_root)')/bin:$PATH
    export PATH
  fi
  command -v gke-gcloud-auth-plugin >/dev/null || { say "install the GKE auth plugin: gcloud components install gke-gcloud-auth-plugin"; return 1; }
  # export_flags is read by cloud_run in cloud-run.sh
  # shellcheck disable=SC2034
  export_flags=(--cloud)
}

# grants_visible succeeds when IAM shows the workload identity binding on the account and the two project bindings, which export --cloud reads
grants_visible() {
  local policy
  policy=$(gcloud iam service-accounts get-iam-policy "$gsa" --project "$project" --format=json 2>/dev/null) || return 1
  grep -qF "$project.svc.id.goog[$(e2e_ns sd-identity)/orders]" <<<"$policy" || return 1
  policy=$(gcloud projects get-iam-policy "$project" --format=json 2>/dev/null) || return 1
  grep -q "serviceAccount:$gsa" <<<"$policy" && grep -qF "$direct" <<<"$policy"
}

# bind_workload_identity lets the ServiceAccount orders of the run act as the test account
bind_workload_identity() {
  gcloud iam service-accounts add-iam-policy-binding "$gsa" --project "$project" \
    --role roles/iam.workloadIdentityUser --member "serviceAccount:$project.svc.id.goog[$(e2e_ns sd-identity)/orders]" --quiet >/dev/null
}

# before_export makes the test account, its bindings and the run's ServiceAccounts, every step repeatable, and waits until IAM shows the grants
before_export() {
  local id number ns
  ns=$(e2e_ns sd-identity)
  id=sd-e2e-$run
  gsa=$id@$project.iam.gserviceaccount.com
  number=$(retry gcloud 300 -- gcloud projects describe "$project" --format 'value(projectNumber)')
  direct=principal://iam.googleapis.com/projects/$number/locations/global/workloadIdentityPools/$project.svc.id.goog/subject/ns/$ns/sa/cart
  say "creating Google service account $id with a workload identity binding and project roles"
  gcloud iam service-accounts describe "$gsa" --project "$project" >/dev/null 2>&1 ||
    retry gcloud 300 -- gcloud iam service-accounts create "$id" --project "$project" --display-name "setdrift e2e run $run, deleted after the run" >/dev/null
  e2e_wait_until 180 "the new account visible to IAM" bind_workload_identity
  retry gcloud 300 -- gcloud projects add-iam-policy-binding "$project" --member "serviceAccount:$gsa" --role roles/logging.logWriter --condition None --quiet >/dev/null
  retry gcloud 300 -- gcloud projects add-iam-policy-binding "$project" --member "$direct" --role roles/logging.logWriter --condition None --quiet >/dev/null
  e2e_wait_until 300 "the grants visible to IAM reads" grants_visible
  fx_render - <<YAML | kc apply -f - >/dev/null
apiVersion: v1
kind: Namespace
metadata:
  name: $ns
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: $ns
  annotations:
    iam.gke.io/gcp-service-account: "$gsa"
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: cart
  namespace: $ns
YAML
}

# cloud_checks checks what --cloud read from Google Cloud about the fixture and the run's account, and the GKE playbook it wrote
cloud_checks() {
  local g='d["inventory"]["gcp"]' ga="[x for x in d[\"inventory\"][\"gcp\"][\"googleServiceAccounts\"] if x[\"email\"] == \"$gsa\"][0]" gke ns
  ns=$(e2e_ns sd-identity)
  check "--cloud read the GKE cluster" test "$(field "$g[\"clusterName\"]")" = "$fx_cluster"
  check "--cloud read the workload pool" test "$(field "$g[\"workloadPool\"]")" = "$project.svc.id.goog"
  check "--cloud said the placeholder account can't be read" test "$(field "len([e for e in $g.get(\"errors\", []) if \"reports@iam.gserviceaccount.com\" in e and (\"NOT_FOUND\" in e or \"may not exist\" in e)])")" = 1
  check "--cloud read no other errors" test "$(field "len([e for e in $g.get(\"errors\", []) if \"reports@iam.gserviceaccount.com\" not in e])")" = 0
  check "--cloud found the account the ServiceAccount names" test "$(field "$ga[\"serviceAccounts\"][0]")" = "$ns/orders"
  check "--cloud read who may act as it" test "$(field "$ga[\"workloadIdentityUsers\"][0]")" = "$ns/orders"
  check "--cloud read its project role" test "$(field "$ga[\"projectRoles\"][0]")" = roles/logging.logWriter
  # the fixture may grant its own ServiceAccounts directly too, so the run's grant is looked for among them
  check "--cloud read the direct grant" test "$(field "\"$ns/cart\" in [x[\"serviceAccount\"] for x in $g[\"directGrants\"]]")" = True
  gke=$(first_of "$work/export/clusters/*/platform/gcp/gke")/RESTORE.md
  check "the GKE playbook binds the new pool" grep -q "gcloud iam service-accounts add-iam-policy-binding $gsa --role roles/iam.workloadIdentityUser" "$gke"
}

# gsa_gone succeeds when IAM no longer lists the test account
gsa_gone() {
  local out
  out=$(e2e_read '' gcloud iam service-accounts list --project "$project" --format='value(email)') || return 1
  ! grep -qx "$gsa" <<<"$out"
}

# fixture_cleanup removes the test account's project bindings and the account, and checks its gone
fixture_cleanup() {
  local fails=0
  [[ -n $gsa ]] || return 0
  say "removing the test identity $gsa and its project bindings"
  retry gcloud 300 -- gcloud projects remove-iam-policy-binding "$project" --member "serviceAccount:$gsa" --role roles/logging.logWriter --condition None --quiet >/dev/null ||
    { say "WARNING: the project binding of $gsa was not removed"; fails=1; }
  if [[ -n $direct ]]; then
    retry gcloud 300 -- gcloud projects remove-iam-policy-binding "$project" --member "$direct" --role roles/logging.logWriter --condition None --quiet >/dev/null ||
      { say "WARNING: the direct project binding was not removed"; fails=1; }
  fi
  retry gcloud 300 -- gcloud iam service-accounts delete "$gsa" --project "$project" --quiet >/dev/null || say "WARNING: deleting $gsa failed"
  e2e_wait_until 60 "$gsa gone" gsa_gone || { say "FAILED: service account $gsa is still there"; fails=1; }
  ((fails == 0))
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
