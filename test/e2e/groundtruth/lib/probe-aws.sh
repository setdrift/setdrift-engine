#!/usr/bin/env bash
# holds the read-only AWS probes of the ground-truth suite, each prints the cloud's answers as one JSON object, which gt normalizes
# every call is a describe, list or get, in the fixture's region with the fixture's profile, nothing here writes to AWS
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
  lbc=$(gt_aws_tagged service.k8s.aws/stack "$1") || return 1
  legacy=$(gt_aws_tagged kubernetes.io/service-name "$1") || return 1
  jq -cn --argjson a "$lbc" --argjson b "$legacy" '{ResourceTagMappingList: ($a.ResourceTagMappingList + $b.ResourceTagMappingList)}'
}

# gt_aws_lbs takes a tagging answer and prints describe-load-balancers for its load balancers, an empty answer when there are none
gt_aws_lbs() {
  local arns
  arns=$(jq -r '.ResourceTagMappingList[].ResourceARN | select(test(":loadbalancer/(net|app)/"))' <<<"$1")
  if [[ -z $arns ]]; then
    # a load balancer tagged another way, like EKS Auto Mode's, is found by its DNS name, so every one is listed
    gt_aws elbv2 describe-load-balancers
    return
  fi
  # shellcheck disable=SC2086 # the ARNs are one argument each
  gt_aws elbv2 describe-load-balancers --load-balancer-arns $arns
}

# gt_resolve takes a host name and prints the addresses it resolves to as a JSON list
gt_resolve() {
  dig +short "$1" A | grep -E '^[0-9.]+$' | jq -R . | jq -cs .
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
  ips=$(gt_resolve "$host")
  [[ $ips != "[]" ]] || return 1
  jq -cn --argjson service "$svc" --argjson tagging "$tags" --argjson elbv2 "$lbs" --argjson ips "$ips" \
    '{service: $service, tagging: $tagging, elbv2: $elbv2, address_ips: $ips}'
}

# probe_lb_exposure reads a Service's NLB, its scheme and the controller that tagged it
probe_lb_exposure() { gt_aws_service "$1" "$2" "$3"; }

# probe_idle_timeout reads a Service's NLB and its TCP listener's attributes, which hold the idle timeout
probe_idle_timeout() {
  local base arn listener attrs
  base=$(gt_aws_service "$1" "$2" "$3") || return 1
  arn=$(jq -r --arg host "$(jq -r '.service.status.loadBalancer.ingress[0].hostname' <<<"$base")" \
    '.elbv2.LoadBalancers[] | select(.DNSName == $host) | .LoadBalancerArn' <<<"$base")
  [[ -n $arn ]] || return 1
  listener=$(gt_aws elbv2 describe-listeners --load-balancer-arn "$arn" | jq -r '[.Listeners[] | select(.Protocol == "TCP")][0].ListenerArn // ""')
  [[ -n $listener ]] || return 1
  attrs=$(gt_aws elbv2 describe-listener-attributes --listener-arn "$listener") || return 1
  jq -c --argjson a "$attrs" '. + {listener_attributes: $a}' <<<"$base"
}

# probe_private_link reads a Service's NLB and the VPC endpoint services in front of any NLB
probe_private_link() {
  local base es
  base=$(gt_aws_service "$1" "$2" "$3") || return 1
  es=$(gt_aws ec2 describe-vpc-endpoint-service-configurations) || return 1
  jq -c --argjson es "$es" '. + {endpoint_services: $es}' <<<"$base"
}

# probe_ingress_exposure reads an Ingress's ALB by the LBC's ingress.k8s.aws/stack tag, and its addresses
probe_ingress_exposure() {
  local kubeconfig=$1 ns=$2 object=$3 ing name host tags lbs ips
  ing=$(gt_object_json "$kubeconfig" "$ns" "$object") || return 1
  gt_lb_ready "$ing" || return 1
  name=$(jq -r .metadata.name <<<"$ing")
  host=$(jq -r '.status.loadBalancer.ingress[0].hostname // ""' <<<"$ing")
  tags=$(gt_aws_tagged ingress.k8s.aws/stack "$ns/$name") || return 1
  lbs=$(gt_aws_lbs "$tags") || return 1
  ips=$(gt_resolve "$host")
  [[ $ips != "[]" ]] || return 1
  jq -cn --argjson ingress "$ing" --argjson tagging "$tags" --argjson elbv2 "$lbs" --argjson ips "$ips" \
    '{ingress: $ingress, tagging: $tagging, elbv2: $elbv2, address_ips: $ips}'
}

# probe_cluster_platform reads the cluster from the EKS API, whose computeConfig says Auto Mode
probe_cluster_platform() {
  local c
  c=$(gt_aws eks describe-cluster --name "${GT_AWS_PROBE_CLUSTER:-$gt_aws_cluster}") || return 1
  jq -c '{cluster: .}' <<<"$c"
}

# gt_aws_caps takes a kubeconfig and prints the fixture's capabilities as a JSON list, read-only
# lbc is the AWS Load Balancer Controller's Deployment, internal-elb-subnets a subnet of the cluster's VPC tagged for internal load balancers
gt_aws_caps() {
  local kubeconfig=$1 caps=() vpc n
  if kubectl --kubeconfig "$kubeconfig" --request-timeout=60s get deploy -A -o json | jq -e '[.items[].spec.template.spec.containers[].image | select(split("@")[0] | test("(^|/)aws-load-balancer-controller(:[^/]*)?$"))] | length > 0' >/dev/null; then
    caps+=(lbc)
  fi
  vpc=$(gt_aws eks describe-cluster --name "$gt_aws_cluster" | jq -r '.cluster.resourcesVpcConfig.vpcId // ""')
  if [[ -n $vpc ]]; then
    n=$(gt_aws ec2 describe-subnets --filters "Name=vpc-id,Values=$vpc" "Name=tag:kubernetes.io/role/internal-elb,Values=1" | jq '.Subnets | length')
    ((n > 0)) && caps+=(internal-elb-subnets)
  fi
  printf '%s\n' "${caps[@]+"${caps[@]}"}" | jq -R . | jq -cs 'map(select(. != ""))'
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
