#!/usr/bin/env bash
# checks the AWS spend guard's deny policy, the users and roles it goes on, and the scope of the action's role
# it reads the functions of setup.sh without running a command, and aws is a stand-in defined here, so it never reaches AWS
#   test/e2e/guardrails/aws/setup-test.sh
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=test/e2e/guardrails/aws/setup.sh
SPEND_GUARD_LIB=1 source "$here/setup.sh"
fails=0

# check takes a description and a command, runs it and counts a failure
check() {
  local what=$1; shift
  if "$@"; then echo "ok: $what"; else echo "FAILED: $what"; fails=$((fails + 1)); fi
}
# refused takes a command and says whether it fails, run in a subshell so its exit doesnt end the test
refused() { ! ("$@") 2>/dev/null; }
# denies takes an action and says whether freeze-policy.json lists it
denies() { jq -e --arg a "$1" '.Statement[0].Action | index($a)' "$policy_file" >/dev/null; }
# same takes two JSON values and says whether they are equal
same() { [[ $(jq -cS . <<<"$1") == "$(jq -cS . <<<"$2")" ]]; }

# the stand-in of the aws command, answering from the users and stack output set by each case, every call is recorded in calls
users='["admin-user"]'
stack_role=arn:aws:iam::123456789012:role/setdrift-reaper-ClusterStackRole-X
calls=$(mktemp)
trap 'rm -f "$calls"' EXIT
aws() {
  echo "$*" >>"$calls"
  case "$*" in
  *"iam list-users"*) echo "$users" ;;
  *"cloudformation describe-stacks"*) [[ $stack_role == missing ]] && return 254; echo "$stack_role" ;;
  *) echo "unexpected aws $*" >&2; return 1 ;;
  esac
}

# the deny policy in this checkout
check 'freeze-policy.json only denies, and denies nothing that reads, stops or deletes' test -z "$(policy_problems <"$policy_file")"
check 'a statement that allows is caught' test -n "$(jq '.Statement += [{Effect: "Allow", Action: "ec2:RunInstances", Resource: "*"}]' "$policy_file" | policy_problems)"
for a in ec2:TerminateInstances ec2:StopInstances eks:DeleteCluster ec2:Describe* 's3:*' '*' autoscaling:SetDesiredCapacity iam:DetachUserPolicy budgets:ExecuteBudgetAction; do
  check "denying $a is caught" test -n "$(jq --arg a "$a" '.Statement[0].Action += [$a]' "$policy_file" | policy_problems)"
done
for a in ec2:RunInstances ec2:Create* eks:Create* eks:Update* elasticloadbalancing:Create* autoscaling:Create* autoscaling:Update* iam:Create* s3:CreateBucket rds:Create*; do
  check "it denies $a" denies "$a"
done

# the users and roles the deny goes on
check 'it goes on every user and the cluster stack role' same "$(find_targets 123456789012)" \
  '{"Users": ["admin-user"], "Roles": ["setdrift-reaper-ClusterStackRole-X"]}'
users='["b", "a"]'
# shellcheck disable=SC2034
extra_roles='extra-role setdrift-reaper-ClusterStackRole-X'
check 'users are sorted and extra roles added once' same "$(find_targets 123456789012)" \
  '{"Users": ["a", "b"], "Roles": ["extra-role", "setdrift-reaper-ClusterStackRole-X"]}'
# shellcheck disable=SC2034
extra_roles=''
stack_role=missing
check 'an account without the stack setdrift-reaper is refused' refused find_targets 123456789012
stack_role=None
check 'a stack without the role output is refused' refused find_targets 123456789012

# the action's role
t='{"Users": ["admin-user"], "Roles": ["stack-role"]}'
p=arn:aws:iam::123456789012:policy/setdrift-freeze
doc=$(exec_policy 123456789012 "$p" "$t")
check 'the action role can only attach and detach' same "$(jq '[.Statement[].Action[]] | sort' <<<"$doc")" \
  '["iam:AttachRolePolicy", "iam:AttachUserPolicy", "iam:DetachRolePolicy", "iam:DetachUserPolicy"]'
check 'only the deny policy' same "$(jq '[.Statement[].Condition.ArnEquals["iam:PolicyARN"]] | unique' <<<"$doc")" "[\"$p\"]"
check 'only on the targets' same "$(jq '[.Statement[].Resource[]] | sort' <<<"$doc")" \
  '["arn:aws:iam::123456789012:role/stack-role", "arn:aws:iam::123456789012:user/admin-user"]'
check 'no statement for an empty list of roles' same "$(exec_policy 123456789012 "$p" '{"Users": ["u"], "Roles": []}' | jq '.Statement | length')" 1
check 'only AWS Budgets of this account can assume it' same "$(trust_policy 123456789012 | jq '.Statement[0] | [.Principal.Service, .Condition.StringEquals["aws:SourceAccount"]]')" \
  '["budgets.amazonaws.com", "123456789012"]'
check 'the budget is before credits' same "$(budget_json | jq '.CostTypes.IncludeCredit')" false

# nothing here asked AWS to change anything
check 'the stand-in saw only reads' bash -c '! grep -vE "iam list-users|cloudformation describe-stacks" "$1"' _ "$calls"

if ((fails)); then echo "$fails cases failed"; exit 1; fi
echo 'all cases passed'

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
