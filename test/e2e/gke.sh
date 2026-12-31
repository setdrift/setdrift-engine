#!/usr/bin/env bash
# runs the GKE e2e, creating a two-node zonal GKE Standard cluster, or a GKE Autopilot one, and running the shared checks in cloud-run.sh
# it deletes the cluster when the run ends, however it ends, passed, failed, or stopped with ctrl-c
# the reaper of the guardrails in guardrails/gcp is only a backstop for a run that crashed before it could clean up
#
#   gke.sh            create, test, delete
#
# export runs with --cloud, so the application default credentials of Google must be set with gcloud auth application-default login
#
# GCP_PROJECT is required, the setdrift-e2e project
# ZONE defaults to us-central1-a
# GKE_AUTOPILOT=1 creates a GKE Autopilot cluster instead, sd-gcp-auto-<run>-gke in REGION (us-central1), since Autopilot is regional only
# it has no node count or machine type, Autopilot makes nodes for the pods and bills by their requests, so GKE_MACHINE_TYPE and GKE_NODE_COUNT dont apply
# Dataplane V2 and workload identity are always on there, and its lock is gke-autopilot, so it can run beside a Standard run
# GKE_NETWORK puts an Autopilot cluster in that network on a subnet of its own, sd-gcp-auto-<run>-gke-subnet, GKE_SUBNET_RANGE (10.92.0.0/20) with pods in
# GKE_POD_RANGE (10.96.0.0/14) and Services in GKE_SERVICE_RANGE (10.100.0.0/20), clear of the fixture's, which GKE deletes with the cluster
# GKE_SERVICE_ACCOUNT names the nodes' service account, so the GCP fixture's firewall rules for its nodes reach them too
# the ground-truth suite reads one project, the GCP fixture's, so a 6-way run makes Autopilot there, sd-gcp-fixture-<id> with GKE_NETWORK=sd-gcp-fixture-vpc
# E2E_HOLD holds an Autopilot cluster for a ground-truth run after the checks, see e2e_hold in cloud-run.sh
# GKE_MACHINE_TYPE defaults to e2-standard-2, 2 vCPUs and 8 GiB, and GKE_NODE_COUNT to 2, the shape every cloud uses
# GKE_DATAPLANE_V2=1 creates the cluster with Dataplane V2, which enforces NetworkPolicy
# GKE_VERSION defaults to the minor 1.36, E2E_SKIP_PREFLIGHT=1 skips preflight.sh, for a run nested in matrix.sh
# E2E_STEPS names a file of steps to run instead of the shared checks, see translate.sh
# E2E_AGENT=1 also runs the agent step in agent.sh first, with E2E_AGENT_INGEST naming the stand-in ingest's directory
# the free tier of GKE covers the management fee of one zonal cluster
set -euo pipefail

# reading the settings and naming the cluster and its kubeconfig context for this run
# the cluster name holds the run's id, so a run never meets, or deletes, the cluster of another
here=$(cd "$(dirname "$0")" && pwd)
project=${GCP_PROJECT:?set GCP_PROJECT to the setdrift-e2e project id}
zone=${ZONE:-us-central1-a}
autopilot=${GKE_AUTOPILOT:-}
[[ -z $autopilot || $autopilot == 1 ]] || { echo "GKE_AUTOPILOT is 1 or unset, not $autopilot" >&2; exit 2; }
machine=${GKE_MACHINE_TYPE:-e2-standard-2}
nodes=${GKE_NODE_COUNT:-2}
version=${GKE_VERSION:-1.36}
run=$(date -u +%m%d%H%M%S)$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')
name=setdrift-e2e-gke-$run
# where the cluster is, a zone for Standard and a region for Autopilot, every gcloud call on the cluster names it with loc
loc=(--zone "$zone")
where=$zone
kind=gke
if [[ -n $autopilot ]]; then
  # the naming schema of the owner, sd-<platform>-<purpose>-<resource_type>, with the run's id in the purpose so runs never meet
  name=sd-gcp-auto-$run-gke
  where=${REGION:-us-central1}
  loc=(--region "$where")
  kind="gke-autopilot"
  nodes=0
fi
context=gke_${project}_${where}_${name}
cloud=gcp
distribution=gke
account=$project
# sourcing cloud-run.sh for say, check, field and cloud_run, with e2e-lib.sh for retry, the gates and teardown
# shellcheck source=cloud-run.sh
source "$here/cloud-run.sh"
# shellcheck source=agent.sh
[[ -z ${E2E_AGENT:-} ]] || source "$here/agent.sh"
e2e_ctx=$context
# a deadline on every cloud call, an hour at most, which a create fits in, before the first one, the gcloud info below
e2e_bound_clis 3600

# checking if the project is a SetDrift test project, its id holding setdrift or the GCP fixture's sd-gcp-fixture-, if not the run stops before creating anything
[[ $project == *setdrift* || $project == sd-gcp-fixture-* ]] || { say "the project is not a SetDrift test project"; exit 1; }
net=()
subnet=""
if [[ -n ${GKE_NETWORK:-} ]]; then
  [[ -n $autopilot ]] || { say "GKE_NETWORK applies to Autopilot only, a Standard run uses the project's default network"; exit 1; }
  subnet=$name-subnet
  net=(--network "$GKE_NETWORK" --create-subnetwork "name=$subnet,range=${GKE_SUBNET_RANGE:-10.92.0.0/20}"
    --cluster-ipv4-cidr "${GKE_POD_RANGE:-10.96.0.0/14}" --services-ipv4-cidr "${GKE_SERVICE_RANGE:-10.100.0.0/20}")
fi
[[ -z ${GKE_SERVICE_ACCOUNT:-} ]] || net+=(--service-account "$GKE_SERVICE_ACCOUNT")
# kubectl and setdrift sign in to GKE through gke-gcloud-auth-plugin, found on PATH
# checking if its missing from PATH, if so the bin folder of the SDK is added, where a Homebrew install keeps it
if ! command -v gke-gcloud-auth-plugin >/dev/null; then
  PATH=$(gcloud info --format='value(installation.sdk_root)')/bin:$PATH
  export PATH
fi
# checking if the plugin is still missing, if so the run stops with how to install it
command -v gke-gcloud-auth-plugin >/dev/null || { say "install the GKE auth plugin: gcloud components install gke-gcloud-auth-plugin"; exit 1; }

# invoking preflight.sh, which checks tools, the build, the logins, the trial's vCPU cap, quota and leftovers for free, its defined in test/e2e/preflight.sh
[[ -n ${E2E_SKIP_PREFLIGHT:-} ]] || "$here/preflight.sh" gke
# what the run and its cleanup call, checked even when the preflight is skipped
e2e_tools_ready gcloud jq kubectl helm || exit 1
e2e_hold_ready
e2e_lock "$kind"
# claiming the cluster for the backstop with a heartbeat, so a held one isnt reported while the run lives, and a crashed run's is
e2e_claim "$run" gcp "$name"
e2e_stay_awake
e2e_keep_dir "$kind"
say "run $run, its folder is $e2e_keep"

# enabling the Compute Engine API GKE needs besides its own, a no-op after the first time
retry gcloud 300 -- gcloud services enable compute.googleapis.com container.googleapis.com --project "$project" >/dev/null
# invoking e2e_build and e2e_fetch_inputs before the cluster exists, so a broken build or a failed download costs nothing, theyre defined in cloud-run.sh and e2e-lib.sh
e2e_build
e2e_fetch_inputs

# cluster_ops prints the operations still running on the cluster of the run, GKE refuses a delete while one runs
cluster_ops() {
  gcloud container operations list --project "$project" "${loc[@]}" \
    --filter="status=RUNNING AND targetLink~/clusters/$name\$" --format='value(name)' 2>/dev/null
}
# cluster_quiet succeeds when no operation runs on the cluster, a failed read isnt quiet
cluster_quiet() {
  local ops
  ops=$(cluster_ops) || return 1
  [[ -z $ops ]]
}
# cluster_gone succeeds when GKE says the cluster of the run doesnt exist, in its own project and zone, a failed read isnt gone
cluster_gone() {
  local err
  err=$(gcloud container clusters describe "$name" --project "$project" "${loc[@]}" --format='value(name)' 2>&1 >/dev/null) && return 1
  grep -qE "$(e2e_gcp_gone_of "$project" "$where" "clusters/$name")" <<<"$err"
}
# disk_label is the cluster-id-gke-io label GKE puts on the disks the cluster's claims make, the base32 of the cluster's id, set after create
disk_label=""
# run_disks prints the disks with the cluster's label as zone/name, never another cluster's, nothing before the label is known
# an Autopilot cluster's disks can be in any zone of its region, so the zone comes from each disk
run_disks() {
  [[ -n $disk_label ]] || return 0
  e2e_read '' gcloud compute disks list --project "$project" --filter="labels.cluster-id-gke-io=$disk_label" --format='value(zone.basename(),name)' |
    awk 'NF == 2 {print $1 "/" $2}'
}
# disk_gone takes a disk as zone/name and succeeds when GKE says it doesnt exist, in the run's project and that zone
disk_gone() {
  local err
  err=$(gcloud compute disks describe "${1#*/}" --project "$project" --zone "${1%%/*}" --format='value(name)' 2>&1 >/dev/null) && return 1
  grep -qE "$(e2e_gcp_gone_of "$project" "${1%%/*}" "disks/${1#*/}")" <<<"$err"
}
# diag_cloud prints the GKE view of the cluster and its operations, for diag_dump
diag_cloud() {
  gcloud container clusters describe "$name" --project "$project" "${loc[@]}" \
    --format='yaml(status,statusMessage,currentMasterVersion,currentNodeCount,nodePools[].config.machineType,nodePools[].status,conditions)'
  gcloud container operations list --project "$project" "${loc[@]}" --filter="targetLink~/clusters/$name\$" \
    --format='table(name,operationType,status,startTime,endTime,statusMessage)'
}

# recording when the run started
started=$(date +%s)
created=""
# set once the footprint begins, so cleanup ends it only then
footprint_ready=""
# cleanup takes the exit status of the run, deletes the cluster, the disks of its claims and the test identity, then exits with that status
# it writes diagnostics when a phase failed, keeps a cluster that showed ready up 15 minutes, snapshots it and drains its claims and load balancers before deleting
# it runs however the run ends, so a failure or ctrl-c still leaves no cluster running, and every delete error shows
cleanup() {
  local rc=$? disks labeled left="" tries=0 lb_ips
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  e2e_unhold
  # checking if the agent step ran, if so its port-forward stops and its Artifact Registry repository is deleted
  if declare -F agent_cleanup >/dev/null; then
    agent_cleanup || left="$left"$'\n'"Artifact Registry repository $agent_repo"
  fi
  # checking if the steps made something of their own, like split-steps.sh's registry, if so it's deleted
  if declare -F steps_cleanup >/dev/null; then steps_cleanup || left="$left"$'\n'"what the steps of $E2E_STEPS made, see the warnings above"; fi
  # checking if a phase failed on a live cluster, if so its diagnostics are written before anything changes
  if ((rc != 0)) && [[ -n ${e2e_phase:-} ]]; then diag_dump "$e2e_phase"; fi
  # checking if the footprint began, if so its measured before the minimum uptime and teardown, and a budget breach fails a run that passed
  if [[ -n $footprint_ready ]]; then footprint_end || { ((rc != 0)) || rc=1; }; fi
  # checking if the cluster was asked for, if so it gets its minimum uptime, snapshot and drain, then is deleted
  if [[ -n $created ]]; then
    e2e_min_uptime
    e2e_snapshot
    # the disks the claims made, named while the cluster can still say which, for the sweep after the delete
    disks=$(kubectl --context "$context" --request-timeout=20s get pv -o jsonpath='{range .items[*]}{.spec.csi.volumeHandle}{"\n"}{end}' 2>/dev/null | sed -n 's#^projects/[^/]*/zones/\([^/]*\)/disks/#\1/#p' || true)
    # the addresses of the run's LoadBalancer Services, read before the drain deletes them, so a shared project's check names only the run's rules
    # a cluster that never showed ready made no Service, one that did and cant be read leaves the run's external rules unknown, so the run fails
    lb_ips=""
    if [[ -n $subnet && -n ${e2e_ready_at:-} ]]; then
      lb_ips=$(kubectl --context "$context" --request-timeout=20s get services -A -o json 2>/dev/null |
        jq -r '.items[] | select(.spec.type == "LoadBalancer") | .status.loadBalancer.ingress[]?.ip // empty') ||
        left="$left"$'\n'"the external forwarding rules of $name, its Services couldn't be read before the drain"
    fi
    e2e_drain_skipped=""
    [[ -n ${e2e_ready_at:-} ]] && e2e_drain "$context"
    # checking if the drain couldnt reach the cluster and the disks' label isnt known, if so the sweep below cant find the claims' disks, so the run fails
    [[ -z $e2e_drain_skipped || -n $disk_label ]] ||
      left="$left"$'\n'"the claims' disks of $name, it wasn't drained and its cluster-id-gke-io label isn't known"
    say "deleting cluster $name"
    # waiting out an operation still running on it, like a create cut short or a repair, since GKE refuses a delete meanwhile
    e2e_wait_until 900 "the cluster's running operations ending" cluster_quiet || say "an operation still runs on $name, deleting anyway"
    until cluster_gone || ((tries >= 3)); do
      tries=$((tries + 1))
      retry gcloud 600 -- gcloud container clusters delete "$name" --project "$project" "${loc[@]}" --quiet >/dev/null ||
        { say "delete of $name failed (try $tries of 3), again in 60s"; sleep 60; }
    done
    cluster_gone || left="$left"$'\n'"cluster $name"
    # the subnet GKE made for the cluster goes with it, checked by its own name, and deleted here only when its left after the cluster is gone
    if [[ -n $subnet ]] && cluster_gone && gcloud compute networks subnets describe "$subnet" --project "$project" --region "$where" --format='value(name)' >/dev/null 2>&1; then
      retry gcloud 300 -- gcloud compute networks subnets delete "$subnet" --project "$project" --region "$where" --quiet >/dev/null ||
        left="$left"$'\n'"subnet $subnet in $where"
    fi
    # deleting the claim disks the cluster named and any labeled with the run, never another run's
    labeled=$(run_disks) || labeled=""
    disks=$(printf '%s\n%s\n' "$disks" "$labeled" | sort -u | sed '/^$/d')
    if [[ -n $disks ]]; then
      say "deleting the claims' disks: $(echo "$disks" | tr '\n' ' ')"
      while IFS= read -r d; do
        # checking if the drain already deleted the disk, if not its deleted here
        disk_gone "$d" && continue
        retry gcloud 300 -- gcloud compute disks delete "${d#*/}" --project "$project" --zone "${d%%/*}" --quiet >/dev/null ||
          say "WARNING: disk $d was not deleted"
      done <<<"$disks"
    fi
    if ! labeled=$(run_disks); then
      left="$left"$'\n'"disks labeled cluster-id-gke-io=$disk_label, they couldn't be listed"
    elif [[ -n $labeled ]]; then
      left="$left"$'\n'"disks $(tr '\n' ' ' <<<"$labeled")"
    fi
    # the load balancer parts the drain should have removed, made during the run, named here if any are left
    # in the e2e project every rule made since the run started is the run's, in a shared project like the GCP fixture's only the run's own count,
    # those on its own subnet and those holding an address one of its Services had, read before the drain, since ground truth's are there too
    local lb rules
    if ! rules=$(e2e_read '' gcloud compute forwarding-rules list --project "$project" --filter="creationTimestamp>=$(date -u -d "@$started" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -r "$started" +%Y-%m-%dT%H:%M:%SZ)" --format='value(name,IPAddress,subnetwork.basename())'); then
      left="$left"$'\n'"forwarding rules made during the run, they couldn't be listed"
    else
      if [[ -z $subnet ]]; then
        lb=$(awk 'NF {print $1}' <<<"$rules")
      else
        lb=$(awk -v subnet="$subnet" -v ips=" $(tr '\n' ' ' <<<"$lb_ips") " 'NF && ($3 == subnet || index(ips, " " $2 " ")) {print $1}' <<<"$rules")
      fi
      [[ -z $lb ]] || left="$left"$'\n'"forwarding rules $(tr '\n' ' ' <<<"$lb")"
    fi
  fi
  # the project bindings and Google service account of the test identity outlive the cluster, so theyre removed here
  # checking if before_export made a test identity, if so its bindings and account are removed, each error shown
  if [[ -n ${gsa:-} ]]; then
    say "removing the test identity $gsa and its project bindings"
    retry gcloud 300 -- gcloud projects remove-iam-policy-binding "$project" --member "serviceAccount:$gsa" --role roles/logging.logWriter --condition None --quiet >/dev/null ||
      say "WARNING: the project binding of $gsa was not removed"
    if [[ -n ${direct:-} ]]; then
      retry gcloud 300 -- gcloud projects remove-iam-policy-binding "$project" --member "$direct" --role roles/logging.logWriter --condition None --quiet >/dev/null ||
        say "WARNING: the direct project binding was not removed"
    fi
    retry gcloud 300 -- gcloud iam service-accounts delete "$gsa" --project "$project" --quiet >/dev/null || say "WARNING: deleting $gsa failed"
    # checking if the account still shows once IAM has had a minute to take the delete, if so its named as left
    e2e_wait_until 60 "$gsa gone" gsa_gone || left="$left"$'\n'"service account $gsa"
  fi
  # checking if anything of the run is left, if so the run warns with it and fails
  if [[ -n ${left//[[:space:]]/} ]]; then
    say "WARNING: still left from run $run, delete it:"
    printf '%s\n' "$left" | sed '/^$/d; s/^/    /' >&2
    ((rc != 0)) || rc=1
  else
    say "deleted; nothing of run $run is left"
  fi
  say "the run took $(( ($(date +%s) - started) / 60 )) minutes, its folder is $e2e_keep"
  e2e_unclaim
  e2e_unlock
  rm -rf "$work"
  exit "$rc"
}
# gsa_gone succeeds when IAM no longer lists the test account
gsa_gone() {
  local out
  out=$(e2e_read '' gcloud iam service-accounts list --project "$project" --format='value(email)') || return 1
  ! grep -qx "$gsa" <<<"$out"
}
# running cleanup on exit, ctrl-c or termination
e2e_traps cleanup
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig

# checking if the agent step is on, if so its images are built and pushed before the cluster is made, so a broken build costs nothing
if [[ -n ${E2E_AGENT:-} ]]; then
  agent_images
fi

# a failed create isnt retried, stockout and quota dont pass on a second try, and cleanup deletes the half-made cluster
created=1
if [[ -n $autopilot ]]; then
  say "creating GKE Autopilot cluster $name in $where, Kubernetes $version, labeled for the reaper as a backstop"
  # Autopilot makes its nodes for the pods, and has Dataplane V2 and the workload pool on by default
  # its ttl is 2 hours, since its first nodes come with the first pods and the run takes longer than on Standard, with a hold the hold and 2 hours
  phase create gcloud container clusters create-auto "$name" --project "$project" "${loc[@]}" ${net[@]+"${net[@]}"} \
    --cluster-version "$version" --release-channel regular \
    --labels "setdrift-e2e=true,ttl-hours=$(e2e_ttl_hours 2),setdrift-e2e-run=$run,sd-platform=gcp,sd-purpose=auto" --quiet >/dev/null
else
  say "creating GKE cluster $name: zonal Standard, Kubernetes $version, $nodes $machine nodes on pd-balanced, labeled for the reaper as a backstop"
  # creating the cluster with the same node shape as every other cloud, the labels the reaper and the disk sweep read, and the workload pool before_export uses
  phase create gcloud container clusters create "$name" --project "$project" "${loc[@]}" \
    --num-nodes "$nodes" --machine-type "$machine" --disk-size 30 --disk-type pd-balanced \
    --cluster-version "$version" --release-channel regular ${GKE_DATAPLANE_V2:+--enable-dataplane-v2} \
    --labels "setdrift-e2e=true,ttl-hours=1,setdrift-e2e-run=$run" --workload-pool "$project.svc.id.goog" --quiet >/dev/null
fi
# reading the cluster's id, whose base32 GKE puts on the disks of its claims as cluster-id-gke-io, so the sweep finds only this cluster's disks
disk_label=$(retry gcloud 300 -- gcloud container clusters describe "$name" --project "$project" "${loc[@]}" --format='value(id)' |
  python3 -I -c 'import base64,sys; print(base64.b32encode(bytes.fromhex(sys.stdin.read().strip())).decode().lower().rstrip("="))')
# a maintenance exclusion stops upgrades for a day, since a zonal control plane goes away while it upgrades, create has no flag for it
# Autopilot's regional control plane stays up while it upgrades, so there the exclusion only keeps nodes steady, and a refusal is a warning
exclusion_end=$(date -u -d '+1 day' +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -v+1d +%Y-%m-%dT%H:%M:%SZ)
# add_exclusion adds the exclusion e2e-run to the cluster, no upgrades until exclusion_end
add_exclusion() {
  gcloud container clusters update "$name" --project "$project" "${loc[@]}" \
    --add-maintenance-exclusion-name e2e-run --add-maintenance-exclusion-start "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    --add-maintenance-exclusion-end "$exclusion_end" --add-maintenance-exclusion-scope no_upgrades --quiet >/dev/null
}
if [[ -n $autopilot ]]; then
  retry gcloud 600 -- add_exclusion || say "WARNING: Autopilot refused the maintenance exclusion, an upgrade during the run shows in the diagnostics"
else
  retry gcloud 600 -- add_exclusion
fi

# writing the credentials into the kubeconfig of the run
retry gcloud 300 -- gcloud container clusters get-credentials "$name" --project "$project" "${loc[@]}" >/dev/null
phase ready gate_cluster_ready "$context" "$nodes"
# measuring SetDrift's footprint from here to the end of the run, see footprint.sh
# set first, so a begin stopped partway still gets its end, which passes with no footprint and stops any sampler it started
footprint_ready=1
footprint_begin

# running export with --cloud, which reads with the application default credentials of Google and finds the cluster from the context, so it needs no other flags
export_flags=(--cloud)
# the test identity before_export makes, empty until then so cleanup can tell if theres one to remove
gsa=""
direct=""

# grants_visible succeeds when IAM shows both the workload identity binding on the account and the two project bindings, which export --cloud reads
grants_visible() {
  local policy
  policy=$(gcloud iam service-accounts get-iam-policy "$gsa" --project "$project" --format=json 2>/dev/null) || return 1
  grep -q "$project.svc.id.goog\[sd-identity/orders\]" <<<"$policy" || return 1
  policy=$(gcloud projects get-iam-policy "$project" --format=json 2>/dev/null) || return 1
  grep -q "serviceAccount:$gsa" <<<"$policy" && grep -qF "$direct" <<<"$policy"
}

# bind_workload_identity lets the ServiceAccount orders act as the test account
bind_workload_identity() {
  gcloud iam service-accounts add-iam-policy-binding "$gsa" --project "$project" \
    --role roles/iam.workloadIdentityUser --member "serviceAccount:$project.svc.id.goog[sd-identity/orders]" --quiet >/dev/null
}

# before_export takes the project of the run and makes what --cloud reads about workload identity, removed by the cleanup above
# it makes a Google service account the ServiceAccount orders may act as, with a role on the project, and grants a role to the ServiceAccount cart directly
# every step is repeatable, and it waits until IAM shows the grants, since reads lag writes
before_export() {
  local id number
  id=sd-e2e-$(date +%H%M%S)
  gsa=$id@$project.iam.gserviceaccount.com
  number=$(retry gcloud 300 -- gcloud projects describe "$project" --format 'value(projectNumber)')
  direct=principal://iam.googleapis.com/projects/$number/locations/global/workloadIdentityPools/$project.svc.id.goog/subject/ns/sd-identity/sa/cart
  say "creating Google service account $id with a workload identity binding and project roles"
  # checking if the account exists, if not its made
  gcloud iam service-accounts describe "$gsa" --project "$project" >/dev/null 2>&1 ||
    retry gcloud 300 -- gcloud iam service-accounts create "$id" --project "$project" --display-name "setdrift e2e, deleted after the run" >/dev/null
  # a new account takes a while to show to IAM, which answers NOT_FOUND meanwhile, so the binding is polled for up to 3 minutes
  e2e_wait_until 180 "the new account visible to IAM" bind_workload_identity
  retry gcloud 300 -- gcloud projects add-iam-policy-binding "$project" --member "serviceAccount:$gsa" --role roles/logging.logWriter --condition None --quiet >/dev/null
  retry gcloud 300 -- gcloud projects add-iam-policy-binding "$project" --member "$direct" --role roles/logging.logWriter --condition None --quiet >/dev/null
  e2e_wait_until 300 "the grants visible to IAM reads" grants_visible
  kc apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Namespace
metadata:
  name: sd-identity
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: sd-identity
  annotations:
    iam.gke.io/gcp-service-account: "$gsa"
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: cart
  namespace: sd-identity
YAML
}

# cloud_checks takes the snapshot through field and checks what --cloud read from Google Cloud and the GKE playbook it wrote, so a regression in either fails the run
cloud_checks() {
  # the account of the test, picked by email, since the placeholder account of the shared fixtures sorts before it
  local g='d["inventory"]["gcp"]' ga="[x for x in d[\"inventory\"][\"gcp\"][\"googleServiceAccounts\"] if x[\"email\"] == \"$gsa\"][0]" gke
  check "--cloud read the GKE cluster" test "$(field "$g[\"clusterName\"]")" = "$name"
  # checking if the run is on Autopilot, if so the inventory must say so, on Standard it must not
  local ap=False
  [[ -z $autopilot ]] || ap=True
  check "--cloud read autopilot as $ap" test "$(field "$g.get(\"autopilot\", False)")" = "$ap"
  check "--cloud read the workload pool" test "$(field "$g[\"workloadPool\"]")" = "$project.svc.id.goog"
  # the shared fixtures give sd-apps/reports a placeholder account, which --cloud rightly says it can't read
  # checking if Google answers NOT_FOUND or, since December 2026, PERMISSION_DENIED "(or it may not exist)"
  check "--cloud said the placeholder account can't be read" test "$(field "len([e for e in $g.get(\"errors\", []) if \"reports@iam.gserviceaccount.com\" in e and (\"NOT_FOUND\" in e or \"may not exist\" in e)])")" = 1
  check "--cloud read no other errors" test "$(field "len([e for e in $g.get(\"errors\", []) if \"reports@iam.gserviceaccount.com\" not in e])")" = 0
  check "--cloud found the account the ServiceAccount names" test "$(field "$ga[\"serviceAccounts\"][0]")" = sd-identity/orders
  check "--cloud read who may act as it" test "$(field "$ga[\"workloadIdentityUsers\"][0]")" = sd-identity/orders
  check "--cloud read its project role" test "$(field "$ga[\"projectRoles\"][0]")" = roles/logging.logWriter
  check "--cloud read the direct grant" test "$(field "[x[\"serviceAccount\"] for x in $g[\"directGrants\"]]")" = "['sd-identity/cart']"
  gke=$(first_of "$work/export/clusters/*/platform/gcp/gke")/RESTORE.md
  check "the GKE playbook binds the new pool" grep -q "gcloud iam service-accounts add-iam-policy-binding $gsa --role roles/iam.workloadIdentityUser" "$gke"
}

# checking if the agent step is on, if so it runs on the fresh cluster first, its failed checks count toward the run's
if [[ -n ${E2E_AGENT:-} ]]; then
  agent_run || true
fi

# checking if steps were given in place of the shared checks (E2E_STEPS, see translate.sh), if so theyre run, the cleanup above deletes the cluster either way
if [[ -n ${E2E_STEPS:-} ]]; then
  # shellcheck source=/dev/null
  source "$E2E_STEPS"
  steps_run
else
  # cloud_run runs as a plain command, so set -e stays on inside it and a failed phase ends the run, and a failed run is never held
  cloud_run
  [[ -z $autopilot ]] || e2e_hold GCP_AUTOPILOT
fi
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
