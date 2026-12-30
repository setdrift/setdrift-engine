#!/usr/bin/env bash
# the names this file reads are set by run.sh, which sources it
# shellcheck disable=SC2154
# holds the GKE Standard and GKE Autopilot steps of an article 2 run, sourced by run.sh with mode set to standard or auto
# both are regional in us-central1 with private nodes, behind a Cloud Router and Cloud NAT the run creates and deletes
# it follows the trial-project rules of test/e2e/gke.sh, the project must be the SetDrift test project and nothing touches billing
# the trial quotas fit one cluster at a time, so the two GKE runs go one after the other
#
# GCP_PROJECT is required with --apply, the setdrift-e2e project

project=${GCP_PROJECT:-<project>}
region=us-central1
# 3 of the 4 zones of us-central1, so a regional Standard cluster gets 3 nodes and not 4
zones=us-central1-a,us-central1-b,us-central1-c
machine=e2-standard-2
name=setdrift-a2-gke-$mode
context=gke_${project}_${region}_${name}
router=$name-router
# member is the direct grant of the identity test, empty until made
member=""
# the Autopilot pool is named through the ComputeClass, Standard needs no selector
[[ $mode == auto ]] && export A2_NODE_SELECTOR='"cloud.google.com/compute-class": article2'
export A2_GATEWAY_CLASS=gke-l7-global-external-managed

# cloud_check checks the project is the SetDrift test project and the tools are there, as test/e2e/gke.sh does, before anything is created
cloud_check() {
  [[ -n ${GCP_PROJECT:-} ]] || { say "set GCP_PROJECT to the setdrift-e2e project id"; exit 1; }
  [[ $project == *setdrift* ]] || { say "the project is not the SetDrift test project"; exit 1; }
  # checking if the auth plugin is on PATH, if not the bin folder of the SDK is added, where a Homebrew install keeps it
  if ! command -v gke-gcloud-auth-plugin >/dev/null; then
    PATH=$(gcloud info --format='value(installation.sdk_root)')/bin:$PATH
    export PATH
  fi
  command -v gke-gcloud-auth-plugin >/dev/null || { say "install the GKE auth plugin: gcloud components install gke-gcloud-auth-plugin"; exit 1; }
}

# preflight lists the versions the release channel offers in the region and checks A2_MINOR is one of them, a read that changes nothing
preflight() {
  local offered
  offered=$(xo versions gcloud container get-server-config --project "$project" --region "$region" \
    --flatten channels --filter channels.channel=REGULAR --format 'value(channels.validVersions)')
  # checking if the run is real and the minor isnt offered, if so it stops before creating anything
  if [[ $apply == 1 && $offered != *"$A2_MINOR".* ]]; then
    say "GKE's regular channel doesn't offer $A2_MINOR in $region: $offered"
    exit 1
  fi
}

# create makes the Cloud Router and NAT the private nodes go out through, then the cluster with its create-time settings
create() {
  # enabling the APIs the run uses, free and a no-op after the first time
  x gcloud services enable compute.googleapis.com container.googleapis.com secretmanager.googleapis.com --project "$project"
  x gcloud compute routers create "$router" --project "$project" --region "$region" --network default
  x gcloud compute routers nats create "$name-nat" --project "$project" --region "$region" --router "$router" \
    --auto-allocate-nat-external-ips --nat-all-subnet-ip-ranges
  # private nodes turn on authorized networks with an empty list, so the run's own address is the one allowed
  local me
  me=$(curl -fsS -m 10 https://api.ipify.org) || { say "can't find this machine's public address for the authorized networks"; return 1; }
  # checking the mode, Standard pins 3 zones and one node per zone, Autopilot has no node settings at create
  # workload identity is set at create on Standard, turning it on later recreates the nodes
  if [[ $mode == standard ]]; then
    x gcloud container clusters create "$name" --project "$project" --region "$region" --node-locations "$zones" \
      --num-nodes 1 --machine-type "$machine" --image-type COS_CONTAINERD --disk-type pd-balanced --disk-size 30 \
      --cluster-version "$A2_MINOR" --release-channel regular --enable-dataplane-v2 --enable-ip-alias \
      --enable-private-nodes --enable-master-authorized-networks --master-authorized-networks "$me/32" --workload-pool "$project.svc.id.goog" \
      --labels setdrift-e2e=true,ttl-hours=3 --quiet
  else
    x gcloud container clusters create-auto "$name" --project "$project" --region "$region" \
      --cluster-version "$A2_MINOR" --release-channel regular --enable-private-nodes --enable-master-authorized-networks --master-authorized-networks "$me/32" \
      --labels setdrift-e2e=true,ttl-hours=3 --quiet
  fi
}

# disk_label is the cluster-id-gke-io label GKE puts on the disks the cluster's claims make, the base32 of the cluster's id, set by credentials
disk_label=""
# credentials writes the kubeconfig of the run, and reads the cluster's id so the disk sweep finds only this cluster's disks
credentials() {
  x gcloud container clusters get-credentials "$name" --project "$project" --region "$region"
  [[ $apply == 1 ]] || return 0
  disk_label=$(gcloud container clusters describe "$name" --project "$project" --region "$region" --format='value(id)' |
    python3 -I -c 'import base64,sys; print(base64.b32encode(bytes.fromhex(sys.stdin.read().strip())).decode().lower().rstrip("="))')
}

# pin makes the ComputeClass of Autopilot, e2-standard-2 with 30 GB pd-balanced boot disks, the default for the namespaces of the harness
pin() {
  [[ $mode == auto ]] || return 0
  kapply "$here/manifests/gke-computeclass.yaml"
  x kubectl --context "$context" label namespace a2-placeholder a2-tests a2-runtime a2-defaults a2-identity a2-gateway \
    cloud.google.com/default-compute-class=article2 --overwrite
}

# hold stops upgrades for the run with a maintenance exclusion of a day
hold() {
  local start end
  start=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  end=$(date -u -d '+1 day' +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -v+1d +%Y-%m-%dT%H:%M:%SZ)
  x gcloud container clusters update "$name" --project "$project" --region "$region" \
    --add-maintenance-exclusion-name article2-run --add-maintenance-exclusion-start "$start" \
    --add-maintenance-exclusion-end "$end" --add-maintenance-exclusion-scope no_upgrades
}

# already_on takes a feature and records that it was on at create, so measure 5 attributes it instead of diffing it
already_on() { note "$1 is on at create on GKE $mode, attributed, not diffed"; }

# the 7 features in the order run.sh calls them
feature_netpol() { already_on "network policy (Dataplane V2)"; }
feature_csi() { already_on "Persistent Disk CSI driver and its default StorageClass"; }
feature_logging() { already_on "Cloud Logging"; }
feature_secrets() {
  x gcloud container clusters update "$name" --project "$project" --region "$region" --enable-secret-manager
}
# feature_identity grants a role to a ServiceAccount of the run directly, then a Job reads the cluster with it
feature_identity() {
  local number
  [[ $mode == standard ]] && already_on "workload identity federation (set at create on Standard)"
  number=$(xo project-number gcloud projects describe "$project" --format 'value(projectNumber)')
  member=principal://iam.googleapis.com/projects/$number/locations/global/workloadIdentityPools/$project.svc.id.goog/subject/ns/a2-identity/sa/reader
  x gcloud projects add-iam-policy-binding "$project" --member "$member" --role roles/container.clusterViewer --condition None
  export A2_SA_ANNOTATIONS="" A2_POD_LABELS="" A2_IDENTITY_IMAGE=gcr.io/google.com/cloudsdktool/google-cloud-cli:596.0.0-slim
  export A2_IDENTITY_CHECK="gcloud container clusters describe $name --region $region --project $project --format=json >/dev/null"
  kapply "$here/manifests/identity.yaml"
  kwait 600 a2-identity job/reader Complete
}
feature_gateway() {
  [[ $mode == standard ]] && x gcloud container clusters update "$name" --project "$project" --region "$region" --gateway-api=standard
  [[ $mode == auto ]] && already_on "Gateway API"
  kapply "$here/manifests/gateway.yaml"
  kwait 900 a2-gateway gateway/web Programmed
}
feature_prometheus() { already_on "Managed Service for Prometheus"; }

# autoscaler_setup prints the autoscaling and node pool settings GKE keeps for the cluster, a read
autoscaler_setup() {
  gcloud container clusters describe "$name" --project "$project" --region "$region" \
    --format 'json(autoscaling,autopilot,nodePools[].name,nodePools[].autoscaling,nodePools[].config.machineType,nodePools[].locations)'
}

# cleanup_cloud deletes the Gateway and the cluster, the claim disks, the NAT and router, and the grant of the identity test
# it then checks for each and warns with the command to delete what is left
cleanup_cloud() {
  local disks labeled="" out what kind failed=0 rc
  # the Gateway goes first so its controller deletes the load balancer, which would outlive the cluster
  x kubectl --context "$context" -n a2-gateway delete gateway web --ignore-not-found --wait --timeout=5m
  disks=$(xo disks kubectl --context "$context" get pv -o 'jsonpath={range .items[*]}{.spec.csi.volumeHandle}{"\n"}{end}' 2>/dev/null || true)
  x gcloud container clusters delete "$name" --project "$project" --region "$region" --quiet
  # the disks of claims outlive the cluster, so those it named and any unattached disk carrying its cluster-id-gke-io label are deleted, never another cluster's
  if [[ $apply == 1 ]]; then
    if [[ -n $disk_label ]]; then
      labeled=$(e2e_read '' gcloud compute disks list --project "$project" --filter="labels.cluster-id-gke-io=$disk_label AND -users:*" --format='value(name,zone.basename())') ||
        { say "WARNING: couldn't list the disks labeled cluster-id-gke-io=$disk_label, they may be left and billing"; failed=1; }
    fi
    disks=$(printf '%s\n%s\n' "$(echo "$disks" | sed -n 's#^projects/[^/]*/zones/\([^/]*\)/disks/\(.*\)#\2 \1#p')" "$labeled" | sort -u | sed '/^$/d')
    echo "$disks" | while read -r disk zone; do
      [[ -n $disk ]] && gcloud compute disks delete "$disk" --project "$project" --zone "$zone" --quiet >/dev/null 2>&1 || true
    done
  else
    note "delete each claim disk the cluster named and any unattached disk labeled with its cluster-id-gke-io"
  fi
  x gcloud compute routers nats delete "$name-nat" --project "$project" --region "$region" --router "$router" --quiet
  x gcloud compute routers delete "$router" --project "$project" --region "$region" --quiet
  [[ -n $member ]] && x gcloud projects remove-iam-policy-binding "$project" --member "$member" --role roles/container.clusterViewer --condition None --quiet
  note "sweep: warn about any cluster, router, pvc- disk or Gateway forwarding rule left in the project"
  [[ $apply == 1 ]] || return 0
  for what in "container clusters:$name" "compute routers:$router"; do
    rc=0
    kind=${what%%:*}
    # the two words of the kind are gcloud's command group, its last word and the name are the path a not found names, like routers/shop
    # shellcheck disable=SC2086
    e2e_read "$(e2e_gcp_gone_of "$project" "$region" "${kind##* }/${what#*:}")" gcloud ${what%%:*} describe "${what#*:}" --project "$project" --region "$region" >/dev/null || rc=$?
    case $rc in
      3) ;;
      0) say "WARNING: ${what#*:} still exists, delete it: gcloud ${what%%:*} delete ${what#*:} --region $region --project $project"; failed=1 ;;
      *) say "WARNING: couldn't read ${what#*:}, it may be left and billing"; failed=1 ;;
    esac
  done
  if ! out=$(e2e_read '' gcloud compute disks list --project "$project" --filter='name~^pvc-' --format='value(name)'); then
    say "WARNING: couldn't list the disks, claim disks may be left and billing"
    failed=1
  elif [[ -n $out ]]; then
    say "WARNING: claim disks are left: gcloud compute disks list --project $project --filter='name~^pvc-'"
    failed=1
  fi
  if ! out=$(e2e_read '' gcloud compute forwarding-rules list --project "$project" --filter='name~^gkegw' --format='value(name)'); then
    say "WARNING: couldn't list the forwarding rules, Gateway forwarding rules may be left and billing"
    failed=1
  elif [[ -n $out ]]; then
    say "WARNING: Gateway forwarding rules are left: gcloud compute forwarding-rules list --project $project"
    failed=1
  fi
  ((failed == 0))
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
