#!/usr/bin/env bash
# sets up the spend guard for the AWS account of SetDrift, see ../README.md
# a budget of BUDGET a month, measured before credits, fires a budget action at 100% that attaches the deny policy in freeze-policy.json
# to the IAM users of the account and the role the e2e's cluster stacks run as, so they cant create or change resources
# it deletes nothing, what runs keeps running, and read, describe, list, stop and delete stay allowed, so a person decides what to stop
#
#   setup.sh setup                create or update the deny policy, the action's role, the budget setdrift-spend-guard and its action (safe to run again)
#   setup.sh test                 check the deny policy deletes nothing, show what it denies and allows, and check what AWS holds is this checkout's, firing nothing
#   setup.sh arm                  let the action apply the deny policy on its own at 100%, after test showed it works
#   setup.sh status               the budgets and the month's spend, the action's state, and who the deny policy is attached to
#   setup.sh remove-kill-switch   lift the deny policy after it fired
#
# ALERT_EMAIL is required for setup, the action emails it when it fires
# BUDGET (150), REAPER_REGION (us-east-2, where the stack setdrift-reaper is) and EXTRA_ROLES (role names, space separated) are optional
# the account must hold the stack setdrift-reaper of ../../reaper.yaml, the role its cluster stacks run as is read from it
set -euo pipefail

# reading the settings and naming what the guard makes
here=$(cd "$(dirname "$0")" && pwd)
email=${ALERT_EMAIL:-}
budget=${BUDGET:-150}
reaper_region=${REAPER_REGION:-us-east-2}
extra_roles=${EXTRA_ROLES:-}
guard_budget=setdrift-spend-guard
policy_name=setdrift-freeze
exec_role=setdrift-budget-action
policy_file=$here/freeze-policy.json

# say takes a message and prints it to stderr as a step
say() { printf '==> %s\n' "$*" >&2; }
# die takes a message, prints it as an error and exits 1
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
# bud runs an AWS Budgets command, whose endpoint is in us-east-1
bud() { aws --region us-east-1 budgets "$@"; }

# policy_problems takes a policy document on stdin and prints each statement that allows something, and each denied action that reads, stops or deletes
policy_problems() {
  jq -r '
    .Statement[] |
    if .Effect != "Deny" then "a statement that is not a deny: \(.Sid // "unnamed")"
    else ([.Action] | flatten | .[] | select(test(":(Delete|Terminate|Stop|Detach|Describe|List|Get|Disassociate|Revoke|Deregister|Remove|Cancel|Release|SetDesiredCapacity|ExecuteBudgetAction)"; "i") or test(":\\*$") or . == "*") | "a denied action that reads, stops or deletes: \(.)")
    end'
}

# find_targets takes the account id and prints the users and roles the deny policy goes on, as {"Users": [...], "Roles": [...]}
# the users are every IAM user of the account, the roles are the one the e2e's cluster stacks run as, read from the stack setdrift-reaper, and EXTRA_ROLES
find_targets() {
  local user_list role_arn_out role_list
  user_list=$(aws iam list-users --query 'Users[].UserName' --output json)
  role_arn_out=$(aws --region "$reaper_region" cloudformation describe-stacks --stack-name setdrift-reaper \
    --query "Stacks[0].Outputs[?OutputKey=='ClusterStackRoleArn'].OutputValue | [0]" --output text 2>/dev/null) ||
    die "the stack setdrift-reaper isnt in $reaper_region of account $1; this guard is for the SetDrift test account, set REAPER_REGION if it is elsewhere"
  [[ -n $role_arn_out && $role_arn_out != None ]] || die "the stack setdrift-reaper has no output ClusterStackRoleArn"
  # the role's name is the last part of its ARN, and EXTRA_ROLES is split on spaces
  # shellcheck disable=SC2086
  role_list=$(printf '%s\n' "${role_arn_out##*/}" $extra_roles | jq -R . | jq -s 'unique')
  jq -n --argjson u "$user_list" --argjson r "$role_list" '{Users: ($u | unique), Roles: $r}'
}

# trust_policy takes the account id and prints the trust policy of the action's role, which only AWS Budgets of this account can assume
trust_policy() {
  jq -n --arg a "$1" '{Version: "2012-10-17", Statement: [{Effect: "Allow", Principal: {Service: "budgets.amazonaws.com"}, Action: "sts:AssumeRole",
    Condition: {StringEquals: {"aws:SourceAccount": $a}, ArnLike: {"aws:SourceArn": "arn:aws:budgets::\($a):budget/*"}}}]}'
}

# exec_policy takes the account id, the deny policy ARN and the targets, and prints the permissions of the action's role
# it can only attach and detach the deny policy, and only on those users and roles
exec_policy() {
  jq -n --arg a "$1" --arg p "$2" --argjson t "$3" '{Version: "2012-10-17", Statement: [
    {Sid: "UsersOnly", Effect: "Allow", Action: ["iam:AttachUserPolicy", "iam:DetachUserPolicy"],
      Resource: [$t.Users[] | "arn:aws:iam::\($a):user/\(.)"], Condition: {ArnEquals: {"iam:PolicyARN": $p}}},
    {Sid: "RolesOnly", Effect: "Allow", Action: ["iam:AttachRolePolicy", "iam:DetachRolePolicy"],
      Resource: [$t.Roles[] | "arn:aws:iam::\($a):role/\(.)"], Condition: {ArnEquals: {"iam:PolicyARN": $p}}}
  ] | map(select(.Resource | length > 0))}'
}

# budget_json prints the budget setdrift-spend-guard, BUDGET a month of cost before credits and refunds
budget_json() {
  jq -n --arg n "$guard_budget" --arg b "$budget" '{BudgetName: $n, BudgetLimit: {Amount: $b, Unit: "USD"}, TimeUnit: "MONTHLY", BudgetType: "COST",
    CostTypes: {IncludeCredit: false, IncludeRefund: false}}'
}

# action_id prints the id of the budget's action, or nothing
action_id() { bud describe-budget-actions-for-budget --account-id "$acct" --budget-name "$guard_budget" --query 'Actions[0].ActionId' --output text 2>/dev/null | grep -v '^None$' || true; }

# action_field takes a JMESPath and prints it for the budget's action
action_field() { bud describe-budget-action --account-id "$acct" --budget-name "$guard_budget" --action-id "$1" --query "Action.$2" --output text; }

# publish_policy creates the deny policy, or gives it a new default version when this checkout's differs, keeping at most four old versions
publish_policy() {
  local current oldest
  if ! aws iam get-policy --policy-arn "$policy_arn" >/dev/null 2>&1; then
    aws iam create-policy --policy-name "$policy_name" --description "SetDrift spend guard: denies new or changed resources, deletes nothing" \
      --policy-document "file://$policy_file" --output text --query Policy.Arn >/dev/null
    return
  fi
  current=$(aws iam get-policy-version --policy-arn "$policy_arn" \
    --version-id "$(aws iam get-policy --policy-arn "$policy_arn" --query Policy.DefaultVersionId --output text)" --query PolicyVersion.Document --output json)
  # checking if the published document is this checkout's, if so theres nothing to publish
  [[ $(jq -S . <<<"$current") == "$(jq -S . "$policy_file")" ]] && return
  # IAM keeps five versions, so the oldest one that isnt the default is dropped when all five are taken
  if [[ $(aws iam list-policy-versions --policy-arn "$policy_arn" --query 'length(Versions)' --output text) -ge 5 ]]; then
    oldest=$(aws iam list-policy-versions --policy-arn "$policy_arn" --query 'Versions[?!IsDefaultVersion] | sort_by(@, &CreateDate)[0].VersionId' --output text)
    aws iam delete-policy-version --policy-arn "$policy_arn" --version-id "$oldest"
  fi
  aws iam create-policy-version --policy-arn "$policy_arn" --policy-document "file://$policy_file" --set-as-default >/dev/null
}

# setup creates or updates the deny policy, the action's role, the budget and its action, keeping the action armed if it was
setup() {
  [[ -n $email ]] || die "set ALERT_EMAIL to the address the budget action emails when it fires"
  [[ -z $(policy_problems <"$policy_file") ]] || die "freeze-policy.json allows or denies the wrong things: $(policy_problems <"$policy_file")"
  say "account $acct"
  targets=$(find_targets "$acct")
  say "the deny policy goes on users $(jq -r '.Users | join(", ")' <<<"$targets") and roles $(jq -r '.Roles | join(", ")' <<<"$targets")"

  say "deny policy $policy_name"
  publish_policy

  say "role $exec_role, which AWS Budgets uses to attach and detach only $policy_name"
  if ! aws iam get-role --role-name "$exec_role" >/dev/null 2>&1; then
    aws iam create-role --role-name "$exec_role" --description "SetDrift spend guard: attaches the freeze policy" \
      --assume-role-policy-document "$(trust_policy "$acct")" >/dev/null
  fi
  aws iam update-assume-role-policy --role-name "$exec_role" --policy-document "$(trust_policy "$acct")"
  aws iam put-role-policy --role-name "$exec_role" --policy-name freeze-only --policy-document "$(exec_policy "$acct" "$policy_arn" "$targets")"

  say "budget $guard_budget: $budget USD a month, before credits"
  if bud describe-budget --account-id "$acct" --budget-name "$guard_budget" >/dev/null 2>&1; then
    bud update-budget --account-id "$acct" --new-budget "$(budget_json)"
  else
    bud create-budget --account-id "$acct" --budget "$(budget_json)"
  fi

  local id model def subs i
  def=$(jq -n --arg p "$policy_arn" --argjson t "$targets" '{IamActionDefinition: {PolicyArn: $p, Users: $t.Users, Roles: $t.Roles} | with_entries(select(.value != []))}')
  subs=$(jq -n --arg e "$email" '[{SubscriptionType: "EMAIL", Address: $e}]')
  id=$(action_id)
  if [[ -n $id ]]; then
    model=$(action_field "$id" ApprovalModel)
    say "budget action at 100%, kept $model"
    bud update-budget-action --account-id "$acct" --budget-name "$guard_budget" --action-id "$id" --notification-type ACTUAL \
      --action-threshold ActionThresholdValue=100,ActionThresholdType=PERCENTAGE --definition "$def" \
      --execution-role-arn "$role_arn" --approval-model "$model" --subscribers "$subs" >/dev/null
  else
    say "budget action at 100%, waiting for approval until setup.sh arm"
    # a role just created takes a few seconds to reach AWS Budgets, so creating the action is retried for two minutes
    for i in $(seq 24); do
      bud create-budget-action --account-id "$acct" --budget-name "$guard_budget" --notification-type ACTUAL --action-type APPLY_IAM_POLICY \
        --action-threshold ActionThresholdValue=100,ActionThresholdType=PERCENTAGE --definition "$def" \
        --execution-role-arn "$role_arn" --approval-model MANUAL --subscribers "$subs" >/dev/null 2>&1 && break
      [[ $i == 24 ]] && bud create-budget-action --account-id "$acct" --budget-name "$guard_budget" --notification-type ACTUAL --action-type APPLY_IAM_POLICY \
        --action-threshold ActionThresholdValue=100,ActionThresholdType=PERCENTAGE --definition "$def" \
        --execution-role-arn "$role_arn" --approval-model MANUAL --subscribers "$subs" >/dev/null
      sleep 5
    done
  fi
  say "done; run setup.sh test, then setup.sh arm"
}

# arm makes the action apply the deny policy on its own at 100%
arm() {
  local id
  id=$(action_id)
  [[ -n $id ]] || die "the budget $guard_budget has no action, run setup.sh setup first"
  bud update-budget-action --account-id "$acct" --budget-name "$guard_budget" --action-id "$id" --approval-model AUTOMATIC >/dev/null
  say "armed: at 100% of $guard_budget the deny policy is attached without waiting for approval"
}

# test_kill checks the deny policy deletes nothing and shows what it denies and allows, then checks what AWS holds is this checkout's, firing nothing
test_kill() {
  local found sim bad=0 a want got id
  found=$(policy_problems <"$policy_file")
  [[ -z $found ]] || die "freeze-policy.json allows or denies the wrong things: $found"
  say "ok: freeze-policy.json only denies, and denies nothing that reads, stops or deletes"
  if [[ -x $here/setup-test.sh ]]; then
    "$here/setup-test.sh" >/dev/null || die "setup-test.sh failed"
    say "ok: setup-test.sh passed"
  fi

  # AWS cant send a budget a pretend notification, so IAM's policy simulator evaluates the deny policy instead, applying it nowhere
  local denied=(ec2:RunInstances ec2:StartInstances ec2:CreateNatGateway eks:CreateCluster eks:CreateNodegroup eks:UpdateNodegroupConfig
    elasticloadbalancing:CreateLoadBalancer autoscaling:CreateAutoScalingGroup autoscaling:UpdateAutoScalingGroup iam:CreateRole iam:AttachRolePolicy
    s3:CreateBucket rds:CreateDBInstance cloudformation:CreateStack lambda:CreateFunction)
  local allowed=(ec2:DescribeInstances ec2:StopInstances ec2:TerminateInstances ec2:DeleteVolume ec2:DeleteNatGateway ec2:ReleaseAddress
    eks:ListClusters eks:DescribeCluster eks:DeleteNodegroup eks:DeleteCluster elasticloadbalancing:DeleteLoadBalancer autoscaling:SetDesiredCapacity
    autoscaling:DeleteAutoScalingGroup iam:DetachUserPolicy iam:DetachRolePolicy iam:DeleteRole s3:ListBucket s3:DeleteBucket rds:StopDBInstance
    rds:DeleteDBInstance cloudformation:DeleteStack budgets:ExecuteBudgetAction)
  sim=$(aws iam simulate-custom-policy --policy-input-list "$(cat "$policy_file")" --action-names "${denied[@]}" "${allowed[@]}" \
    --query 'EvaluationResults[].[EvalActionName,EvalDecision]' --output text)
  say "what the deny policy would do, from IAM's policy simulator (allowed means it leaves the action to the principal's own permissions):"
  printf '%s\n' "$sim" | sed 's/explicitDeny/DENIED/; s/implicitDeny/allowed/' | column -t >&2
  for a in "${denied[@]}" "${allowed[@]}"; do
    want=implicitDeny
    [[ " ${denied[*]} " == *" $a "* ]] && want=explicitDeny
    got=$(awk -v a="$a" '$1 == a { print $2 }' <<<"$sim")
    [[ $got == "$want" ]] || { printf 'FAILED: %s is %s, want %s\n' "$a" "$got" "$want" >&2; bad=1; }
  done
  [[ $bad == 0 ]] || die "the deny policy doesnt deny or allow what it should"
  say "ok: it denies creating and changing, and leaves read, stop and delete to the principal's own permissions"

  got=$(aws iam get-policy-version --policy-arn "$policy_arn" \
    --version-id "$(aws iam get-policy --policy-arn "$policy_arn" --query Policy.DefaultVersionId --output text)" --query PolicyVersion.Document --output json 2>/dev/null) ||
    die "could not read the deny policy $policy_name, run setup.sh setup"
  [[ $(jq -S . <<<"$got") == "$(jq -S . "$policy_file")" ]] || die "the published $policy_name isnt this checkout's, run setup.sh setup to publish it"
  say "ok: the published $policy_name is this checkout's"

  # checking the action's role can do nothing but attach and detach the deny policy
  got=$(aws iam get-role-policy --role-name "$exec_role" --policy-name freeze-only --query PolicyDocument --output json 2>/dev/null) ||
    die "could not read the permissions of $exec_role, run setup.sh setup"
  found=$(jq -r --arg p "$policy_arn" '.Statement[] | select(.Effect != "Allow" or ([.Action] | flatten | any(test("^iam:(Attach|Detach)(User|Role)Policy$") | not)) or .Condition.ArnEquals["iam:PolicyARN"] != $p) | .Sid' <<<"$got")
  [[ -z $found ]] || die "$exec_role can do more than attach and detach $policy_name: $found"
  [[ $(aws iam list-attached-role-policies --role-name "$exec_role" --query 'length(AttachedPolicies)' --output text) == 0 ]] ||
    die "$exec_role has managed policies attached, it should hold only freeze-only"
  say "ok: $exec_role can only attach and detach $policy_name, and deletes nothing"

  # checking the budget is before credits and the action applies this policy to the users and roles found now
  [[ $(bud describe-budget --account-id "$acct" --budget-name "$guard_budget" --query 'Budget.CostTypes.IncludeCredit' --output text) == False ]] ||
    die "the budget $guard_budget counts credits, run setup.sh setup"
  id=$(action_id)
  [[ -n $id ]] || die "the budget $guard_budget has no action, run setup.sh setup"
  got=$(bud describe-budget-action --account-id "$acct" --budget-name "$guard_budget" --action-id "$id" --output json)
  want=$(find_targets "$acct")
  found=$(jq -r --arg p "$policy_arn" --argjson t "$want" '.Action |
    [ (select(.ActionType != "APPLY_IAM_POLICY") | "it isnt APPLY_IAM_POLICY"),
      (select(.Definition.IamActionDefinition.PolicyArn != $p) | "it applies another policy"),
      (select(.ActionThreshold.ActionThresholdValue != 100 or .ActionThreshold.ActionThresholdType != "PERCENTAGE") | "it isnt at 100%"),
      (select(((.Definition.IamActionDefinition.Users // []) | sort) != $t.Users or ((.Definition.IamActionDefinition.Roles // []) | sort) != $t.Roles) | "its users and roles arent the ones found now") ] | join(", ")' <<<"$got")
  [[ -z $found ]] || die "the budget action is wrong: $found; run setup.sh setup"
  say "ok: at 100% of $guard_budget the action attaches $policy_name to $(jq -r '(.Users + .Roles) | join(", ")' <<<"$want"), $(jq -r .Action.ApprovalModel <<<"$got" | tr '[:upper:]' '[:lower:]')"
}

# status prints the budgets and spend this month, the action's state, and who the deny policy is attached to
status() {
  local id entities
  say "account $acct"
  bud describe-budgets --account-id "$acct" \
    --query 'Budgets[].{budget: BudgetName, limit: BudgetLimit.Amount, spentThisMonth: CalculatedSpend.ActualSpend.Amount, forecast: CalculatedSpend.ForecastedSpend.Amount, credits: CostTypes.IncludeCredit}' --output table
  id=$(action_id)
  if [[ -z $id ]]; then
    say "the budget $guard_budget has no action, run setup.sh setup"
  else
    say "budget action: $(action_field "$id" Status), $(action_field "$id" ApprovalModel) (MANUAL waits for approval, AUTOMATIC is armed)"
  fi
  entities=$(aws iam list-entities-for-policy --policy-arn "$policy_arn" --query '[PolicyUsers[].UserName, PolicyRoles[].RoleName][]' --output text 2>/dev/null || true)
  if [[ -n $entities ]]; then
    say "the kill switch has fired: $policy_name is attached to $entities (setup.sh remove-kill-switch lifts it)"
  else
    say "the kill switch has not fired"
  fi
}

# remove_kill_switch reverses the budget action, then detaches the deny policy from anyone it is still on
remove_kill_switch() {
  local id state u r
  id=$(action_id)
  if [[ -n $id ]]; then
    state=$(action_field "$id" Status)
    # checking if the action applied the policy, if so AWS Budgets reverses it, which also lets it fire again later
    if [[ $state == EXECUTION_SUCCESS || $state == REVERSE_FAILURE ]]; then
      say "reversing the budget action"
      bud execute-budget-action --account-id "$acct" --budget-name "$guard_budget" --action-id "$id" --execution-type REVERSE_BUDGET_ACTION >/dev/null
      sleep 20
    fi
  fi
  # detaching what the reverse left, only this one policy, from anyone it is on
  for u in $(aws iam list-entities-for-policy --policy-arn "$policy_arn" --query 'PolicyUsers[].UserName' --output text 2>/dev/null); do
    aws iam detach-user-policy --user-name "$u" --policy-arn "$policy_arn"
  done
  for r in $(aws iam list-entities-for-policy --policy-arn "$policy_arn" --query 'PolicyRoles[].RoleName' --output text 2>/dev/null); do
    aws iam detach-role-policy --role-name "$r" --policy-arn "$policy_arn"
  done
  [[ -z $(aws iam list-entities-for-policy --policy-arn "$policy_arn" --query '[PolicyUsers[], PolicyRoles[]][]' --output text 2>/dev/null) ]] ||
    die "$policy_name is still attached"
  say "new resources are allowed again"
}

# setup-test.sh reads the functions above without running a command
[[ ${SPEND_GUARD_LIB:-} == 1 ]] && return 0

# reading the account and naming the deny policy and the action's role
acct=$(aws sts get-caller-identity --query Account --output text) || die "the AWS credentials dont work, set AWS_PROFILE"
policy_arn=arn:aws:iam::$acct:policy/$policy_name
role_arn=arn:aws:iam::$acct:role/$exec_role

# running the command given, or printing the usage at the top of this file
case ${1:-} in
setup) setup ;;
test) test_kill ;;
arm) arm ;;
status) status ;;
remove-kill-switch) remove_kill_switch ;;
*) sed -n '2,15p' "$0" >&2; exit 2 ;;
esac

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
