#!/usr/bin/env bash
# the names this file reads are set by run.sh, which sources it
# shellcheck disable=SC2154
# holds the EKS standard and EKS Auto Mode steps of an article 2 run, sourced by run.sh with mode set to standard or auto
# both are made with eksctl in us-east-2, Bottlerocket nodes in private subnets behind one NAT gateway, so they differ only in mode
# standard takes article 1's eksctl config, see the blog run, with Bottlerocket and 3 nodes, Auto Mode has its built-in pools off
# the cleanup deletes the cluster, the load balancers and volumes its controllers made, and every IAM and Prometheus resource of the run
#
# AWS_PROFILE picks the AWS profile, as for test/e2e/cluster.sh, the account must be on a plan that launches m7i-flex.large

region=${E2E_REGION:-us-east-2}
name=setdrift-a2-eks-$mode
context=$name
node_role=$name-node
lbc_policy=$name-lbc
account="<account>"
# the Prometheus scraper and workspace, empty until made so cleanup can tell if theres one to delete
scraper=""
workspace=""
export A2_CLUSTER=$name A2_REGION=$region
export A2_GATEWAY_CLASS=article2-alb

# aws takes the arguments of an aws command and runs it in the region of the run
aws() { command aws --region "$region" "$@"; }

# cloud_check reads the account of the caller, the ARNs below need it, and stops if the credentials dont work
cloud_check() {
  account=$(aws sts get-caller-identity --query Account --output text) || { say "the AWS credentials don't work, set AWS_PROFILE"; exit 1; }
}

# preflight lists the versions EKS offers and checks A2_MINOR is one of them, a read that changes nothing
preflight() {
  local offered
  offered=$(xo versions aws eks describe-cluster-versions --region "$region" --query 'clusterVersions[].clusterVersion' --output text)
  if [[ $apply == 1 && $offered != *"$A2_MINOR"* ]]; then
    say "EKS doesn't offer $A2_MINOR: $offered"
    exit 1
  fi
}

# create makes the cluster from the eksctl config of the mode, and for Auto Mode the node role its NodeClass names first
create() {
  # checking the mode, Auto Mode with its built-in pools off needs a node role of the run, with the access entry nodes join through
  if [[ $mode == auto ]]; then
    x aws iam create-role --role-name "$node_role" --tags Key=setdrift-e2e,Value=article2 \
      --assume-role-policy-document '{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Service":"ec2.amazonaws.com"},"Action":["sts:AssumeRole","sts:TagSession"]}]}'
    x aws iam attach-role-policy --role-name "$node_role" --policy-arn arn:aws:iam::aws:policy/AmazonEKSWorkerNodeMinimalPolicy
    x aws iam attach-role-policy --role-name "$node_role" --policy-arn arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryPullOnly
  fi
  render_to "$here/manifests/eks-$mode.yaml" "$work/eksctl.yaml"
  x eksctl create cluster -f "$work/eksctl.yaml" --write-kubeconfig=false
  if [[ $mode == auto ]]; then
    x aws eks create-access-entry --cluster-name "$name" --principal-arn "arn:aws:iam::$account:role/$node_role" --type EC2
    x aws eks associate-access-policy --cluster-name "$name" --principal-arn "arn:aws:iam::$account:role/$node_role" \
      --policy-arn arn:aws:eks::aws:cluster-access-policy/AmazonEKSAutoNodePolicy --access-scope type=cluster
  fi
}

# credentials writes the kubeconfig of the run under the context name
credentials() {
  x aws eks update-kubeconfig --name "$name" --alias "$context" --kubeconfig "$KUBECONFIG"
}

# pin makes the NodeClass and static NodePool of Auto Mode, standard is pinned by its node group
pin() {
  [[ $mode == auto ]] || return 0
  export A2_NODE_ROLE=$node_role
  kapply "$here/manifests/eks-nodepool.yaml"
}

# hold has nothing to set, EKS doesnt upgrade on its own, and Auto Mode node replacement cant be stopped, versions records any
hold() { note "EKS has no upgrade to stop, any Auto Mode node replacement shows in the version records"; }

# already_on takes a feature and records that it was on at create, so measure 5 attributes it instead of diffing it
already_on() { note "$1 is on at create on EKS $mode, attributed, not diffed"; }

# pod_identity takes a namespace, a ServiceAccount and a policy ARN, and has eksctl make a role with the policy and its Pod Identity association
# eksctl deletes both with the cluster
pod_identity() {
  x eksctl create podidentityassociation --cluster "$name" --region "$region" --namespace "$1" \
    --service-account-name "$2" --permission-policy-arns "$3"
}

# addon takes the name of an EKS add-on, installs it and waits until its active
addon() {
  x aws eks create-addon --cluster-name "$name" --addon-name "$1"
  x aws eks wait addon-active --cluster-name "$name" --addon-name "$1"
}

# the 7 features in the order run.sh calls them
feature_netpol() {
  [[ $mode == standard ]] && { already_on "network policy (VPC CNI enableNetworkPolicy)"; return 0; }
  kapply "$here/manifests/eks-vpc-cni.yaml"
}
feature_csi() {
  export A2_EBS_PROVISIONER=ebs.csi.eks.amazonaws.com
  # checking the mode, standard installs the EBS CSI driver add-on with its role, Auto Mode has block storage built in
  if [[ $mode == standard ]]; then
    A2_EBS_PROVISIONER=ebs.csi.aws.com
    pod_identity kube-system ebs-csi-controller-sa arn:aws:iam::aws:policy/service-role/AmazonEBSCSIDriverPolicy
    addon aws-ebs-csi-driver
  fi
  kapply "$here/manifests/eks-storageclass.yaml"
}
feature_logging() {
  pod_identity amazon-cloudwatch cloudwatch-agent arn:aws:iam::aws:policy/CloudWatchAgentServerPolicy
  addon amazon-cloudwatch-observability
}
feature_secrets() { addon aws-secrets-store-csi-driver-provider; }
# feature_identity gives the ServiceAccount of the run a read-only EC2 role through Pod Identity, then a Job lists the VPC of the cluster with it
feature_identity() {
  [[ $mode == standard ]] && already_on "the Pod Identity agent (set at create, built into Auto Mode)"
  pod_identity a2-identity reader arn:aws:iam::aws:policy/AmazonEC2ReadOnlyAccess
  export A2_SA_ANNOTATIONS="" A2_POD_LABELS="" A2_IDENTITY_IMAGE=amazon/aws-cli:2.44.2
  export A2_IDENTITY_CHECK="aws ec2 describe-vpcs --region $region --filters Name=tag:alpha.eksctl.io/cluster-name,Values=$name --output json >/dev/null"
  kapply "$here/manifests/identity.yaml"
  kwait 600 a2-identity job/reader Complete
}
# update_done succeeds once the Auto Mode update of feature_gateway reports Successful
update_done() { [[ $(aws eks describe-update --name "$name" --update-id "$update" --query update.status --output text) == Successful ]]; }
# feature_gateway installs the AWS Load Balancer Controller v3 by Helm on standard, installed by you, and turns on the managed Gateway API on Auto Mode
feature_gateway() {
  if [[ $mode == standard ]]; then
    export A2_GATEWAY_CONTROLLER=gateway.k8s.aws/alb
    x kubectl --context "$context" apply --server-side=true -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.6.0/standard-install.yaml
    x kubectl --context "$context" apply -f https://raw.githubusercontent.com/kubernetes-sigs/aws-load-balancer-controller/v3.8.0/config/crd/gateway/gateway-crds.yaml
    x curl -fsSL -o "$work/lbc-policy.json" https://raw.githubusercontent.com/kubernetes-sigs/aws-load-balancer-controller/v3.8.0/docs/install/iam_policy.json
    x aws iam create-policy --policy-name "$lbc_policy" --policy-document "file://$work/lbc-policy.json" --tags Key=setdrift-e2e,Value=article2
    pod_identity kube-system aws-load-balancer-controller "arn:aws:iam::$account:policy/$lbc_policy"
    x helm repo add eks https://aws.github.io/eks-charts --force-update
    x helm install aws-load-balancer-controller eks/aws-load-balancer-controller --version 3.8.0 --kube-context "$context" \
      -n kube-system --set clusterName="$name" --set region="$region" --set serviceAccount.name=aws-load-balancer-controller \
      --set vpcId="$(xo vpc-id aws eks describe-cluster --name "$name" --query cluster.resourcesVpcConfig.vpcId --output text)" --wait
  else
    export A2_GATEWAY_CONTROLLER=eks.amazonaws.com/gateway-alb
    update=$(xo update-id aws eks update-cluster-config --name "$name" --query update.id --output text \
      --kubernetes-network-config '{"elasticLoadBalancing":{"enabled":true,"gatewayApi":{"crds":{"managed":true}}}}')
    # the cluster stays ACTIVE while the update runs, so the run waits for the update itself and then for the GatewayClass CRD it installs
    if [[ $apply == 1 ]]; then
      e2e_wait_until 1200 "the Auto Mode update $update Successful" update_done || return 1
      e2e_wait_until 300 "the GatewayClass CRD" k get crd gatewayclasses.gateway.networking.k8s.io || return 1
      x kubectl --context "$context" wait --for=condition=Established crd/gatewayclasses.gateway.networking.k8s.io --timeout=120s
    else
      x aws eks describe-update --name "$name" --update-id "$update" --query update.status --output text
    fi
  fi
  kapply "$here/manifests/eks-gatewayclass.yaml"
  # checking if the cluster has the controller's TargetGroupConfiguration, if so the ALB targets pod IPs, since the placeholder Service is ClusterIP
  if [[ $apply != 1 ]] || k get crd targetgroupconfigurations.gateway.k8s.aws >/dev/null 2>&1; then
    kapply "$here/manifests/eks-targetgroup.yaml"
  else
    note "no TargetGroupConfiguration on EKS $mode, the Gateway takes the controller's default target type"
  fi
  kapply "$here/manifests/gateway.yaml"
  kwait 900 a2-gateway gateway/web Programmed
}
# feature_prometheus makes an Amazon Managed Prometheus workspace and a managed scraper for the cluster, which runs outside it
# the scraper reads the cluster through the access entry AMP makes for its role, with AmazonPrometheusScraperPolicy, since the cluster takes API access entries
feature_prometheus() {
  local subnets scrape role
  workspace=$(xo workspace-id aws amp create-workspace --alias "$name" --tags setdrift-e2e=article2 --query workspaceId --output text)
  x aws amp wait workspace-active --workspace-id "$workspace"
  # the private subnets only, the scraper takes at most 5 and the cluster has 3 public and 3 private, the nodes are in the private ones
  subnets=$(xo subnet-ids aws ec2 describe-subnets --filters "Name=tag:alpha.eksctl.io/cluster-name,Values=$name" "Name=tag:kubernetes.io/role/internal-elb,Values=1" \
    --query 'Subnets[].SubnetId' --output text)
  scrape=$(xo default-scrape-config aws amp get-default-scraper-configuration --query configuration --output text)
  scraper=$(xo scraper-id aws amp create-scraper --alias "$name" --tags setdrift-e2e=article2 \
    --source "eksConfiguration={clusterArn=arn:aws:eks:$region:$account:cluster/$name,subnetIds=[$(echo "$subnets" | tr '\t ' ',,')]}" \
    --destination "ampConfiguration={workspaceArn=arn:aws:aps:$region:$account:workspace/$workspace}" \
    --scrape-configuration "configurationBlob=$scrape" --query scraperId --output text)
  # the CLI waiter gives up before a scraper is active, which takes 15 to 20 minutes, so the run polls for up to 30
  note "wait up to 30 minutes for scraper $scraper to be active"
  if [[ $apply == 1 ]]; then
    local state _
    for _ in $(seq 60); do
      state=$(aws amp describe-scraper --scraper-id "$scraper" --query scraper.status.statusCode --output text)
      [[ $state == ACTIVE ]] && break
      [[ $state == CREATING ]] || { say "scraper $scraper is $state"; return 1; }
      sleep 30
    done
    [[ $state == ACTIVE ]] || { say "scraper $scraper is not active after 30 minutes"; return 1; }
  fi
  # checking AMP made the access entry of the scraper role, with its full ARN, the run makes none itself
  role=$(xo scraper-role aws amp describe-scraper --scraper-id "$scraper" --query scraper.roleArn --output text)
  note "check the cluster has the access entry AMP makes for $role"
  [[ $apply == 1 ]] || return 0
  # the entry may hold the role with or without its service-role path, so either counts
  local entries
  entries=$(aws eks list-access-entries --cluster-name "$name" --query accessEntries --output text) || return 1
  tr '\t' '\n' <<<"$entries" | grep -xF -e "$role" -e "${role/role\/aws-service-role\/scraper.aps.amazonaws.com\//role/}" >/dev/null ||
    { say "the cluster has no access entry for the scraper role $role, so the scraper cant read it"; return 1; }
}

# autoscaler_setup prints the compute config of the cluster and its node groups, a read
autoscaler_setup() {
  aws eks describe-cluster --name "$name" --query 'cluster.{computeConfig: computeConfig, version: version}' --output json
  aws eks list-nodegroups --cluster-name "$name" --output json
}

# eks_read takes a pattern of the errors that say a thing doesnt exist and the arguments of an aws read, see e2e_read
eks_read() {
  local gone=$1
  shift
  e2e_read "$gone" env aws --region "$region" "$@"
}

# stack_gone takes a stack name and succeeds when CloudFormation says it no longer has it, a failed read isnt gone
stack_gone() {
  local rc=0
  eks_read "$e2e_cfn_gone" cloudformation describe-stacks --stack-name "$1" --query 'Stacks[0].StackStatus' --output text >/dev/null || rc=$?
  ((rc == 3))
}

# amp_workspace_gone takes a workspace id and succeeds when AMP says it no longer has it, a failed read or one still DELETING isnt gone
amp_workspace_gone() {
  local rc=0
  eks_read '\(ResourceNotFoundException\)' amp describe-workspace --workspace-id "$1" >/dev/null || rc=$?
  ((rc == 3))
}

# iam_gone takes a description and the arguments of an IAM read, and succeeds when IAM says the thing doesnt exist
# it warns with what is left, or that it couldnt be read, and fails
iam_gone() {
  local what=$1 rc=0
  shift
  eks_read '\(NoSuchEntity\)' iam "$@" >/dev/null || rc=$?
  case $rc in
    3) return 0 ;;
    0) say "WARNING: the IAM $what of $name is left: aws iam $*" ;;
    *) say "WARNING: couldn't read the IAM $what of $name, it may be left" ;;
  esac
  return 1
}

# stack_settled takes a stack name and succeeds when CloudFormation no longer has it or no operation runs on it, a failed read isnt settled
stack_settled() {
  local status rc=0
  status=$(eks_read "$e2e_cfn_gone" cloudformation describe-stacks --stack-name "$1" --query 'Stacks[0].StackStatus' --output text) || rc=$?
  ((rc != 3)) || return 0
  ((rc == 0)) && [[ $status != *_IN_PROGRESS ]]
}

# stack_retry deletes the cluster stack again when eksctl left it DELETE_FAILED, which EKS's cluster security group causes by staying in the VPC
# it first waits out a delete still running, which an eksctl that timed out leaves, and fails on a stack in any other state, or one it cant read
# the group is deleted only once the cluster is gone, and only the one EKS tagged with this cluster's name
stack_retry() {
  local stack=eksctl-$name-cluster status sg groups rc=0
  e2e_wait_until 1800 "stack $stack done deleting" stack_settled "$stack" ||
    { say "FAILED: the stack $stack is still being deleted or cant be read, it and its VPC may be left and billing"; return 1; }
  status=$(eks_read "$e2e_cfn_gone" cloudformation describe-stacks --stack-name "$stack" --query 'Stacks[0].StackStatus' --output text) || rc=$?
  ((rc != 3)) || return 0
  ((rc == 0)) || { say "FAILED: couldn't read the stack $stack, it and its VPC may be left and billing"; return 1; }
  # checking if the stack failed to delete, if not eksctl didnt delete it and theres nothing to retry
  [[ $status == DELETE_FAILED ]] || { say "FAILED: the stack $stack is $status, not deleted, it and its VPC may be left and billing"; return 1; }
  # checking if the cluster still exists, if so its security group is still its own and stays
  rc=0
  eks_read '\(ResourceNotFoundException\)' eks describe-cluster --name "$name" >/dev/null || rc=$?
  if ((rc == 0)); then
    say "$name still exists, its security group stays"
    return 1
  fi
  ((rc == 3)) || { say "FAILED: couldn't read the cluster $name, it may still be there and billing"; return 1; }
  groups=$(eks_read '' ec2 describe-security-groups --filters "Name=tag:aws:eks:cluster-name,Values=$name" "Name=group-name,Values=eks-cluster-sg-$name-*" \
    --query 'SecurityGroups[].GroupId' --output text) ||
    { say "FAILED: couldn't list the security groups of $name, the stack $stack and its VPC may be left and billing"; return 1; }
  for sg in $groups; do
    say "deleting $sg, the cluster security group EKS left for $name"
    aws ec2 delete-security-group --group-id "$sg" || return 1
  done
  aws cloudformation delete-stack --stack-name "$stack" || return 1
  e2e_wait_until 1800 "stack $stack deleted" stack_gone "$stack"
}

# cleanup_cloud deletes the Gateway and claims first so their controllers delete the load balancer and volumes, then the Prometheus scraper, then the cluster
# then the Prometheus workspace, the Container Insights log groups, the controller policy and the node role, and warns about anything left
cleanup_cloud() {
  local failed=0 rc out group groups
  x kubectl --context "$context" -n a2-gateway delete gateway web --ignore-not-found --wait --timeout=5m
  x kubectl --context "$context" delete pvc --all -A --wait --timeout=5m
  # the scraper goes before the cluster, its network interfaces sit in the private subnets and keep eksctl from deleting them
  # a scraper a stop kept from being recorded is found by its alias
  if [[ -z $scraper && $apply == 1 ]]; then
    scraper=$(eks_read '' amp list-scrapers --query "scrapers[?alias=='$name'].scraperId | [0]" --output text) ||
      { say "WARNING: couldn't list the scrapers, a scraper of $name may be left and billing"; scraper=""; failed=1; }
  elif [[ -z $scraper ]]; then
    scraper=$(xo scraper-id aws amp list-scrapers --query "scrapers[?alias=='$name'].scraperId | [0]" --output text)
  fi
  [[ $scraper == None ]] && scraper=""
  if [[ -n $scraper ]]; then
    x aws amp delete-scraper --scraper-id "$scraper"
    # the CLI waiter gives up in minutes and the cluster's subnets cant go until the scraper is, so the run polls for up to 20
    note "wait up to 20 minutes for scraper $scraper to be deleted"
    if [[ $apply == 1 ]]; then
      local _
      for _ in $(seq 40); do
        rc=0
        eks_read '\(ResourceNotFoundException\)' amp describe-scraper --scraper-id "$scraper" >/dev/null || rc=$?
        ((rc == 0)) || break
        sleep 30
      done
      ((rc == 3)) || { say "WARNING: scraper $scraper isn't confirmed gone, it may be left and billing"; failed=1; }
    fi
  fi
  x eksctl delete cluster --name "$name" --region "$region" --wait --disable-nodegroup-eviction
  note "if the cluster stack ends DELETE_FAILED, delete the cluster security group EKS left in its VPC once the cluster is gone, then delete the stack again, polled up to 30 minutes"
  [[ $apply == 1 ]] && { stack_retry || { say "WARNING: the cluster stack of $name is left, see the sweep below"; failed=1; }; }
  [[ -n $workspace ]] && x aws amp delete-workspace --workspace-id "$workspace"
  if [[ $apply == 1 ]]; then
    groups=$(eks_read '' logs describe-log-groups --log-group-name-prefix "/aws/containerinsights/$name/" --query 'logGroups[].logGroupName' --output text) ||
      { say "WARNING: couldn't list the log groups, those under /aws/containerinsights/$name/ may be left and billing"; failed=1; }
  else
    groups=$(xo log-groups aws logs describe-log-groups --log-group-name-prefix "/aws/containerinsights/$name/" --query 'logGroups[].logGroupName' --output text)
  fi
  for group in $groups; do
    x aws logs delete-log-group --log-group-name "$group"
  done
  [[ $mode == standard ]] && x aws iam delete-policy --policy-arn "arn:aws:iam::$account:policy/$lbc_policy"
  if [[ $mode == auto ]]; then
    x aws iam detach-role-policy --role-name "$node_role" --policy-arn arn:aws:iam::aws:policy/AmazonEKSWorkerNodeMinimalPolicy
    x aws iam detach-role-policy --role-name "$node_role" --policy-arn arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryPullOnly
    x aws iam delete-role --role-name "$node_role"
  fi
  note "sweep: warn about any eksctl stack, load balancer, volume, workspace, log group or IAM policy or role of $name left"
  [[ $apply == 1 ]] || return 0
  # every stack not DELETE_COMPLETE is left, one still DELETE_IN_PROGRESS included
  if ! out=$(eks_read '' cloudformation list-stacks --query "StackSummaries[?starts_with(StackName, 'eksctl-$name-') && StackStatus != 'DELETE_COMPLETE'].[StackName, StackStatus]" --output text); then
    say "WARNING: couldn't list the stacks, eksctl stacks of $name may be left and billing"
    failed=1
  elif [[ -n $out ]]; then
    say "WARNING: eksctl stacks of $name are left: $(tr '\t\n' '  ' <<<"$out"), aws cloudformation list-stacks --region $region"
    failed=1
  fi
  if [[ -n $workspace ]] && ! e2e_wait_until 600 "workspace $workspace deleted" amp_workspace_gone "$workspace"; then
    say "WARNING: workspace $workspace isn't confirmed gone, it may be left and billing: aws amp describe-workspace --workspace-id $workspace --region $region"
    failed=1
  fi
  if ! out=$(eks_read '' amp list-workspaces --alias "$name" --query 'workspaces[].workspaceId' --output text); then
    say "WARNING: couldn't list the workspaces, a workspace of $name may be left and billing"
    failed=1
  elif [[ -n $out ]]; then
    say "WARNING: workspaces of $name are left: $(tr '\t\n' '  ' <<<"$out"), aws amp list-workspaces --alias $name --region $region"
    failed=1
  fi
  if ! out=$(eks_read '' logs describe-log-groups --log-group-name-prefix "/aws/containerinsights/$name/" --query 'logGroups[].logGroupName' --output text); then
    say "WARNING: couldn't list the log groups, those under /aws/containerinsights/$name/ may be left and billing"
    failed=1
  elif [[ -n $out ]]; then
    say "WARNING: log groups of $name are left: $(tr '\t\n' '  ' <<<"$out")"
    failed=1
  fi
  if [[ $mode == standard ]]; then
    iam_gone "policy $lbc_policy" get-policy --policy-arn "arn:aws:iam::$account:policy/$lbc_policy" || failed=1
  else
    iam_gone "role $node_role" get-role --role-name "$node_role" || failed=1
  fi
  if ! out=$(eks_read '' resourcegroupstaggingapi get-resources --tag-filters "Key=elbv2.k8s.aws/cluster,Values=$name" "Key=eks:eks-cluster-name,Values=$name" --query 'ResourceTagMappingList[].ResourceARN' --output text); then
    say "WARNING: couldn't list the tagged resources, load balancers or volumes of $name may be left and billing"
    failed=1
  elif [[ -n $out ]]; then
    say "WARNING: load balancers or volumes of $name are left: aws resourcegroupstaggingapi get-resources --region $region --tag-filters Key=eks:eks-cluster-name,Values=$name"
    failed=1
  fi
  if ! out=$(eks_read '' ec2 describe-volumes --filters "Name=tag:kubernetes.io/cluster/$name,Values=owned" Name=status,Values=available --query 'Volumes[].VolumeId' --output text); then
    say "WARNING: couldn't list the volumes, volumes of $name may be left and billing"
    failed=1
  elif [[ -n $out ]]; then
    say "WARNING: volumes of $name are left: aws ec2 describe-volumes --region $region --filters Name=tag:kubernetes.io/cluster/$name,Values=owned"
    failed=1
  fi
  ((failed == 0))
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
