#!/usr/bin/env bash
# holds the fixture org findings check of a ground-truth run, sourced by run.sh, the same check as PR #507's fx_findings_check for the sd-gt- namespaces
# a fixture is enrolled in the SetDrift fixture org, so what a run made shows there as findings, which must close once the run is cleaned up
# after the cleanup it waits for the fixture's agent to send its snapshot of the cleaned cluster, then for every finding in a namespace of the run to close
#
# SETDRIFT_TOKEN is a read-only findings API token of the fixture org, sent in a header read from stdin, so its never in an argument or a log
# GT_ORG_CLUSTER_AZURE, GT_ORG_CLUSTER_AWS and GT_ORG_CLUSTER_GCP are each fixture's cluster name in the org, azure-fixture by default on Azure
# setdrift-fixture must have the check, so run.sh refuses a run that touches it without them, the AWS and GCP fixtures have it when theyre set
# GT_FINDINGS_SECONDS is the whole check's one deadline per fixture, 1800 by default
#
# the caller sets gt_run and defines say and e2e_wait_until, as e2e-lib.sh does

# gt_org_cluster takes a cloud and prints its fixture's cluster name in the fixture org, empty when it isnt set
gt_org_cluster() {
  case $1 in
    azure) echo "${GT_ORG_CLUSTER_AZURE:-azure-fixture}" ;;
    aws) echo "${GT_ORG_CLUSTER_AWS:-}" ;;
    gcp) echo "${GT_ORG_CLUSTER_GCP:-}" ;;
  esac
}

# gt_findings_ready takes a cloud and succeeds when its fixture's findings can be checked
gt_findings_ready() {
  local c
  c=$(gt_org_cluster "$1")
  [[ -n ${SETDRIFT_TOKEN:-} && $c =~ ^[a-z0-9][a-z0-9-]{0,62}$ ]]
}

# gt_findings_open takes a cloud and prints each open finding of its fixture in the fixture org that is in a namespace of the run
# the platform's export lists the objects still present unless asked for all, with a present column, setdrift modules/findings/web.go exportCSV and objects
# it fails when the findings cant be downloaded, the answer isnt CSV, its header lacks kind, namespace, name and present, or the export was cut,
# so a page that isnt the export, or a part of it, never passes as clean
gt_findings_open() {
  local cluster dir rc=0
  cluster=$(gt_org_cluster "$1")
  dir=$(mktemp -d)
  printf 'Authorization: Bearer %s\n' "$SETDRIFT_TOKEN" |
    curl -fsS --max-time 60 -H @- -D "$dir/headers" -o "$dir/csv" "${SETDRIFT_API:-https://app.setdrift.io}/api/v1/clusters/$cluster/findings/export.csv" || rc=$?
  if ((rc != 0)); then
    rm -rf "$dir"
    say "couldnt download the findings of $cluster (curl exit $rc)"
    return 1
  fi
  if ! grep -qi '^content-type: *text/csv' "$dir/headers"; then
    rm -rf "$dir"
    say "the findings of $cluster came back as $(grep -i '^content-type:' "$dir/headers" 2>/dev/null | tr -d '\r' || echo 'no content type'), not CSV"
    return 1
  fi
  if grep -qi '^x-export-truncated: *true' "$dir/headers"; then
    rm -rf "$dir"
    say "the findings export of $cluster was cut, so it cant say the run's are closed"
    return 1
  fi
  python3 -I - "$dir/csv" "sd-gt-$gt_run-" <<'PY'
import csv, sys
path, prefix = sys.argv[1], sys.argv[2]
rows = csv.DictReader(open(path, newline=""))
need = {"kind", "namespace", "name", "present"}
if not need.issubset(set(rows.fieldnames or [])):
    sys.stderr.write("the findings export has no %s column\n" % ", ".join(sorted(need - set(rows.fieldnames or []))))
    sys.exit(1)
for row in rows:
    if row["namespace"].startswith(prefix) and row["present"].strip().lower() != "false":
        print("%s %s/%s" % (row["kind"], row["namespace"], row["name"]))
PY
  rc=$?
  rm -rf "$dir"
  return "$rc"
}

# gt_findings_clean takes a cloud and succeeds when none of its fixture's open findings is the run's
gt_findings_clean() {
  local left
  left=$(gt_findings_open "$1") || return 1
  [[ -z $left ]]
}

# gt_findings_check takes a cloud, its fixture's kubeconfig, the time the cleanup began and the time the run's namespaces were gone, and confirms the run's findings there closed
# a fixture whose check isnt set up fails it on Azure, where run.sh has refused already, and is a note elsewhere
gt_findings_check() {
  local cloud=$1 kubeconfig=$2 begun=$3 after=$4 limit=${GT_FINDINGS_SECONDS:-1800} end left wait
  if ! gt_findings_ready "$cloud"; then
    if [[ $cloud == azure ]]; then
      say "FAILED: the fixture org findings check of setdrift-fixture needs SETDRIFT_TOKEN and GT_ORG_CLUSTER_AZURE"
      return 1
    fi
    say "NOTE: no findings check on the $cloud fixture, it needs SETDRIFT_TOKEN and GT_ORG_CLUSTER_$(tr '[:lower:]' '[:upper:]' <<<"$cloud")"
    return 0
  fi
  # one deadline for the whole check, the agent's snapshot of the cleaned cluster and the findings closing, see e2e_agent_wait in e2e-lib.sh
  end=$(($(date +%s) + limit))
  e2e_agent_wait "$end" "$begun" "$after" --kubeconfig "$kubeconfig" || return 1
  # ingest reads a snapshot within moments, polled once a minute, under the token's 10 requests a minute
  until gt_findings_clean "$cloud"; do
    wait=$((end - $(date +%s)))
    if ((wait <= 0)); then
      left=$(gt_findings_open "$cloud" 2>/dev/null || true)
      say "FAILED: findings of run $gt_run still open on the $cloud fixture at the findings check's deadline, ${limit}s after it began:"
      printf '%s\n' "${left:-(the findings could not be read)}" | sed 's/^/    /' >&2
      return 1
    fi
    sleep "$((wait < ${GT_FINDINGS_POLL:-60} ? wait : ${GT_FINDINGS_POLL:-60}))"
  done
  say "ok: no finding of run $gt_run is open on the $cloud fixture"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
