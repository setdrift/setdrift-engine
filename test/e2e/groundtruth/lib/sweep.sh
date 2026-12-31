#!/usr/bin/env bash
# holds the cloud sweep of a ground-truth run, sourced by run.sh after the run's namespaces are deleted
# a cluster deletes what it built for a Service or Ingress once the object goes, this waits for that, deletes what is left, then lists again
# gt sweep-select picks the run's resources, by the tags and descriptions the clouds wrote for a namespace of the run, sd-gt-<run>-,
# by the uids and names the run recorded before its namespaces went, and on a per-run Auto Mode cluster by that cluster's own tag, never by a broad name
# every kind the sweep can pick is listed here, a listing that fails fails the sweep, so a type it cant read never reads as nothing left
# on Azure every delete goes through guard_gt_delete in azure-guard.sh, which reads each target again and refuses anything not the run's,
# and a refusal stops the run for the owner, naming the resource
# on Azure the run lists the node resource group before it applies anything, gt_az_start, the sweep picks only what is new since,
# and the run passes only when the group matches that list again, so it leaves the fixture as it found it
# the rules an AWS controller adds to a node group's shared security group for the run are found only, the owner deletes them,
# on Azure the guard takes only the run's addresses out of a shared k8s-azure-lb_ rule
#
# the caller sources the three probe files for their settings, and sets gt, gt_run and gt_work
# it holds the lock testcluster-azure-fixture across the sweep, which run.sh takes before its lanes and gives back after the findings check

# azure-guard.sh sits two folders up, beside the other e2e scripts
# shellcheck source-path=SCRIPTDIR source=../../azure-guard.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/../../azure-guard.sh"

# gt_sweep_kinds_gcp are the compute lists the sweep reads, each the gcloud compute group of a kind gt sweep-select picks
gt_sweep_kinds_gcp="service-attachments forwarding-rules target-http-proxies target-https-proxies url-maps target-pools backend-services network-endpoint-groups health-checks firewall-rules addresses disks snapshots"

# gt_sweep_tags_aws are the AWS tag keys the sweep lists by, each one gt sweep-select reads
gt_sweep_tags_aws="service.k8s.aws/stack ingress.k8s.aws/stack kubernetes.io/service-name kubernetes.io/created-for/pvc/namespace kubernetes.io/created-for/volumesnapshot/namespace"

# gt_az_inventory prints the inventory of the fixture's node resource group, see azure_inventory in azure-guard.sh, failing when any of it cant be read
gt_az_inventory() {
  local node_rg res lbs nsgs
  node_rg=$(GT_AZURE_PROBE_CLUSTER="" gt_az_node_rg) || return 1
  res=$(gt_az resource list -g "$node_rg") || return 1
  lbs=$(gt_az network lb list -g "$node_rg") || return 1
  nsgs=$(gt_az network nsg list -g "$node_rg") || return 1
  azure_inventory "$res" "$lbs" "$nsgs"
}

# gt_az_start writes the start inventory of the node resource group, $gt_work/azure-start.jsonl, before any lane applies anything
# what is on it stays as it was, the guard refuses to delete or change it, and the run passes only when the group matches it at the end
# it refuses to start while the group holds what an earlier run left, see azure_leftovers_check in azure-guard.sh, E2E_FIXTURE_ACCEPT_LEFTOVERS=1 keeps them as found
# the fixture's live Services tell a leftover load balancer part or security rule from one in use, see azure_orphan_parts
gt_az_start() {
  local inv svc
  inv=$(gt_az_inventory) || { say "FAILED: couldnt list the node resource group of $gt_az_cluster before the run"; return 1; }
  svc=$(guard_gt_services) || { say "FAILED: couldnt list the Services of $gt_az_cluster to tell a leftover part from a live one"; return 1; }
  azure_leftovers_check <(printf '%s\n' "$inv") "$svc" || return 1
  printf '%s\n' "$inv" >"$gt_work/azure-start.jsonl"
  say "$(grep -c . "$gt_work/azure-start.jsonl") items in the node resource group of $gt_az_cluster at the start of run $gt_run, none of them is deleted or changed"
}

# gt_az_new takes the node resource group's security groups as json and reads the lines gt sweep-select prints for Azure, kind and id,
# and prints only those not in the start inventory, and each shared security rule in it that now holds an address of the run it didnt hold then,
# which the guard takes back out
# a line whose key cant be made or read is kept, so the guard refuses it and the run stops naming it
gt_az_new() {
  local nsgs='[]' kind id key found start=$gt_work/azure-start.jsonl now gained
  [[ -z ${1:-} ]] || nsgs=$1
  while read -r kind id; do
    [[ -n $id ]] || continue
    if key=$(guard_gt_key "$kind" "$id") && found=$(azure_inventory_has "$start" "$key") && [[ $found == true ]]; then
      [[ $kind == nsg-rule ]] || continue
      now=$(jq -r --arg g "$(lower "${id%%|*}")" --arg n "${id##*|}" '.[] | select((.id | ascii_downcase) == $g) | (.securityRules // [])[] | select(.name == $n)
        | ([.destinationAddressPrefix // empty] + (.destinationAddressPrefixes // []))[]' <<<"$nsgs") || { echo "$kind $id"; continue; }
      gained=$(comm -23 <(guard_gt_record ip) <(azure_start_destinations "$start" "$key" | sort -u))
      [[ -n $gained && -n $now ]] && grep -qxF -f <(printf '%s\n' "$gained") <<<"$now" || continue
    fi
    echo "$kind $id"
  done
}

# gt_az_left prints each difference of the node resource group from the start inventory, missing, changed or new, see azure_inventory_diff
gt_az_left() {
  local inv
  [[ -f $gt_work/azure-start.jsonl ]] || { say "run $gt_run has no start inventory, $gt_work/azure-start.jsonl"; return 1; }
  inv=$(gt_az_inventory) || return 1
  azure_inventory_diff "$gt_work/azure-start.jsonl" "$inv"
}

# gt_az_verify waits for the node resource group to match the start inventory, and stops the run for the owner naming each difference when it doesnt
# something new that isnt the run's is never deleted, it fails the run here so the owner sees it
gt_az_verify() {
  local left end
  end=$(($(date +%s) + ${GT_AZ_VERIFY_SECONDS:-300}))
  while :; do
    left=$(gt_az_left) || { say "FAILED: couldnt list the node resource group of $gt_az_cluster to check it matches the start of run $gt_run"; return 1; }
    [[ -z $left ]] && { say "the node resource group of $gt_az_cluster matches the start of run $gt_run"; return 0; }
    (($(date +%s) >= end)) && break
    sleep 30
  done
  printf '%s\n' "$left" >"$gt_work/azure-left.txt"
  say "STOP: the node resource group of $gt_az_cluster doesnt match the start of run $gt_run, each difference is in $gt_work/azure-left.txt, for the owner:"
  sed 's/^/    /' <<<"$left" >&2
  return 1
}

# gt_sweep_add_tags takes the tagging listing so far and a get-resources answer, and prints the two together,
# failing on an answer with no ResourceTagMappingList list, so an answer that cant be read never adds up to nothing left
gt_sweep_add_tags() {
  jq -c --argjson b "$2" '{ResourceTagMappingList: (.ResourceTagMappingList + ($b.ResourceTagMappingList
    | if type == "array" then . else error("get-resources answered no ResourceTagMappingList") end))}' <<<"$1" ||
    { say "couldnt read the tagging answer, it lists no ResourceTagMappingList"; return 1; }
}

# gt_sweep_list takes a cloud and prints the run's cloud resources still there, kind and id on each line, nothing when its clean
# it fails when the cloud cant be read, so a failed read never passes as clean
gt_sweep_list() {
  local cloud=$1 listing kind out node_rg="" cluster_id="" managed_by="" auto=""
  case $cloud in
    aws)
      listing='{"ResourceTagMappingList":[]}'
      for kind in $gt_sweep_tags_aws; do
        out=$(gt_aws resourcegroupstaggingapi get-resources --tag-filters "Key=$kind") || return 1
        listing=$(gt_sweep_add_tags "$listing" "$out") || return 1
      done
      # a per-run Auto Mode cluster tags what it makes with eks:eks-cluster-name only, all of it the run's
      auto=${GT_NAME_AWS_AUTO_MODE:-}
      if [[ -n $auto ]]; then
        out=$(gt_aws resourcegroupstaggingapi get-resources --tag-filters "Key=eks:eks-cluster-name,Values=$auto") || return 1
        listing=$(gt_sweep_add_tags "$listing" "$out") || return 1
      fi
      # the groups that have a rule for a security group tagged for the run, like the nodes' group the controller opened to the load balancer's
      # gt sweep-select checks each group is the run's again, so this only lists, it picks nothing
      local sg refs
      listing=$(jq -c '. + {SecurityGroupRefs: []}' <<<"$listing") || return 1
      for sg in $(jq -r --arg p "sd-gt-$gt_run-" --arg keys "$gt_sweep_tags_aws" '($keys | split(" ")) as $k
          | .ResourceTagMappingList[] | select(.ResourceARN | test(":security-group/"))
          | select(any(.Tags[]; (.Key as $key | $k | index($key)) and (.Value | startswith($p)))) | .ResourceARN | sub(".*/"; "")' <<<"$listing" | sort -u); do
        refs=$(gt_aws ec2 describe-security-groups --filters "Name=ip-permission.group-id,Values=$sg") || return 1
        listing=$(jq -c --argjson r "$refs" --arg sg "$sg" '.SecurityGroupRefs += [$r.SecurityGroups[] | {GroupId, ReferencedGroupId: $sg}]' <<<"$listing") || return 1
      done
      ;;
    gcp)
      listing='[]'
      for kind in $gt_sweep_kinds_gcp; do
        out=$(gt_gcloud compute "$kind" list) || return 1
        # a list is an array, anything else, an object or null, is an answer that lists nothing it can be trusted for
        listing=$(jq -c --argjson b "$out" '. + [($b | if type == "array" then .[] else error("gcloud compute list answered \(type), not a list") end) | {name, selfLink, description: (.description // "")}]' <<<"$listing") ||
          { say "couldnt read the project's $kind, the answer isnt a list"; return 1; }
      done
      ;;
    azure)
      local proof res lbs nsgs
      # the group, the cluster's id and what manages the group, which gt sweep-select checks a second time, on this same read
      proof=$(GT_AZURE_PROBE_CLUSTER="" gt_az_node_proof) || return 1
      node_rg=$(sed -n 1p <<<"$proof") cluster_id=$(sed -n 2p <<<"$proof") managed_by=$(sed -n 3p <<<"$proof")
      res=$(gt_az resource list -g "$node_rg") || return 1
      lbs=$(gt_az network lb list -g "$node_rg") || return 1
      nsgs=$(gt_az network nsg list -g "$node_rg") || return 1
      listing=$(jq -cn --argjson r "$res" --argjson l "$lbs" --argjson n "$nsgs" '{resources: $r, lbs: $l, nsgs: $n}') || return 1
      ;;
    *) say "the cloud is aws, azure or gcp, not $cloud"; return 1 ;;
  esac
  if [[ $cloud == azure ]]; then
    # only what is new since the start of the run, what was there when it came stays as it was
    out=$("$gt" sweep-select --cloud "$cloud" --run "$gt_run" --node-rg "$node_rg" --cluster-id "$cluster_id" --node-rg-managed-by "$managed_by" --record "$gt_work/record-$cloud" \
      --auto-cluster "$auto" --fixture "$gt_aws_cluster" <<<"$listing") || return 1
    gt_az_new "$nsgs" <<<"$out"
    return 0
  fi
  "$gt" sweep-select --cloud "$cloud" --run "$gt_run" --node-rg "$node_rg" --cluster-id "$cluster_id" --node-rg-managed-by "$managed_by" --record "$gt_work/record-$cloud" \
    --auto-cluster "$auto" --fixture "$gt_aws_cluster" <<<"$listing"
}

# gt_sweep_delete takes a cloud, a kind and an id, and deletes it, refusing a kind it doesnt know
gt_sweep_delete() {
  local cloud=$1 kind=$2 id=$3 group end
  say "deleting $kind $id"
  case $cloud/$kind in
    aws/listener-rule) gt_aws elbv2 delete-rule --rule-arn "$id" >/dev/null ;;
    aws/listener) gt_aws elbv2 delete-listener --listener-arn "$id" >/dev/null ;;
    aws/load-balancer)
      case $id in
        *:loadbalancer/app/* | *:loadbalancer/net/*) gt_aws elbv2 delete-load-balancer --load-balancer-arn "$id" >/dev/null ;;
        *) gt_aws elb delete-load-balancer --load-balancer-name "${id##*/}" >/dev/null ;;
      esac
      ;;
    aws/target-group) gt_aws elbv2 delete-target-group --target-group-arn "$id" >/dev/null ;;
    aws/security-group)
      # a load balancer's network interfaces outlive it by minutes, so the group is tried again until they go
      end=$(($(date +%s) + 600))
      until gt_aws ec2 delete-security-group --group-id "${id##*/}" >/dev/null 2>&1; do
        (($(date +%s) < end)) || { say "the security group ${id##*/} is still in use after 10 minutes"; return 1; }
        sleep 30
      done
      ;;
    aws/sg-rule)
      say "STOP: security group ${id%%|*} still has a rule for ${id#*|} of run $gt_run, a group other Services share, so the owner deletes the rule"
      return 1
      ;;
    aws/disk) gt_aws ec2 delete-volume --volume-id "${id##*/}" >/dev/null ;;
    aws/snapshot) gt_aws ec2 delete-snapshot --snapshot-id "${id##*/}" >/dev/null ;;
    gcp/*)
      case $id in
        */serviceAttachments/*) group=service-attachments ;;
        */forwardingRules/*) group=forwarding-rules ;;
        */targetHttpProxies/*) group="target-http-proxies" ;;
        */targetHttpsProxies/*) group="target-https-proxies" ;;
        */urlMaps/*) group=url-maps ;;
        */targetPools/*) group="target-pools" ;;
        */backendServices/*) group=backend-services ;;
        */networkEndpointGroups/*) group=network-endpoint-groups ;;
        */healthChecks/*) group=health-checks ;;
        */firewalls/*) group=firewall-rules ;;
        */addresses/*) group=addresses ;;
        */disks/*) group=disks ;;
        */snapshots/*) group=snapshots ;;
        *) say "REFUSED: $id isnt a kind the sweep deletes"; return 1 ;;
      esac
      retry gcloud 300 -- gcloud compute "$group" delete "$id" --project "$gt_gcp_project" --quiet >/dev/null
      ;;
    azure/*)
      # the guard reads the fixture, the lock and the target again, and logs each delete and refusal in $gt_work/azure-guard.log
      gt_az_kubeconfig=${gt_az_kubeconfig:-$(gt_kubeconfig azure fixture)}
      guard_gt_delete "$kind" "$id" || { say "STOP: the guard refused $kind $id, see $gt_work/azure-guard.log, the owner deletes it"; return 1; }
      ;;
    *) say "REFUSED: $kind on $cloud isnt a kind the sweep deletes"; return 1 ;;
  esac
}

# gt_sweep takes a cloud and sweeps the run's resources on it, it fails when anything is left, which stops the run for the owner
# on Azure the node resource group must then match the run's start inventory, nothing missing, changed or new
gt_sweep() {
  local rc=0
  gt_sweep_cloud "$1" || rc=1
  if [[ $1 == azure ]] && guard_gt_locked 2>/dev/null; then gt_az_verify || rc=1; fi
  return "$rc"
}

# gt_sweep_cloud takes a cloud and deletes what the run left on it, see gt_sweep
gt_sweep_cloud() {
  local cloud=$1 left deadline start kind id fails=0
  deadline=$("$gt" deadline --delete load-balancer) || return 1
  # the sweep runs only while this run holds the fixture's lock, so nothing else changes the fixture's node resource group meanwhile
  if [[ $cloud == azure ]] && ! guard_gt_locked; then
    say "FAILED: run $gt_run doesnt hold the lock testcluster-azure-fixture, so it doesnt sweep setdrift-fixture"
    return 1
  fi
  start=$(date +%s)
  say "waiting up to $deadline seconds for $cloud to delete what it built for run $gt_run"
  while :; do
    left=$(gt_sweep_list "$cloud") || { say "FAILED: couldnt list the run's resources on $cloud, so the sweep cant say its clean"; return 1; }
    [[ -z $left ]] && { say "nothing of run $gt_run is left on $cloud"; return 0; }
    (($(date +%s) - start >= deadline)) && break
    sleep 30
  done
  printf '%s\n' "$left" >"$gt_work/sweep-$cloud.txt"
  say "deleting what $cloud left, listed in $gt_work/sweep-$cloud.txt"
  # gt sweep-select gives the kinds in delete order, a load balancer before what it uses
  while read -r kind id; do
    [[ -n $id ]] || continue
    # a group another group still has a rule for cant go until the owner deletes that rule, so its not tried
    if [[ $kind == security-group ]] && grep -q "^sg-rule [^|]*|${id##*/}\$" <<<"$left"; then
      say "STOP: ${id##*/} waits on a rule the owner deletes first"
      fails=$((fails + 1))
      continue
    fi
    gt_sweep_delete "$cloud" "$kind" "$id" || { say "WARNING: deleting $id failed"; fails=$((fails + 1)); }
  done <<<"$left"
  # a delete takes a minute to show in the listings
  sleep 60
  left=$(gt_sweep_list "$cloud") || { say "FAILED: couldnt list the run's resources on $cloud after the deletes"; return 1; }
  if [[ -n $left ]]; then
    printf '%s\n' "$left" >"$gt_work/sweep-$cloud-left.txt"
    say "STOP: run $gt_run left resources on $cloud, listed in $gt_work/sweep-$cloud-left.txt, for the owner"
    return 1
  fi
  ((fails == 0))
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
