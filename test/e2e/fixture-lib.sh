#!/usr/bin/env bash
# holds what a run on a standing fixture cluster needs, sourced by fixture.sh and testclusters.sh, and tested by fixture-test.sh
# a fixture cluster stays between runs and runs other things too, the agent of the fixture org, acme/shop and on Azure CI runners
# so a run works only in what it makes, and finds that only by its own id, never by a broad name pattern
#   its namespaces are sd-e2e-<run>-<name>, see e2e_ns in e2e-lib.sh
#   every other object it applies carries the label setdrift.io/e2e-run=<run>
#   the cloud resources the cluster makes for it are found by the namespace or service they were made for, which the cloud tags them with
# it refuses to apply over an object that exists without its label, so a run never changes what the fixture runs
#
# the caller sources e2e-lib.sh first, for say, retry, kc and e2e_wait_until, and sets e2e_ctx to the fixture's context

# sourcing footprint-watch.sh for fp_cronjob_left, part of the check that nothing of a run is left
# shellcheck source=footprint-watch.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/footprint-watch.sh"

# the label every object a fixture run applies carries, its value the run's id
fx_label=setdrift.io/e2e-run

# fx_config takes a cloud, azure, aws or gcp, and sets the fixture of that cloud from the FIXTURE_ variables or their defaults
# the defaults are the names the infrastructure repo gives them, an account, subscription id or project id is never one, it comes from the environment
# every value is checked before any call, so none can carry a flag or a second name
fx_config() {
  fx_cloud=$1
  fx_nodes=${FIXTURE_NODES:-${TESTCLUSTERS_STD_NODES:-3}}
  case $fx_cloud in
    azure)
      fx_cluster=${FIXTURE_AZURE_CLUSTER:-setdrift-fixture}
      fx_rg=${FIXTURE_AZURE_RESOURCE_GROUP:-setdrift-fixtures-rg}
      fx_sub=${FIXTURE_AZURE_SUBSCRIPTION:-setdrift-mfs-sub}
      fx_org_cluster=${FIXTURE_ORG_CLUSTER:-azure-fixture}
      # the only Azure fixture there is, any other cluster's node group would pass guard_node_rg_proof too, the platform's included
      [[ $fx_cluster == setdrift-fixture ]] || { say "REFUSED: FIXTURE_AZURE_CLUSTER is $fx_cluster, the Azure fixture is setdrift-fixture"; return 1; }
      [[ $fx_rg == setdrift-fixtures-rg ]] || { say "REFUSED: FIXTURE_AZURE_RESOURCE_GROUP is $fx_rg, the Azure fixture is in setdrift-fixtures-rg"; return 1; }
      [[ $fx_sub =~ ^[A-Za-z0-9._-]{1,64}$ ]] || { say "REFUSED: $fx_sub is not a subscription name or id"; return 1; }
      ;;
    aws)
      fx_cluster=${FIXTURE_AWS_CLUSTER:-sd-aws-fixture-eks}
      fx_pool=${FIXTURE_AWS_NODEGROUP:-sd-aws-fixture-ng}
      fx_region=${FIXTURE_AWS_REGION:-us-east-2}
      # an empty profile leaves the AWS CLI to its own chain, like the environment's keys of a headless run
      fx_profile=${FIXTURE_AWS_PROFILE-setdrift}
      fx_org_cluster=${FIXTURE_ORG_CLUSTER:-}
      [[ $fx_region =~ ^[a-z]{2}(-[a-z]+)+-[0-9]$ ]] || { say "REFUSED: $fx_region is not an AWS region"; return 1; }
      [[ -z $fx_profile || $fx_profile =~ ^[A-Za-z0-9._-]{1,64}$ ]] || { say "REFUSED: $fx_profile is not an AWS profile name"; return 1; }
      ;;
    gcp)
      fx_cluster=${FIXTURE_GCP_CLUSTER:-sd-gcp-fixture-gke}
      fx_pool=${FIXTURE_GCP_POOL:-sd-gcp-fixture-pool}
      fx_zone=${FIXTURE_GCP_ZONE:-us-central1-a}
      fx_project=${FIXTURE_GCP_PROJECT:-${TESTCLUSTERS_GCP_PROJECT:-}}
      fx_org_cluster=${FIXTURE_ORG_CLUSTER:-}
      [[ -n $fx_project ]] || { say "set FIXTURE_GCP_PROJECT to the exact project id of the GCP fixture"; return 1; }
      [[ $fx_project =~ ^[a-z][a-z0-9-]{4,28}[a-z0-9]$ ]] || { say "REFUSED: $fx_project is not a GCP project id"; return 1; }
      [[ $fx_zone =~ ^[a-z]+-[a-z]+[0-9]-[a-z]$ ]] || { say "REFUSED: $fx_zone is not a GCP zone"; return 1; }
      ;;
    *) say "the cloud is azure, aws or gcp, not ${fx_cloud:-none}"; return 1 ;;
  esac
  [[ $fx_cluster =~ ^[a-z0-9][a-z0-9-]{0,62}$ ]] || { say "REFUSED: $fx_cluster is not a cluster name"; return 1; }
  [[ -z ${fx_pool:-} || $fx_pool =~ ^[a-z0-9][a-z0-9-]{0,62}$ ]] || { say "REFUSED: $fx_pool is not a node group or pool name"; return 1; }
  [[ -z $fx_org_cluster || $fx_org_cluster =~ ^[a-z0-9][a-z0-9-]{0,62}$ ]] || { say "REFUSED: $fx_org_cluster is not a cluster name"; return 1; }
  [[ $fx_nodes =~ ^[1-3]$ ]] || { say "REFUSED: FIXTURE_NODES is $fx_nodes, it must be a whole number from 1 to 3"; return 1; }
}

# fx_new_run picks the id of a run and sets E2E_FIXTURE_RUN to it, the time to the minute and 4 random hex digits
# it stays short so sd-e2e-<run>-<name> fits a namespace name, and lower case so it fits every label and tag
fx_new_run() {
  E2E_FIXTURE_RUN=$(date -u +%m%d%H%M)$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')
  export E2E_FIXTURE_RUN
}

# fx_check_run succeeds when E2E_FIXTURE_RUN is a run id, so an empty or odd one never matches what another run made
fx_check_run() {
  [[ ${E2E_FIXTURE_RUN:-} =~ ^[a-z0-9]{6,20}$ ]] || { say "REFUSED: E2E_FIXTURE_RUN '${E2E_FIXTURE_RUN:-}' is not a run id"; return 1; }
}

# fx_prefix prints the start of every namespace of this run
fx_prefix() { echo "sd-e2e-$E2E_FIXTURE_RUN-"; }

# fixture_kubefile prints the kubeconfig testclusters.sh writes for the fixture, its context named for the cluster
fixture_kubefile() { echo "$HOME/.kube/$fx_cluster"; }

# fx_gate gates the fixture before the run's load, as gate_cluster_ready does a fresh cluster, but only reads the cluster
# and runs its DNS probe in a namespace of the run, E2E_PROBE_NS, never in default
fx_gate() {
  local host
  say "gating $e2e_ctx: DNS, API steady, nodes Ready, kube-system available, in-cluster DNS in ${E2E_PROBE_NS:?}"
  host=$(e2e_api_host "$e2e_ctx")
  e2e_wait_until 180 "the API name $host resolving" e2e_resolves "$host"
  e2e_api_steady "$e2e_ctx" 12 600
  e2e_wait_until 600 "the nodes Ready" e2e_nodes_ready "$e2e_ctx" 1
  e2e_wait_until 600 "every kube-system Deployment available" e2e_all_available "$e2e_ctx" kube-system ||
    { say "not available in kube-system: $(e2e_unavailable "$e2e_ctx" kube-system 2>/dev/null | tr '\n' ' ')"; return 1; }
  fx_earlier_runs
  kc create namespace "$E2E_PROBE_NS" --dry-run=client -o yaml | fx_render - | kc apply -f - >/dev/null
  e2e_dns_probe "$e2e_ctx"
  # e2e_ready_at is read by e2e-lib.sh's teardown steps
  # shellcheck disable=SC2034
  e2e_ready_at=$(date +%s)
}

# fx_earlier_runs names each earlier run whose namespaces are still on the fixture, like one stopped by a crash its trap never saw,
# the run leaves them as it found them, since they arent its own, and says how to clean each, it fails only when the namespaces cant be read
fx_earlier_runs() {
  local out ids
  out=$(kc get namespaces -l "$fx_label" -o json) || { say "couldn't list the namespaces of earlier runs on $e2e_ctx"; return 1; }
  ids=$(jq -r --arg l "$fx_label" --arg r "$E2E_FIXTURE_RUN" '[.items[].metadata.labels[$l] // empty | select(. != $r)] | unique | join(" ")' <<<"$out")
  [[ -z $ids ]] && return 0
  say "WARNING: earlier runs left namespaces on $e2e_ctx, this run leaves them as they are: $ids"
  say "    clean each with: E2E_FIXTURE_RUN=<id> test/e2e/testclusters.sh empty ${fx_cloud:-<cloud>} fixture"
}

# fx_render takes a manifest file, - for stdin, and prints it as this run applies it: the fixtures' namespaces renamed and every object labeled
# a fixture's default StorageClass is the owner's, so a StorageClass that would be a default is refused, nothing of the file printed,
# and with FX_STORAGE_CLASS set, a claim or StatefulSet claim template that names no class names that one, the run's own, see fx_eks_storage
# off a fixture run it prints the file as it is
fx_render() {
  if [[ -z ${E2E_FIXTURE_RUN:-} ]]; then
    cat "$1"
    return
  fi
  fx_check_run || return 1
  # renaming only whole names, never one inside a longer name, then labeling offline, so nothing reaches the cluster here
  # kubectl prints the objects as a stream of JSON objects, which are split here into YAML documents, one per object, in their order
  perl -pe 'BEGIN { $r = shift } s/(?<![A-Za-z0-9-])sd-(apps|ssa|imperative|flux|argo|helm|identity)(?![A-Za-z0-9-])/sd-e2e-$r-$1/g' "$E2E_FIXTURE_RUN" "$1" |
    KUBECONFIG=/dev/null kubectl label --local -f - -o json "$fx_label=$E2E_FIXTURE_RUN" --overwrite |
    FX_STORAGE_CLASS=${FX_STORAGE_CLASS:-} python3 -I -c '
import json, os, sys
text, dec, i = sys.stdin.read(), json.JSONDecoder(), 0
sc, out = os.environ.get("FX_STORAGE_CLASS", ""), []
while True:
    while i < len(text) and text[i].isspace():
        i += 1
    if i >= len(text):
        break
    obj, i = dec.raw_decode(text, i)
    for o in obj.get("items", [obj]) if obj.get("kind") == "List" else [obj]:
        ann = (o.get("metadata") or {}).get("annotations") or {}
        if o.get("kind") == "StorageClass" and any(ann.get(k) == "true" for k in ("storageclass.kubernetes.io/is-default-class", "storageclass.beta.kubernetes.io/is-default-class")):
            sys.exit("REFUSED: the StorageClass %s would be a default class of the fixture, which is the owner\x27s" % o["metadata"].get("name"))
        if sc:
            spec = o.get("spec") or {}
            if o.get("kind") == "PersistentVolumeClaim":
                spec.setdefault("storageClassName", sc)
            elif o.get("kind") == "StatefulSet":
                for t in spec.get("volumeClaimTemplates") or []:
                    t.setdefault("spec", {}).setdefault("storageClassName", sc)
        out.append(o)
for o in out:
    print("---")
    print(json.dumps(o))
'
}

# fx_storage_class prints the name of the run's own StorageClass on EKS, which no other run or the fixture has
fx_storage_class() { echo "$(fx_prefix)gp3"; }

# fx_eks_storage takes the EKS storage fixture file and a provisioner, see e2e_eks_ebs_provisioner, and prints it as a fixture run applies it
# the run's StorageClass is named for the run, never a default, so the fixture's default class, or its lack of one, stays as it was,
# and the run's claims name it through FX_STORAGE_CLASS, it carries the run's label, so the record and the cleanup take it with the run
fx_eks_storage() {
  local out
  fx_check_run || return 1
  out=$(KUBECONFIG=/dev/null kubectl label --local -f "$1" -o json "$fx_label=$E2E_FIXTURE_RUN" --overwrite) || return 1
  jq -c --arg n "$(fx_storage_class)" --arg p "$2" '(if .kind == "List" then .items[] else . end) | select(.kind == "StorageClass")
    | .metadata.name = $n | .provisioner = $p | .reclaimPolicy = "Delete"
    | .metadata.annotations = ((.metadata.annotations // {}) | del(.["storageclass.kubernetes.io/is-default-class"], .["storageclass.beta.kubernetes.io/is-default-class"]))' <<<"$out"
}

# fx_foreign takes a rendered manifest file and kubectl flags, like -n argocd, and prints each object in it that exists without this run's label
# a failed read fails, so an object that couldnt be checked is never applied over
fx_foreign() {
  local file=$1 out
  shift
  out=$(kc get -f "$file" "$@" --ignore-not-found -o json) || return 1
  [[ -n $out ]] || return 0
  jq -r --arg l "$fx_label" --arg run "$E2E_FIXTURE_RUN" '(if .items then .items[] else . end)
    | select((.metadata.labels[$l] // "") != $run) | "\(.kind) \(.metadata.namespace // "-")/\(.metadata.name)"' <<<"$out"
}

# fx_apply takes a manifest file and the flags of kubectl apply, and applies it as this run, refusing it when any object in it belongs to someone else
# kubectl flags after -- are given to the check alone, like the -n of a manifest with no namespaces, which the apply flags carry too
# off a fixture run its kubectl apply as before
fx_apply() {
  local file=$1 rendered foreign
  shift
  local flags=() extra=()
  while (($#)); do
    if [[ $1 == -- ]]; then shift; extra=("$@"); break; fi
    flags+=("$1")
    shift
  done
  if [[ -z ${E2E_FIXTURE_RUN:-} ]]; then
    kc apply ${flags[@]+"${flags[@]}"} -f "$file"
    return
  fi
  rendered=$(mktemp)
  fx_render "$file" >"$rendered" || { rm -f "$rendered"; return 1; }
  if ! foreign=$(fx_foreign "$rendered" ${extra[@]+"${extra[@]}"}); then
    rm -f "$rendered"
    say "REFUSED: couldn't check $(basename "$file") against the cluster, nothing of it applied"
    return 1
  fi
  if [[ -n $foreign ]]; then
    rm -f "$rendered"
    say "REFUSED: $(basename "$file") would change objects this run didn't make, nothing of it applied:"
    printf '%s\n' "$foreign" | sed 's/^/    /' >&2
    return 1
  fi
  kc apply ${flags[@]+"${flags[@]}"} -f "$rendered"
  local rc=$?
  rm -f "$rendered"
  return "$rc"
}

# fx_free takes a namespace and CRD names and succeeds when each is missing or carries this run's label
# a tool the fixture runs itself, like the Argo CD of the Azure fixture, isnt free, so a run never installs over it
fx_free() {
  local ns=$1 out crd
  shift
  out=$(kc get namespace "$ns" --ignore-not-found -o jsonpath="{.metadata.labels.setdrift\.io/e2e-run}|{.metadata.name}") || return 1
  [[ -z $out || ${out%%|*} == "$E2E_FIXTURE_RUN" ]] || return 1
  for crd in "$@"; do
    out=$(kc get crd "$crd" --ignore-not-found -o jsonpath="{.metadata.labels.setdrift\.io/e2e-run}|{.metadata.name}") || return 1
    [[ -z $out || ${out%%|*} == "$E2E_FIXTURE_RUN" ]] || return 1
  done
}

# fx_label_live takes a manifest on stdin and labels the live objects it names as this run's, for what Helm made
# it labels only objects Helm just made for this run, in a namespace fx_free found free
fx_label_live() { kc label -f - "$fx_label=$E2E_FIXTURE_RUN" --overwrite >/dev/null; }

# fx_types takes namespaced or cluster and prints every resource type of that scope the cluster lets the caller list and delete
# it fails when the cluster cant list them all, so a type it missed never passes as having nothing of the run
fx_types() {
  local scoped=true out
  [[ $1 == cluster ]] && scoped=false
  out=$(kc api-resources --verbs=list,delete --namespaced="$scoped" -o name) || { say "couldn't list the $1 resource types of $e2e_ctx"; return 1; }
  grep -vE '^events(\.events\.k8s\.io)?$' <<<"$out" | sort -u
}

# fx_namespaces prints this run's namespaces, those named with its prefix and those carrying its label, like an argocd it installed
fx_namespaces() {
  local out
  out=$(kc get namespaces -o json) || return 1
  jq -r --arg p "$(fx_prefix)" --arg l "$fx_label" --arg run "$E2E_FIXTURE_RUN" \
    '.items[] | select((.metadata.name | startswith($p)) or ((.metadata.labels[$l] // "") == $run)) | .metadata.name' <<<"$out"
}

# fx_labeled takes a scope, namespaced or cluster, and prints every object of that scope carrying this run's label, as type namespace/name
# a type that cant be read fails it, so an object of the run is never missed by a failed read
fx_labeled() {
  local t out err types ns=()
  [[ $1 == namespaced ]] && ns=(-A)
  types=$(fx_types "$1") || return 1
  err=$(mktemp)
  for t in $types; do
    # stderr apart, since a deprecation warning there would break the json
    out=$(kubectl --context "$e2e_ctx" --request-timeout=60s get "$t" ${ns[@]+"${ns[@]}"} -l "$fx_label=$E2E_FIXTURE_RUN" -o json 2>"$err") || {
      # a type served by an API thats gone, like a removed aggregated API, has nothing of the run
      grep -qE 'the server could not find the requested resource|no matches for kind' "$err" && continue
      say "couldn't read $t: $(head -1 "$err")"
      rm -f "$err"
      return 1
    }
    jq -r --arg t "$t" '.items[] | "\($t) \(.metadata.namespace // "-")/\(.metadata.name)"' <<<"$out"
  done
  rm -f "$err"
}

# fx_pv_mine is the jq test both fx_record and fx_delete_volumes make of a volume, with $l the run's label, $run the run, $p its prefix,
# $ns its namespaces one per line and $start the time the run started, a volume is the run's when it carries the run's label,
# or a provisioner made it, its pv.kubernetes.io/provisioned-by annotation, for a claim in one of the run's namespaces,
# named pvc-<the claim's uid> as the CSI provisioners name the volume they make for a claim, and made at or after the run's start
# so a volume someone made by hand, like a static one with the Retain policy, or one from before the run, Available and bound since
# to a claim of the run, is never recorded nor deleted, and without a start time no provisioned volume is the run's
fx_pv_mine='def mine: (.spec.claimRef.namespace // "") as $c
  | ((.metadata.labels // {})[$l] // "") == $run
    or (((.metadata.annotations // {})["pv.kubernetes.io/provisioned-by"] // "") != ""
      and $c != "" and (($c | startswith($p)) or any($ns | split("\n")[]; . == $c))
      and (.spec.claimRef.uid // "") != "" and .metadata.name == "pvc-" + .spec.claimRef.uid
      and $start != "" and (.metadata.creationTimestamp // "") >= $start);'

# fx_record takes a file and adds to it what the run made that a cloud sweep or the findings check needs after the cluster forgets it
# each line is ns <name>, svc <namespace>/<name> <uid>, ip <address> of such a Service, pv <name> <namespace>/<claim> <volume handle>
# of a volume that is the run's, obj <type> <name> for a cluster-wide object, or helm <namespace> <release>, which fx_helm_uninstall adds,
# and start <time>, which fx_record_start adds before the run makes anything
# its called before the cleanup deletes anything, and again during it, so what a run made late is in it too
fx_record() {
  local file=$1 nss svcs pvs n
  rm -f "$file.new"
  nss=$(fx_namespaces) || return 1
  {
    for n in $nss; do echo "ns $n"; done
    svcs=$(kc get services -A -o json) || return 1
    jq -r --arg ns "$nss" '($ns | split("\n")) as $mine | .items[] | select(.spec.type == "LoadBalancer" and (.metadata.namespace as $n | any($mine[]; . == $n)))
      | "svc \(.metadata.namespace)/\(.metadata.name) \(.metadata.uid)", ((.status.loadBalancer.ingress // [])[] | .ip // empty | "ip \(.)")' <<<"$svcs"
    pvs=$(kc get pv -o json) || return 1
    # only a volume that is the run's, see fx_pv_mine, since the cloud sweep deletes the disk of each one recorded
    jq -r --arg l "$fx_label" --arg run "$E2E_FIXTURE_RUN" --arg p "$(fx_prefix)" --arg ns "$nss" --arg start "$(fx_run_start "$file")" "$fx_pv_mine"'
      ($ns | split("\n")) as $mine | .items[] | select(.spec.claimRef.namespace as $n | $n != null and any($mine[]; . == $n)) | select(mine)
      | "pv \(.metadata.name) \(.spec.claimRef.namespace)/\(.spec.claimRef.name) \(.spec.csi.volumeHandle // .spec.azureDisk.diskURI // .spec.awsElasticBlockStore.volumeID // .spec.gcePersistentDisk.pdName // "-")"' <<<"$pvs"
    n=$(fx_labeled cluster) || return 1
    awk 'NF {split($2, a, "/"); print "obj", $1, a[2]}' <<<"$n"
  } >>"$file.new" || { rm -f "$file.new"; return 1; }
  cat "$file.new" >>"$file"
  rm -f "$file.new"
  sort -u "$file" -o "$file"
}

# fx_record_start takes the record file and adds the time the run starts, UTC to the second as the cluster writes creationTimestamp
fx_record_start() { echo "start $(date -u +%Y-%m-%dT%H:%M:%SZ)" >>"$1"; }

# fx_run_start takes the record file and prints the time the run started, nothing when the record has none
fx_run_start() { fx_recorded "$1" start | sort | head -1; }

# fx_recorded takes the record file and a kind, ns, svc, ip, pv, obj, helm or start, and prints the rest of each of its lines
fx_recorded() { [[ -f $1 ]] && awk -v k="$2" '$1 == k { $1 = ""; sub(/^ /, ""); print }' "$1"; return 0; }

# fx_uids takes the record file and prints the uid of each of the run's load balancer Services without its dashes
# the clouds name a Service's load balancer parts a and the first 31 of these, so they find them, the uid being the run's own
fx_uids() { fx_recorded "$1" svc | awk '{gsub(/-/, "", $2); print $2}'; }

# fx_ips takes the record file and prints the address of each of the run's load balancer Services, which a k8s-azure-lb_ security rule names
fx_ips() { fx_recorded "$1" ip | sort -u; }

# fx_disks takes the record file and prints, in lower case, the name of each of the run's volumes and the last part of its volume handle
# a disk a CSI driver made for a claim of the run has one of these names, on Azure the handle is the disk's id
fx_disks() { fx_recorded "$1" pv | awk '{print tolower($1); n = split($3, a, "/"); if (a[n] != "-") print tolower(a[n])}' | sort -u; }

# fx_clean_cluster takes the record file and deletes everything this run made in the cluster, never anything else
# Flux and Argo CD objects go first, while their controllers still run their finalizers, then the run's namespaces,
# then its cluster-wide objects with its CRDs last, then any volume a claim of the run left
# it returns 1 when the run's namespaces dont all go in time, and 2 when it deletes nothing, or no namespace, because what the run made
# couldnt be recorded first, its helm releases included, which fails the run, since nothing is deleted without a record
fx_clean_cluster() {
  local rec=$1 objs t n ns pass gone=1 hrc=0
  fx_check_run || return 2
  if ! e2e_wait_until 120 "a record of what run $E2E_FIXTURE_RUN made" fx_record "$rec"; then
    say "FAILED: couldn't record what run $E2E_FIXTURE_RUN made, so nothing of it is deleted, the end check lists what stays"
    return 2
  fi
  # clearing the finalizer the fixtures put on sd-apps/stuck on purpose, which would hold its namespace terminating
  kc -n "$(e2e_ns sd-apps)" patch configmap stuck --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null 2>&1 || true
  # the run's Flux and Argo CD objects, which prune what they made while their controllers run
  objs=$(fx_labeled namespaced | grep -E '^(kustomizations|gitrepositories|helmreleases|helmrepositories|ocirepositories)\.[a-z.]*fluxcd\.io |^applications\.argoproj\.io ' || true)
  while read -r t n; do
    [[ -n $t ]] || continue
    say "deleting $t $n"
    kc -n "${n%%/*}" delete "$t" "${n#*/}" --ignore-not-found --wait=false >/dev/null || true
  done <<<"$objs"
  [[ -z $objs ]] || e2e_wait_until 180 "the run's Flux and Argo CD objects gone" fx_none_left_of "$objs" || say "some Flux or Argo CD objects of the run are still there, their finalizers go below"
  # the run's helm releases, whose objects a failed install left without the run's label, see fx_helm_uninstall
  fx_helm_uninstall "$rec" || hrc=$?
  if ((hrc == 2)); then
    say "FAILED: couldn't list the helm releases of run $E2E_FIXTURE_RUN, so its namespaces aren't deleted, a release's record would go with them"
    return 2
  fi
  ((hrc == 0)) || say "WARNING: couldn't uninstall every helm release of the run, the end check lists what stays"
  for ns in $(fx_namespaces); do
    say "deleting namespace $ns"
    kc delete namespace "$ns" --ignore-not-found --wait=false >/dev/null || true
  done
  if ! e2e_wait_until 600 "the run's namespaces gone" fx_no_namespaces; then
    # a namespace held by finalizers whose controller went with it, like Flux's, has them cleared, only on objects in the run's namespaces
    for ns in $(fx_namespaces); do
      fx_unfinalize_namespace "$ns"
    done
    e2e_wait_until 300 "the run's namespaces gone" fx_no_namespaces || gone=0
  fi
  # the run's cluster-wide objects, its CRDs last, which takes the custom resources of the run with them
  objs=$(fx_labeled cluster) || { say "WARNING: couldn't list the run's cluster-wide objects, none is deleted here, the end check lists what stays"; objs=""; }
  for pass in other crds; do
    while read -r t n; do
      [[ -n $t ]] || continue
      if [[ $pass == crds ]]; then [[ $t == customresourcedefinitions.apiextensions.k8s.io ]] || continue
      else [[ $t != customresourcedefinitions.apiextensions.k8s.io ]] || continue; fi
      say "deleting $t ${n#-/}"
      kc delete "$t" "${n#-/}" --ignore-not-found --wait=false >/dev/null || true
    done <<<"$objs"
  done
  fx_delete_volumes "$rec"
  ((gone == 1))
}

# fx_delete_volumes takes the record file and deletes each volume it names that is the run's, a volume with the Retain policy outlives its claim,
# the cloud sweep takes their disks
# a volume is the run's by fx_pv_mine, fx_record records no other, and the volume is read again here in case it changed
fx_delete_volumes() {
  local rec=$1 n out
  fx_recorded "$rec" pv | while read -r n _; do
    out=$(kc get pv "$n" --ignore-not-found -o json) || { say "WARNING: couldn't read volume $n, left for the end check"; continue; }
    [[ -n $out ]] || continue
    if jq -e --arg l "$fx_label" --arg run "$E2E_FIXTURE_RUN" --arg p "$(fx_prefix)" --arg ns "$(fx_recorded "$rec" ns)" --arg start "$(fx_run_start "$rec")" \
      "$fx_pv_mine mine" <<<"$out" >/dev/null; then
      say "deleting volume $n"
      kc delete pv "$n" --ignore-not-found --wait=false >/dev/null || true
    else
      say "WARNING: volume $n was bound to a claim of the run but isnt one the run's provisioner made, see fx_pv_mine, so it stays for the owner"
    fi
  done
}

# fx_helm_file takes the record file, a namespace and a release, and prints the file the release's manifest is kept in, beside the record
fx_helm_file() { echo "${1%.txt}.helm-$2-$3.yaml"; }

# fx_helm_uninstall takes the record file and uninstalls every helm release in the run's namespaces, failed and pending ones too
# a chart install that fails partway leaves its cluster-wide objects, its CRDs and webhooks, without the run's label, which only the populate
# step adds once the install passes, so the release's manifest is kept beside the record first and fx_helm_left checks each of its objects is gone
# it returns 2 when the releases of a namespace couldnt be listed, after retries, and 1 when a release couldnt be read or uninstalled
fx_helm_uninstall() {
  local rec=$1 ns r f out nss fails=0
  nss=$(fx_namespaces) || return 2
  for ns in $nss; do
    out=$(retry helm "${E2E_RETRY_SECONDS:-300}" -- helm --kube-context "$e2e_ctx" list -n "$ns" -a -q) || { say "couldn't list the helm releases in $ns"; fails=2; continue; }
    for r in $out; do
      f=$(fx_helm_file "$rec" "$ns" "$r")
      # a manifest an earlier pass kept is kept, a release that is partly gone may print less
      [[ -s $f ]] || helm --kube-context "$e2e_ctx" get manifest "$r" -n "$ns" >"$f" || { say "couldn't read the manifest of helm release $ns/$r"; ((fails == 2)) || fails=1; }
      echo "helm $ns $r" >>"$rec"
      say "uninstalling helm release $ns/$r"
      helm --kube-context "$e2e_ctx" uninstall "$r" -n "$ns" --wait --timeout 5m >/dev/null || { say "couldn't uninstall helm release $ns/$r"; ((fails == 2)) || fails=1; }
    done
  done
  sort -u "$rec" -o "$rec"
  return "$fails"
}

# fx_helm_left takes the record file and prints each object of a helm release of the run still in the cluster, as helm <namespace>/<release> <type>/<name>
# it fails when a manifest cant be read back, so a failed read never passes as clean
fx_helm_left() {
  local rec=$1 ns r f out
  while read -r ns r; do
    [[ -n $ns ]] || continue
    f=$(fx_helm_file "$rec" "$ns" "$r")
    [[ -s $f ]] || { say "the manifest of helm release $ns/$r wasn't kept, so what it made can't be checked"; return 1; }
    out=$(kc -n "$ns" get -f "$f" --ignore-not-found -o name) || return 1
    sed "/^\$/d; s|^|helm $ns/$r |" <<<"$out"
  done < <(fx_recorded "$rec" helm)
}

# fx_none_left_of takes lines of type namespace/name and succeeds when none of them exists
fx_none_left_of() {
  local t n out
  while read -r t n; do
    [[ -n $t ]] || continue
    out=$(kc -n "${n%%/*}" get "$t" "${n#*/}" --ignore-not-found -o name) || return 1
    [[ -z $out ]] || return 1
  done <<<"$1"
}

# fx_no_namespaces succeeds when the run has no namespace left
fx_no_namespaces() {
  local left
  left=$(fx_namespaces) || return 1
  [[ -z $left ]]
}

# fx_unfinalize_namespace takes a namespace of the run and clears the finalizers of every object left in it
fx_unfinalize_namespace() {
  local ns=$1 t o types
  [[ $ns == "$(fx_prefix)"* || -n $(kc get namespace "$ns" -l "$fx_label=$E2E_FIXTURE_RUN" -o name --ignore-not-found) ]] || return 0
  types=$(fx_types namespaced) || return 1
  for t in $types; do
    for o in $(kubectl --context "$e2e_ctx" --request-timeout=60s -n "$ns" get "$t" -o name 2>/dev/null); do
      say "clearing the finalizers of $ns/$o"
      kc -n "$ns" patch "$o" --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null 2>&1 || true
    done
  done
}

# fx_cluster_left takes the record file and prints what the run made that is still in the cluster, nothing when its clean
# it fails when the cluster cant be read, so a failed read never passes as clean
fx_cluster_left() {
  local rec=$1 n out
  out=$(fx_namespaces) || return 1
  for n in $out; do echo "namespace $n"; done
  fx_labeled cluster || return 1
  fx_labeled namespaced || return 1
  fx_helm_left "$rec" || return 1
  # what a CronJob left, in the run's namespaces anything it made, and SetDrift's own Jobs and Pods piling up, see footprint-watch.sh
  # shellcheck disable=SC2046 # one word per namespace
  fp_cronjob_left "$(fx_prefix)" $(fx_recorded "$rec" ns) || return 1
  out=$(kc get pv -o json) || return 1
  fx_recorded "$rec" pv | while read -r n _; do
    jq -r --arg n "$n" '.items[] | select(.metadata.name == $n) | "pv \(.metadata.name)"' <<<"$out"
  done
}

# fx_cluster_clean succeeds when nothing of the run is left in the cluster
fx_cluster_clean() {
  local left
  left=$(fx_cluster_left "$1") || return 1
  [[ -z $left ]]
}

# fx_owned_by_run takes a comma-separated list of namespace/name and succeeds when every entry is in one of the run's namespaces
# the clouds tag a load balancer's address with each Service it serves, so an address another Service shares isnt the run's alone
fx_owned_by_run() {
  local p e
  p=$(fx_prefix)
  [[ -n $1 ]] || return 1
  for e in ${1//,/ }; do
    [[ $e == "$p"*/* ]] || return 1
  done
}

# fx_findings_open takes the record file and prints each open finding of the fixture's cluster in the fixture org that is the run's
# it downloads the cluster's findings CSV with the read-only API token in SETDRIFT_TOKEN, sent in a header read from stdin, so its never in an argument or a log
# a finding is the run's when its namespace is one of the run's, or its a cluster-wide object the run made
fx_findings_open() {
  local rec=$1 csv rc=0
  csv=$(mktemp)
  printf 'Authorization: Bearer %s\n' "$SETDRIFT_TOKEN" |
    curl -fsS --max-time 60 -H @- -o "$csv" "${SETDRIFT_API:-https://app.setdrift.io}/api/v1/clusters/$fx_org_cluster/findings/export.csv" || rc=$?
  if ((rc != 0)); then
    rm -f "$csv"
    say "couldn't download the findings of $fx_org_cluster (curl exit $rc)"
    return 1
  fi
  python3 -I - "$csv" "$(fx_prefix)" "$(fx_recorded "$rec" ns)" "$(fx_recorded "$rec" obj | awk '{print $2}')" <<'PY'
import csv, sys
path, prefix, nss, objs = sys.argv[1], sys.argv[2], set(sys.argv[3].split()), set(sys.argv[4].split())
for row in csv.DictReader(open(path, newline="")):
    ns, name = row.get("namespace", ""), row.get("name", "")
    if ns.startswith(prefix) or ns in nss or (ns == "" and (name in objs or name in nss)):
        print("%s %s/%s" % (row.get("kind", ""), ns or "-", name))
PY
  local prc=$?
  rm -f "$csv"
  return "$prc"
}

# fx_findings_clean takes the record file and succeeds when no open finding of the fixture org is the run's
fx_findings_clean() {
  local left
  left=$(fx_findings_open "$1") || return 1
  [[ -z $left ]]
}

# fx_findings_begin takes the record file and the times the cleanup began and the run's objects were gone from the cluster, and starts the findings check
# E2E_FINDINGS is auto by default, the check runs when SETDRIFT_TOKEN and the org's cluster name are set and is skipped with a note otherwise,
# require fails a run that cant check, off skips it, E2E_FINDINGS_SECONDS is the whole check's one deadline, 1800 by default
# it sets fx_findings_end to that deadline, waits for the agent to send its snapshot of the cleaned cluster, see e2e_agent_wait,
# and sets fx_findings_go once fx_findings_poll is to run, the poll reads only the platform, so the nodes can go down before it
fx_findings_begin() {
  local mode=${E2E_FINDINGS:-auto} limit=${E2E_FINDINGS_SECONDS:-1800}
  fx_findings_go=""
  case $mode in
    off) say "NOTE: the fixture org findings check is off (E2E_FINDINGS=off)"; return 0 ;;
    auto | require) ;;
    *) say "E2E_FINDINGS is auto, require or off, not $mode"; return 1 ;;
  esac
  if [[ -z ${SETDRIFT_TOKEN:-} || -z ${fx_org_cluster:-} ]]; then
    say "SKIPPED: the fixture org findings check needs SETDRIFT_TOKEN, a findings API token of the fixture org, and FIXTURE_ORG_CLUSTER, the fixture's cluster name there"
    [[ $mode == require ]] && return 1
    return 0
  fi
  fx_findings_end=$(( $(date +%s) + limit ))
  e2e_agent_wait "$fx_findings_end" "$2" "$3" --context "$e2e_ctx" || return 1
  fx_findings_go=1
}

# fx_findings_poll takes the record file and waits for the run's findings to close, until fx_findings_end, which fx_findings_begin set
# ingest reads a snapshot within moments, polled every E2E_FINDINGS_POLL seconds, 60 by default, under the token's 10 requests a minute
fx_findings_poll() {
  local rec=$1 left wait
  until fx_findings_clean "$rec"; do
    wait=$(( fx_findings_end - $(date +%s) ))
    if ((wait <= 0)); then
      left=$(fx_findings_open "$rec" 2>/dev/null || true)
      say "FAILED: findings of run $E2E_FIXTURE_RUN still open in the fixture org at the findings check's deadline, ${E2E_FINDINGS_SECONDS:-1800}s after it began:"
      printf '%s\n' "${left:-(the findings could not be read)}" | sed 's/^/    /' >&2
      return 1
    fi
    sleep "$(( wait < ${E2E_FINDINGS_POLL:-60} ? wait : ${E2E_FINDINGS_POLL:-60} ))"
  done
  say "ok: no finding of run $E2E_FIXTURE_RUN is open in the fixture org"
}

# fx_findings_check takes the record file and the times the cleanup began and the run's objects were gone, and runs the whole findings check, fx_findings_begin then fx_findings_poll
fx_findings_check() {
  fx_findings_begin "$1" "$2" "$3" || return 1
  [[ -z $fx_findings_go ]] || fx_findings_poll "$1"
}

# fx_cleanup takes the exit status of a fixture run, cleans up what the run made, checks nothing of it is left, then turns the nodes off, and exits
# the cluster and the cloud are cleaned and checked even when the test failed, and the nodes go even when the check failed
# what it cleans follows how far the run got: up_started once the nodes were asked for, upped once the cluster was up and listed
# it reads fixture.sh's here, cloud, run, rec, work and started, and the cloud's fixture_cleanup
fx_cleanup() {
  local rc=$1 left begun gone crc
  fx_findings_go=""
  e2e_cleanup_begins
  if ((rc != 0)) && [[ -n ${e2e_phase:-} ]]; then diag_dump "$e2e_phase"; fi
  if [[ -n ${upped:-} ]]; then
    # SetDrift's footprint over the run, while its agent still runs and before the cleanup
    if [[ -n ${fp_started:-} ]]; then fp_report || rc=1; fi
    e2e_snapshot
    # the agent's snapshots from before this show the run's objects, so the findings check counts none of them
    begun=$(date +%s)
    say "cleaning up run $run on $fx_cluster"
    crc=0
    fx_clean_cluster "$rec" || crc=$?
    # 2 is a cleanup that deleted nothing, or no namespace, without a record of what the run made, which fails the run
    case $crc in
      0) ;;
      2) rc=1 ;;
      *) say "WARNING: some namespaces of run $run are still going" ;;
    esac
    e2e_wait_until 120 "a record of what run $run made" fx_record "$rec" ||
      { say "FAILED: couldn't record again what run $run made, so a cloud resource made since the first record may be left and billing"; rc=1; }
    # the cloud's own resources of the test, like its identity, which fixture-<cloud>.sh made
    fixture_cleanup || { say "WARNING: the cloud side of the test wasn't all removed"; rc=1; }
    # the cloud deletes a Service's load balancer within minutes of the Service, so the sweep waits for that before deleting any itself
    # shellcheck disable=SC2034 # read by the guard in azure-guard.sh
    fixture_uids=$(fx_uids "$rec" | tr '\n' ' ')
    # shellcheck disable=SC2034 # read by the guard in azure-guard.sh
    fixture_ips=$(fx_ips "$rec" | tr '\n' ' ')
    # shellcheck disable=SC2034 # read by the guard in azure-guard.sh
    fixture_disks=$(fx_disks "$rec" | tr '\n' ' ')
    e2e_wait_until 300 "the cloud resources of run $run gone" fx_cloud_clean "$rec" || fx_cloud_sweep "$rec" || true
    # verifying, both lists again, each failing the run when anything of it is left
    if ! e2e_wait_until 600 "nothing of run $run left in $fx_cluster" fx_cluster_clean "$rec"; then
      left=$(fx_cluster_left "$rec" 2>&1 || true)
      say "FAILED: LEFT in $fx_cluster by run $run:"
      printf '%s\n' "$left" | sed 's/^/    /' >&2
      rc=1
    fi
    # the agent's snapshot of the cleaned cluster is taken after this, the findings check waits for it
    gone=$(date +%s)
    if ! e2e_wait_until 600 "no cloud resource of run $run left" fx_cloud_clean "$rec"; then
      left=$(fx_cloud_left "$rec" 2>&1 || true)
      say "FAILED: LEFT in $cloud by run $run, still billing:"
      printf '%s\n' "$left" | sed 's/^/    /' >&2
      rc=1
    fi
    # on Azure the fixture's node resource group must match what the run found, nothing of it gone or changed, nothing new left
    if [[ $cloud == azure ]]; then fx_azure_verify "$rec" || rc=1; fi
    # the agent sending its snapshot of the cleaned cluster needs the nodes on aws and gcp, where it runs, so it comes before down
    fx_findings_begin "$rec" "$begun" "$gone" || rc=1
  fi
  # down, at once on aws and gcp, however the steps above went
  if [[ $cloud != azure && -n ${up_started:-} ]]; then
    "$here/testclusters.sh" down "$cloud" fixture || { say "FAILED: scaling $fx_cluster to 0, it may still be billing: test/e2e/testclusters.sh down $cloud fixture"; rc=1; }
  fi
  fp_stop
  # the findings poll reads only the platform, so the nodes are off while it waits, within the one deadline fx_findings_begin set
  if [[ -n $fx_findings_go ]]; then fx_findings_poll "$rec" || rc=1; fi
  e2e_unlock
  # the backstop downs any other test cluster of this cloud left idle, like the one of a run that crashed before its own trap
  "$here/testclusters.sh" backstop "$cloud" || say "WARNING: the backstop failed, run: test/e2e/testclusters.sh status"
  ((rc == 0)) && say "run $run passed and left nothing" || say "run $run FAILED"
  say "the run took $(( ($(date +%s) - ${started:-$(date +%s)}) / 60 )) minutes, its folder is ${e2e_keep:-none}, what it made is in ${rec:-none}"
  [[ -z ${work:-} ]] || rm -rf "$work"
  exit "$rc"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
