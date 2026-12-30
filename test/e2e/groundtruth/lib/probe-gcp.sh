#!/usr/bin/env bash
# holds the read-only GCP probes of the ground-truth suite, each prints the cloud's answers as one JSON object, which gt normalizes
# every call is a list or describe in the fixture's project, but for probe_disk_baseline, which makes one throwaway disk and deletes it at once
# a probe fails while what it reads isnt built yet, gt_probe in kube.sh calls it again until its deadline
#
# the fixture is sd-gcp-fixture-gke in us-central1-a, the project comes only from FIXTURE_GCP_PROJECT, as fixture-lib.sh reads it

gt_gcp_project=${FIXTURE_GCP_PROJECT:-${TESTCLUSTERS_GCP_PROJECT:-}}
gt_gcp_cluster=${FIXTURE_GCP_CLUSTER:-sd-gcp-fixture-gke}
gt_gcp_zone=${FIXTURE_GCP_ZONE:-us-central1-a}

# gt_gcloud takes gcloud arguments and runs them in the fixture's project, failing before any call when the project isnt set
gt_gcloud() {
  [[ -n $gt_gcp_project ]] || { say "set FIXTURE_GCP_PROJECT to the exact project id of the GCP fixture"; return 1; }
  e2e_deadline gcloud "$@" --project "$gt_gcp_project" --format=json
}

# gt_gcp_rules prints every forwarding rule of the project, gt picks the one for the Service or Ingress
# an Ingress's rule names no Service, so gt finds it by the name GKE writes on the Ingress
gt_gcp_rules() { gt_read "the project's forwarding rules" gt_gcloud compute forwarding-rules list; }

# gt_gcp_service takes a kubeconfig, namespace and a Service, waits for its address, and prints the Service and the forwarding rules
gt_gcp_service() {
  local kubeconfig=$1 ns=$2 object=$3 svc rules
  svc=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  gt_lb_ready "$svc" || return 1
  rules=$(gt_gcp_rules) || return 1
  jq -cn --argjson service "$svc" --argjson rules "$rules" '{service: $service, forwarding_rules: $rules}'
}

# probe_lb_exposure reads a Service's forwarding rule, its load balancing scheme EXTERNAL or INTERNAL
probe_lb_exposure() { gt_gcp_service "$1" "$2" "$3"; }

# probe_idle_timeout reads the forwarding rule, GKE has no idle timeout setting on an L4 load balancer, which gt reads as none
probe_idle_timeout() { gt_gcp_service "$1" "$2" "$3"; }

# probe_private_link reads the forwarding rule and each of the project's service attachments from GCP, never the cluster's ServiceAttachment objects, which the translation writes
probe_private_link() {
  local base list link one sa='[]'
  base=$(gt_gcp_service "$1" "$2" "$3") || return 1
  list=$(gt_read "the project's service attachments" gt_gcloud compute service-attachments list) || return 1
  link=$(jq -r '.[] | .selfLink // error("an attachment has no selfLink")' <<<"$list") || { say "couldnt read the project's service attachments, one names no selfLink"; return 1; }
  for one in $link; do
    one=$(gt_read "the service attachment $one" gt_gcloud compute service-attachments describe "$one") || return 1
    sa=$(jq -c --argjson o "$one" '. + [$o]' <<<"$sa") || return 1
  done
  jq -c --argjson sa "$sa" '. + {service_attachments: $sa}' <<<"$base"
}

# probe_ingress_exposure reads an Ingress, once GKE names its forwarding rule on it, and the forwarding rules
probe_ingress_exposure() {
  local kubeconfig=$1 ns=$2 object=$3 ing rules
  ing=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  gt_lb_ready "$ing" || return 1
  jq -e '.metadata.annotations["ingress.kubernetes.io/forwarding-rule"] // .metadata.annotations["ingress.kubernetes.io/https-forwarding-rule"]' >/dev/null <<<"$ing" ||
    { say "GKE hasnt named its forwarding rule on the Ingress yet"; return 1; }
  rules=$(gt_gcp_rules) || return 1
  jq -cn --argjson ingress "$ing" --argjson rules "$rules" '{ingress: $ingress, forwarding_rules: $rules}'
}

# probe_cluster_platform reads the cluster from the GKE API, whose autopilot field says Autopilot
probe_cluster_platform() {
  local c
  c=$(gt_read "the GKE cluster" gt_gcloud container clusters describe "${GT_GCP_PROBE_CLUSTER:-$gt_gcp_cluster}" --location "${GT_GCP_PROBE_LOCATION:-$gt_gcp_zone}") || return 1
  jq -c '{cluster: .}' <<<"$c"
}

# gt_gcp_vcpus prints the vCPUs of the project's running VMs, the fixture's nodes and anything else, which the trial caps at 8 together
# Autopilot's own nodes, named gk3-, count too, they run against the cap like any VM, and a machine type it cant size fails it
gt_gcp_vcpus() {
  local vms
  vms=$(gt_read "the project's running VMs" gt_gcloud compute instances list) || return 1
  jq -e '[.[] | select(.status != "TERMINATED") | .machineType | sub(".*/"; "")
    | if test("(^|-)custom-(micro|small|medium)-[0-9]+(-ext)?$") or test("^e2-(micro|small|medium)$") then 2
      elif test("(^|-)custom-[0-9]+-[0-9]+(-ext)?$") then capture("custom-(?<n>[0-9]+)-").n | tonumber
      elif test("^(f1-micro|g1-small)$") then 1
      elif test("-(standard|highmem|highcpu|megamem|ultramem)-[0-9]+(-lssd)?$") then capture("-(?<n>[0-9]+)(-lssd)?$").n | tonumber
      else error("unknown machine type \(.)") end] | add // 0' <<<"$vms" || { say "couldnt read the vCPUs of the project's running VMs"; return 1; }
}

# probe_disk_baseline takes a kubeconfig, namespace and a claim, and makes the disk the claim's class would, at the claim's size, never attached,
# reads the IOPS and throughput GCP gave it, and deletes it at once, it prints the claim, its class and the disk as GCP described it
# only a Hyperdisk type has its own provisioned IOPS and throughput, a persistent disk's performance is the VM's, and dynamic picks its type by the node,
# so a class of either is refused, the disk is in the fixture's zone, described with the case's namespace, which the sweep reads, see sweep.sh
probe_disk_baseline() {
  local kubeconfig=$1 ns=$2 object=$3 cc type gib disk rc=0 perf=() v
  cc=$(gt_claim_class "$kubeconfig" "$ns" "$object") || return 1
  [[ $(jq -r '.class.provisioner // ""' <<<"$cc") == pd.csi.storage.gke.io ]] || { say "couldnt make a disk for $object, its class isnt a persistent disk class: $(jq -c .class <<<"$cc")"; return 1; }
  type=$(gt_class_param "$cc" type pd-standard) gib=$(jq -r .gib <<<"$cc")
  [[ $type == hyperdisk-* && $type =~ ^[a-z-]+$ ]] || { say "couldnt read a baseline for type $type, only a Hyperdisk's IOPS and throughput are the disk's own"; return 1; }
  v=$(gt_class_param "$cc" provisioned-iops-on-create "") && [[ -n $v ]] && perf+=(--provisioned-iops "$v")
  v=$(gt_class_param "$cc" provisioned-throughput-on-create "") && [[ -n $v ]] && perf+=(--provisioned-throughput "${v%Mi}")
  gt_disk_once "$gib" "$type" "$ns" "named for it in $gt_gcp_zone" || return 1
  gt_gcloud compute disks create "$ns" --zone "$gt_gcp_zone" --type "$type" --size "${gib}GB" ${perf[@]+"${perf[@]}"} \
    --description "{\"setdrift.io/e2e-namespace\":\"$ns\"}" >/dev/null || { say "couldnt make the disk $ns"; gt_gcp_disk_delete "$ns" || true; return 1; }
  disk=$(gt_read "the disk $ns" gt_gcloud compute disks describe "$ns" --zone "$gt_gcp_zone") || rc=1
  gt_gcp_disk_delete "$ns" || { say "couldnt delete the disk $ns, the sweep tries again"; rc=1; }
  ((rc == 0)) || return 1
  jq -c --argjson d "$disk" '{claim: .claim, class: .class, disk: $d}' <<<"$cc" || { say "couldnt read the disk $ns"; return 1; }
}

# gt_gcp_disk_delete takes a namespace of the run and deletes the disk the probe made for it, read again first,
# refusing a namespace outside the run, a disk not described with it, and one a VM uses, a disk already gone is fine
gt_gcp_disk_delete() {
  local ns=$1 out
  [[ -n ${gt_run:-} && $ns == "sd-gt-$gt_run-"?* ]] || { say "REFUSED: $ns isnt a namespace of run ${gt_run:-<none>}"; return 1; }
  out=$(gt_read "the disks named $ns" gt_gcloud compute disks list --filter "name=$ns") || return 1
  jq -e 'type == "array"' >/dev/null <<<"$out" || { say "couldnt read the disks named $ns"; return 1; }
  [[ $(jq --arg n "$ns" '[.[] | select(.name == $n)] | length' <<<"$out") == 0 ]] && return 0
  jq -e --arg n "$ns" '[.[] | select(.name == $n)][0] | ((.description // "") | fromjson? // {})["setdrift.io/e2e-namespace"] == $n' >/dev/null <<<"$out" ||
    { say "REFUSED: the disk $ns isnt described with the run's namespace"; return 1; }
  jq -e --arg n "$ns" '[.[] | select(.name == $n)][0] | (.users // []) | length == 0' >/dev/null <<<"$out" ||
    { say "REFUSED: the disk $ns is used by a VM, the probe never attaches one"; return 1; }
  gt_gcloud compute disks delete "$ns" --zone "$gt_gcp_zone" --quiet >/dev/null || { say "couldnt delete the disk $ns"; return 1; }
}

# gt_gcp_caps prints the fixture's capabilities as a JSON list, read-only
# proxy-only-subnet is a subnet of purpose REGIONAL_MANAGED_PROXY in the fixture's region, which an internal Ingress needs
gt_gcp_caps() {
  local region=${gt_gcp_zone%-*} subnets n
  subnets=$(gt_read "the region's proxy-only subnets" gt_gcloud compute networks subnets list --filter "purpose=REGIONAL_MANAGED_PROXY AND region:$region") || return 1
  n=$(jq length <<<"$subnets") || return 1
  if ((n > 0)); then echo '["proxy-only-subnet"]'; else echo '[]'; fi
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
