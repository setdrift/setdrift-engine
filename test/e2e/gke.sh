#!/usr/bin/env bash
# runs the GKE e2e, creating a small zonal GKE cluster and running the shared checks in cloud-run.sh
# it deletes the cluster when the run ends, however it ends, passed, failed, or stopped with ctrl-c
# the reaper of the guardrails in guardrails/gcp is only a backstop for a run that crashed before it could clean up
#
#   gke.sh            create, test, delete
#
# export runs with --cloud, so the application default credentials of Google must be set with gcloud auth application-default login
#
# GCP_PROJECT is required, the setdrift-e2e project
# ZONE defaults to us-central1-a
# GKE_MACHINE_TYPE defaults to e2-standard-2, 2 vCPUs and 8 GiB
# E2E_STEPS names a file of steps to run instead of the shared checks, see translate.sh
# E2E_AGENT=1 also runs the agent step in agent.sh first, with E2E_AGENT_INGEST naming the stand-in ingest's directory
# the free tier of GKE covers the management fee of one zonal cluster
set -euo pipefail

# reading the settings and naming the cluster and its kubeconfig context for this run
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
# sourcing cloud-run.sh for say, check, field and cloud_run
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"
# shellcheck source=agent.sh
[[ -z ${E2E_AGENT:-} ]] || source "$here/agent.sh"

# checking if the project id contains setdrift, if not the run stops before creating anything
[[ $project == *setdrift* ]] || { say "the project is not the SetDrift test project"; exit 1; }
# kubectl and setdrift sign in to GKE through gke-gcloud-auth-plugin, found on PATH
# checking if its missing from PATH, if so the bin folder of the SDK is added, where a Homebrew install keeps it
if ! command -v gke-gcloud-auth-plugin >/dev/null; then
  PATH=$(gcloud info --format='value(installation.sdk_root)')/bin:$PATH
  export PATH
fi
# checking if the plugin is still missing, if so the run stops with how to install it
command -v gke-gcloud-auth-plugin >/dev/null || { say "install the GKE auth plugin: gcloud components install gke-gcloud-auth-plugin"; exit 1; }

# enabling the Compute Engine API GKE needs besides its own, a no-op after the first time
gcloud services enable compute.googleapis.com container.googleapis.com --project "$project" >/dev/null

# recording when the run started, since picks out the claim disks made during it
started=$(date +%s)
since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# cleanup takes the exit status of the run, deletes the cluster, the disks of its claims and the test identity, then exits with that status
# it runs however the run ends, so a failure or ctrl-c still leaves no cluster running
cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  # checking if the agent step ran, if so its port-forward stops and its Artifact Registry repository is deleted
  if declare -F agent_cleanup >/dev/null; then
    agent_cleanup || true
  fi
  # the disks the claims made outlive the cluster, GKE doesnt delete them with it, so theyre listed while the cluster can still say which
  local disks
  disks=$(kubectl get pv -o jsonpath='{range .items[*]}{.spec.csi.volumeHandle}{"\n"}{end}' 2>/dev/null | sed -n 's#^projects/[^/]*/zones/[^/]*/disks/##p' || true)
  say "deleting cluster $name"
  gcloud container clusters delete "$name" --project "$project" --zone "$zone" --quiet 2>/dev/null || true
  # checking if the cluster still exists, if so the run warns with the command to delete it
  if gcloud container clusters describe "$name" --project "$project" --zone "$zone" >/dev/null 2>&1; then
    say "WARNING: $name still exists, delete it: gcloud container clusters delete $name --zone $zone --project $project"
  else
    say "deleted; nothing is left running"
  fi
  # collecting the claim disks, those the cluster named and any other unattached claim disk made during the run, for a cluster that couldnt be read at the end
  disks=$(printf '%s\n%s\n' "$disks" "$(gcloud compute disks list --project "$project" --filter="zone:$zone AND name~^pvc- AND creationTimestamp>=$since" --format='value(name,users.len())' 2>/dev/null | awk '$2 == "" || $2 == 0 {print $1}')" | sort -u | sed '/^$/d')
  # checking if there are claim disks to delete, if so theyre deleted
  if [[ -n $disks ]]; then
    say "deleting the claims' disks: $(echo "$disks" | tr '\n' ' ')"
    echo "$disks" | xargs gcloud compute disks delete --project "$project" --zone "$zone" --quiet >/dev/null 2>&1 || true
  fi
  # checking if any claim disk is left in the zone, if so the run warns with the command to list them
  if [[ -n $(gcloud compute disks list --project "$project" --filter="zone:$zone AND name~^pvc-" --format='value(name)' 2>/dev/null) ]]; then
    say "WARNING: claim disks are left, delete them: gcloud compute disks list --project $project --filter='name~^pvc-'"
  fi
  # the project bindings and Google service account of the test identity outlive the cluster, so theyre removed here
  # checking if before_export made a test identity, if so its bindings and account are removed
  if [[ -n ${gsa:-} ]]; then
    say "removing the test identity $gsa and its project bindings"
    gcloud projects remove-iam-policy-binding "$project" --member "serviceAccount:$gsa" --role roles/logging.logWriter --condition None --quiet >/dev/null 2>&1 || true
    [[ -n ${direct:-} ]] && gcloud projects remove-iam-policy-binding "$project" --member "$direct" --role roles/logging.logWriter --condition None --quiet >/dev/null 2>&1 || true
    gcloud iam service-accounts delete "$gsa" --project "$project" --quiet >/dev/null 2>&1 || true
    # checking if the account still exists after IAM's delete has had 30 seconds to take effect, if so the run warns with the command to delete it
    local tries=0
    while gcloud iam service-accounts list --project "$project" --format='value(email)' 2>/dev/null | grep -qx "$gsa" && ((tries++ < 6)); do sleep 5; done
    if gcloud iam service-accounts list --project "$project" --format='value(email)' 2>/dev/null | grep -qx "$gsa"; then
      say "WARNING: $gsa is left, delete it: gcloud iam service-accounts delete $gsa --project $project"
    fi
  fi
  say "the cluster existed for $(( ($(date +%s) - started) / 60 )) minutes"
  rm -rf "$work"
  exit "$rc"
}
# running cleanup on exit, ctrl-c or termination
trap cleanup EXIT INT TERM

# checking if the agent step is on, if so its images are built and pushed before the cluster is made, so a broken build costs nothing
if [[ -n ${E2E_AGENT:-} ]]; then
  agent_images
fi

say "creating GKE cluster $name: zonal, one $machine node, labeled for the reaper as a backstop"
# creating the cluster with one node, the labels the reaper reads, and the workload pool before_export uses
gcloud container clusters create "$name" --project "$project" --zone "$zone" \
  --num-nodes 1 --machine-type "$machine" --disk-size 30 --disk-type pd-standard \
  --labels setdrift-e2e=true,ttl-hours=1 --release-channel regular --workload-pool "$project.svc.id.goog" --quiet >/dev/null

# writing the credentials into the kubeconfig of the run
gcloud container clusters get-credentials "$name" --project "$project" --zone "$zone" >/dev/null
say "cluster ready"

# running export with --cloud, which reads with the application default credentials of Google and finds the cluster from the context, so it needs no other flags
export_flags=(--cloud)
# the test identity before_export makes, empty until then so cleanup can tell if theres one to remove
gsa=""
direct=""

# before_export takes the project of the run and makes what --cloud reads about workload identity, removed by the cleanup above
# it makes a Google service account the ServiceAccount orders may act as, with a role on the project, and grants a role to the ServiceAccount cart directly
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

# cloud_checks takes the snapshot through field and checks what --cloud read from Google Cloud and the GKE playbook it wrote, so a regression in either fails the run
cloud_checks() {
  # the account of the test, picked by email, since the placeholder account of the shared fixtures sorts before it
  local g='d["inventory"]["gcp"]' ga="[x for x in d[\"inventory\"][\"gcp\"][\"googleServiceAccounts\"] if x[\"email\"] == \"$gsa\"][0]" gke
  check "--cloud read the GKE cluster" test "$(field "$g[\"clusterName\"]")" = "$name"
  check "--cloud read the workload pool" test "$(field "$g[\"workloadPool\"]")" = "$project.svc.id.goog"
  # the shared fixtures give sd-apps/reports a placeholder account, which --cloud rightly says it can't read
  # checking if Google answers NOT_FOUND or, since December 2026, PERMISSION_DENIED "(or it may not exist)"
  check "--cloud said the placeholder account can't be read" test "$(field "len([e for e in $g.get(\"errors\", []) if \"reports@iam.gserviceaccount.com\" in e and (\"NOT_FOUND\" in e or \"may not exist\" in e)])")" = 1
  check "--cloud read no other errors" test "$(field "len([e for e in $g.get(\"errors\", []) if \"reports@iam.gserviceaccount.com\" not in e])")" = 0
  check "--cloud found the account the ServiceAccount names" test "$(field "$ga[\"serviceAccounts\"][0]")" = sd-identity/orders
  check "--cloud read who may act as it" test "$(field "$ga[\"workloadIdentityUsers\"][0]")" = sd-identity/orders
  check "--cloud read its project role" test "$(field "$ga[\"projectRoles\"][0]")" = roles/logging.logWriter
  check "--cloud read the direct grant" test "$(field "[x[\"serviceAccount\"] for x in $g[\"directGrants\"]]")" = "['sd-identity/cart']"
  gke=$(ls -d "$work"/export/clusters/*/platform/gcp/gke)/RESTORE.md
  check "the GKE playbook binds the new pool" grep -q "gcloud iam service-accounts add-iam-policy-binding $gsa --role roles/iam.workloadIdentityUser" "$gke"
}

# checking if the agent step is on, if so it runs on the fresh cluster first, its failed checks count toward the run's
if [[ -n ${E2E_AGENT:-} ]]; then
  agent_run || true
fi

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
