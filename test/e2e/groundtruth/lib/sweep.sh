#!/usr/bin/env bash
# holds the cloud sweep of a ground-truth run, sourced by run.sh after the run's namespaces are deleted
# a cluster deletes what it built for a Service or Ingress once the object goes, this waits for that, deletes what is left, then lists again
# it finds a resource only by the tags the cloud wrote for a namespace of the run, sd-gt-<run>-, picked by gt sweep-select, never by a broad name
# the deletes are fixture-cloud.sh's, from PR #507, and refuse to run without it
# on Azure every delete must go through guard_delete in azure-guard.sh, which knows only sd-e2e- namespaces yet, so Azure leftovers stop for the owner
#
# the caller sources kube.sh and the three probe files' settings first, and sets gt, gt_run and gt_work

# gt_sweep_list takes a cloud and prints the run's cloud resources still there, kind and id on each line, nothing when its clean
# it fails when the cloud cant be read, so a failed read never passes as clean
gt_sweep_list() {
  local cloud=$1 listing kind out node_rg=""
  case $cloud in
    aws)
      listing='{"ResourceTagMappingList":[]}'
      for kind in service.k8s.aws/stack ingress.k8s.aws/stack kubernetes.io/service-name kubernetes.io/created-for/pvc/namespace kubernetes.io/created-for/volumesnapshot/namespace; do
        out=$(gt_aws resourcegroupstaggingapi get-resources --tag-filters "Key=$kind") || return 1
        listing=$(jq -c --argjson b "$out" '{ResourceTagMappingList: (.ResourceTagMappingList + $b.ResourceTagMappingList)}' <<<"$listing")
      done
      ;;
    gcp)
      listing='[]'
      for kind in forwarding-rules target-pools backend-services health-checks firewall-rules addresses disks snapshots; do
        out=$(gt_gcloud compute "$kind" list) || return 1
        listing=$(jq -c --argjson b "$out" --arg k "$kind" '. + [$b[] | {kind: $k, selfLink, description: (.description // "")}]' <<<"$listing")
      done
      ;;
    azure)
      node_rg=$(gt_az_node_rg) || return 1
      listing=$(gt_az resource list -g "$node_rg") || return 1
      ;;
    *) say "the cloud is aws, azure or gcp, not $cloud"; return 1 ;;
  esac
  "$gt" sweep-select --cloud "$cloud" --run "$gt_run" --node-rg "$node_rg" <<<"$listing"
}

# gt_sweep_delete takes a cloud, a kind and an id, and deletes it through fixture-cloud.sh, refusing when PR #507 isnt there
gt_sweep_delete() {
  local cloud=$1 kind=$2 id=$3
  case $cloud in
    aws)
      declare -F fx_aws_delete >/dev/null || { say "REFUSED: deleting $id needs fixture-cloud.sh from PR #507"; return 1; }
      fx_profile=$gt_aws_profile fx_region=$gt_aws_region fx_aws_delete "$id" >/dev/null
      ;;
    gcp)
      declare -F fx_gcp_delete >/dev/null || { say "REFUSED: deleting $id needs fixture-cloud.sh from PR #507"; return 1; }
      fx_project=$gt_gcp_project fx_gcp_delete "$id"
      ;;
    azure)
      say "STOP: $kind $id is left in the fixture's node resource group, azure-guard.sh doesnt know sd-gt- namespaces yet, so the owner deletes it"
      return 1
      ;;
  esac
}

# gt_sweep takes a cloud and sweeps the run's resources on it, it fails when anything is left, which stops the run for the owner
gt_sweep() {
  local cloud=$1 left deadline start kind id fails=0
  deadline=$("$gt" deadline --delete load-balancer) || return 1
  start=$(date +%s)
  say "waiting up to $deadline seconds for $cloud to delete what it built for run $gt_run"
  while :; do
    left=$(gt_sweep_list "$cloud") || { say "couldnt list the run's resources on $cloud"; return 1; }
    [[ -z $left ]] && { say "nothing of run $gt_run is left on $cloud"; return 0; }
    (($(date +%s) - start >= deadline)) && break
    sleep 30
  done
  printf '%s\n' "$left" >"$gt_work/sweep-$cloud.txt"
  say "deleting what $cloud left, listed in $gt_work/sweep-$cloud.txt"
  # gt sweep-select gives the kinds in delete order, a load balancer before what it uses
  while read -r kind id; do
    [[ -n $id ]] || continue
    gt_sweep_delete "$cloud" "$kind" "$id" || { say "WARNING: deleting $id failed"; fails=$((fails + 1)); }
  done <<<"$left"
  # a delete takes a minute to show in the listings
  sleep 60
  left=$(gt_sweep_list "$cloud") || return 1
  if [[ -n $left ]]; then
    printf '%s\n' "$left" >"$gt_work/sweep-$cloud-left.txt"
    say "STOP: run $gt_run left resources on $cloud, listed in $gt_work/sweep-$cloud-left.txt, for the owner"
    return 1
  fi
  ((fails == 0))
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
