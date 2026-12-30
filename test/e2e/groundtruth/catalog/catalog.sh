#!/usr/bin/env bash
# runs phase 0's catalog checks, every instance type, permission action and CLI flag setdrift's tables claim, against the clouds' own catalogs
# every call is a read of a catalog, no cluster and no resource, so it costs nothing, but it calls the clouds, so it needs GT_OWNER_OK=1 too
#
#   catalog.sh [--cloud all|aws|azure|gcp]
#
# aws reads describe-instance-types in us-east-2 and the service authorization reference, azure list-skus in GT_AZURE_LOCATION (eastus)
# and the provider operations, gcp the machine types of us-central1-a and the testable permissions of the fixture's project
# the results are in ~/.cache/setdrift-e2e/groundtruth-catalog-<time>/catalog.tsv
# it runs on the bash 3.2 macOS ships, so no associative arrays or mapfile
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../../.." && pwd)
# shellcheck source=../../e2e-lib.sh
source "$here/../../e2e-lib.sh"
# kube.sh for gt_cli and gt_raw, which the clouds' wrappers below keep what a CLI said with
# shellcheck source=../lib/kube.sh
source "$here/../lib/kube.sh"
# shellcheck source=../lib/probe-aws.sh
source "$here/../lib/probe-aws.sh"
# shellcheck source=../lib/probe-azure.sh
source "$here/../lib/probe-azure.sh"
# shellcheck source=../lib/probe-gcp.sh
source "$here/../lib/probe-gcp.sh"

cloud=all
while (($#)); do
  case $1 in
    --cloud) cloud=$2; shift 2 ;;
    *) say "unknown argument $1, see the top of $0"; exit 2 ;;
  esac
done
case $cloud in all | aws | azure | gcp) ;; *) say "the cloud is all, aws, azure or gcp, not $cloud"; exit 2 ;; esac
[[ ${GT_OWNER_OK:-} == 1 ]] || { say "REFUSED: the catalog checks call the clouds, set GT_OWNER_OK=1 once the owner has said yes"; exit 1; }

work=${GT_WORK:-${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/groundtruth-catalog-$(date -u +%Y%m%dT%H%M%SZ)}
(umask 077 && mkdir -p "$work") && chmod 700 "$work"
# what a CLI says goes to raw/ of the run's folder, gt_raw's and e2e-lib.sh's alike
# shellcheck disable=SC2034 # read by kube.sh and e2e-lib.sh
gt_work=$work e2e_keep=$work e2e_keep_owner=$$
# tidy_on_exit tidies the raw folders this run made as it exits, with its status, see e2e_raw_tidy in e2e-lib.sh
tidy_on_exit() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  e2e_raw_tidy "$rc"
  exit "$rc"
}
trap tidy_on_exit EXIT
gt=$work/gt
(cd "$root" && go build -o "$gt" ./test/e2e/groundtruth/compare/cmd/gt)

say "writing setdrift's claims"
(cd "$root/test/e2e/groundtruth" && GT_CATALOG_CLAIMS=$work/claims.json go test -count=1 -run TestWriteCatalogClaims .) >"$work/claims.log" 2>&1 ||
  { e2e_redact_stream <"$work/claims.log" >&2; exit 1; }
claims=$work/claims.json
# keeping only the claims of the clouds asked for
if [[ $cloud != all ]]; then
  jq --arg c "$cloud" '.instances |= map(select(.cloud == $c)) | .actions |= map(select(.cloud == $c)) | .flags |= map(select(.command | startswith(if $c == "azure" then "az " elif $c == "gcp" then "gcloud " else "aws " end)))' \
    "$claims" >"$work/claims-$cloud.json"
  claims=$work/claims-$cloud.json
fi

answers='{"instances":{},"actions":{},"help":{}}'
want() { [[ $cloud == all || $cloud == "$1" ]]; }

if want aws; then
  say "reading the AWS catalog"
  names=$(jq -r '.instances[] | select(.cloud == "aws") | .name' "$claims" | sort -u)
  # describe-instance-types takes up to 100 names a call, each answer is kept by name
  while read -r batch; do
    [[ -n $batch ]] || continue
    # shellcheck disable=SC2086 # the names are one argument each
    out=$(gt_aws ec2 describe-instance-types --instance-types $batch 2>>"$work/aws.log" || echo '{"InstanceTypes":[]}')
    answers=$(jq -c --argjson o "$out" 'reduce $o.InstanceTypes[] as $t (.; .instances["aws/" + $t.InstanceType] = {InstanceTypes: [$t]})' <<<"$answers")
  done < <(xargs -n 100 <<<"$names")
  # the service authorization reference lists each service's actions, one public JSON file a service
  acts='[]'
  for svc in $(jq -r '.actions[] | select(.cloud == "aws") | .action | split(":")[0] | ascii_downcase' "$claims" | sort -u); do
    [[ $svc =~ ^[a-z0-9-]+$ ]] || continue
    out=$(retry fetch 120 -- curl -fsS "https://servicereference.us-east-1.amazonaws.com/v1/$svc/$svc.json" || echo '{}')
    acts=$(jq -c --argjson o "$out" --arg s "$svc" '. + [($o.Actions // [])[] | $s + ":" + .Name]' <<<"$acts")
  done
  answers=$(jq -c --argjson a "$acts" '.actions.aws = $a' <<<"$answers")
fi

if want azure; then
  say "reading the Azure catalog"
  skus=$(gt_az vm list-skus --location "${GT_AZURE_LOCATION:-eastus}" --resource-type virtualMachines)
  answers=$(jq -c --argjson s "$skus" 'reduce $s[] as $k (.; .instances["azure/" + $k.name] = [$k])' <<<"$answers")
  ops=$(gt_az provider operation list)
  answers=$(jq -c --argjson o "$ops" '.actions.azure = [$o | .. | objects | select(has("name") and has("isDataAction")) | .name]' <<<"$answers")
fi

if want gcp; then
  say "reading the GCP catalog"
  types=$(gt_gcloud compute machine-types list --zones "$gt_gcp_zone")
  answers=$(jq -c --argjson t "$types" 'reduce $t[] as $m (.; .instances["gcp/" + $m.name] = $m)' <<<"$answers")
  perms=$(gt_gcloud iam list-testable-permissions "//cloudresourcemanager.googleapis.com/projects/$gt_gcp_project")
  answers=$(jq -c --argjson p "$perms" '.actions.gcp = [$p[].name]' <<<"$answers")
fi

say "reading the CLIs' help for the flags setdrift's READMEs name"
while read -r command; do
  [[ -n $command ]] || continue
  # shellcheck disable=SC2086 # the command is its words
  help=$($command --help 2>&1) || {
    keep=$(gt_raw help) && printf '%s\n' "$help" >"$keep"
    say "FAILED: couldnt read $command --help, its output is in ${keep:-no file}"
    exit 1
  }
  answers=$(jq -c --arg c "$command" --arg h "$help" '.help[$c] = $h' <<<"$answers")
done < <(jq -r '.flags[].command' "$claims" | sort -u)

printf '%s\n' "$answers" >"$work/answers.json"
rc=0
"$gt" catalog --claims "$claims" --answers "$work/answers.json" >"$work/catalog.tsv" || rc=$?
awk -F'\t' 'NR > 1 { n[$3]++ } END { for (s in n) printf "%s %d\n", s, n[s] }' "$work/catalog.tsv"
say "results in $work/catalog.tsv"
e2e_done=1
exit "$rc"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
