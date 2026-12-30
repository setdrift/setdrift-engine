#!/usr/bin/env bash
# holds the read-only GCP probes of the ground-truth suite, each prints the cloud's answers as one JSON object, which gt normalizes
# every call is a list or describe in the fixture's project, nothing here writes to GCP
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
gt_gcp_rules() { gt_gcloud compute forwarding-rules list; }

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

# probe_private_link reads the forwarding rule and the namespace's ServiceAttachments, an empty list when GKE doesnt serve the kind
probe_private_link() {
  local base sa
  base=$(gt_gcp_service "$1" "$2" "$3") || return 1
  sa=$(kubectl --kubeconfig "$1" --request-timeout=60s -n "$2" get serviceattachments.networking.gke.io -o json 2>/dev/null) || sa='{"items":[]}'
  jq -c --argjson sa "$sa" '. + {service_attachments: $sa}' <<<"$base"
}

# probe_ingress_exposure reads an Ingress, once GKE names its forwarding rule on it, and the forwarding rules
probe_ingress_exposure() {
  local kubeconfig=$1 ns=$2 object=$3 ing rules
  ing=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  gt_lb_ready "$ing" || return 1
  jq -e '.metadata.annotations["ingress.kubernetes.io/forwarding-rule"] // .metadata.annotations["ingress.kubernetes.io/https-forwarding-rule"]' >/dev/null <<<"$ing" || return 1
  rules=$(gt_gcp_rules) || return 1
  jq -cn --argjson ingress "$ing" --argjson rules "$rules" '{ingress: $ingress, forwarding_rules: $rules}'
}

# probe_cluster_platform reads the cluster from the GKE API, whose autopilot field says Autopilot
probe_cluster_platform() {
  local c
  c=$(gt_gcloud container clusters describe "${GT_GCP_PROBE_CLUSTER:-$gt_gcp_cluster}" --location "${GT_GCP_PROBE_LOCATION:-$gt_gcp_zone}") || return 1
  jq -c '{cluster: .}' <<<"$c"
}

# gt_gcp_caps prints the fixture's capabilities as a JSON list, read-only
# proxy-only-subnet is a subnet of purpose REGIONAL_MANAGED_PROXY in the fixture's region, which an internal Ingress needs
gt_gcp_caps() {
  local region=${gt_gcp_zone%-*} n
  n=$(gt_gcloud compute networks subnets list --filter "purpose=REGIONAL_MANAGED_PROXY AND region:$region" | jq length) || n=0
  if ((n > 0)); then echo '["proxy-only-subnet"]'; else echo '[]'; fi
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
