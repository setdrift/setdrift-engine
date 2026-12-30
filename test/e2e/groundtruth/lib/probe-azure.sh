#!/usr/bin/env bash
# holds the read-only Azure probes of the ground-truth suite, each prints the cloud's answers as one JSON object, which gt normalizes
# every call is a list or show, in the fixture's node resource group or of the fixture itself, nothing here writes to Azure
# a probe fails while what it reads isnt built yet, gt_probe in kube.sh calls it again until its deadline
#
# the fixture is setdrift-fixture in setdrift-fixtures-rg, its subscription named by FIXTURE_AZURE_SUBSCRIPTION as fixture-lib.sh reads it
# the FIXTURE_AZURE_ variables name another, and the subscription is only ever a name or id from the environment, never written here

gt_az_sub=${FIXTURE_AZURE_SUBSCRIPTION:-setdrift-mfs-sub}
gt_az_cluster=${FIXTURE_AZURE_CLUSTER:-setdrift-fixture}
gt_az_rg=${FIXTURE_AZURE_RESOURCE_GROUP:-setdrift-fixtures-rg}

# gt_az takes az arguments and runs them in the fixture's subscription
gt_az() { gt_cli e2e_deadline az "$@" --subscription "$gt_az_sub" -o json; }

# gt_az_node_rg prints the fixture's node resource group, the MC_ group AKS builds its load balancers in, refusing any other
gt_az_node_rg() {
  local g
  g=$(gt_read "the node resource group of $gt_az_cluster" gt_az aks show -g "$gt_az_rg" -n "$gt_az_cluster" --query nodeResourceGroup) || return 1
  g=$(jq -r . <<<"$g") || return 1
  [[ $g == MC_* ]] || { say "REFUSED: the fixture's node resource group, $(gt_ref "$g"), isnt an MC_ group"; return 1; }
  echo "$g"
}

# gt_az_service takes a kubeconfig, namespace and a Service, waits for its address, and prints the Service and the node group's load balancers
gt_az_service() {
  local kubeconfig=$1 ns=$2 object=$3 svc g lbs
  svc=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  gt_lb_ready "$svc" || return 1
  g=$(gt_az_node_rg) || return 1
  lbs=$(gt_read "the node resource group's load balancers" gt_az network lb list -g "$g") || return 1
  jq -cn --argjson service "$svc" --argjson lbs "$lbs" '{service: $service, lbs: $lbs}'
}

# probe_lb_exposure reads a Service's frontend, a<uid>, on the kubernetes or kubernetes-internal load balancer
probe_lb_exposure() { gt_az_service "$1" "$2" "$3"; }

# probe_idle_timeout reads the same, the frontend's load balancing rules hold the idle timeout in minutes
probe_idle_timeout() { gt_az_service "$1" "$2" "$3"; }

# probe_private_link reads the frontend and the node group's Private Link services, one fronting the frontend when the Service asked
probe_private_link() {
  local base g pls
  base=$(gt_az_service "$1" "$2" "$3") || return 1
  g=$(gt_az_node_rg) || return 1
  pls=$(gt_read "the node resource group's Private Link services" gt_az network private-link-service list -g "$g") || return 1
  jq -c --argjson pls "$pls" '. + {pls: $pls}' <<<"$base"
}

# probe_ingress_exposure prints the Ingress only, AKS has no Ingress controller of its own to read without Application Gateway for Containers
# gt then says the probe has no reading on Azure yet, a fact the run records instead of a pass
probe_ingress_exposure() {
  local ing
  ing=$(gt_object_json "$1" "$2" "$3") || return 1
  jq -c '{ingress: .}' <<<"$ing"
}

# probe_cluster_platform reads the fixture from the AKS API, whose network profile names its plugin and mode
probe_cluster_platform() {
  local c
  c=$(gt_read "the AKS cluster" gt_az aks show -g "$gt_az_rg" -n "${GT_AZURE_PROBE_CLUSTER:-$gt_az_cluster}") || return 1
  jq -c '{cluster: .}' <<<"$c"
}

# gt_azure_caps prints the fixture's capabilities as a JSON list, none of the cases on Azure need one yet
gt_azure_caps() { echo '[]'; }

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
