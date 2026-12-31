#!/usr/bin/env bash
# runs the ground-truth suite, which proves each exposure rule against what the real cloud builds, never against setdrift's own tables
# for each case it applies the source manifest on the source cluster, reads what the cloud built, exports and translates it,
# applies each translation on its target, reads what that cloud built, and has gt judge the two facts against the case
#
#   run.sh [--cloud all|aws|azure|gcp] [--phase 1|1b|...] [--case <glob>] [--run <id>] [--dry-run] [--release] [--gcp-credit <dollars>]
#
# --dry-run prints the plan, the skips and the estimate with every capability assumed on, it calls no cloud and no cluster
# a real run bills, so it needs GT_OWNER_OK=1, the owner's go-ahead for this run, and refuses without it before any call
# --release fails on any skip, any run key without a pass or declared loss, a gate that isnt strict or a failed catalog check, as release step 3a asks
#
# the clusters are the standing fixtures, which the suite never creates, scales, stops or deletes
#   aws    sd-aws-fixture-eks in us-east-2, its profile from FIXTURE_AWS_PROFILE, never root, its kubeconfig ~/.kube/sd-aws-fixture-eks
#   azure  setdrift-fixture in setdrift-fixtures-rg, the test's own namespaces and what AKS builds in the node resource group it manages for the cluster only
#   gcp    sd-gcp-fixture-gke in us-central1-a, its project from FIXTURE_GCP_PROJECT
# testclusters.sh up fixture, from PR #507, brings a fixture's nodes up first, a fixture without Ready nodes counts as down and its cases are skipped
# a per-run cluster, like EKS Auto Mode or GKE Autopilot, is used only when GT_KUBECONFIG_<CLOUD>_<CLUSTER> and GT_NAME_<CLOUD>_<CLUSTER> name it,
# like GT_KUBECONFIG_AWS_AUTO_MODE, made and deleted by the caller, otherwise its cases are skipped, aks-standard is refused until it has a sweep
# the 6-way release run makes them with test/e2e/eks-auto.sh, aks.sh and gke.sh held by E2E_HOLD, whose env files set these, see test/e2e/README.md
# a run with an Automatic cluster also runs each case's target run on its cloud's fixture again on it, see Siblings in compare/expand.go,
# and skips one Automatic cant host with the reason, which never fails a release
# a real run starts only on the Studio, E2E_NOT_STUDIO=1 starts one elsewhere with a warning
#
# everything a run makes sits in namespaces sd-gt-<run>-, labeled setdrift.io/e2e-run=<run>, each case's deleted when the case ends
# each source cloud is a lane, GT_LANE_WORKERS cases at once, 3 by default, and each cloud holds GT_MAX_LB_<CLOUD> load balancers of the run at once, 10 by default
# the trap stops every lane first, deletes what is left, sweeps the clouds by their tags, see lib/sweep.sh,
# and confirms the fixture org's findings of the run closed, see lib/findings.sh, a run that touches setdrift-fixture without that check is refused
# the results are in ~/.cache/setdrift-e2e/groundtruth-<run>, results.tsv first
# it runs on the bash 3.2 macOS ships, so no associative arrays or mapfile
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../.." && pwd)
# shellcheck source=../e2e-lib.sh
source "$here/../e2e-lib.sh"
gt_lib=$here/lib
# shellcheck source=lib/kube.sh
source "$gt_lib/kube.sh"
# the probe files set each cloud's names, their probe_ functions are sourced again per call in kube.sh's gt_probe
# shellcheck source=lib/probe-aws.sh
source "$gt_lib/probe-aws.sh"
# shellcheck source=lib/probe-azure.sh
source "$gt_lib/probe-azure.sh"
# shellcheck source=lib/probe-gcp.sh
source "$gt_lib/probe-gcp.sh"
# shellcheck source=lib/sweep.sh
source "$gt_lib/sweep.sh"
# shellcheck source=lib/lanes.sh
source "$gt_lib/lanes.sh"
# shellcheck source=lib/findings.sh
source "$gt_lib/findings.sh"
# every cloud call of the run and its sweep gets a deadline, a gcloud delete waits for its operation, so 600s
e2e_bound_clis 600
# shellcheck source=lib/capture.sh
source "$gt_lib/capture.sh"

cloud=all phase="" glob="" gt_run="" dry=0 release=0 credit=""
# the run's flags and start, which the capture records
gt_args=("$@")
gt_started=$(date +%s)
while (($#)); do
  case $1 in
    --cloud) cloud=$2; shift 2 ;;
    --phase) phase=$2; shift 2 ;;
    --case) glob=$2; shift 2 ;;
    --run) gt_run=$2; shift 2 ;;
    --dry-run) dry=1; shift ;;
    --release) release=1; shift ;;
    --gcp-credit) credit=$2; shift 2 ;;
    *) say "unknown argument $1, see the top of $0"; exit 2 ;;
  esac
done
case $cloud in all | aws | azure | gcp) ;; *) say "the cloud is all, aws, azure or gcp, not $cloud"; exit 2 ;; esac
[[ -n $gt_run ]] || gt_run=$(gt_new_run)
[[ $gt_run =~ ^[a-z0-9]{4,12}$ ]] || { say "REFUSED: the run id $gt_run isnt 4 to 12 lowercase letters and digits"; exit 2; }
workers=${GT_LANE_WORKERS:-3}
[[ $workers =~ ^[1-9]$ ]] || { say "REFUSED: GT_LANE_WORKERS is $workers, it must be 1 to 9"; exit 2; }
for c in aws azure gcp; do gt_slot_cap "$c" >/dev/null || exit 2; done
[[ $gt_gcp_vcpu_cap =~ ^[1-9][0-9]?$ ]] && ((gt_gcp_vcpu_cap <= 32)) || { say "REFUSED: GT_GCP_VCPU_CAP is $gt_gcp_vcpu_cap, it must be 1 to 32"; exit 2; }
# a real run takes the fixtures' locks, files on the host it runs on, so it starts only on the Studio, whose backstop reads them, E2E_NOT_STUDIO=1 overrides
((dry)) || e2e_studio_only "a ground-truth run" || exit 1
# aks-standard has no sweep yet, see unswept in compare/case.go, so a run never reads or applies on one
for v in GT_KUBECONFIG_AZURE_AKS_STANDARD GT_NAME_AZURE_AKS_STANDARD; do
  [[ -z ${!v:-} ]] || { say "REFUSED: $v is set, but aks-standard has no sweep yet, so what Azure builds for it would be left behind"; exit 2; }
done
# a per-run Automatic cluster is named and given together, its name is what the probes read and the sweep picks by
for p in AWS_AUTO_MODE GCP_AUTOPILOT AZURE_AKS_AUTOMATIC; do
  kv=GT_KUBECONFIG_$p nv=GT_NAME_$p
  [[ -z ${!kv:-} && -z ${!nv:-} ]] || [[ -n ${!kv:-} && -n ${!nv:-} ]] || { say "REFUSED: set $kv and $nv together, or neither"; exit 2; }
done
# the AKS Automatic cluster is aks.sh's, in setdrift-e2e-testing-rg with a node resource group of its own, which AKS deletes with it,
# so nothing Azure builds for a case outlives it, any other name is refused
if [[ -n ${GT_NAME_AZURE_AKS_AUTOMATIC:-} && ! $GT_NAME_AZURE_AKS_AUTOMATIC =~ ^sd-azure-auto-[0-9]{14}[0-9a-f]{4}-aks$ ]]; then
  say "REFUSED: GT_NAME_AZURE_AKS_AUTOMATIC is $GT_NAME_AZURE_AKS_AUTOMATIC, not a per-run cluster of aks.sh, sd-azure-auto-<run>-aks"
  exit 2
fi
if [[ -n ${GT_NAME_GCP_AUTOPILOT:-} && ! $GT_NAME_GCP_AUTOPILOT =~ ^(sd-gt-[a-z0-9]+-.+|sd-gcp-auto-[0-9]{10}[0-9a-f]{4}-gke)$ ]]; then
  say "REFUSED: GT_NAME_GCP_AUTOPILOT is $GT_NAME_GCP_AUTOPILOT, not a per-run cluster, sd-gt-<run>- or gke.sh's sd-gcp-auto-<run>-gke"
  exit 2
fi
# every CLI runs without a prompt, a lane has no one to answer it
export CLOUDSDK_CORE_DISABLE_PROMPTS=1 AZURE_CORE_ONLY_SHOW_ERRORS=1 AZURE_CORE_NO_COLOR=1 AZURE_CORE_COLLECT_TELEMETRY=0 AWS_PAGER="" KUBECTL_INTERACTIVE_DELETE=false

# every file the run writes, its logs and facts holding what kubectl and the clouds said, is readable by the user alone
umask 077

# a dry run works in a temporary folder it removes on exit, unless GT_WORK names one to keep
if ((dry)) && [[ -z ${GT_WORK:-} ]]; then
  gt_work=$(mktemp -d "${TMPDIR:-/tmp}/groundtruth-$gt_run.XXXXXX")
  trap 'rm -rf "$gt_work"' EXIT
else
  gt_work=${GT_WORK:-${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/groundtruth-$gt_run}
fi
mkdir -p "$gt_work"
gt_work=$(cd "$gt_work" && pwd -P)
# the marker of a run folder, ../rescrub.sh rewrites only a folder that holds it
: >>"$gt_work/.setdrift-e2e-run"
# what the capture of an earlier harness left raw in any run folder goes first, see lib/capture.sh
gt_cap_old_raw "${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e" || { say "FAILED: couldnt remove what an earlier run left raw in ${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e"; exit 1; }
cases=$here/cases
gt=$gt_work/gt
setdrift=$root/bin/setdrift
say "run $gt_run, its folder $gt_work"

say "building gt"
(cd "$root" && go build -o "$gt" ./test/e2e/groundtruth/compare/cmd/gt)
# the capture's redactor, SetDrift's own redaction, which every captured read goes through, see lib/capture.sh
gt_redact=$gt_work/capture-redact
(cd "$root" && go build -o "$gt_redact" ./test/e2e/capture-redact)
"$gt" validate --cases "$cases"

say "checking the oracle reads nothing of setdrift's tables, and every family has a case or a dated waiver"
gate_strict=${GT_STRICT:-} gate_release=${GT_RELEASE:-}
((release)) && gate_strict=1 gate_release=${GT_RELEASE:?a release run sets GT_RELEASE to the version it tags}
(cd "$root" && GT_STRICT=$gate_strict GT_RELEASE=$gate_release go test -count=1 ./test/e2e/groundtruth/ -run 'TestCompleteness|TestOracle|TestGuard') >"$gt_work/gate.log" 2>&1 ||
  { tail -30 "$gt_work/gate.log" >&2; say "FAILED: the gate, see $gt_work/gate.log"; exit 1; }

plan_args=(--cases "$cases" --run "$gt_run" --cloud "$cloud" --phase "$phase" --case "$glob")
if ((dry)); then
  say "dry run, every capability assumed on, no cloud or cluster is called"
  "$gt" plan "${plan_args[@]}" --assume-all >"$gt_work/plan.jsonl"
  jq -r '"\(.cloud) \(.cluster) \(.case) \(.probe) runs=\((.runs // []) | map(.target + (if .choice then "+" + .choice else "" end)) | join(","))"' "$gt_work/plan.jsonl"
  if [[ -n ${GT_WORK:-} ]]; then say "the plan is in $gt_work/plan.jsonl"; else say "the plan is above, its folder is removed, set GT_WORK to keep it"; fi
  exit 0
fi

# a lane keeps its fixture since testclusters.sh never downs a cluster while a test holds its lock testcluster-<cloud>-fixture,
# it reads the lock again and takes it around down, testclusters-test.sh checks both and CI runs it

# a per-run Auto Mode cluster is swept by its own tag, so its name must be the run's, or eks-auto.sh's per-run one, never the fixture or another cluster
auto=${GT_NAME_AWS_AUTO_MODE:-}
if [[ -n $auto && $auto != sd-gt-$gt_run-* && ! $auto =~ ^setdrift-e2e-auto-[0-9]{10}[0-9a-f]{4}$ ]]; then
  say "REFUSED: GT_NAME_AWS_AUTO_MODE is $auto, a per-run cluster is named sd-gt-$gt_run- or setdrift-e2e-auto-<run>, so the sweep can tell it is the run's"
  exit 1
fi

# gt_upper takes a name and prints it as an environment variable's part, auto-mode as AUTO_MODE
gt_upper() { tr '[:lower:]-' '[:upper:]_' <<<"$1"; }

# gt_kubeconfig takes a cloud and a cluster and prints its kubeconfig file, empty when the run has none for it
gt_kubeconfig() {
  local var
  var=GT_KUBECONFIG_$(gt_upper "$1")_$(gt_upper "$2")
  if [[ -n ${!var:-} ]]; then
    echo "${!var}"
  elif [[ $2 == fixture ]]; then
    case $1 in
      aws) echo "$HOME/.kube/$gt_aws_cluster" ;;
      azure) echo "$HOME/.kube/$gt_az_cluster" ;;
      gcp) echo "$HOME/.kube/$gt_gcp_cluster" ;;
    esac
  fi
}

# gt_fake_ok checks a fake run, fake.sh's, can reach no cloud, each cloud CLI on PATH is fake/cloud.py's and each kubeconfig a cluster on this host
gt_fake_ok() {
  local t c cl kc var server re='^https://(127\.0\.0\.1|localhost)(:[0-9]+)?/?$'
  [[ -z ${GT_OWNER_OK:-} ]] || { say "REFUSED: GT_FAKE=1 and GT_OWNER_OK are both set, a run is fake or real"; return 1; }
  for t in az aws gcloud dig curl; do
    [[ $(type -P "$t") == "$here/fake/bin/$t" ]] || { say "REFUSED: GT_FAKE=1 but $t on PATH is $(type -P "$t" || echo nothing), not $here/fake/bin/$t"; return 1; }
  done
  for c in aws azure gcp; do
    for cl in fixture auto-mode autopilot; do
      kc=$(gt_kubeconfig "$c" "$cl")
      [[ -n $kc ]] || continue
      server=$(kubectl --kubeconfig "$kc" config view --minify -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null) || server=""
      [[ $server =~ $re ]] || { say "REFUSED: GT_FAKE=1 but the $c $cl kubeconfig $kc points at ${server:-nothing}, not a cluster on this host"; return 1; }
    done
    var=GT_KUBECONFIG_$(gt_upper "$c")_FIXTURE
    [[ -n ${!var:-} ]] || { say "REFUSED: GT_FAKE=1 needs $var, never the real fixture's kubeconfig"; return 1; }
  done
}

# a fake run, fake.sh's, calls no cloud, a real run bills them and needs the owner's yes
if [[ ${GT_FAKE:-} == 1 ]]; then
  gt_fake_ok || exit 1
  say "a fake run, no cloud is called, its facts say the harness ran and are never evidence"
else
  [[ ${GT_OWNER_OK:-} == 1 ]] || { say "REFUSED: a real run bills the clouds, set GT_OWNER_OK=1 once the owner has said yes to this run"; exit 1; }
fi

# AWS runs on the fixture's own named profile, never the default chain, and never as the account's root user
if [[ $cloud == all || $cloud == aws ]] && [[ -f $(gt_kubeconfig aws fixture) || -n ${GT_KUBECONFIG_AWS_AUTO_MODE:-} ]]; then
  [[ -n ${FIXTURE_AWS_PROFILE:-} ]] || { say "REFUSED: set FIXTURE_AWS_PROFILE to the fixture's AWS profile"; exit 1; }
  arn=$(gt_aws sts get-caller-identity | jq -r .Arn) || { say "FAILED: couldnt read the AWS identity of profile $FIXTURE_AWS_PROFILE"; exit 1; }
  [[ $arn == *:root ]] && { say "REFUSED: profile $FIXTURE_AWS_PROFILE is the account's root user"; exit 1; }
fi
gt_slots_reset
(cd "$root" && make build >/dev/null)

if ((release)); then
  say "checking setdrift's catalog claims, a release runs them too"
  GT_WORK=$gt_work/catalog "$here/catalog/catalog.sh" --cloud "$cloud" || { say "FAILED: the catalog checks, a release cant go on"; exit 1; }
fi

# the Azure guard reads the fixture through gt_az_kubeconfig, so it is set once here, before gt_az_start reads the fixture's Services
gt_az_kubeconfig=${gt_az_kubeconfig:-$(gt_kubeconfig azure fixture)}

# gt_target_cloud and gt_target_cluster take a translate target, like eks/auto-mode, and print its cloud and the cluster its run applies on
# they follow compare.TargetCloud and compare.TargetCluster, EKS's default variant is Auto Mode
gt_target_cloud() { case $1 in eks*) echo aws ;; aks*) echo azure ;; gke*) echo gcp ;; esac; }
gt_target_cluster() { case $1 in eks | eks/auto-mode) echo auto-mode ;; gke/autopilot) echo autopilot ;; aks/automatic) echo aks-automatic ;; *) echo fixture ;; esac; }

# gt_cluster_up takes a kubeconfig and returns 0 when the cluster has a Ready node, 1 when it has none or theres no kubeconfig,
# and 2 when its nodes cant be read, which is never taken as down
gt_cluster_up() {
  [[ -f $1 ]] || return 1
  local nodes n
  nodes=$(gt_read "the nodes of the cluster of $1" kubectl --kubeconfig "$1" --request-timeout=30s get nodes -o json) || return 2
  n=$(jq '[.items | .[] | select(any(.status.conditions[]; .type == "Ready" and .status == "True"))] | length' <<<"$nodes") || return 2
  ((n > 0))
}

# gt_read_caps reads which clusters are up and what each has into gt_caps and used, failing on a cluster or a capability it cant read
gt_read_caps() {
  local c cl kc up have name nv
  for c in aws azure gcp; do
    for cl in fixture auto-mode autopilot aks-automatic; do
      kc=$(gt_kubeconfig "$c" "$cl")
      [[ -n $kc ]] || continue
      up=0
      gt_cluster_up "$kc" || up=$?
      ((up != 2)) || { say "FAILED: couldnt read whether $c $cl is up, fix or remove $kc"; return 1; }
      ((up == 0)) || continue
      # a per-run cluster is read by its own name, the fixture by the fixture's
      name="" nv=GT_NAME_$(gt_upper "$c")_$(gt_upper "$cl")
      [[ $cl == fixture ]] || name=${!nv:-}
      case $c in
        aws) have=$(gt_aws_caps "$kc" "$name") ;;
        azure) have=$(gt_azure_caps) ;;
        gcp) have=$(gt_gcp_caps) ;;
      esac || { say "FAILED: couldnt read what $c $cl has"; return 1; }
      gt_caps=$(jq -c --arg c "$c" --arg cl "$cl" --argjson h "$have" '.[$c][$cl] = $h' <<<"$gt_caps") || return 1
      used+=("$c|$kc")
    done
  done
}

say "reading which clusters are up and what they have, read-only"
gt_caps='{}'
# used holds cloud|kubeconfig for every cluster that is up, the cleanup deletes the run's namespaces on each
used=()
gt_read_caps || exit 1
printf '%s\n' "$gt_caps" >"$gt_work/caps.json"
say "capabilities $gt_caps"

credit_args=()
[[ -n $credit ]] && credit_args=(--gcp-credit "$credit")
release_args=()
((release)) && release_args=(--release)
"$gt" plan "${plan_args[@]}" --caps "$gt_work/caps.json" ${release_args[@]+"${release_args[@]}"} ${credit_args[@]+"${credit_args[@]}"} >"$gt_work/plan.jsonl"

# the vCPUs free under the GCP trial's cap, read from the running VMs, the fixture's nodes among them, only when a case adds some
gcp_free=0
if jq -es 'any(.[]; (.gcpExtraVCPUs // 0) > 0)' "$gt_work/plan.jsonl" >/dev/null; then
  running=$(gt_gcp_vcpus) || { say "FAILED: couldnt count the GCP project's running vCPUs, the trial's cap cant be kept"; exit 1; }
  gcp_free=$((gt_gcp_vcpu_cap - running))
  say "$running vCPUs run on GCP, $gcp_free are free under the trial's cap of $gt_gcp_vcpu_cap"
fi

# the clouds whose fixture the run applies on, its sources' and its targets', each locked so two runs never race on one, swept and checked at the end
clouds=$(jq -r 'select(.skipped == null or .skipped == "") | .cloud, (.runs // [] | .[].target)' "$gt_work/plan.jsonl" | while read -r t; do
  # the ( before each pattern lets bash 3.2 parse a case inside $(...)
  case $t in (aws | eks*) echo aws ;; (azure | aks*) echo azure ;; (gcp | gke*) echo gcp ;; esac
done | sort -u | tr '\n' ' ')

# checking the fixture org findings check can run for each fixture the run touches, setdrift-fixture always needs it, a release needs it everywhere
for c in $clouds; do
  if ! gt_findings_ready "$c"; then
    if [[ $c == azure ]]; then
      say "REFUSED: the run applies on setdrift-fixture, whose fixture org findings must be confirmed cleared after it, set SETDRIFT_TOKEN and GT_ORG_CLUSTER_AZURE"
      exit 1
    fi
    if ((release)); then
      say "REFUSED: a release run confirms the fixture org findings on every fixture, set SETDRIFT_TOKEN and GT_ORG_CLUSTER_$(gt_upper "$c")"
      exit 1
    fi
  fi
done

# cleanup stops every lane first, deletes the run's namespaces left on every cluster, sweeps the clouds, confirms the fixture org's findings closed,
# and gives the locks back, it runs on every exit, and anything left stops the run for the owner
# it deletes namespaces only once the run held every lock, so a run that stopped at a lock another run holds never deletes that run's namespaces
# a cloud whose cluster's namespaces didnt all go isnt swept, their Services and claims may still own what the cloud made, as fx_cloud_sweep waits
cleanup() {
  local rc=$? u kc c begun ended unclean=" "
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  gt_lanes_stop || { say "FAILED: a lane of run $gt_run wouldnt stop"; rc=1; }
  # everything that could explain a failure is captured before any delete or sweep, see lib/capture.sh, and a capture that fails never stops the cleanup
  if ((locked)); then
    say "capturing run $gt_run in $gt_work/capture before anything is deleted"
    gt_capture_run || say "WARNING: the capture of run $gt_run failed, see $gt_work/capture/manifest.json"
  fi
  # the redactor hides every file it wrote again with every value the run saw, and ends, see lib/capture.sh
  gt_cap_unserve || { say "FAILED: the redactor didnt end cleanly, see $gt_work/redactor.log"; rc=1; }
  rmdir "${gt_sock_dir:-/nonexistent}" 2>/dev/null || true
  # the agent's snapshots from before this show the run's namespaces, so the findings check counts none of them
  begun=$(date +%s)
  if ((locked)); then
    for u in ${used[@]+"${used[@]}"}; do
      c=${u%%|*} kc=${u#*|}
      gt_cleanup_cluster "$kc" "$gt_work/record-$c" || { say "FAILED: the run's namespaces on $kc didnt all go"; rc=1; unclean+="$c "; }
    done
  fi
  # nothing was applied when the run stopped before its lanes, so theres nothing to sweep and no finding to wait for
  if ((applied)); then
    for c in $clouds; do
      if [[ $unclean == *" $c "* ]]; then
        say "SKIPPED: the sweep of $c, namespaces of run $gt_run are still there, the owner sweeps it once they go"
        rc=1
        continue
      fi
      gt_sweep "$c" || rc=1
    done
    ended=$(date +%s)
    for c in $clouds; do
      gt_findings_check "$c" "$(gt_kubeconfig "$c" fixture)" "$begun" "$ended" || rc=1
    done
  fi
  # each lock goes only while this run still holds it, as e2e_unlock does
  for c in ${gt_locks[@]+"${gt_locks[@]}"}; do
    [[ $(cat "$c/pid" 2>/dev/null || true) == "$$" ]] && rm -rf "$c"
  done
  rm -rf "$gt_work/tmp"
  exit "$rc"
}

gt_locks=()
applied=0
locked=0
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
# the capture's redactor runs as one server for the rest of the run, holding what the run knows in memory alone, see lib/capture.sh,
# its socket in a private folder short enough for a socket's path, the values the run planted read from the descriptor GT_KNOWN_FD names, see fake.sh
gt_sock_dir=$(mktemp -d "${TMPDIR:-/tmp}/gtr.XXXXXX")
((${#gt_sock_dir} < 80)) || { rmdir "$gt_sock_dir"; gt_sock_dir=$(mktemp -d /tmp/gtr.XXXXXX); }
chmod 700 "$gt_sock_dir"
gt_cap_serve "$gt_sock_dir/redact.sock" || { say "FAILED: the capture's redactor didnt start, see $gt_work/redactor.log"; exit 1; }
for c in $clouds; do
  e2e_lock "testcluster-$c-fixture"
  gt_locks+=("$e2e_lock_dir")
done
locked=1
e2e_stay_awake
# listing setdrift-fixture's node resource group before any lane applies anything, so the run leaves it as it found it
# the Azure guard reads the fixture's kubeconfig for every check, set once here so no guard call runs without it
if [[ " $clouds " == *" azure "* ]]; then
  gt_az_kubeconfig=$(gt_kubeconfig azure fixture)
  gt_az_start || exit 1
fi

# gt_profile takes a target and the folder to write in, and prints the target profile it needs, empty when --to is enough
# a variant, or a target on the source's own platform, needs one, translate says so
gt_profile() {
  local t=$1 dir=$2 platform variant region
  case $t in
    eks/standard | eks/auto-mode) platform=eks variant=${t#eks/} region=$gt_aws_region ;;
    gke/autopilot) platform=gke variant=autopilot region=${gt_gcp_zone%-*} ;;
    *) return 0 ;;
  esac
  printf 'apiVersion: setdrift.io/v1alpha1\nkind: TargetProfile\nmetadata:\n  name: sd-gt-%s\ntarget:\n  platform: %s\n  variant: %s\n  region: %s\n' "$variant" "$platform" "$variant" "$region" >"$dir/target-profile.yaml"
  echo "$dir/target-profile.yaml"
}

# gt_error_fact takes the fact file, case, side, run key, cloud, probe and the error, and writes a fact that judges as a failure
gt_error_fact() {
  jq -cn --arg case "$2" --arg side "$3" --arg run "$4" --arg cloud "$5" --arg probe "$6" --arg e "$7" \
    '{case: $case, side: $side, run: $run, cloud: $cloud, probe: $probe, raw: {}, error: $e}' >"$1"
}

# gt_translate takes the case's folder, the run as JSON and the case's translate arguments as JSON, and translates a copy of the export for it
# it makes the run's choices, its decision and the case's answers, with gt choose as each is asked, and translates again, whether translate
# stopped for the choice or finished on a default, so no default decides for the case with nobody choosing
# it prints the translation's folder, failing with why when translate cant finish or never asks one of the choices
gt_translate() {
  local dir=$1 run=$2 args=$3 key target out profile tdir left f o ok made chosen=" " choices n=0
  key=$(jq -r '.case + "@" + .target + (if .choice then "+" + .choice else "" end)' <<<"$run")
  target=$(jq -r .target <<<"$run")
  choices=$(jq -r '([{key: .feature, value: .choice} | select(.key)] + ((.answers // {}) | to_entries))[] | [.key, .value] | @tsv' <<<"$run")
  out=$dir/runs/$(tr '/@+' '---' <<<"$key")
  rm -rf "$out"
  mkdir -p "$out"
  cp -R "$dir/export" "$out/export"
  local flags=()
  profile=$(gt_profile "$target" "$out")
  if [[ -n $profile ]]; then flags=(--target-profile "$profile"); else flags=(--to "${target%%/*}"); fi
  while read -r a; do [[ -n $a ]] && flags+=("$a"); done < <(jq -r '.[]' <<<"$args")
  : >"$out/translate.log"
  # each round makes the choices translate asks for the first time, a choice can bring the next decision, so it goes on until a round makes none
  while :; do
    ok=1 made=0 n=$((n + 1))
    "$setdrift" translate "$out/export" "${flags[@]}" >>"$out/translate.log" 2>&1 || ok=0
    tdir=$(find "$out"/export/clusters -mindepth 3 -maxdepth 3 -path '*/translations/*' -type d | head -1)
    while IFS=$'\t' read -r f o; do
      [[ -n $f && $chosen != *" $f "* && -f $tdir/translate-decisions.yaml ]] || continue
      "$gt" choose --file "$tdir/translate-decisions.yaml" --feature "$f" --option "$o" 2>>"$out/translate.log" || continue
      chosen+="$f " made=1
    done <<<"$choices"
    ((made)) && ((n <= 20)) && continue
    break
  done
  if ((!ok)); then
    [[ -f $tdir/translate-decisions.yaml ]] || { echo "translate failed, $(tail -1 "$out/translate.log")"; return 1; }
    left=$("$gt" pending --file "$tdir/translate-decisions.yaml" | tr '\n' ' ')
    [[ -z $left ]] || { echo "translate asked ${left% }, which the case doesnt answer"; return 1; }
    echo "translate failed with the decisions made, $(tail -1 "$out/translate.log")"
    return 1
  fi
  while IFS=$'\t' read -r f o; do
    [[ -z $f || $chosen == *" $f "* ]] || { echo "translate finished without asking $f with $o"; return 1; }
  done <<<"$choices"
  echo "$tdir"
}

# gt_case takes one plan item as JSON and runs the case, its results in the case's own results file
# it takes a load balancer slot on each cloud it builds on first, and deletes its namespaces and gives the slots back when it ends, however it ends
gt_case() {
  local item=$1 id dir key why slots=()
  id=$(jq -r .case <<<"$item")
  dir=$gt_work/cases/$(tr '/' '-' <<<"$id")
  mkdir -p "$dir"
  : >"$dir/namespaces"
  # recording each skipped run, which covers nothing
  while IFS=$'\t' read -r key why; do
    [[ -n $key ]] && "$gt" skip --case "$id" --key "$key" --why "$why" --out "$dir/results.jsonl"
  done < <(jq -r '(.skippedRuns // {}) | to_entries[] | [.key, .value] | @tsv' <<<"$item")
  why=$(jq -r '.skipped // ""' <<<"$item")
  if [[ -n $why ]]; then
    "$gt" skip --case "$id" --key "" --why "$why" --out "$dir/results.jsonl"
    return 0
  fi
  slots=("$(jq -r .cloud <<<"$item")")
  while read -r key; do [[ -n $key ]] && slots+=("$(gt_target_cloud "$key")"); done < <(jq -r '(.runs // [])[].target' <<<"$item")
  # the vCPUs are taken before the load balancer slots, so a case waiting for one never holds the other's turn
  local vcpus
  vcpus=$(jq -r '.gcpExtraVCPUs // 0' <<<"$item")
  # Autopilot sizes its own nodes, maybe past one node's worth, so its work holds every free vCPU and runs alone on GCP
  if [[ $(jq -r '.gcpAutopilot // false' <<<"$item") == true ]] && ((gcp_free > vcpus)); then vcpus=$gcp_free; fi
  if ((vcpus > 0)) && ! gt_vcpu_take "$id" "$vcpus" "$gcp_free"; then
    "$gt" skip --case "$id" --key "" --why "it needs $vcpus vCPUs on GCP, which didnt come free under the trial's cap, $gcp_free are free with nothing else running" --out "$dir/results.jsonl"
    return 1
  fi
  gt_slots_take "$id" "${slots[@]}" || { gt_vcpu_give "$id"; return 1; }
  local rc=0
  gt_mark "$dir" start
  gt_case_body "$item" "$dir" || rc=$?
  # a case that failed is captured whole before its namespaces go, so its failure can be diagnosed from the capture alone
  # judged is marked only once its capture finished, so a case stopped mid-capture, or whose capture failed, is captured again in the run's cleanup
  local captured=0
  gt_mark "$dir" body "$rc"
  if ((rc != 0)) || jq -es 'any(.[]; .status != "pass" and .status != "skipped" and .status != "declared-loss")' "$dir/results.jsonl" >/dev/null 2>&1; then
    gt_capture_case "$id" "$dir" || { captured=1; say "WARNING: the capture of $id failed, see $gt_work/capture/items.jsonl, the run's cleanup captures it again"; }
  fi
  ((captured != 0)) || gt_mark "$dir" judged "$rc"
  gt_case_end "$id" "$dir" || rc=1
  return "$rc"
}

# gt_case_end takes the case's id and folder, records what the sweep needs of each of the case's namespaces, deletes them and gives the case's slots back
gt_case_end() {
  local id=$1 dir=$2 c kc ns fails=0
  while read -r c kc ns; do
    [[ -n $ns ]] || continue
    gt_record "$kc" "$ns" "$gt_work/record-$c" || fails=1
    gt_ns_delete "$kc" "$ns" || { say "FAILED: namespace $ns of $id didnt go, the cleanup tries again"; fails=1; }
    gt_classes_delete "$kc" "$ns" || { say "FAILED: the StorageClasses of $ns didnt go, the cleanup tries again"; fails=1; }
  done <"$dir/namespaces"
  gt_slots_give "$id"
  gt_vcpu_give "$id"
  ((fails == 0))
}

# gt_export_scope takes a plan item and prints the scope its export takes, -n and the case's namespace, or nothing for the whole cluster
# only a case that reads the cluster's own profile exports the whole cluster: a pr/ case, a components probe or an export file under cluster_profile/,
# since a namespaced export holds none of kube-system's components, every other case keeps to its namespace, and an item it cant read fails
gt_export_scope() {
  local whole ns
  whole=$(jq -r '((.case // "") | startswith("pr/")) or (.probe == "components") or ((.exportFile // "") | startswith("cluster_profile/"))' <<<"$1") || return 1
  case $whole in
    true) return 0 ;;
    false)
      ns=$(jq -r '.namespace // ""' <<<"$1")
      [[ $ns =~ ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]] || return 1
      echo "-n $ns" ;;
    *) return 1 ;;
  esac
}

# gt_case_body takes a plan item and the case's folder, applies the source, probes, exports, translates each run, applies, probes and judges
gt_case_body() {
  local item=$1 dir=$2 id cloud cluster ns manifest object probe tprobe after dl tdl args efile kc key run results
  id=$(jq -r .case <<<"$item")
  cloud=$(jq -r .cloud <<<"$item")
  cluster=$(jq -r .cluster <<<"$item")
  ns=$(jq -r .namespace <<<"$item")
  # the plan gives the manifest under the cases folder, which is already a full path, so only a relative one gets run.sh's folder
  manifest=$(jq -r .manifest <<<"$item")
  [[ $manifest == /* ]] || manifest=$here/$manifest
  object=$(jq -r .object <<<"$item")
  probe=$(jq -r .probe <<<"$item")
  tprobe=$(jq -r .targetProbe <<<"$item")
  after=$(jq -r '.afterExport // false' <<<"$item")
  dl=$(jq -r .deadlineSeconds <<<"$item")
  tdl=$(jq -r .targetDeadlineSeconds <<<"$item")
  args=$(jq -c '.args // []' <<<"$item")
  efile=$(jq -r '.exportFile // ""' <<<"$item")
  results=$dir/results.jsonl
  # the case's start, which the diagnostics read the CSI driver's logs from
  local started
  started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  say "case $id on $cloud $cluster, in $ns"
  kc=$(gt_kubeconfig "$cloud" "$cluster")
  # the cluster-platform probe of a per-run cluster reads that cluster by its name
  local nvar
  nvar=GT_NAME_$(gt_upper "$cloud")_$(gt_upper "$cluster")
  export GT_AWS_PROBE_CLUSTER="" GT_GCP_PROBE_CLUSTER="" GT_AZURE_PROBE_CLUSTER=""
  [[ $cluster == fixture ]] || export "GT_$(gt_upper "$cloud")_PROBE_CLUSTER=${!nvar:-}"
  echo "$cloud $kc $ns" >>"$dir/namespaces"
  # a source that failed, to apply, export or probe, fails the case whatever the targets build, so no probe waits on what was never applied,
  # its first error is kept, and its runs are translated, which costs nothing, but never applied on a target, which bills
  local applied=1 exported=1
  if ! gt_apply "$kc" "$ns" "$manifest" >>"$dir/apply.log" 2>&1; then
    applied=0
    gt_mark "$dir" source-apply 1
    gt_error_fact "$dir/source.json" "$id" source "" "$cloud" "$probe" "applying the source manifest failed, see $dir/apply.log"
  elif [[ $after != true ]]; then
    gt_mark "$dir" source-apply
    gt_probe "$cloud" "$probe" "$kc" "$ns" "$object" "$dl" "$dir/source.json" "$id" source "" "$manifest" || true
    gt_mark "$dir" source-probe
  fi
  local scope
  rm -rf "$dir/export"
  # the scope is one flag and its namespace, or nothing for the whole cluster, so its left unquoted
  # shellcheck disable=SC2086
  if ! scope=$(gt_export_scope "$item"); then
    exported=0
    gt_error_fact "$dir/source.json" "$id" source "" "$cloud" "$probe" "couldnt read the export scope of the plan item"
  # an API server that didnt answer is retried, with the export's folder cleared each try, any other export error fails the case, see e2e_sd
  elif ! e2e_sd e2e_fresh "$dir/export" "$setdrift" export --kubeconfig "$kc" $scope -o "$dir/export" >"$dir/export.log" 2>&1; then
    exported=0
    ((applied == 0)) || gt_error_fact "$dir/source.json" "$id" source "" "$cloud" "$probe" "setdrift export failed, see $dir/export.log"
  elif [[ $after == true ]] && ((applied)); then
    gt_mark "$dir" export
    gt_probe "$cloud" "$probe" "$kc" "$ns" "$object" "$dl" "$dir/source.json" "$id" source "" "$manifest" || true
    gt_mark "$dir" source-probe
  fi
  gt_mark "$dir" export-done "$((1 - exported))"
  local src_ok=1
  jq -e '(.error // "") == ""' "$dir/source.json" >/dev/null 2>&1 || src_ok=0
  if [[ $(jq '(.runs // []) | length' <<<"$item") == 0 ]]; then
    local exp=$dir/export.txt
    : >"$exp"
    if [[ -n $efile ]]; then
      # shellcheck disable=SC2086 # the export file is a glob
      if ((exported)) && ! cat "$dir"/export/clusters/*/$efile >"$exp" 2>>"$dir/export.log"; then
        gt_error_fact "$dir/source.json" "$id" source "" "$cloud" "$probe" "couldnt read the export's $efile, see $dir/export.log"
      fi
    fi
    "$gt" judge --cases "$cases" --run "$gt_run" --case "$id" --source "$dir/source.json" --export "$exp" --out "$results" >&2
    return 0
  fi
  while read -r run; do
    [[ -n $run ]] || continue
    local target tcloud tcluster tkc tns tdir tfact
    key=$(jq -r '.case + "@" + .target + (if .choice then "+" + .choice else "" end)' <<<"$run")
    target=$(jq -r .target <<<"$run")
    tcloud=$(gt_target_cloud "$target")
    tcluster=$(gt_target_cluster "$target")
    tkc=$(gt_kubeconfig "$tcloud" "$tcluster")
    tns=$(jq -r .namespace <<<"$run")
    tfact=$dir/target-$(tr '/@+' '---' <<<"$key").json
    export GT_AWS_PROBE_CLUSTER="" GT_GCP_PROBE_CLUSTER="" GT_AZURE_PROBE_CLUSTER=""
    nvar=GT_NAME_$(gt_upper "$tcloud")_$(gt_upper "$tcluster")
    [[ $tcluster == fixture ]] || export "GT_$(gt_upper "$tcloud")_PROBE_CLUSTER=${!nvar:-}"
    echo "$tcloud $tkc $tns" >>"$dir/namespaces"
    if ((!exported)); then
      tdir=""
      gt_error_fact "$tfact" "$id" target "$key" "$tcloud" "$tprobe" "not translated, the source's export failed"
    elif ! tdir=$(gt_translate "$dir" "$run" "$args"); then
      gt_error_fact "$tfact" "$id" target "$key" "$tcloud" "$tprobe" "$tdir"
    elif ((!src_ok)); then
      gt_error_fact "$tfact" "$id" target "$key" "$tcloud" "$tprobe" "translated but not applied, the source failed, see $dir/source.json"
    elif ! gt_apply_overlay "$tkc" "$tdir" "$ns" "$tns" "$tprobe" >>"$dir/apply.log" 2>&1; then
      gt_error_fact "$tfact" "$id" target "$key" "$tcloud" "$tprobe" "applying the translation failed, see $dir/apply.log"
    else
      gt_mark "$dir" "$key translated-applied"
      gt_probe "$tcloud" "$tprobe" "$tkc" "$tns" "$object" "$tdl" "$tfact" "$id" target "$key" "$manifest" || true
      # the storage-provision probe had the fixture build a disk, so before the judge its diagnostics are kept, the Pod and the claim deleted,
      # and the disk read again, its teardown written into the fact, see gt_az_provision_end in lib/probe-azure.sh
      if [[ $tprobe == storage-provision ]]; then
        gt_az_provision_end "$tkc" "$tns" "$object" "$started" "$tfact" "$tfact.diagnostics" >>"$dir/apply.log" 2>&1 ||
          say "FAILED: the teardown of $object in $tns, see $tfact.diagnostics and $dir/apply.log"
      fi
    fi
    gt_mark "$dir" "$key target-probe"
    local readme=""
    [[ -f $tdir/README.md ]] && readme=$tdir/README.md
    "$gt" judge --cases "$cases" --run "$gt_run" --case "$id" --source "$dir/source.json" --target "$tfact" --key "$key" \
      --readme "$readme" --out "$results" >&2
  done < <(jq -c '.runs[]' <<<"$item")
}

# gt_lane takes a cloud and runs its cases, up to GT_LANE_WORKERS at once, and fails when one of them did
gt_lane() {
  local c=$1 item p fail=0 pids=()
  # the lane's workers stay in the lane's process group, so stopping the lane stops them
  set +m
  while read -r item; do
    [[ -n $item ]] || continue
    gt_workers_wait "$workers"
    gt_case "$item" </dev/null &
    pids+=($!)
  done < <(jq -c --arg c "$c" 'select(.cloud == $c)' "$gt_work/plan.jsonl")
  for p in ${pids[@]+"${pids[@]}"}; do wait "$p" || fail=1; done
  ((fail == 0))
}

# each source cloud is a lane, in a process group of its own, so the cleanup can stop it and everything it started
# a cloud whose cases are all skipped has a lane too, which records the skips
applied=1
for c in $(jq -r .cloud "$gt_work/plan.jsonl" | sort -u); do
  gt_lane_start "$gt_work/lane-$c.log" gt_lane "$c"
done
lane_fail=0
gt_lanes_wait || { lane_fail=1; say "WARNING: a lane failed, see $gt_work/lane-*.log"; }

find "$gt_work/cases" -name results.jsonl -exec cat {} + >"$gt_work/results.jsonl" || { lane_fail=1; say "FAILED: couldnt read the cases' results in $gt_work/cases"; }
report_args=(--cases "$cases" --results "$gt_work/results.jsonl" --tsv "$gt_work/results.tsv" --cloud "$cloud" --phase "$phase" --case "$glob")
"$gt" report "${report_args[@]}" ${release_args[@]+"${release_args[@]}"}
say "results in $gt_work/results.tsv"
((lane_fail == 0)) || exit 1
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
