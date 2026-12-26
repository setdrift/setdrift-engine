#!/usr/bin/env bash
# sets up the spend guard for the GCP billing account of SetDrift, see ../README.md
# a budget of BUDGET a month on the billing account, measured before credits, sends its updates to a Pub/Sub topic
# at 100% the function in freeze/main.py attaches the IAM deny policy setdrift-freeze to each setdrift- project on the account
# the policy denies creating or changing resources, and leaves read, stop and delete allowed
# it deletes nothing and never touches billing, what runs keeps running, so a person decides what to stop
#
#   setup.sh setup                create or update the service accounts, the topic, the function and the budget setdrift-spend-guard, keeping it armed if it was (safe to run again)
#   setup.sh test                 run main_test.py, check what is deployed, and send the function a simulated budget update at 100%, showing what it would deny
#   setup.sh arm                  let the function attach the deny policy, after test showed it works
#   setup.sh status               the budgets, the function's mode, and which projects are frozen
#   setup.sh remove-kill-switch   lift the deny policy from every project after it fired
#   setup.sh reaper               deploy the hourly reaper of E2E_PROJECT from functions/, which deletes test clusters past their time to live
#
# GCP_PROJECT is required, the project the guard runs in, its id must contain setdrift and it must belong to an organization, not an e2e project
# BILLING_ACCOUNT is required, the id like 0X0X0X-0X0X0X-0X0X0X
# BUDGET (150, in the account's currency) and REGION (us-central1) are optional, E2E_PROJECT is required for reaper
# Deny Admin is granted to the guard's service account on the project's organization, the only place Google allows it, so a project outside the organization cant be frozen
set -euo pipefail

# reading the settings and naming what the guard makes
here=$(cd "$(dirname "$0")" && pwd)
project=${GCP_PROJECT:?set GCP_PROJECT to the project the guard runs in}
account=${BILLING_ACCOUNT:?set BILLING_ACCOUNT to the billing account id (gcloud billing accounts list)}
budget=${BUDGET:-150}
region=${REGION:-us-central1}
name=setdrift-spend-guard
sa=$name@$project.iam.gserviceaccount.com
build_sa=setdrift-guard-build@$project.iam.gserviceaccount.com
topic=projects/$project/topics/$name
policy=setdrift-freeze

# say takes a message and prints it to stderr as a step
say() { printf '==> %s\n' "$*" >&2; }
# die takes a message, prints it as an error and exits 1
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

# checking the project before anything changes, it must be SetDrift's and not an e2e project, since the guard lives on
[[ $project == *setdrift* ]] || die "project \"$project\" is not named for SetDrift"
[[ $project != setdrift-e2e-* ]] || die "project \"$project\" is an e2e project, which holds nothing long-lived; run the guard in a project of its own or the platform's"

# grant takes what to grant on (projects, organizations, or billing accounts), its id, a member and a role, and adds the binding
# projects and organizations get --condition=None, which billing accounts dont take
# a service account just created takes up to a minute to appear to IAM, so each grant is retried for two minutes
grant() {
  local _ cond=()
  [[ $1 == "billing accounts" ]] || cond=(--condition=None)
  for _ in $(seq 24); do
    # $1 is left unquoted, "billing accounts" is two words to gcloud
    # shellcheck disable=SC2086
    if gcloud $1 add-iam-policy-binding "$2" --member="$3" --role="$4" ${cond[@]+"${cond[@]}"} >/dev/null 2>&1; then
      return
    fi
    sleep 5
  done
  # shellcheck disable=SC2086
  gcloud $1 add-iam-policy-binding "$2" --member="$3" --role="$4" ${cond[@]+"${cond[@]}"} >/dev/null
}

# projects prints the setdrift- projects on the billing account, one a line
# the platform's projects (EXEMPT_PROJECTS, by default setdrift-platform-infra) are left out, as on Azure
exempt=${EXEMPT_PROJECTS:-setdrift-platform-infra}
projects() { gcloud billing projects list --billing-account="$account" --format='value(projectId)' | grep '^setdrift-' | grep -vxF -f <(tr ',' '\n' <<<"$exempt") | sort; }

# attachment takes a project id and prints the attachment point of its deny policies
attachment() { printf 'cloudresourcemanager.googleapis.com/projects/%s' "$1"; }

# source_sum prints the hash of the function's source in this checkout, which setup gives the function so test can tell it is this checkout's
source_sum() { cat "$here/freeze/main.py" "$here/freeze/requirements.txt" | shasum -a 256 | cut -c1-16; }

# deployed takes an environment variable of the function and prints it, or nothing when the function isnt there
deployed() { gcloud functions describe "$name" --project="$project" --region="$region" --format="value(serviceConfig.environmentVariables.$1)" 2>/dev/null || true; }

# deploy takes true or false for SIMULATE and deploys the function from freeze/, triggered by the budget's topic
deploy() {
  local fixed
  fixed=$(projects | paste -sd, -)
  # the source's test file stays out of the upload
  printf 'main_test.py\n__pycache__/\n' >"$here/freeze/.gcloudignore"
  gcloud functions deploy "$name" --project="$project" --gen2 --runtime=python313 --region="$region" --source="$here/freeze" \
    --entry-point=freeze --trigger-topic="$name" --service-account="$sa" --trigger-service-account="$sa" \
    --build-service-account="projects/$project/serviceAccounts/$build_sa" --max-instances=1 \
    --set-env-vars="^;^BILLING_ACCOUNT=$account;FREEZE_PROJECTS=$fixed;FREEZE_FRACTION=1.0;SIMULATE=$1;EXEMPT_PROJECTS=$exempt;SOURCE_SUM=$(source_sum)" --quiet >/dev/null
  rm -f "$here/freeze/.gcloudignore"
}

# setup creates or updates the service accounts and their roles, the topic, the function and the budget
setup() {
  local org simulate existing
  say "project $project, billing account $account"
  org=$(gcloud projects describe "$project" --format='value(parent.type,parent.id)')
  [[ $org == organization* ]] || die "project $project isnt in an organization; Deny Admin can only be granted on one, so run the guard in a project of the organization"
  org=${org##*[[:space:]]}

  say "APIs"
  gcloud services enable --project="$project" billingbudgets.googleapis.com cloudbilling.googleapis.com cloudbuild.googleapis.com \
    cloudfunctions.googleapis.com eventarc.googleapis.com run.googleapis.com pubsub.googleapis.com artifactregistry.googleapis.com \
    iam.googleapis.com cloudresourcemanager.googleapis.com logging.googleapis.com >/dev/null

  # every account is named, since a new project's default compute account, which functions would otherwise build and run with, has no roles
  say "service accounts $name (runs the function) and setdrift-guard-build (builds it)"
  gcloud iam service-accounts describe "$sa" --project="$project" >/dev/null 2>&1 ||
    gcloud iam service-accounts create "$name" --project="$project" --display-name="SetDrift spend guard" >/dev/null
  gcloud iam service-accounts describe "$build_sa" --project="$project" >/dev/null 2>&1 ||
    gcloud iam service-accounts create setdrift-guard-build --project="$project" --display-name="SetDrift spend guard build" >/dev/null
  grant projects "$project" "serviceAccount:$build_sa" roles/cloudbuild.builds.builder
  # the Pub/Sub trigger needs Eventarc Event Receiver and Cloud Run Invoker, reading the account's projects needs Billing Account Viewer
  # attaching deny policies needs Deny Admin, which Google grants only on an organization; nothing broader
  for role in roles/eventarc.eventReceiver roles/run.invoker; do
    grant projects "$project" "serviceAccount:$sa" "$role"
  done
  grant "billing accounts" "$account" "serviceAccount:$sa" roles/billing.viewer
  grant organizations "$org" "serviceAccount:$sa" roles/iam.denyAdmin
  # remove-kill-switch acts as the guard's service account, so whoever runs setup can lift the freeze without Deny Admin of their own
  gcloud iam service-accounts add-iam-policy-binding "$sa" --project="$project" \
    --member="user:$(gcloud config get-value account 2>/dev/null)" --role=roles/iam.serviceAccountTokenCreator >/dev/null

  say "Pub/Sub topic $name"
  gcloud pubsub topics describe "$name" --project="$project" >/dev/null 2>&1 || gcloud pubsub topics create "$name" --project="$project" >/dev/null

  # checking if the function is armed, if so it stays armed, otherwise it only logs until setup.sh arm
  simulate=$(deployed SIMULATE)
  [[ $simulate == false ]] || simulate=true
  say "function $name, SIMULATE=$simulate, freezing at least $(projects | paste -sd' ' -)"
  deploy "$simulate"

  say "budget $name: $budget a month on the billing account, before credits, updates to the topic, plus the billing admins email at 100% (Google refuses a budget with no email recipients)"
  existing=$(gcloud billing budgets list --billing-account="$account" --filter="displayName=$name" --format='value(name)')
  if [[ -n $existing ]]; then
    gcloud billing budgets update "$existing" --billing-account="$account" --budget-amount="$budget" \
      --credit-types-treatment=exclude-all-credits --notifications-rule-pubsub-topic="$topic" >/dev/null
  else
    gcloud billing budgets create --billing-account="$account" --display-name="$name" --budget-amount="$budget" \
      --credit-types-treatment=exclude-all-credits --threshold-rule=percent=1.0 \
      --notifications-rule-pubsub-topic="$topic" >/dev/null
  fi
  say "done; run setup.sh test, then setup.sh arm"
}

# test_kill runs main_test.py, checks the function deletes nothing and is this checkout's, then sends it a simulated update at 100% and shows its log
test_kill() {
  local found b since
  python3 -I "$here/freeze/main_test.py" >/dev/null 2>&1 || die "freeze/main_test.py failed, run it to see why"
  say "ok: freeze/main_test.py passed"
  found=$(grep -v '^[[:space:]]*#' "$here/freeze/main.py" | grep -nE '\.delete\(|delete_|updateBillingInfo|update_project_billing_info|billingAccountName|"DELETE"' || true)
  [[ -z $found ]] || die "freeze/main.py deletes something or touches billing: $found"
  say "ok: freeze/main.py deletes nothing and never touches billing"
  [[ $(deployed SOURCE_SUM) == "$(source_sum)" ]] || die "the deployed function isnt this checkout's, run setup.sh setup"
  say "ok: the deployed function is this checkout's, SIMULATE=$(deployed SIMULATE)"
  b=$(gcloud billing budgets list --billing-account="$account" --filter="displayName=$name" \
    --format='value(budgetFilter.creditTypesTreatment,notificationsRule.pubsubTopic,amount.specifiedAmount.units)')
  [[ $b == "EXCLUDE_ALL_CREDITS"*"$topic"*"$budget" ]] || die "the budget $name isnt $budget before credits with the topic $name, run setup.sh setup"
  say "ok: the budget $name is $budget a month before credits and sends its updates to the topic"

  say "it denies these permissions to every principal, on each project it freezes:"
  grep -oE '"[a-z]+\.googleapis\.com/[A-Za-z]+\.[A-Za-z]+"' "$here/freeze/main.py" | tr -d '"' | sed 's/^/    /' >&2
  # the update says simulate, so the function only logs what it would do even when armed
  since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  say "sending the function a simulated budget update of $budget of $budget"
  gcloud pubsub topics publish "$name" --project="$project" \
    --message="{\"budgetDisplayName\": \"$name (test)\", \"costAmount\": $budget, \"budgetAmount\": $budget, \"currencyCode\": \"USD\", \"simulate\": true}" >/dev/null
  say "waiting a minute for it to run"
  sleep 60
  found=$(gcloud logging read "resource.type=cloud_run_revision AND resource.labels.service_name=$name AND timestamp>=\"$since\" AND textPayload:*" \
    --project="$project" --order=asc --limit=50 --format='value(textPayload)')
  printf '%s\n' "$found" | sed 's/^/    /' >&2
  [[ $found == *"nothing deleted"* ]] || die "the function didnt log its run, read its logs with gcloud functions logs read $name --region $region --project $project"
  [[ $found != *": denied"* ]] || die "the simulated update froze a project; lift it with setup.sh remove-kill-switch"
  say "ok: it ran on the simulated update, changed nothing and deleted nothing; a project marked FAILED above couldnt be frozen for real"
}

# arm redeploys the function so it attaches the deny policy at 100%
arm() {
  say "arming: at 100% of the budget $name the function attaches $policy to the setdrift- projects"
  deploy false
  say "armed"
}

# status prints the budgets, the function's mode, and the projects with the deny policy attached
status() {
  local p frozen=0
  gcloud billing budgets list --billing-account="$account" \
    --format='table(displayName,amount.specifiedAmount.units:label=AMOUNT,budgetFilter.creditTypesTreatment:label=CREDITS,notificationsRule.pubsubTopic.basename():label=TOPIC)'
  case $(deployed SIMULATE) in
  true) say "function $name: logging only (setup.sh arm to arm it)" ;;
  false) say "function $name: armed" ;;
  *) say "function $name: not deployed (setup.sh setup)" ;;
  esac
  for p in $(projects); do
    # checking if the project has the deny policy, if so the kill switch has fired there
    if gcloud iam policies get "$policy" --attachment-point="$(attachment "$p")" --kind=denypolicies >/dev/null 2>&1; then
      say "$p: frozen"; frozen=1
    elif [[ -z $(gcloud projects describe "$p" --format='value(parent.id)') ]]; then
      say "$p: not frozen, and cant be, it is outside the organization"
    else
      say "$p: not frozen"
    fi
  done
  if ((frozen)); then
    say "the kill switch has fired: new or changed resources are denied (setup.sh remove-kill-switch lifts it)"
  else
    say "the kill switch has not fired"
  fi
}

# remove_kill_switch deletes the deny policy setdrift-freeze from every setdrift- project, acting as the guard's service account
remove_kill_switch() {
  local p left=0
  for p in $(projects); do
    # checking if the project has the deny policy, if not there is nothing to lift
    gcloud iam policies get "$policy" --attachment-point="$(attachment "$p")" --kind=denypolicies >/dev/null 2>&1 || continue
    say "lifting $policy from $p"
    gcloud iam policies delete "$policy" --attachment-point="$(attachment "$p")" --kind=denypolicies \
      --impersonate-service-account="$sa" --quiet >/dev/null 2>&1 || { say "couldnt lift it from $p"; left=1; }
  done
  ((left == 0)) || die "the deny policy is still on a project above"
  say "new resources are allowed again"
}

# reaper deploys the hourly reaper of E2E_PROJECT from functions/, its service account, topic and schedule, as before the spend guard
reaper() {
  local e2e=${E2E_PROJECT:?set E2E_PROJECT to the test project the reaper cleans}
  local rsa=setdrift-guard@$e2e.iam.gserviceaccount.com rbuild=setdrift-build@$e2e.iam.gserviceaccount.com role
  [[ $e2e == *setdrift* ]] || die "project \"$e2e\" is not named for SetDrift"
  gcloud services enable --project="$e2e" cloudbuild.googleapis.com cloudfunctions.googleapis.com eventarc.googleapis.com run.googleapis.com \
    pubsub.googleapis.com artifactregistry.googleapis.com cloudscheduler.googleapis.com container.googleapis.com >/dev/null
  gcloud iam service-accounts describe "$rsa" --project="$e2e" >/dev/null 2>&1 ||
    gcloud iam service-accounts create setdrift-guard --project="$e2e" --display-name="SetDrift reaper" >/dev/null
  gcloud iam service-accounts describe "$rbuild" --project="$e2e" >/dev/null 2>&1 ||
    gcloud iam service-accounts create setdrift-build --project="$e2e" --display-name="SetDrift reaper build" >/dev/null
  grant projects "$e2e" "serviceAccount:$rbuild" roles/cloudbuild.builds.builder
  # deleting clusters needs Kubernetes Engine Cluster Admin, the Pub/Sub trigger Eventarc Event Receiver and Cloud Run Invoker
  for role in roles/container.clusterAdmin roles/eventarc.eventReceiver roles/run.invoker; do
    grant projects "$e2e" "serviceAccount:$rsa" "$role"
  done
  gcloud pubsub topics describe setdrift-reaper-tick --project="$e2e" >/dev/null 2>&1 ||
    gcloud pubsub topics create setdrift-reaper-tick --project="$e2e" >/dev/null
  gcloud functions deploy setdrift-reaper --project="$e2e" --gen2 --runtime=python313 --region="$region" --source="$here/functions" \
    --entry-point=reap --trigger-topic=setdrift-reaper-tick --service-account="$rsa" --trigger-service-account="$rsa" \
    --build-service-account="projects/$e2e/serviceAccounts/$rbuild" --set-env-vars="GOOGLE_CLOUD_PROJECT=$e2e,SIMULATE=false" --quiet >/dev/null
  gcloud scheduler jobs describe setdrift-reaper --project="$e2e" --location="$region" >/dev/null 2>&1 ||
    gcloud scheduler jobs create pubsub setdrift-reaper --project="$e2e" --location="$region" --schedule="0 * * * *" \
      --topic=setdrift-reaper-tick --message-body=tick >/dev/null
  say "reaper deployed in $e2e"
}

# running the command given, or printing the usage at the top of this file
case ${1:-} in
setup) setup ;;
test) test_kill ;;
arm) arm ;;
status) status ;;
remove-kill-switch) remove_kill_switch ;;
reaper) reaper ;;
*) sed -n '2,19p' "$0" >&2; exit 2 ;;
esac

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
