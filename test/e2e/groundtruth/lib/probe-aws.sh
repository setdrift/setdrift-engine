#!/usr/bin/env bash
# holds the read-only AWS probes of the ground-truth suite, each prints the cloud's answers as one JSON object, which gt normalizes
# every call is a describe, list or get, in the fixture's region with the fixture's profile, but for probe_disk_baseline,
# which makes one throwaway volume and deletes it at once through gt_aws_volumes_delete
# a probe fails while what it reads isnt built yet, gt_probe in kube.sh calls it again until its deadline
#
# the FIXTURE_AWS_ variables of fixture-lib.sh name the fixture, its region us-east-2 and cluster sd-aws-fixture-eks by default
# a real run refuses without FIXTURE_AWS_PROFILE, see run.sh, so the CLI never falls back to its default chain

gt_aws_profile=${FIXTURE_AWS_PROFILE:-}
gt_aws_region=${FIXTURE_AWS_REGION:-us-east-2}
gt_aws_cluster=${FIXTURE_AWS_CLUSTER:-sd-aws-fixture-eks}

# gt_aws takes aws arguments and runs them with the fixture's profile, when theres one, and region
gt_aws() {
  if [[ -n $gt_aws_profile ]]; then
    e2e_deadline aws --profile "$gt_aws_profile" --region "$gt_aws_region" --output json "$@"
  else
    e2e_deadline aws --region "$gt_aws_region" --output json "$@"
  fi
}

# gt_aws_tagged takes a tag key and value and prints the tagging API's answer for load balancers and target groups with it
gt_aws_tagged() {
  gt_aws resourcegroupstaggingapi get-resources --tag-filters "Key=$1,Values=$2" \
    --resource-type-filters elasticloadbalancing:loadbalancer elasticloadbalancing:targetgroup
}

# gt_aws_tags_of_service takes namespace/name and prints one tagging answer for the LBC's tag and the legacy cloud provider's together
# the legacy tag is read so a load balancer the legacy provider built reads as that, never as an untagged one
gt_aws_tags_of_service() {
  local lbc legacy
  lbc=$(gt_read "the tags of the LBC's load balancers" gt_aws_tagged service.k8s.aws/stack "$1") || return 1
  legacy=$(gt_read "the tags of the cloud provider's load balancers" gt_aws_tagged kubernetes.io/service-name "$1") || return 1
  jq -cn --argjson a "$lbc" --argjson b "$legacy" '[$a, $b] | map(.ResourceTagMappingList | arrays)
    | if length == 2 then {ResourceTagMappingList: add} else error("no ResourceTagMappingList") end' ||
    { say "couldnt read the load balancers' tags, an answer lists none"; return 1; }
}

# gt_aws_lbs takes a tagging answer and prints describe-load-balancers for its load balancers, an empty answer when there are none
gt_aws_lbs() {
  local arns
  arns=$(jq -r '.ResourceTagMappingList | .[] | .ResourceARN | select(test(":loadbalancer/(net|app)/"))' <<<"$1") ||
    { say "couldnt read the load balancers' tags, the answer lists none"; return 1; }
  if [[ -z $arns ]]; then
    # a load balancer tagged another way, like EKS Auto Mode's, is found by its DNS name, so every one is listed
    gt_read "the account's load balancers" gt_aws elbv2 describe-load-balancers
    return
  fi
  # shellcheck disable=SC2086 # the ARNs are one argument each
  gt_read "the tagged load balancers" gt_aws elbv2 describe-load-balancers --load-balancer-arns $arns
}

# gt_resolve takes a host name and prints the addresses it resolves to as a JSON list
gt_resolve() {
  local out
  out=$(dig +short "$1" A) || { say "couldnt resolve $1"; return 1; }
  jq -Rnc '[inputs | select(test("^[0-9.]+$"))]' <<<"$out"
}

# gt_aws_service takes a kubeconfig, namespace and a Service, waits for its address, and prints the Service, its tags, its load balancer and its addresses
gt_aws_service() {
  local kubeconfig=$1 ns=$2 object=$3 svc name host tags lbs ips
  svc=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  gt_lb_ready "$svc" || return 1
  name=$(jq -r .metadata.name <<<"$svc")
  host=$(jq -r '.status.loadBalancer.ingress[0].hostname // ""' <<<"$svc")
  tags=$(gt_aws_tags_of_service "$ns/$name") || return 1
  lbs=$(gt_aws_lbs "$tags") || return 1
  ips=$(gt_resolve "$host") || return 1
  [[ $ips != "[]" ]] || { say "$host resolves to no address yet"; return 1; }
  jq -cn --argjson service "$svc" --argjson tagging "$tags" --argjson elbv2 "$lbs" --argjson ips "$ips" \
    '{service: $service, tagging: $tagging, elbv2: $elbv2, address_ips: $ips}'
}

# probe_lb_exposure reads a Service's NLB, its scheme and the controller that tagged it
probe_lb_exposure() { gt_aws_service "$1" "$2" "$3"; }

# probe_idle_timeout reads a Service's NLB and its TCP listener's attributes, which hold the idle timeout
probe_idle_timeout() {
  local base host arn listeners listener attrs
  base=$(gt_aws_service "$1" "$2" "$3") || return 1
  host=$(jq -r '.service.status.loadBalancer.ingress[0].hostname' <<<"$base") || return 1
  arn=$(jq -r --arg host "$host" '.elbv2.LoadBalancers | .[] | select(.DNSName == $host) | .LoadBalancerArn' <<<"$base") ||
    { say "couldnt read the account's load balancers, the answer lists none"; return 1; }
  [[ -n $arn ]] || { say "no load balancer is named $host yet"; return 1; }
  listeners=$(gt_read "the load balancer's listeners" gt_aws elbv2 describe-listeners --load-balancer-arn "$arn") || return 1
  listener=$(jq -r '[.Listeners | .[] | select(.Protocol == "TCP")][0].ListenerArn // ""' <<<"$listeners") ||
    { say "couldnt read the load balancer's listeners, the answer lists none"; return 1; }
  [[ -n $listener ]] || { say "the load balancer has no TCP listener yet"; return 1; }
  attrs=$(gt_read "the listener's attributes" gt_aws elbv2 describe-listener-attributes --listener-arn "$listener") || return 1
  jq -c --argjson a "$attrs" '. + {listener_attributes: $a}' <<<"$base"
}

# probe_private_link reads a Service's NLB and the VPC endpoint services in front of any NLB
probe_private_link() {
  local base es
  base=$(gt_aws_service "$1" "$2" "$3") || return 1
  es=$(gt_read "the VPC endpoint services" gt_aws ec2 describe-vpc-endpoint-service-configurations) || return 1
  jq -c --argjson es "$es" '. + {endpoint_services: $es}' <<<"$base"
}

# probe_ingress_exposure reads an Ingress's ALB by the LBC's ingress.k8s.aws/stack tag, and its addresses
probe_ingress_exposure() {
  local kubeconfig=$1 ns=$2 object=$3 ing name host tags lbs ips
  ing=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  gt_lb_ready "$ing" || return 1
  name=$(jq -r .metadata.name <<<"$ing")
  host=$(jq -r '.status.loadBalancer.ingress[0].hostname // ""' <<<"$ing")
  tags=$(gt_read "the tags of the Ingress's load balancer" gt_aws_tagged ingress.k8s.aws/stack "$ns/$name") || return 1
  lbs=$(gt_aws_lbs "$tags") || return 1
  ips=$(gt_resolve "$host") || return 1
  [[ $ips != "[]" ]] || { say "$host resolves to no address yet"; return 1; }
  jq -cn --argjson ingress "$ing" --argjson tagging "$tags" --argjson elbv2 "$lbs" --argjson ips "$ips" \
    '{ingress: $ingress, tagging: $tagging, elbv2: $elbv2, address_ips: $ips}'
}

# probe_cluster_platform reads the cluster from the EKS API, whose computeConfig says Auto Mode
probe_cluster_platform() {
  local c
  c=$(gt_read "the EKS cluster" gt_aws eks describe-cluster --name "${GT_AWS_PROBE_CLUSTER:-$gt_aws_cluster}") || return 1
  jq -c '{cluster: .}' <<<"$c"
}

# gt_aws_volume_tag is the tag a volume the disk-baseline probe makes carries, the case's namespace, which the sweep lists by, see sweep.sh
gt_aws_volume_tag=setdrift.io/e2e-namespace

# probe_disk_baseline takes a kubeconfig, namespace and a claim, and makes the volume the claim's class would, at the claim's size, never attached,
# reads the IOPS and throughput EBS gave it, and deletes it at once, it prints the claim, its class and the volume as EC2 described it
# the volume is in the fixture's region, in its first Availability Zone, tagged with the case's namespace, so the sweep finds one a failed delete left,
# a class that sets no type gets the driver's gp3, https://github.com/kubernetes-sigs/aws-ebs-csi-driver/blob/master/docs/parameters.md
probe_disk_baseline() {
  local kubeconfig=$1 ns=$2 object=$3 cc type gib az made vol rc=0 perf=() v
  cc=$(gt_claim_class "$kubeconfig" "$ns" "$object") || return 1
  case $(jq -r '.class.provisioner // ""' <<<"$cc") in
    ebs.csi.aws.com | ebs.csi.eks.amazonaws.com) ;;
    *) say "couldnt make a volume for $object, its class isnt an EBS class: $(jq -c .class <<<"$cc")"; return 1 ;;
  esac
  type=$(gt_class_param "$cc" type gp3) gib=$(jq -r .gib <<<"$cc")
  [[ $type =~ ^[a-z0-9]+$ ]] || { say "couldnt make a volume of type $type"; return 1; }
  v=$(gt_class_param "$cc" iops "") && [[ -n $v ]] && perf+=(--iops "$v")
  v=$(gt_class_param "$cc" throughput "") && [[ -n $v ]] && perf+=(--throughput "$v")
  az=$(gt_read "the region's Availability Zones" gt_aws ec2 describe-availability-zones --filters Name=state,Values=available) || return 1
  az=$(jq -er '.AvailabilityZones[0].ZoneName' <<<"$az") || { say "couldnt read an Availability Zone of $gt_aws_region"; return 1; }
  gt_disk_once "$gib" "$type" "$ns" "tagged $gt_aws_volume_tag=$ns in $az" || return 1
  made=$(gt_read "the volume it made" gt_aws ec2 create-volume --availability-zone "$az" --size "$gib" --volume-type "$type" ${perf[@]+"${perf[@]}"} \
    --tag-specifications "ResourceType=volume,Tags=[{Key=$gt_aws_volume_tag,Value=$ns},{Key=Name,Value=$ns}]") || { gt_aws_volumes_delete "$ns" || true; return 1; }
  vol=$(jq -r '.VolumeId // ""' <<<"$made")
  [[ $vol == vol-* ]] || { say "couldnt read the id of the volume it made"; gt_aws_volumes_delete "$ns" || true; return 1; }
  made=$(gt_aws_volume_ready "$vol") || rc=1
  gt_aws_volumes_delete "$ns" || { say "couldnt delete the volume $vol, the sweep tries again"; rc=1; }
  ((rc == 0)) || return 1
  jq -c --argjson d "$made" '{claim: .claim, class: .class, disk: $d}' <<<"$cc" || { say "couldnt read the volume $vol"; return 1; }
}

# gt_aws_volume_ready takes a volume id, waits up to two minutes for it to be available, and prints it as describe-volumes gave it
gt_aws_volume_ready() {
  local out end
  end=$(($(date +%s) + 120))
  while :; do
    out=$(gt_read "the volume $1" gt_aws ec2 describe-volumes --volume-ids "$1") || return 1
    out=$(jq -ce '.Volumes[0] | select(.VolumeId)' <<<"$out") || { say "couldnt read the volume $1, the answer holds none"; return 1; }
    [[ $(jq -r .State <<<"$out") == available ]] && { printf '%s\n' "$out"; return 0; }
    (($(date +%s) < end)) || { say "the volume $1 wasnt available after two minutes"; return 1; }
    sleep 5
  done
}

# gt_aws_volumes_delete takes a namespace of the run and deletes every volume tagged with it, each read again first,
# refusing a namespace outside the run, and a volume attached to anything, so only what the probe made for this run goes
gt_aws_volumes_delete() {
  local ns=$1 out id
  [[ -n ${gt_run:-} && $ns == "sd-gt-$gt_run-"?* ]] || { say "REFUSED: $ns isnt a namespace of run ${gt_run:-<none>}"; return 1; }
  out=$(gt_read "the volumes tagged for $ns" gt_aws ec2 describe-volumes --filters "Name=tag:$gt_aws_volume_tag,Values=$ns") || return 1
  jq -e '.Volumes | type == "array"' >/dev/null <<<"$out" || { say "couldnt read the volumes tagged for $ns"; return 1; }
  for id in $(jq -r --arg k "$gt_aws_volume_tag" --arg ns "$ns" '.Volumes[] | select(any(.Tags[]?; .Key == $k and .Value == $ns)) | .VolumeId' <<<"$out"); do
    if [[ $(jq -r --arg id "$id" '.Volumes[] | select(.VolumeId == $id) | (.Attachments // []) | length' <<<"$out") != 0 ]]; then
      say "REFUSED: the volume $id is attached, the probe never attaches one"
      return 1
    fi
    gt_aws ec2 delete-volume --volume-id "$id" >/dev/null || { say "couldnt delete the volume $id"; return 1; }
  done
}

# gt_aws_caps takes a kubeconfig and prints the fixture's capabilities as a JSON list, read-only
# lbc is the AWS Load Balancer Controller's Deployment, internal-elb-subnets a subnet of the cluster's VPC tagged for internal load balancers
gt_aws_caps() {
  local kubeconfig=$1 caps=() deps c vpc subnets n
  deps=$(gt_read "the cluster's Deployments" kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get deploy -A -o json) || return 1
  n=$(jq '[.items | .[] | .spec.template.spec.containers[].image | select(split("@")[0] | test("(^|/)aws-load-balancer-controller(:[^/]*)?$"))] | length' <<<"$deps") ||
    { say "couldnt read the cluster's Deployments, the answer lists none"; return 1; }
  ((n > 0)) && caps+=(lbc)
  c=$(gt_read "the EKS cluster" gt_aws eks describe-cluster --name "$gt_aws_cluster") || return 1
  vpc=$(jq -er '.cluster.resourcesVpcConfig.vpcId' <<<"$c") || { say "couldnt read the EKS cluster's VPC, the answer names none"; return 1; }
  subnets=$(gt_read "the VPC's internal load balancer subnets" gt_aws ec2 describe-subnets --filters "Name=vpc-id,Values=$vpc" "Name=tag:kubernetes.io/role/internal-elb,Values=1") || return 1
  n=$(jq '.Subnets | arrays | length' <<<"$subnets") && [[ -n $n ]] || { say "couldnt read the VPC's subnets, the answer lists none"; return 1; }
  ((n > 0)) && caps+=(internal-elb-subnets)
  printf '%s\n' "${caps[@]+"${caps[@]}"}" | jq -R . | jq -cs 'map(select(. != ""))'
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
