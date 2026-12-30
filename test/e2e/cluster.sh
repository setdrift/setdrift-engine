#!/usr/bin/env bash
# manages the EKS e2e test cluster defined in eks-cluster.yaml
# the reaper in reaper.yaml deletes it after E2E_IDLE_MINUTES without use, default 120
# up, ensure and touch count as use
#
#   cluster.sh setup     deploy the reaper (once per account and region)
#   cluster.sh up        start creating the cluster in the background and return at once
#   cluster.sh ensure    create it if needed, wait until ready, point kubectl at it
#   cluster.sh touch     record use, postponing teardown
#   cluster.sh status    stack state and time until teardown
#   cluster.sh down      tear it down now (through the reaper, which also
#                        cleans up load balancers, volumes and test secrets),
#                        wait for the stack to go, and delete its claims'
#                        unattached volumes, and the restore cluster's once
#                        its stack is gone too
#   cluster.sh context   print the kubeconfig context, <cluster>-admin
#
# E2E_VERSION defaults to 1.37, E2E_CLUSTER to setdrift-e2e-<version without dots>, E2E_REGION to AWS_REGION, else us-east-2
# E2E_ADMIN_ARN defaults to the caller, and AWS_PROFILE picks the AWS profile
set -euo pipefail

# reading the settings and naming the stacks, the context and the files that track the cluster
here=$(cd "$(dirname "$0")" && pwd)
version=${E2E_VERSION:-1.37}
cluster=${E2E_CLUSTER:-setdrift-e2e-${version//./}}
region=${E2E_REGION:-${AWS_REGION:-us-east-2}}
idle=${E2E_IDLE_MINUTES:-120}
reaper_stack=setdrift-reaper # must not start with setdrift-e2e-, or it would reap itself
context=$cluster-admin
state=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e
log=$state/$cluster.log
pidfile=$state/$cluster.pid
param=/setdrift-e2e/$cluster/last-used

# aws takes the arguments of an aws command and runs it in the region of the cluster, with a deadline of an hour unless the call sets its own, see e2e_timed in e2e-lib.sh
aws() { E2E_CLI_DEADLINE=${E2E_CLI_DEADLINE:-3600} e2e_timed aws --region "$region" "$@"; }
# say takes a message and prints it to stderr, so stdout carries only output like the context name
say() { printf '%s\n' "$*" >&2; }
# sourcing e2e-lib.sh for the readiness gate and e2e_wait_until
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
e2e_bound_clis 3600

# stack_status takes a stack name and prints its CloudFormation status, NONE when the stack doesnt exist
stack_status() {
  aws cloudformation describe-stacks --stack-name "$1" --query 'Stacks[0].StackStatus' --output text 2>/dev/null || echo NONE
}

# reaper_output takes an output key of the reaper stack and prints its value, the role or function the commands below need
reaper_output() {
  aws cloudformation describe-stacks --stack-name "$reaper_stack" \
    --query "Stacks[0].Outputs[?OutputKey=='$1'].OutputValue" --output text 2>/dev/null
}

# touch_cluster records the current time in the SSM parameter of the cluster, which the reaper reads as its last use
touch_cluster() {
  aws ssm put-parameter --name "$param" --type String --overwrite \
    --value "$(date -u +%Y-%m-%dT%H:%M:%S+00:00)" >/dev/null
}

# admin_arn prints the IAM principal kubectl runs as, E2E_ADMIN_ARN when its set, otherwise the caller
admin_arn() {
  # checking if E2E_ADMIN_ARN is set, if so its printed as is
  if [[ -n ${E2E_ADMIN_ARN:-} ]]; then echo "$E2E_ADMIN_ARN"; return; fi
  local arn
  arn=$(aws sts get-caller-identity --query Arn --output text)
  # checking if the caller is an assumed-role session, if so the ARN of its role is printed instead, since an access entry needs the role
  if [[ $arn =~ ^arn:([^:]+):sts::([0-9]+):assumed-role/([^/]+)/ ]]; then
    arn="arn:${BASH_REMATCH[1]}:iam::${BASH_REMATCH[2]}:role/${BASH_REMATCH[3]}"
  fi
  echo "$arn"
}

# setup deploys the reaper stack from reaper.yaml with the idle time, once per account and region
setup() {
  # deploy waits up to an hour for the stack, so its deadline is past that
  E2E_CLI_DEADLINE=3900 aws cloudformation deploy --stack-name "$reaper_stack" \
    --template-file "$here/reaper.yaml" --capabilities CAPABILITY_IAM \
    --parameter-overrides IdleMinutes="$idle" --no-fail-on-empty-changeset
}

# up starts creating the cluster stack in the background and returns at once, so other work can go on while it builds
up() {
  local role status
  role=$(reaper_output ClusterStackRoleArn)
  # checking if the reaper is deployed, if not up stops, since the cluster stack is created with the role of the reaper
  if [[ -z $role || $role == None ]]; then
    say "The reaper is not deployed in $region; run: $0 setup"
    exit 1
  fi
  # checking the state of the stack, a cluster that is up or on its way is touched and left alone
  # a stack that is gone or failed is created again, and any other state stops up
  status=$(stack_status "$cluster")
  case $status in
    CREATE_COMPLETE | UPDATE_COMPLETE | UPDATE_ROLLBACK_COMPLETE)
      touch_cluster; say "$cluster is up ($status)"; return ;;
    CREATE_IN_PROGRESS | UPDATE_IN_PROGRESS | *CLEANUP_IN_PROGRESS)
      touch_cluster; say "$cluster is being created ($status); log: $log"; return ;;
    NONE | DELETE_COMPLETE | DELETE_IN_PROGRESS | ROLLBACK_COMPLETE | DELETE_FAILED) ;;
    *) say "$cluster is $status; fix or delete it first"; exit 1 ;;
  esac
  mkdir -p "$state"
  touch_cluster
  local admin
  admin=$(admin_arn)
  say "Creating $cluster (Kubernetes $version) in the background; log: $log"
  # deploying in the background, first deleting a failed stack and waiting until any previous stack is gone
  # the pid is kept so wait_ready can tell if the background deploy is still running
  # it runs through e2e_bash, so its aws calls keep the deadline of the aws above, and ignores HUP, as nohup would, so a closed terminal leaves it
  (
    trap '' HUP
    export region
    e2e_bash -c '
      set -e
      while true; do
        s=$(aws cloudformation describe-stacks --stack-name "$1" --query "Stacks[0].StackStatus" --output text 2>/dev/null || echo NONE)
        case $s in
          NONE|DELETE_COMPLETE) break ;;
          ROLLBACK_COMPLETE|DELETE_FAILED) aws cloudformation delete-stack --stack-name "$1" --role-arn "$3" ;;
        esac
        echo "waiting for the previous $1 to be deleted ($s)"; sleep 30
      done
      # deploy waits up to an hour for the stack, so its deadline is past that
      E2E_CLI_DEADLINE=3900 aws cloudformation deploy --stack-name "$1" --template-file "$2" \
        --capabilities CAPABILITY_IAM --role-arn "$3" \
        --parameter-overrides ClusterName="$1" KubernetesVersion="$4" AdminPrincipalArn="$5"
    ' _ "$cluster" "$here/eks-cluster.yaml" "$role" "$version" "$admin"
  ) >"$log" 2>&1 &
  echo $! >"$pidfile"
  disown
}

# wait_ready waits up to 45 minutes for the cluster stack to finish, then points kubectl at the cluster and gates it ready
# Auto Mode starts with no nodes, so the gate expects none and makes its first node with the DNS probe
wait_ready() {
  local status start=$SECONDS
  while true; do
    # checking if the stack has taken over 45 minutes, if so the wait stops instead of hanging while it bills
    if ((SECONDS - start > 2700)); then
      say "$cluster is still $status after 45 minutes; see $log"
      exit 1
    fi
    status=$(stack_status "$cluster")
    case $status in
      CREATE_COMPLETE | UPDATE_COMPLETE | UPDATE_ROLLBACK_COMPLETE) break ;;
      *_IN_PROGRESS) ;;
      *)  # NONE, DELETE_COMPLETE, ROLLBACK_COMPLETE and *_FAILED are fine only while up is still working
        # checking if the background deploy has stopped, if so the cluster isnt coming and the end of its log is printed
        if ! kill -0 "$(cat "$pidfile" 2>/dev/null)" 2>/dev/null; then
          say "$cluster is $status"; [[ -f $log ]] && tail -20 "$log" >&2; exit 1
        fi ;;
    esac
    say "$(date +%H:%M:%S) $cluster: $status ($(((SECONDS - start) / 60)) min)"
    sleep 30
  done
  # passing AWS_PROFILE on, so the kubeconfig uses the same profile
  local profile=()
  [[ -n ${AWS_PROFILE:-} ]] && profile=(--profile "$AWS_PROFILE")
  aws eks update-kubeconfig --name "$cluster" --alias "$context" ${profile[@]+"${profile[@]}"} >/dev/null
  # invoking gate_cluster_ready, its defined in e2e-lib.sh, with the probes kept beside the log of the cluster
  e2e_keep=$state/$cluster-gate
  mkdir -p "$e2e_keep"
  gate_cluster_ready "$context" 0
  touch_cluster
  say "$cluster is ready; kubectl context: $context"
}

# status prints the state of the stack, when it was last used and when the reaper tears it down, and the state of the reaper
status() {
  local s last
  s=$(stack_status "$cluster")
  echo "stack $cluster: $s"
  last=$(aws ssm get-parameter --name "$param" --query Parameter.Value --output text 2>/dev/null || true)
  # checking if a last use is recorded and the stack exists, if so its age is shown
  # the age reads the time with the GNU date first and the macOS date after, since GNU and uutils take some BSD flags with another meaning
  if [[ -n $last && $s != NONE ]]; then
    local age=$(( ($(date -u +%s) - $(date -u -d "$last" +%s 2>/dev/null || date -u -j -f %Y-%m-%dT%H:%M:%S "${last%+00:00}" +%s)) / 60 ))
    echo "last used $last ($age min ago); torn down after $idle min idle (checked every 15 min)"
  fi
  echo "reaper: $(stack_status "$reaper_stack")"
}

# down asks the reaper to delete the cluster now, and the reaper also cleans up what its controllers made outside CloudFormation
# it then waits for the stack to be gone and deletes the claims' volumes itself, rather than leave them to the reaper's next pass
down() {
  local fn
  fn=$(reaper_output ReaperFunction)
  # checking if the reaper is deployed, if not down stops
  [[ -n $fn && $fn != None ]] || { say "The reaper is not deployed; run: $0 setup"; exit 1; }
  aws lambda invoke --function-name "$fn" --cli-binary-format raw-in-base64-out \
    --payload "{\"force\":\"$cluster\"}" /dev/stdout >/dev/null
  say "Deleting $cluster; \`$0 status\` shows progress"
  wait_gone "$cluster" || return 0
  # the run's restore cluster, made by restore.sh, has its own stack, its volumes go once that stack is gone too
  claim_volumes "$cluster"
  [[ $(stack_status "$cluster-restore") == NONE ]] && claim_volumes "$cluster-restore"
  return 0
}

# wait_gone takes a stack name and waits until CloudFormation no longer has it, giving back 1 when its deletion failed or took over 30 minutes
wait_gone() {
  local s deadline=$(( $(date +%s) + 1800 ))
  # checking the stack every 20 seconds until its gone, its deletion failed or the time is up
  while s=$(stack_status "$1"); [[ $s != NONE ]]; do
    if [[ $s == DELETE_FAILED || $(date +%s) -gt $deadline ]]; then
      say "WARNING: $1 is $s; its volumes are left for the reaper's next pass"
      return 1
    fi
    sleep 20
  done
}

# claim_volumes takes a cluster name and deletes the EBS volumes its claims left: only unattached ones the EBS CSI driver tagged with that cluster's name
# KubernetesCluster is the add-on driver's tag and eks:eks-cluster-name Auto Mode's, an untagged volume or another cluster's is never touched
claim_volumes() {
  local key ids id
  for key in KubernetesCluster eks:eks-cluster-name; do
    ids=$(aws ec2 describe-volumes --filters Name=status,Values=available "Name=tag:$key,Values=$1" \
      --query 'Volumes[].VolumeId' --output text 2>/dev/null || true)
    # deleting each, printing it first so the run's log says what went
    for id in $ids; do
      [[ $id == None ]] && continue
      say "deleting $1's unattached claim volume $id"
      aws ec2 delete-volume --volume-id "$id" >/dev/null || say "WARNING: deleting $id failed; the reaper retries it"
    done
  done
}

# running the command the first argument names, or printing the help at the top of this file
case ${1:-} in
  setup) setup ;;
  up) up ;;
  ensure) up; wait_ready ;;
  touch) touch_cluster ;;
  status) status ;;
  down) down ;;
  context) echo "$context" ;;
  *) sed -n '2,19p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
