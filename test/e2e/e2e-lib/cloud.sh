#!/usr/bin/env bash
# what the clouds share, their not-found errors, AWS retries and the EKS reads, a part of e2e-lib.sh, which sources every part in order, never source it on its own

# the AWS CLI retries throttling and 5xx itself in adaptive mode, so aws calls need no retry of ours except our own long polls
export AWS_RETRY_MODE=${AWS_RETRY_MODE:-adaptive} AWS_MAX_ATTEMPTS=${AWS_MAX_ATTEMPTS:-10}

# the errors that say a thing doesnt exist, each cloud's own code, never a bare "not found",
# which a missing command, profile or subscription says too
# read by the scripts that source this file
# shellcheck disable=SC2034
e2e_cfn_gone='Stack with id [^ ]+ does not exist'

# shellcheck disable=SC2034
e2e_az_gone='\((ResourceNotFound|ResourceGroupNotFound|ParentResourceNotFound|NotFound)\)|"code": ?"(ResourceNotFound|NotFound)"|Code: (ResourceNotFound|ResourceGroupNotFound|ParentResourceNotFound)'

# e2e_gcp_gone_of takes a project, a zone or region and the rest of a resource's path, like clusters/shop, and prints the pattern of the error
# that says that resource doesnt exist, GKE's "Not found: projects/..." or Compute's "The resource 'projects/...' was not found"
# it names the resource's own project, location and name, so a not found of another zone, region or project, or any other error, is a failed read
e2e_gcp_gone_of() {
  local path
  path=$(printf 'projects/%s/(zones|regions|locations)/%s/%s' "$1" "$2" "$3" | sed 's/\./\\./g')
  printf "(Not found: |The resource ')%s([.' ]|\$)" "$path"
}

# e2e_api_host takes a context and prints the host name of its API server
e2e_api_host() {
  kubectl config view --minify --context "$1" -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null | sed -E 's#^https?://##; s#[:/].*$##'
}

# e2e_eks_nlb_class takes an EKS context and prints the load balancer class of an NLB the cluster serves, and fails when it cant be read
# EKS Auto Mode, the per-run cluster of cluster.sh, serves eks.amazonaws.com/nlb, a cluster with a managed node group and the AWS Load Balancer
# Controller, like the standing fixture sd-aws-fixture-eks, serves service.k8s.aws/nlb, a class nothing serves leaves the Service pending, no NLB built
# the controller's TargetGroupBinding CRD, with no Auto Mode NodeClass CRD, tells the second
e2e_eks_nlb_class() {
  local auto lbc
  auto=$(kubectl --context "$1" --request-timeout=20s get crd nodeclasses.eks.amazonaws.com --ignore-not-found -o name) || return 1
  lbc=$(kubectl --context "$1" --request-timeout=20s get crd targetgroupbindings.elbv2.k8s.aws --ignore-not-found -o name) || return 1
  if [[ -z $auto && -n $lbc ]]; then echo service.k8s.aws/nlb; else echo eks.amazonaws.com/nlb; fi
}

# e2e_eks_ebs_provisioner takes an EKS context and prints the EBS provisioner the cluster runs, the one whose CSIDriver it has
# EKS Auto Mode runs ebs.csi.eks.amazonaws.com, a cluster with a managed node group and the EBS CSI driver, like the standing fixture
# sd-aws-fixture-eks, runs ebs.csi.aws.com, it never guesses, so it fails when a CSIDriver cant be read, when the cluster has neither,
# and when it has both, since then which one serves the run's nodes cant be told
e2e_eks_ebs_provisioner() {
  local d out all found=()
  for d in ebs.csi.aws.com ebs.csi.eks.amazonaws.com; do
    out=$(kubectl --context "$1" --request-timeout=20s get csidriver "$d" --ignore-not-found -o name) || { say "couldn't read the CSIDriver $d of $1"; return 1; }
    [[ -z $out ]] || found+=("$d")
  done
  case ${#found[@]} in
    1) echo "${found[0]}" ;;
    0)
      all=$(kubectl --context "$1" --request-timeout=20s get csidriver -o name 2>/dev/null | sed 's|.*/||' | tr '\n' ' ') || all=""
      say "$1 has no EBS CSIDriver, neither ebs.csi.aws.com nor ebs.csi.eks.amazonaws.com, the CSIDrivers it has are: ${all:-none}"
      say "a per-run EKS Auto Mode cluster may not show ebs.csi.eks.amazonaws.com as a CSIDriver object, if so the provisioner can't be read from it, so no claim of the run would be bound"
      return 1 ;;
    *) say "$1 has both EBS CSIDrivers, so which one serves the run's nodes can't be told"; return 1 ;;
  esac
}

# e2e_claims_bound takes a context, a namespace and claim names, and succeeds when each of them is Bound
e2e_claims_bound() {
  local ctx=$1 ns=$2 c phase
  shift 2
  for c in "$@"; do
    phase=$(kubectl --context "$ctx" --request-timeout=20s -n "$ns" get pvc "$c" -o jsonpath='{.status.phase}') || return 1
    [[ $phase == Bound ]] || return 1
  done
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
