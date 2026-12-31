#!/usr/bin/env bash
# checks testclusters.sh against a fake az, aws, gcloud and kubectl on PATH, so nothing reaches a cloud or a cluster
# it checks the script refuses any other group, names the subscription and the group on every az aks call, and reads power state right
# that the Azure fixture is never started, stopped or changed, that on aws and gcp up and down scale the fixture's node group or pool,
# that empty on a fixture deletes only what the run made, and that status and the backstop read every cloud and down only an idle cluster
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
tmp=$(mktemp -d)
# cleanup deletes the scratch folder however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -rf "$tmp"
  exit "$rc"
}
trap cleanup EXIT
mkdir -p "$tmp/bin"
export XDG_CACHE_HOME=$tmp/cache HOME=$tmp/home AZURE_CONFIG_DIR=$tmp/azure FAKE_DIR=$tmp/fake
mkdir -p "$FAKE_DIR"
# the fake az logs every call, answers the subscription check, gives std the power state in FAKE_STD, the fixture FAKE_FIXTURE and auto FAKE_AUTO or none
cat >"$tmp/bin/az" <<'SH'
#!/usr/bin/env bash
echo "az $*" >>"$FAKE_LOG"
# the deadline a call set for itself, none for the default, and FAKE_HANG makes a show hang
echo "${E2E_CLI_DEADLINE:-none} az $1 $2" >>"$FAKE_LOG.deadlines"
[[ -n ${FAKE_HANG:-} && "$1 $2" == "aks show" ]] && sleep 300
case "$1 $2" in
  "account show") [[ $* == *"--query id"* ]] && echo 00000000-0000-0000-0000-000000000000 || echo setdrift-mfs-sub ;;
  "aks show")
    case "$*" in
      *"--name setdrift-fixture --query {id: id, nodeResourceGroup: nodeResourceGroup} -o json"*)
        echo '{"id": "/subscriptions/00000000-0000-0000-0000-000000000000/resourcegroups/setdrift-fixtures-rg/providers/Microsoft.ContainerService/managedClusters/setdrift-fixture", "nodeResourceGroup": "MC_setdrift-fixtures-rg_setdrift-fixture_eastus"}' ;;
      # std and auto name their node resource group, as guard_node_rg_proof reads it
      *"--name setdrift-test-"*"--query {id: id, nodeResourceGroup: nodeResourceGroup} -o json"*)
        n=$(sed -n 's/.*--name \([^ ]*\).*/\1/p' <<<"$*")
        printf '{"id": "/subscriptions/00000000-0000-0000-0000-000000000000/resourcegroups/setdrift-testclusters-rg/providers/Microsoft.ContainerService/managedClusters/%s", "nodeResourceGroup": "%s-nodes-rg"}\n' "$n" "$n" ;;
      *"-n setdrift-test-auto "*)
        [[ -n ${FAKE_AUTO:-} ]] || { echo "(ResourceNotFound) The Resource was not found" >&2; exit 3; }
        printf '%s\tSucceeded\n' "$FAKE_AUTO" ;;
      *setdrift-test-std*)
        [[ $FAKE_STD != missing ]] || { echo "(ResourceNotFound) The Resource was not found" >&2; exit 3; }
        printf '%s\tSucceeded\n' "$FAKE_STD" ;;
      *"-n setdrift-fixture "*)
        [[ ${FAKE_FIXTURE:-} != missing ]] || { echo "(ResourceNotFound) The Resource was not found" >&2; exit 3; }
        printf '%s\tSucceeded\n' "${FAKE_FIXTURE:-Running}" ;;
      *) echo "(ResourceNotFound) The Resource was not found" >&2; exit 3 ;;
    esac ;;
  # the fixture's node resource group is managed by the fixture, in Azure's other casing, as guard_node_rg_proof reads it, or by FAKE_MANAGED_BY
  "group show")
    if [[ $* =~ -n\ (setdrift-test-(std|auto))-nodes-rg\  ]]; then
      printf '{"managedBy": "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/setdrift-testclusters-rg/providers/Microsoft.ContainerService/managedClusters/%s"}\n' "${BASH_REMATCH[1]}"
      exit 0
    fi
    [[ $* == *"-n MC_setdrift-fixtures-rg_setdrift-fixture_eastus --query {managedBy: managedBy} -o json"* ]] || { echo "unexpected az $*" >&2; exit 9; }
    printf '{"managedBy": "%s"}\n' "${FAKE_MANAGED_BY-/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/setdrift-fixtures-rg/providers/microsoft.containerservice/managedClusters/setdrift-fixture}" ;;
  "aks get-credentials") file=$(sed -n 's/.*--file \([^ ]*\).*/\1/p' <<<"$*"); echo "apiVersion: v1" >"$file" ;;
  "aks stop") ;;
  # the clusters of setdrift-testclusters-rg, FAKE_AZ_CLUSTERS or std alone, and of the fixture's group, FAKE_AZ_FX_CLUSTERS or the fixture alone, or a failed list
  "aks list")
    if [[ $* == *"--resource-group setdrift-e2e-testing-rg "* ]]; then
      [[ ${FAKE_AZ_E2E_CLUSTERS:-} == fail ]] && { echo "(AuthorizationFailed) no" >&2; exit 1; }
      printf '%b' "${FAKE_AZ_E2E_CLUSTERS:-}"
      exit 0
    fi
    if [[ $* == *"--resource-group setdrift-fixtures-rg "* ]]; then
      [[ ${FAKE_AZ_FX_CLUSTERS:-} == fail ]] && { echo "(AuthorizationFailed) no" >&2; exit 1; }
      printf '%b' "${FAKE_AZ_FX_CLUSTERS:-setdrift-fixture\n}"
      exit 0
    fi
    [[ ${FAKE_AZ_CLUSTERS:-} == fail ]] && { echo "(AuthorizationFailed) no" >&2; exit 1; }
    printf '%b' "${FAKE_AZ_CLUSTERS:-setdrift-test-std\n}" ;;
  # the node pools of the fixture, FAKE_AZ_FX_POOLS or its three, and of std, FAKE_AZ_STD_POOLS or its system pool, or a failed list
  "aks nodepool")
    [[ $3 == list ]] || { echo "unexpected az $*" >&2; exit 9; }
    case "$*" in
      *"--resource-group setdrift-fixtures-rg "*"--cluster-name setdrift-fixture "*)
        [[ ${FAKE_AZ_FX_POOLS:-} == fail ]] && { echo "(AuthorizationFailed) no" >&2; exit 1; }
        printf '%b' "${FAKE_AZ_FX_POOLS-infra\nplatformci\nsystem\n}" ;;
      *"--resource-group setdrift-testclusters-rg "*"--cluster-name setdrift-test-std "*) printf '%b' "${FAKE_AZ_STD_POOLS-system\n}" ;;
      *) echo "unexpected az $*" >&2; exit 9 ;;
    esac ;;
  # the unattached disks of a node resource group, in FAKE_DISKS, or a failed list when its fail
  "disk list")
    [[ ${FAKE_DISKS:-} == fail ]] && { echo "(AuthorizationFailed) no" >&2; exit 1; }
    printf '%s' "${FAKE_DISKS:-}" ;;
  "resource list" | "network lb" | "network nsg") echo "[]" ;;
  "monitor activity-log") echo "" ;;
  *) echo "unexpected az $*" >&2; exit 9 ;;
esac
SH
# the fake hostname is the Studio's, studio, or the one in FAKE_HOST
cat >"$tmp/bin/hostname" <<'SH'
#!/usr/bin/env bash
echo "${FAKE_HOST:-studio}"
SH
cat >"$tmp/bin/kubelogin" <<'SH'
#!/usr/bin/env bash
echo "kubelogin $*" >>"$FAKE_LOG"
SH
# the fake aws gives the node group the state and size in FAKE_AWS, or none when its missing, and has no tagged resource
cat >"$tmp/bin/aws" <<'SH'
#!/usr/bin/env bash
echo "aws $*" >>"$FAKE_LOG"
all="$*"
region=$(sed -n 's/.*--region \([^ ]*\).*/\1/p' <<<"$all")
# the verb pair, read past --profile and --region wherever they sit
rest=()
while (($#)); do
  case $1 in --profile | --region) shift 2 ;; *) rest+=("$1"); shift ;; esac
done
a=${rest[0]:-} b=${rest[1]:-}
case "$a $b" in
  # FAKE_STS_OK is how many sign-in checks pass before the login ends, unset for all of them
  "sts get-caller-identity")
    if [[ -n ${FAKE_STS_OK:-} ]]; then
      k=$(cat "$FAKE_LOG.sts" 2>/dev/null || echo 0); echo $((k + 1)) >"$FAKE_LOG.sts"
      ((k < FAKE_STS_OK)) || { echo "An error occurred (ExpiredToken)" >&2; exit 255; }
    fi
    echo arn:aws:iam::000000000000:user/stub ;;
  "eks describe-nodegroup")
    [[ -z ${FAKE_HANG_AWS:-} ]] || sleep 300
    [[ $FAKE_AWS == missing ]] && { echo "An error occurred (ResourceNotFoundException): No cluster found for name: sd-aws-fixture-eks." >&2; exit 254; }
    # the node group's Auto Scaling group, FAKE_ASG or one, None for none
    if [[ $all == *nodegroup.resources* ]]; then printf '%s\n' "${FAKE_ASG-eks-sd-aws-fixture-ng-0a1b}"; exit 0; fi
    printf '%s\n' "$FAKE_AWS" ;;
  # the group's instances, as many as the node group wants until a scale to 0, then those in FAKE_EC2_AFTER, or none when FAKE_ASG_FOUND=no
  "autoscaling describe-auto-scaling-groups")
    [[ ${FAKE_ASG_FOUND:-yes} == yes ]] || exit 0
    if [[ -e $FAKE_LOG.zero ]]; then ids=$(printf '%b' "${FAKE_EC2_AFTER-i-0000000a\tshutting-down\ni-0000000b\tterminated\n}" | cut -f1 | paste -sd, -)
    else ids=$(for ((i = 0; i < ${FAKE_EC2_N:-$(cut -f2 <<<"$FAKE_AWS")}; i++)); do echo "i-0000000$i"; done | paste -sd, -); fi
    [[ $FAKE_EC2_AFTER == fail ]] && ids=i-0000000a
    printf '%s\t%s\n' "${FAKE_ASG-eks-sd-aws-fixture-ng-0a1b}" "$ids" ;;
  "ec2 describe-instances")
    [[ ${FAKE_EC2_AFTER:-} == fail ]] && { echo "An error occurred (UnauthorizedOperation)" >&2; exit 254; }
    if [[ -e $FAKE_LOG.zero ]]; then printf '%b' "${FAKE_EC2_AFTER-i-0000000a\tshutting-down\ni-0000000b\tterminated\n}"
    else for id in $(sed -n 's/.*--instance-ids \(.*\) --query.*/\1/p' <<<"$all"); do printf '%s\trunning\n' "$id"; done; fi ;;
  # the EKS clusters of the region and the fixture's node groups, FAKE_AWS_CLUSTERS and FAKE_AWS_NGS, or a failed list
  "ec2 describe-regions")
    [[ ${FAKE_AWS_REGIONS:-} == fail ]] && { echo "An error occurred (UnauthorizedOperation)" >&2; exit 254; }
    printf 'us-east-2\tus-west-2\n' ;;
  "eks list-clusters")
    if [[ $region == us-west-2 ]]; then
      [[ ${FAKE_AWS_WEST:-} == fail ]] && { echo "An error occurred (AccessDenied)" >&2; exit 254; }
      printf '%b' "${FAKE_AWS_WEST:-}"
      exit 0
    fi
    [[ ${FAKE_AWS_CLUSTERS:-} == fail ]] && { echo "An error occurred (AccessDenied)" >&2; exit 254; }
    printf '%b' "${FAKE_AWS_CLUSTERS:-sd-aws-fixture-eks\n}" ;;
  "eks list-nodegroups")
    [[ ${FAKE_AWS_NGS:-} == fail ]] && { echo "An error occurred (AccessDenied)" >&2; exit 254; }
    printf '%b' "${FAKE_AWS_NGS-sd-aws-fixture-ng\n}" ;;
  # FAKE_AWS_READS_STDIN makes the scale read its stdin, as a cli may, so a caller that feeds it its own list loses the rest
  "eks update-nodegroup-config") [[ -z ${FAKE_AWS_READS_STDIN:-} ]] || cat >/dev/null; [[ $all == *desiredSize=0* ]] && touch "$FAKE_LOG.zero"; echo update ;;
  # the node group's instances, FAKE_NODES running until a scale to 0, then the ones in FAKE_EC2_AFTER, shutting down by default, or a failed read
  "ec2 describe-instances")
    [[ ${FAKE_EC2_AFTER:-} == fail ]] && { echo "An error occurred (UnauthorizedOperation)" >&2; exit 254; }
    if [[ -e $FAKE_LOG.zero ]]; then printf '%b' "${FAKE_EC2_AFTER-i-0a\tshutting-down\ni-0b\tterminated\n}"
    else for ((i = 0; i < ${FAKE_NODES:-0}; i++)); do printf 'i-0%d\trunning\n' "$i"; done; fi ;;
  "eks update-kubeconfig") file=$(sed -n 's/.*--kubeconfig \([^ ]*\).*/\1/p' <<<"$all"); echo "apiVersion: v1" >"$file" ;;
  "ec2 describe-volumes" | "resourcegroupstaggingapi get-resources") ;;
  # the fixture's VPC with the nodes' security group alone, as it was at the start of the run
  "eks describe-cluster") if [[ $all == *cluster.createdAt* ]]; then printf '%s\n' "${FAKE_AWS_CREATED:-2026-01-01T00:00:00.123000-05:00}"; else echo vpc-0f1e; fi ;;
  "ec2 describe-security-groups") echo '["sg-node"]' ;;
  "ec2 describe-security-group-rules") echo '[{"id": "sgr-1", "group": "sg-node", "ref": null}]' ;;
  *) echo "unexpected aws $*" >&2; exit 9 ;;
esac
SH
# the fake helm finds no release
cat >"$tmp/bin/helm" <<'SH'
#!/usr/bin/env bash
echo "helm $*" >>"$FAKE_LOG"
SH
# the fake gcloud gives the cluster the status and node count in FAKE_GKE, or none when its missing, and has no compute resource
cat >"$tmp/bin/gcloud" <<'SH'
#!/usr/bin/env bash
echo "gcloud $*" >>"$FAKE_LOG"
echo "${E2E_CLI_DEADLINE:-none} gcloud $1 $2 $3" >>"$FAKE_LOG.deadlines"
case "$1 $2 $3" in
  # FAKE_PROJ_OK is how many project reads pass before the login ends, unset for all of them
  "projects describe "*)
    if [[ -n ${FAKE_PROJ_OK:-} ]]; then
      k=$(cat "$FAKE_LOG.proj" 2>/dev/null || echo 0); echo $((k + 1)) >"$FAKE_LOG.proj"
      ((k < FAKE_PROJ_OK)) || { echo "ERROR: (gcloud.projects.describe) Reauthentication required" >&2; exit 1; }
    fi
    echo "$3" ;;
  "container clusters describe")
    # FAKE_TAKE_LOCK names a lock folder a test takes while status reads gcp, after it read aws, with the pid in FAKE_LOCK_PID or none
    if [[ -n ${FAKE_TAKE_LOCK:-} && ! -d $FAKE_TAKE_LOCK ]]; then
      mkdir -p "$FAKE_TAKE_LOCK"
      [[ -z ${FAKE_LOCK_PID:-} ]] || echo "$FAKE_LOCK_PID" >"$FAKE_TAKE_LOCK/pid"
    fi
    # GKE's not found names the cluster's project, zone and name, FAKE_GKE=otherzone is one of another zone
    if [[ $FAKE_GKE == missing || $FAKE_GKE == otherzone ]]; then
      p=$(sed -n 's/.*--project \([^ ]*\).*/\1/p' <<<"$*") z=$(sed -n 's/.*--zone \([^ ]*\).*/\1/p' <<<"$*")
      [[ $FAKE_GKE == missing ]] || z=us-east1-b
      echo "ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: projects/$p/zones/$z/clusters/$4." >&2
      exit 1
    fi
    case "$*" in *'value(id)'*) echo 0123abcd ;; *) printf '%s\n' "$FAKE_GKE" ;; esac ;;
  "container clusters resize") [[ $* == *"--num-nodes 0"* ]] && touch "$FAKE_LOG.zero"; true ;;
  # the pool's instance group, of the project in --project, none, another project's or a failed read by FAKE_MIG
  "container node-pools describe")
    p=$(sed -n 's/.*--project \([^ ]*\).*/\1/p' <<<"$*")
    case ${FAKE_MIG:-} in
      fail) echo "ERROR: (gcloud.container.node-pools.describe) code=403" >&2; exit 1 ;;
      none) echo "" ;;
      other) p=acme-other; echo "https://www.googleapis.com/compute/v1/projects/$p/zones/us-central1-a/instanceGroupManagers/gke-pool-grp" ;;
      *) echo "https://www.googleapis.com/compute/v1/projects/$p/zones/us-central1-a/instanceGroupManagers/gke-sd-gcp-fixture-pool-grp" ;;
    esac ;;
  "container node-pools list") printf '%b' "${FAKE_GKE_POOLS-sd-gcp-fixture-pool\n}" ;;
  "container clusters list")
    [[ ${FAKE_GKE_CLUSTERS:-} == fail ]] && { echo "ERROR: (gcloud.container.clusters.list) code=403" >&2; exit 1; }
    if [[ $* == *"--project sd-e2e-stub "* ]]; then printf '%b' "${FAKE_GKE_E2E:-}"; exit 0; fi
    [[ -z ${FAKE_GKE_PARTIAL:-} ]] || echo "WARNING: The following zones did not respond: us-east1-b. List results may be incomplete." >&2
    printf '%b' "${FAKE_GKE_CLUSTERS:-sd-gcp-fixture-gke\tus-central1-a\t2026-01-01T00:00:00Z\n}" ;;
  # the group's instances, as many as the cluster's count until a resize to 0, then those in FAKE_GCE_AFTER, or a failed read
  "compute instance-groups managed")
    [[ ${FAKE_GCE_AFTER:-} == fail ]] && { echo "ERROR: (gcloud.compute.instance-groups.managed.list-instances) code=403" >&2; exit 1; }
    if [[ -e $FAKE_LOG.zero ]]; then printf '%b' "${FAKE_GCE_AFTER:-}"
    else n=$(cut -f2 <<<"${FAKE_GKE:-}"); [[ $n =~ ^[0-9]+$ ]] || n=0; for ((i = 0; i < ${FAKE_GCE_N:-$n}; i++)); do printf 'gke-node-%d\tRUNNING\n' "$i"; done; fi ;;
  "container clusters get-credentials") echo "apiVersion: v1" >"$KUBECONFIG" ;;
  "compute disks list") [[ $* == *json* ]] && echo "[]" ;;
  "compute "*) echo "[]" ;;
  *) echo "unexpected gcloud $*" >&2; exit 9 ;;
esac
SH
# the fake kubectl has FAKE_NODES Ready nodes until a scale to 0, and the namespaces and objects in FAKE_DIR, each until its deleted
# a namespace line is the name and its run label, - for none, an object line is its type, namespace/name and run label
cat >"$tmp/bin/kubectl" <<'SH'
#!/usr/bin/env python3
import json, os, sys
d = os.environ["FAKE_DIR"]
a = sys.argv[1:]
open(os.environ["FAKE_LOG"], "a").write("kubectl " + " ".join(a) + "\n")
b = []
i = 0
while i < len(a):
    if a[i] in ("--context", "--kubeconfig"):
        i += 2
        continue
    if not a[i].startswith("--request-timeout") and not a[i].startswith("--kubeconfig=") and not a[i].startswith("--context="):
        b.append(a[i])
    i += 1
a = b
ns = [l.split() for l in open(d + "/ns").read().splitlines() if l.strip()] if os.path.exists(d + "/ns") else []
objs = [l.split() for l in open(d + "/objs").read().splitlines() if l.strip()] if os.path.exists(d + "/objs") else []
def save():
    open(d + "/ns", "w").write("".join(" ".join(x) + "\n" for x in ns))
    open(d + "/objs", "w").write("".join(" ".join(x) + "\n" for x in objs))
def flag(f):
    return a[a.index(f) + 1] if f in a else None
sel = flag("-l")
want = sel.split("=")[1] if sel and "=" in sel else None
s = " ".join(a)
if "get nodes" in s:
    if not os.path.exists(os.environ["FAKE_LOG"] + ".zero"):
        for i in range(int(os.environ.get("FAKE_NODES", "0"))):
            print("node-%d Ready <none> 1m v1.37.0" % i)
elif a[:1] == ["api-resources"]:
    print("\n".join(["configmaps", "kustomizations.kustomize.toolkit.fluxcd.io"] if "--namespaced=true" in a else
                     ["namespaces", "clusterroles.rbac.authorization.k8s.io", "customresourcedefinitions.apiextensions.k8s.io", "storageclasses.storage.k8s.io"]))
elif a[:2] == ["get", "namespaces"] and flag("-o") == "json":
    items = [{"metadata": {"name": n, "labels": {} if l == "-" else {"setdrift.io/e2e-run": l}}} for n, l in ns if not want or l == want]
    print(json.dumps({"items": items}))
elif a[:2] == ["get", "namespaces"]:
    print(" ".join(n for n, _ in ns))
elif a[:2] == ["get", "namespace"]:
    pass
elif a[:1] == ["get"] and a[1] in ("services", "pv", "cronjobs,jobs,pods,configmaps"):
    # none of these is there, so only a json read prints anything
    if flag("-o") == "json":
        print(json.dumps({"items": []}))
elif a[:1] == ["get"] and want:
    items = [{"metadata": {"name": o.split("/")[1], **({} if o.startswith("-/") else {"namespace": o.split("/")[0]})}}
             for t, o, l in objs if t == a[1] and l == want]
    if a[1] == "namespaces":
        items = [{"metadata": {"name": n}} for n, l in ns if l == want]
    print(json.dumps({"items": items}))
elif a[:2] == ["delete", "namespace"]:
    gone = a[2]
    ns = [x for x in ns if x[0] != gone]
    objs = [x for x in objs if not x[1].startswith(gone + "/")]
    save()
elif a[:1] == ["delete"] or (len(a) > 2 and a[0] == "-n" and a[2] == "delete"):
    b = a[2:] if a[0] == "-n" else a
    names = [x for x in b[1:] if not x.startswith("-")]
    objs = [x for x in objs if not (x[0] == b[1] and x[1].split("/")[1] in names[1:])]
    save()
elif (len(a) > 2 and a[0] == "-n" and a[2] == "get"):
    t, n = a[3], a[4]
    for x in objs:
        if x[0] == t and x[1] == a[1] + "/" + n:
            print(t + "/" + n)
elif "config rename-context" in s or " patch " in " " + s + " " or a[:1] in (["get"], ["delete"], ["patch"]) or (len(a) > 2 and a[2] in ("patch", "get", "delete")):
    pass
else:
    sys.stderr.write("unexpected kubectl %s\n" % s)
    sys.exit(9)
SH
chmod +x "$tmp/bin/"*
export PATH=$tmp/bin:$PATH FAKE_LOG=$tmp/az.log TESTCLUSTERS_GCP_E2E_PROJECT=sd-e2e-stub
fails=0
# reset empties the log and the fakes' state between checks, the cluster holding the cloud's namespaces, the agent's, acme/shop and the run's
reset() {
  : >"$FAKE_LOG"
  rm -f "$FAKE_LOG.zero" "$FAKE_LOG.deadlines" "$FAKE_LOG.sts" "$FAKE_LOG.proj"
  printf '%s\n' "default -" "kube-system -" "setdrift -" "shop -" "argocd -" "sd-e2e-0101abcd-apps 0101abcd" "sd-e2e-0101abcd-flux -" \
    "flux-system 0101abcd" "sd-e2e-0102beef-apps 0102beef" >"$FAKE_DIR/ns"
  printf '%s\n' "kustomizations.kustomize.toolkit.fluxcd.io flux-system/podinfo 0101abcd" "configmaps shop/front -" \
    "clusterroles.rbac.authorization.k8s.io -/sd-e2e-reader 0101abcd" "clusterroles.rbac.authorization.k8s.io -/shop-reader -" \
    "customresourcedefinitions.apiextensions.k8s.io -/widgets.example.com 0101abcd" \
    "storageclasses.storage.k8s.io -/sd-e2e-0101abcd-gp3 0101abcd" "storageclasses.storage.k8s.io -/gp2 -" >"$FAKE_DIR/objs"
}
reset
# scaled_then_waited takes the scale call's pattern and succeeds when a get nodes call came after it, so down waited for the nodes
scaled_then_waited() { awk -v p="$1" '$0 ~ p { s = 1 } s && /get nodes/ { w = 1 } END { exit !w }' "$FAKE_LOG"; }
# kept_all succeeds when every namespace and object the run 0101abcd didnt make is still there
kept_all() {
  local n
  for n in default kube-system setdrift shop argocd sd-e2e-0102beef-apps; do grep -q "^$n " "$FAKE_DIR/ns" || return 1; done
  grep -q "configmaps shop/front" "$FAKE_DIR/objs" && grep -q "shop-reader" "$FAKE_DIR/objs" && grep -q "storageclasses.storage.k8s.io -/gp2 -" "$FAKE_DIR/objs"
}
# run_gone succeeds when nothing of the run 0101abcd is left
run_gone() { ! grep -qE '0101abcd|sd-e2e-0101abcd' "$FAKE_DIR/ns" "$FAKE_DIR/objs"; }
export -f scaled_then_waited kept_all run_gone

# check takes a description and a command, and counts a failure when the command fails
check() {
  local what=$1
  shift
  if "$@"; then echo "ok: $what"; else echo "FAIL: $what"; fails=$((fails + 1)); fi
}

t=$here/testclusters.sh
: >"$FAKE_LOG"
# refused takes the message a refusal says and a command, and succeeds when the command fails saying it, so a script that breaks some other way never passes
refused() {
  local said=$1 out
  shift
  out=$("$@" 2>&1) && return 1
  grep -q -- "$said" <<<"$out" || { printf '    said instead: %s\n' "$out" | head -3; return 1; }
}
export -f refused
check "another group is refused before any az call" \
  bash -c 'TESTCLUSTERS_RESOURCE_GROUP=setdrift-platform-rg refused "REFUSED: this script works only in" "$0" status && [[ ! -s $FAKE_LOG ]]' "$t"
check "another cloud is refused" refused "the cloud is azure, aws or gcp, not oci" "$t" up oci fixture
check "std and auto are refused on aws and gcp" \
  bash -c 'refused "aws has only fixture here" "$0" up aws std && refused "aws has only fixture here" "$0" up aws auto &&
    TESTCLUSTERS_GCP_PROJECT=acme-shop-test refused "gcp has only fixture here" "$0" up gcp auto' "$t"
reset
check "gcp needs FIXTURE_GCP_PROJECT or TESTCLUSTERS_GCP_PROJECT, and GCP_PROJECT_ID doesnt stand in for it" \
  bash -c 'TESTCLUSTERS_GCP_PROJECT= GCP_PROJECT_ID=acme-shop-test refused "set FIXTURE_GCP_PROJECT" "$0" up gcp fixture && [[ ! -s $FAKE_LOG ]]' "$t"
check "gcp refuses a malformed project id before any call" \
  bash -c 'TESTCLUSTERS_GCP_PROJECT="acme-shop --project=other" refused "is not a GCP project id" "$0" up gcp fixture && [[ ! -s $FAKE_LOG ]]' "$t"
check "a malformed fixture name is refused before any call" \
  bash -c 'FIXTURE_AWS_CLUSTER="shop --name other" refused "is not a cluster name" "$0" up aws fixture &&
    FIXTURE_AWS_NODEGROUP="a b" refused "is not a node group or pool name" "$0" down aws fixture && [[ ! -s $FAKE_LOG ]]' "$t"
reset
check "another Azure fixture cluster or group is refused before any call" \
  bash -c '! FIXTURE_AZURE_CLUSTER=platform "$0" up azure fixture 2>/dev/null && ! FIXTURE_AZURE_RESOURCE_GROUP=setdrift-platform-rg "$0" empty azure fixture 2>/dev/null && [[ ! -s $FAKE_LOG ]]' "$t"
for n in 4 10 0 03 abc 2.5 -1 99999999999999999999; do
  reset
  check "TESTCLUSTERS_STD_NODES=$n is refused with no cloud call" \
    bash -c '! TESTCLUSTERS_STD_NODES=$1 FAKE_AWS=$(printf "ACTIVE\t0") FAKE_NODES=99 "$0" up aws fixture 2>"$FAKE_LOG.err" &&
      grep -q "must be a whole number from 1 to 3" "$FAKE_LOG.err" && ! grep -q "unbound variable" "$FAKE_LOG.err" && [[ ! -s $FAKE_LOG ]]' "$t" "$n"
done
check "another mode is refused" bash -c '! "$0" down azure big 2>/dev/null' "$t"

FAKE_AWS=$(printf "ACTIVE\t0")
export FAKE_STD=Stopped FAKE_AWS
check "status: a stopped std reads as down, a missing auto as missing, the Azure fixture stands, aws at 0 nodes is down, gcp with no project is unknown" \
  bash -c '[[ $(TESTCLUSTERS_GCP_PROJECT= "$0" status --tsv 2>/dev/null) == "$(printf "azure\tstd\tdown\t\tno\nazure\tauto\tmissing\t\tno\nazure\tfixture\tstanding\t\tno\naws\tfixture\tdown\t\tno\ngcp\tfixture\tunknown\t\tno")" ]]' "$t"
check "status by hand says why gcp with no project can't be read" \
  bash -c 'out=$(TESTCLUSTERS_GCP_PROJECT= "$0" status 2>/dev/null) && grep -q "gcp fixture  can.t be read, set FIXTURE_GCP_PROJECT" <<<"$out"' "$t"
export FAKE_STD=""
check "a std with no power state reads as its provisioning state alone, as before" \
  bash -c 'out=$(TESTCLUSTERS_GCP_PROJECT= "$0" status 2>/dev/null) && [[ $out == *"setdrift-test-std  Succeeded (Succeeded)"* && $out != *"Succeeded 0"* ]]' "$t"

export FAKE_STD=Running
reset
check "down stops a running std" bash -c '"$0" down azure std 2>/dev/null && grep -q "^az aks stop .*-n setdrift-test-std" "$FAKE_LOG"' "$t"
check "the stop of a std, longer by design, gets a deadline of 2400s" grep -qx "2400 az aks stop" "$FAKE_LOG.deadlines"
check "an az call that sets no deadline of its own takes the default" grep -qx "none az aks show" "$FAKE_LOG.deadlines"
# a hung az call is cut by the default deadline, here 2s, tried once more, and fails, so a down never hangs with the nodes billing
hung_down() {
  local start rc=0
  start=$(date +%s)
  FAKE_HANG=1 E2E_CLI_DEADLINE=2 E2E_RETRY_FIRST_PAUSE=0 "$t" down azure std >/dev/null 2>&1 || rc=$?
  ((rc != 0 && $(date +%s) - start < 40))
}
check "a hung az call of a down is cut and fails, never holds the down" hung_down
check "every az aks call on std names the subscription and its group" \
  bash -c '! grep "^az aks" "$FAKE_LOG" | grep -v -- "--subscription setdrift-mfs-sub --resource-group setdrift-testclusters-rg"'

# empty on std and auto ends by listing the unattached disks of the node resource group, a failed list never passes as none
for m in std auto; do
  reset
  check "empty azure $m passes with no loose disk in its proven node resource group" \
    bash -c 'out=$(FAKE_AUTO=Running "$0" empty azure "$1" 2>&1) && grep -q "setdrift-test-$1 is empty" <<<"$out" &&
      grep -q "^az disk list --subscription setdrift-mfs-sub --resource-group setdrift-test-$1-nodes-rg " "$FAKE_LOG"' "$t" "$m"
  reset
  check "empty azure $m fails on a loose disk and names it" \
    bash -c 'out=$(FAKE_AUTO=Running FAKE_DISKS=pvc-0101 "$0" empty azure "$1" 2>&1); rc=$?; ((rc != 0)) && grep -q "unattached disks still billing: pvc-0101" <<<"$out"' "$t" "$m"
  reset
  check "empty azure $m fails when the disks cant be listed" \
    bash -c 'out=$(FAKE_AUTO=Running FAKE_DISKS=fail "$0" empty azure "$1" 2>&1); rc=$?; ((rc != 0)) && grep -q "FAILED: couldn.t list the disks" <<<"$out" && ! grep -q "is empty" <<<"$out"' "$t" "$m"
done

# the Azure fixture, setdrift-fixture in setdrift-fixtures-rg, always runs
reset
check "down on the Azure fixture leaves it on and calls nothing that changes it" \
  bash -c '"$0" down azure fixture 2>/dev/null && ! grep -qE "^az aks (stop|start|delete|update|scale)" "$FAKE_LOG"' "$t"
reset
check "up on a stopped Azure fixture fails and never starts it" \
  bash -c '! FAKE_FIXTURE=Stopped "$0" up azure fixture 2>"$FAKE_LOG.err" && grep -q "never starts it" "$FAKE_LOG.err" && ! grep -q "^az aks start" "$FAKE_LOG"' "$t"
reset
check "up on the running Azure fixture writes its kubeconfig and waits for its nodes" \
  bash -c 'FAKE_NODES=1 "$0" up azure fixture 2>/dev/null && [[ -s $HOME/.kube/setdrift-fixture ]] &&
    grep -q "^az aks get-credentials --subscription setdrift-mfs-sub --resource-group setdrift-fixtures-rg -n setdrift-fixture" "$FAKE_LOG"' "$t"
check "every az aks call on the fixture names the subscription and the fixture's group" \
  bash -c '! grep "^az aks" "$FAKE_LOG" | grep -v -- "--subscription setdrift-mfs-sub --resource-group setdrift-fixtures-rg"'
reset
check "empty on a fixture needs the run's id" bash -c '! E2E_FIXTURE_RUN= FAKE_NODES=1 "$0" empty azure fixture 2>/dev/null' "$t"
reset
check "empty on the Azure fixture without the run's start inventory cleans the cluster, deletes nothing in the cloud and fails" \
  bash -c 'out=$(E2E_FIXTURE_RUN=0101abcd FAKE_NODES=1 "$0" empty azure fixture 2>&1); rc=$?; ((rc != 0)) && run_gone && kept_all &&
    grep -q "FAILED: there.s no start inventory of run 0101abcd" <<<"$out" && ! grep -qE "^az (resource|network) " "$FAKE_LOG"' "$t"
reset
mkdir -p "$XDG_CACHE_HOME/setdrift-e2e/testclusters"
: >"$XDG_CACHE_HOME/setdrift-e2e/testclusters/run-0101abcd.azure-start.jsonl"
check "empty on the Azure fixture deletes only what run 0101abcd made, and checks the node resource group" \
  bash -c 'E2E_FIXTURE_RUN=0101abcd FAKE_NODES=1 "$0" empty azure fixture 2>/dev/null && run_gone && kept_all &&
    grep -q "^az resource list --subscription 00000000-0000-0000-0000-000000000000 --resource-group MC_setdrift-fixtures-rg_setdrift-fixture_eastus" "$FAKE_LOG"' "$t"
reset
check "empty on the Azure fixture refuses a node resource group another cluster manages, and lists or deletes nothing in it" \
  bash -c 'out=$(FAKE_MANAGED_BY=/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/setdrift-platform-rg/providers/Microsoft.ContainerService/managedClusters/platform \
    E2E_FIXTURE_RUN=0101abcd FAKE_NODES=1 "$0" empty azure fixture 2>&1); rc=$?; ((rc != 0)) &&
    grep -q "REFUSED: MC_setdrift-fixtures-rg_setdrift-fixture_eastus is managed by .*platform, not setdrift-fixture" <<<"$out" && ! grep -qE "^az (resource|network) " "$FAKE_LOG"' "$t"
check "empty on a fixture gives back the fixture's lock it took" test -z "$(ls -A "$XDG_CACHE_HOME/setdrift-e2e/locks" 2>/dev/null)"
# empty on a fixture starts only on the Studio and only while no run holds the fixture's lock, before any call
reset
check "empty on a fixture refuses off the Studio, before any call" \
  bash -c 'out=$(FAKE_HOST=laptop E2E_FIXTURE_RUN=0101abcd FAKE_NODES=1 "$0" empty azure fixture 2>&1); rc=$?; ((rc != 0)) &&
    grep -q "REFUSED: empty azure fixture starts only on the Studio" <<<"$out" && [[ ! -s $FAKE_LOG ]]' "$t"
reset
sleep 600 &
holder=$!
mkdir -p "$XDG_CACHE_HOME/setdrift-e2e/locks/testcluster-azure-fixture"
echo "$holder" >"$XDG_CACHE_HOME/setdrift-e2e/locks/testcluster-azure-fixture/pid"
check "empty on a fixture refuses while a run holds the fixture's lock, before any call" \
  bash -c 'out=$(E2E_FIXTURE_RUN=0101abcd FAKE_NODES=1 "$0" empty azure fixture 2>&1); rc=$?; ((rc != 0)) &&
    grep -q "REFUSED: a run holds the fixture.s lock" <<<"$out" && [[ ! -s $FAKE_LOG ]] && [[ -d $XDG_CACHE_HOME/setdrift-e2e/locks/testcluster-azure-fixture ]]' "$t"
kill "$holder" 2>/dev/null || true
wait "$holder" 2>/dev/null || true
rm -rf "$XDG_CACHE_HOME/setdrift-e2e/locks/testcluster-azure-fixture"

# aws, the node group in FAKE_AWS as state and desired size
reset
check "up on a missing aws fixture fails clearly and scales nothing" \
  bash -c '! FAKE_AWS=missing "$0" up aws fixture 2>"$FAKE_LOG.err" && grep -q "doesn.t exist on aws yet" "$FAKE_LOG.err" && ! grep -q update-nodegroup-config "$FAKE_LOG"' "$t"
check "down on a missing aws fixture is a no-op" bash -c 'FAKE_AWS=missing "$0" down aws fixture 2>/dev/null' "$t"
reset
check "up scales the aws node group to 3, sends only desiredSize, and writes its kubeconfig" \
  bash -c 'FAKE_AWS=$(printf "ACTIVE\t0") FAKE_NODES=3 "$0" up aws fixture 2>/dev/null &&
    grep -q "^aws eks update-nodegroup-config --profile setdrift --region us-east-2 --cluster-name sd-aws-fixture-eks --nodegroup-name sd-aws-fixture-ng --scaling-config desiredSize=3 --output text$" "$FAKE_LOG" &&
    ! grep -qE "minSize|maxSize" "$FAKE_LOG" &&
    [[ -s $HOME/.kube/sd-aws-fixture-eks ]] && [[ -e $XDG_CACHE_HOME/setdrift-e2e/testclusters/aws-fixture.up ]]' "$t"
check "up leaves an aws node group already at 3" \
  bash -c ': >"$FAKE_LOG"; FAKE_AWS=$(printf "ACTIVE\t3") FAKE_NODES=3 "$0" up aws fixture 2>/dev/null && ! grep -q update-nodegroup-config "$FAKE_LOG"' "$t"
reset
check "an empty FIXTURE_AWS_PROFILE leaves the AWS CLI to its own chain, for a headless run" \
  bash -c 'FIXTURE_AWS_PROFILE= FAKE_AWS=$(printf "ACTIVE\t3") FAKE_NODES=3 "$0" up aws fixture 2>/dev/null && grep -q "^aws eks" "$FAKE_LOG" && ! grep -q -- "--profile" "$FAKE_LOG"' "$t"
reset
check "empty on the aws fixture without the run's start list of security groups cleans the cluster, checks nothing in the cloud and fails" \
  bash -c 'out=$(E2E_FIXTURE_RUN=0101abcd FAKE_AWS=$(printf "ACTIVE\t3") FAKE_NODES=3 "$0" empty aws fixture 2>&1); rc=$?; ((rc != 0)) && run_gone && kept_all &&
    grep -q "FAILED: there.s no start list of the security groups of run 0101abcd" <<<"$out" && ! grep -q "^aws .*resourcegroupstaggingapi" "$FAKE_LOG"' "$t"
reset
echo '{"groups": ["sg-node"], "rules": [{"id": "sgr-1", "group": "sg-node", "ref": null}]}' >"$XDG_CACHE_HOME/setdrift-e2e/testclusters/run-0101abcd.aws-start.json"
check "empty on the aws fixture deletes only what run 0101abcd made" \
  bash -c 'E2E_FIXTURE_RUN=0101abcd FAKE_AWS=$(printf "ACTIVE\t3") FAKE_NODES=3 "$0" empty aws fixture 2>/dev/null && run_gone && kept_all' "$t"
reset
check "empty refuses an aws fixture at 0 nodes" bash -c 'E2E_FIXTURE_RUN=0101abcd FAKE_AWS=$(printf "ACTIVE\t0") refused "isn.t running, up it first" "$0" empty aws fixture' "$t"
reset
check "down scales the aws node group to 0 and waits for its EC2 instances, shutting-down counting as gone" \
  bash -c 'FAKE_AWS=$(printf "ACTIVE\t3") FAKE_NODES=3 "$0" down aws fixture 2>/dev/null &&
    grep -q "^aws eks update-nodegroup-config --profile setdrift --region us-east-2 --cluster-name sd-aws-fixture-eks --nodegroup-name sd-aws-fixture-ng --scaling-config desiredSize=0 --output text$" "$FAKE_LOG" &&
    awk "/desiredSize=0/ { s = 1 } s && /autoscaling describe-auto-scaling-groups --auto-scaling-group-names eks-sd-aws-fixture-ng-0a1b/ { a = 1 } a && /ec2 describe-instances --instance-ids i-0000000a i-0000000b/ { w = 1 } END { exit !w }" "$FAKE_LOG" &&
    [[ ! -e $XDG_CACHE_HOME/setdrift-e2e/testclusters/aws-fixture.up ]]' "$t"
for after in 'i-0000000a\trunning\n' 'i-0000000a\tstopping\n' 'i-0000000a\tpending\n' 'i-0000000a\tstopped\n' 'i-0000000a\t\n' fail; do
  reset
  state=unreadable
  [[ $after == fail ]] || state=$(printf "%b" "$after" | cut -f2 | tr -d "\n")
  check "down on aws fails when an instance is still $state after TESTCLUSTERS_DOWN_WAIT, keeping its stamp" \
    bash -c 'echo 1 >"$XDG_CACHE_HOME/setdrift-e2e/testclusters/aws-fixture.up"
      out=$(TESTCLUSTERS_DOWN_WAIT=1 FAKE_EC2_AFTER=$1 FAKE_AWS=$(printf "ACTIVE\t3") FAKE_NODES=3 "$0" down aws fixture 2>&1); rc=$?
      ((rc != 0)) && grep -q "FAILED: every instance of sd-aws-fixture-ng shutting down or gone, not within 1s" <<<"$out" &&
      grep -q "isn.t confirmed off" <<<"$out" && [[ -e $XDG_CACHE_HOME/setdrift-e2e/testclusters/aws-fixture.up ]]' "$t" "$after"
done
reset
check "down and the backstop refuse a TESTCLUSTERS_DOWN_WAIT that isnt seconds, before any call" \
  bash -c 'out=$(TESTCLUSTERS_DOWN_WAIT=30m FAKE_AWS=$(printf "ACTIVE\t3") FAKE_NODES=3 "$0" down aws fixture 2>&1); rc=$?
    ((rc != 0)) && grep -q "REFUSED: TESTCLUSTERS_DOWN_WAIT is 30m" <<<"$out" && [[ ! -s $FAKE_LOG ]] &&
    out=$(TESTCLUSTERS_DOWN_WAIT=-1 "$0" backstop --dry-run 2>&1); rc=$?; ((rc != 0)) && grep -q "REFUSED: TESTCLUSTERS_DOWN_WAIT is -1" <<<"$out" && [[ ! -s $FAKE_LOG ]]' "$t"
check "every aws eks call names the profile and the region, and none uses --debug" \
  bash -c '! grep "^aws eks" "$FAKE_LOG" | grep -v -- "--profile setdrift --region us-east-2" && ! grep -q -- "--debug" "$FAKE_LOG"'

# gcp, the cluster in FAKE_GKE as status and node count
export TESTCLUSTERS_GCP_PROJECT=sd-gcp-fixture-stub
reset
check "up on a missing gcp fixture fails clearly and resizes nothing" \
  bash -c '! FAKE_GKE=missing "$0" up gcp fixture 2>"$FAKE_LOG.err" && grep -q "doesn.t exist on gcp yet" "$FAKE_LOG.err" && ! grep -q "clusters resize" "$FAKE_LOG"' "$t"
reset
check "a gcp fixture not found in another zone isnt missing, up fails on the read and resizes nothing" \
  bash -c '! FAKE_GKE=otherzone "$0" up gcp fixture 2>"$FAKE_LOG.err" && grep -q "zones/us-east1-b/clusters/sd-gcp-fixture-gke" "$FAKE_LOG.err" &&
    ! grep -q "doesn.t exist" "$FAKE_LOG.err" && ! grep -q "clusters resize" "$FAKE_LOG"' "$t"
reset
check "up resizes the gcp pool to 3 and names the context for the cluster" \
  bash -c 'FAKE_GKE=RUNNING FAKE_NODES=3 "$0" up gcp fixture 2>/dev/null &&
    grep -q "^gcloud container clusters resize sd-gcp-fixture-gke --project sd-gcp-fixture-stub --zone us-central1-a --node-pool sd-gcp-fixture-pool --num-nodes 3" "$FAKE_LOG" &&
    grep -q "config rename-context gke_sd-gcp-fixture-stub_us-central1-a_sd-gcp-fixture-gke sd-gcp-fixture-gke" "$FAKE_LOG" &&
    [[ -s $HOME/.kube/sd-gcp-fixture-gke ]]' "$t"
reset
check "empty on the gcp fixture deletes only what run 0101abcd made" \
  bash -c 'E2E_FIXTURE_RUN=0101abcd FAKE_GKE=$(printf "RUNNING\t3") FAKE_NODES=3 "$0" empty gcp fixture 2>/dev/null && run_gone && kept_all' "$t"
reset
check "down resizes the gcp pool to 0 and waits for its nodes" \
  bash -c 'FAKE_GKE=$(printf "RUNNING\t3") FAKE_NODES=3 "$0" down gcp fixture 2>/dev/null && grep -q "^gcloud container clusters resize .*--num-nodes 0" "$FAKE_LOG" &&
    awk "/clusters resize .*--num-nodes 0/ { s = 1 } s && /compute instance-groups managed list-instances gke-sd-gcp-fixture-pool-grp --zone us-central1-a --project sd-gcp-fixture-stub/ { w = 1 } END { exit !w }" "$FAKE_LOG" &&
    [[ ! -e $XDG_CACHE_HOME/setdrift-e2e/testclusters/gcp-fixture.up ]]' "$t"
check "the resize of the gcp pool, longer by design, gets a deadline of 1800s" grep -qx "1800 gcloud container clusters resize" "$FAKE_LOG.deadlines"
check "every gcloud container call names the project and the zone, the project's cluster list excepted" \
  bash -c '! grep "^gcloud container" "$FAKE_LOG" | grep -v "^gcloud container clusters list --project sd-gcp-fixture-stub " | grep -v -- "--project sd-gcp-fixture-stub --zone us-central1-a"'

# the backstop, with aws and gcp up two hours by their stamps, std stopped and the Azure fixture standing
stamps=$XDG_CACHE_HOME/setdrift-e2e/testclusters
locks=$XDG_CACHE_HOME/setdrift-e2e/locks
mkdir -p "$stamps"
FAKE_AWS=$(printf "ACTIVE\t3")
FAKE_GKE=$(printf "RUNNING\t3")
export FAKE_STD=Stopped FAKE_AWS FAKE_GKE FAKE_NODES=3
up_two_hours() { echo $(($(date +%s) - 7200)) >"$stamps/aws-fixture.up"; echo $(($(date +%s) - 7200)) >"$stamps/gcp-fixture.up"; }
reset
up_two_hours
check "status reads aws and gcp up two hours" \
  bash -c 'out=$("$0" status --tsv 2>/dev/null) && grep -qE "^aws.fixture.up.72[0-9]{2}.no$" <<<"$out" && grep -qE "^gcp.fixture.up.72[0-9]{2}.no$" <<<"$out"' "$t"
reset
up_two_hours
check "backstop --dry-run names the idle aws and gcp fixtures and changes nothing" \
  bash -c 'out=$("$0" backstop --dry-run 2>&1) && grep -q "aws fixture: up 120 minutes with no test running, would down it" <<<"$out" &&
    grep -q "gcp fixture: up 120 minutes with no test running, would down it" <<<"$out" && ! grep -q "azure fixture" <<<"$out" &&
    ! grep -qE "update-nodegroup-config|clusters resize|aks stop" "$FAKE_LOG"' "$t"
reset
up_two_hours
check "backstop --dry-run reads all 5 clusters of the inventory and says so" \
  bash -c 'out=$("$0" backstop --dry-run 2>&1) && grep -q "checked 5 of 5 test clusters, 0 failed" <<<"$out"' "$t"
reset
up_two_hours
check "backstop with no gcp project fails on the gcp fixture, never skips it, and still downs aws" \
  bash -c 'out=$(TESTCLUSTERS_GCP_PROJECT= "$0" backstop 2>&1); rc=$?; ((rc != 0)) &&
    grep -q "FAILED: gcp fixture: its state can.t be read" <<<"$out" && grep -q "FAILED: gcp extra: its fixture can.t be named" <<<"$out" &&
    grep -q "checked 5 of 5 test clusters, 2 failed" <<<"$out" &&
    grep -q "update-nodegroup-config .*desiredSize=0" "$FAKE_LOG" && ! grep -q "^gcloud" "$FAKE_LOG"' "$t"
reset
up_two_hours
check "backstop dry run with no gcp project fails too" \
  bash -c '! out=$(TESTCLUSTERS_GCP_PROJECT= "$0" backstop --dry-run 2>&1) && grep -q "FAILED: gcp fixture" <<<"$out"' "$t"
check "backstop fails for each cluster of the inventory status has no line for" \
  bash -c 'src=$(sed -n "/^backstop() {/,/^}/p" "$0"); eval "$src"; say() { echo "$*"; }; usage() { exit 2; }; check_down_wait() { :; }; extras() { :; }
    inventory="azure:std azure:auto azure:fixture aws:fixture gcp:fixture"
    status() { printf "azure\tstd\tdown\t\tno\nazure\tfixture\tstanding\t\tno\naws\tfixture\tdown\t\tno\n"; }
    rc=0; out=$(backstop --dry-run) || rc=$?; ((rc != 0)) && grep -q "FAILED: azure auto: not read by status" <<<"$out" &&
    grep -q "FAILED: gcp fixture: not read by status" <<<"$out" && grep -q "checked 3 of 5 test clusters, 2 failed" <<<"$out" &&
    out=$(backstop --dry-run aws) && grep -q "checked 1 of 1 test clusters, 0 failed" <<<"$out"' "$t"
reset
up_two_hours
check "a down that reads its stdin never eats the backstop's list, so the clusters after it are still read and downed" \
  bash -c 'FAKE_AWS_READS_STDIN=1 "$0" backstop 2>/dev/null && grep -q "clusters resize .*--num-nodes 0" "$FAKE_LOG"' "$t"
reset
up_two_hours
check "a failed down names its cloud and mode for the alert" \
  bash -c 'out=$(TESTCLUSTERS_DOWN_WAIT=1 FAKE_EC2_AFTER="i-0000000a\trunning\n" "$0" backstop aws 2>&1); rc=$?; ((rc != 0)) &&
    grep -q "FAILED: aws fixture: down isn.t confirmed, it may still be billing" <<<"$out"' "$t"
reset
up_two_hours
check "backstop leaves a cluster idle less than TESTCLUSTERS_IDLE_MINUTES" \
  bash -c 'out=$(TESTCLUSTERS_IDLE_MINUTES=180 "$0" backstop --dry-run 2>&1) && ! grep -q "would down" <<<"$out"' "$t"
reset
up_two_hours
mkdir -p "$locks/testcluster-aws-fixture"
echo $$ >"$locks/testcluster-aws-fixture/pid"
check "backstop leaves a fixture whose lock a live test holds" \
  bash -c 'out=$("$0" backstop --dry-run 2>&1) && grep -q "aws fixture: up 120 minutes, a test is running, left on" <<<"$out"' "$t"
rm -rf "$locks/testcluster-aws-fixture"
reset
up_two_hours
check "backstop scales the idle aws and gcp fixtures to 0, never stops the Azure fixture" \
  bash -c '"$0" backstop 2>/dev/null && grep -q "update-nodegroup-config .*desiredSize=0" "$FAKE_LOG" && grep -q "clusters resize .*--num-nodes 0" "$FAKE_LOG" &&
    ! grep -qE "^az aks (stop|start|delete)" "$FAKE_LOG"' "$t"
reset
rm -f "$stamps/aws-fixture.up"
check "backstop downs an idle fixture up for a time not known" \
  bash -c 'out=$("$0" backstop --dry-run aws 2>&1) && grep -q "aws fixture: up for a time not known with no test running, would down it" <<<"$out" && ! grep -q "gcp fixture" <<<"$out"' "$t"
check "backstop refuses an idle time that isnt minutes" bash -c 'TESTCLUSTERS_IDLE_MINUTES=1h refused "it must be a whole number of minutes" "$0" backstop --dry-run' "$t"
reset
check "a cloud whose login fails reads unknown, and the backstop leaves it alone, downs the others and fails" \
  bash -c 'printf "#!/usr/bin/env bash\necho \"An error occurred (ExpiredToken)\" >&2; exit 255\n" >"$FAKE_DIR/aws" && chmod +x "$FAKE_DIR/aws" &&
    ! out=$(PATH=$FAKE_DIR:$PATH "$0" backstop 2>&1) && grep -q "FAILED: aws fixture: its state can.t be read, left alone" <<<"$out" &&
    grep -q "clusters resize .*--num-nodes 0" "$FAKE_LOG"' "$t"
rm -f "$FAKE_DIR/aws"

# a read that isnt clean is FAILED, never a pass: each attack on one cluster's read fails that cluster, and the others are still read
# attack takes a description, the cluster that must fail as "cloud mode", the cluster that must still be read as "cloud mode" or -, and env settings
attack() {
  local what=$1 bad=$2 good=$3
  shift 3
  reset
  up_two_hours
  check "attack, $what: FAILED $bad, the run fails${good:+, $good still read}" \
    bash -c 'out=$(env "${@:3}" "$0" backstop --dry-run 2>&1); rc=$?
      ((rc != 0)) && grep -q "FAILED: $1" <<<"$out" && grep -qE "checked [0-9]+ of 5 test clusters, [1-9][0-9]* failed" <<<"$out" &&
      { [[ $2 == - ]] || grep -q "$2: up 120 minutes with no test running, would down it" <<<"$out"; } || { printf "    said: %s\n" "$out" | tail -4; exit 1; }' \
    "$t" "$bad" "$good" "$@"
}
attack "aws desiredSize None" "aws fixture" "gcp fixture" FAKE_AWS="$(printf 'ACTIVE\tNone')"
attack "aws desiredSize empty" "aws fixture" "gcp fixture" FAKE_AWS="ACTIVE"
attack "aws desiredSize 3x" "aws fixture" "gcp fixture" FAKE_AWS="$(printf 'ACTIVE\t3x')"
attack "aws desiredSize huge" "aws fixture" "gcp fixture" FAKE_AWS="$(printf 'ACTIVE\t99999999999999999999')"
attack "aws desiredSize negative" "aws fixture" "gcp fixture" FAKE_AWS="$(printf 'ACTIVE\t-3')"
attack "aws state empty" "aws fixture" "gcp fixture" FAKE_AWS="$(printf '\t3')"
attack "aws state None" "aws fixture" "gcp fixture" FAKE_AWS="$(printf 'None\t3')"
attack "aws extra field" "aws fixture" "gcp fixture" FAKE_AWS="$(printf 'ACTIVE\t3\t7')"
attack "gcp count 3x" "gcp fixture" "aws fixture" FAKE_GKE="$(printf 'RUNNING\t3x')"
attack "gcp count huge" "gcp fixture" "aws fixture" FAKE_GKE="$(printf 'RUNNING\t123456789')"
attack "gcp state empty" "gcp fixture" "aws fixture" FAKE_GKE="$(printf '\t3')"
attack "aws node group names no Auto Scaling group" "aws fixture" "gcp fixture" FAKE_ASG=None
attack "aws Auto Scaling group name empty" "aws fixture" "gcp fixture" FAKE_ASG=""
attack "aws Auto Scaling group not found" "aws fixture" "gcp fixture" FAKE_ASG_FOUND=no
attack "aws Auto Scaling group name malformed" "aws fixture" "gcp fixture" FAKE_ASG="bad;name"
attack "aws describe-instances errors" "aws fixture" "gcp fixture" FAKE_EC2_AFTER=fail
attack "aws CLI hangs" "aws fixture" "gcp fixture" FAKE_HANG_AWS=1 E2E_CLI_DEADLINE=2 E2E_RETRY_FIRST_PAUSE=0
attack "gcp pool's instance group read errors" "gcp fixture" "aws fixture" FAKE_MIG=fail
attack "gcp pool names no instance group" "gcp fixture" "aws fixture" FAKE_MIG=none
attack "gcp instance group of another project" "gcp fixture" "aws fixture" FAKE_MIG=other
attack "gcp list-instances errors" "gcp fixture" "aws fixture" FAKE_GCE_AFTER=fail
attack "aws fixture not found (renamed, wrong region or name)" "aws fixture: not found" "gcp fixture" FAKE_AWS=missing
attack "gcp fixture not found (renamed, wrong zone)" "gcp fixture: not found" "aws fixture" FAKE_GKE=missing
attack "Azure fixture not found" "azure fixture: not found" "aws fixture" FAKE_FIXTURE=missing
attack "aws fixture renamed in tofu, its new name listed" "aws extra: sd-aws-fixture-eks-v2 isn.t in the inventory" "gcp fixture" \
  FAKE_AWS=missing FAKE_AWS_CLUSTERS="sd-aws-fixture-eks-v2\n"
attack "aws cluster list errors" "aws extra: couldn.t list" "gcp fixture" FAKE_AWS_CLUSTERS=fail
attack "aws cluster list empty" "aws extra: the list of us-east-2 left out sd-aws-fixture-eks" "gcp fixture" FAKE_AWS_CLUSTERS=" "
attack "an old aws cluster not in the inventory" "aws extra: sd-e2e-0101abcd isn.t in the inventory, up" "gcp fixture" \
  FAKE_AWS_CLUSTERS="sd-aws-fixture-eks\nsd-e2e-0101abcd\n"
attack "an aws cluster made at a time not known" "aws extra: sd-e2e-0101abcd isn.t in the inventory, made at a time not known" "gcp fixture" \
  FAKE_AWS_CLUSTERS="sd-aws-fixture-eks\nsd-e2e-0101abcd\n" FAKE_AWS_CREATED=None
attack "a second node group on the aws fixture" "aws extra: spare of sd-aws-fixture-eks isn.t sd-aws-fixture-ng" "gcp fixture" \
  FAKE_AWS_NGS="sd-aws-fixture-ng\nspare\n"
attack "aws node group list empty" "aws extra: couldn.t list the node groups" "gcp fixture" FAKE_AWS_NGS=""
attack "gcp cluster list errors" "gcp extra: couldn.t list" "aws fixture" FAKE_GKE_CLUSTERS=fail
attack "gcp cluster list empty" "gcp extra: the list of sd-gcp-fixture-stub left out" "aws fixture" FAKE_GKE_CLUSTERS=" "
attack "an old gcp cluster not in the inventory" "gcp extra: shop-test in us-central1-a isn.t in the inventory" "aws fixture" \
  FAKE_GKE_CLUSTERS="sd-gcp-fixture-gke\tus-central1-a\t2026-01-01T00:00:00Z\nshop-test\tus-central1-a\t2026-01-01T00:00:00Z\n"
attack "a second pool on the gcp fixture" "gcp extra: spare of sd-gcp-fixture-gke" "aws fixture" FAKE_GKE_POOLS="sd-gcp-fixture-pool\nspare\n"
attack "Azure cluster list errors" "azure extra: couldn.t list" "aws fixture" FAKE_AZ_CLUSTERS=fail
attack "Azure cluster list leaves out std" "azure extra: the list of setdrift-testclusters-rg left out setdrift-test-std" "aws fixture" FAKE_AZ_CLUSTERS=" "
attack "a third cluster in setdrift-testclusters-rg" "azure extra: platform in setdrift-testclusters-rg" "aws fixture" \
  FAKE_AZ_CLUSTERS="setdrift-test-std\nplatform\n"
attack "no gcp project" "gcp fixture: its state can.t be read" "aws fixture" TESTCLUSTERS_GCP_PROJECT=
# a cluster is the inventory's by its name and where it lives, so the fixture's name in another zone or region is an extra, whatever its age
attack "a second gcp fixture by name in another zone" "gcp extra: sd-gcp-fixture-gke in us-east1-b isn.t the fixture" "aws fixture" \
  FAKE_GKE_CLUSTERS="sd-gcp-fixture-gke\tus-central1-a\t2026-01-01T00:00:00Z\nsd-gcp-fixture-gke\tus-east1-b\t2025-06-01T00:00:00Z\n"
attack "a new gcp fixture by name in a region" "gcp extra: sd-gcp-fixture-gke in us-central1 isn.t the fixture" "aws fixture" \
  FAKE_GKE_CLUSTERS="sd-gcp-fixture-gke\tus-central1-a\t2026-01-01T00:00:00Z\nsd-gcp-fixture-gke\tus-central1\t$(date -u +%Y-%m-%dT%H:%M:%SZ)\n"
attack "the gcp fixture listed only in another zone" "gcp extra: the list of sd-gcp-fixture-stub left out sd-gcp-fixture-gke in us-central1-a" "aws fixture" \
  FAKE_GKE_CLUSTERS="sd-gcp-fixture-gke\tus-east1-b\t2026-01-01T00:00:00Z\n"
attack "the gcp fixture listed with no location" "gcp extra: the list of sd-gcp-fixture-stub left out" "aws fixture" \
  FAKE_GKE_CLUSTERS="sd-gcp-fixture-gke\n"
attack "a gcp cluster made in the future" "gcp extra: shop-test in us-central1-a isn.t in the inventory, made [0-9]* minutes from now" "aws fixture" \
  FAKE_GKE_CLUSTERS="sd-gcp-fixture-gke\tus-central1-a\t2026-01-01T00:00:00Z\nshop-test\tus-central1-a\t2099-01-01T00:00:00Z\n"
attack "an aws cluster made in the future" "aws extra: sd-e2e-0101abcd isn.t in the inventory, made [0-9]* minutes from now" "gcp fixture" \
  FAKE_AWS_CLUSTERS="sd-aws-fixture-eks\nsd-e2e-0101abcd\n" FAKE_AWS_CREATED=2099-01-01T00:00:00Z
attack "a 3 day old aws cluster under a long idle time" "aws extra: sd-e2e-0101abcd isn.t in the inventory, up" - \
  TESTCLUSTERS_IDLE_MINUTES=9999 FAKE_AWS_CLUSTERS="sd-aws-fixture-eks\nsd-e2e-0101abcd\n" \
  FAKE_AWS_CREATED="$(python3 -I -c 'import datetime; print((datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=3)).strftime("%Y-%m-%dT%H:%M:%SZ"))')"
attack "an aws cluster named None" "aws extra: None isn.t in the inventory" "gcp fixture" FAKE_AWS_CLUSTERS="sd-aws-fixture-eks\nNone\n"
attack "aws node group list errors" "aws extra: couldn.t list the node groups or pools of sd-aws-fixture-eks" "gcp fixture" FAKE_AWS_NGS=fail
attack "gcp pool list leaves out the fixture's pool" "gcp extra: the list of sd-gcp-fixture-gke's node groups or pools left out sd-gcp-fixture-pool" "aws fixture" \
  FAKE_GKE_POOLS="spare\n"
attack "a second cluster in the Azure fixture's group" "azure extra: platform in setdrift-fixtures-rg" "aws fixture" FAKE_AZ_FX_CLUSTERS="setdrift-fixture\nplatform\n"
attack "Azure fixture group list errors" "azure extra: couldn.t list the clusters of setdrift-fixtures-rg" "aws fixture" FAKE_AZ_FX_CLUSTERS=fail
attack "Azure fixture group list leaves out the fixture" "azure extra: the list of setdrift-fixtures-rg left out setdrift-fixture" "aws fixture" FAKE_AZ_FX_CLUSTERS=" "
attack "a user pool added to the Azure fixture" "azure extra: spare of setdrift-fixture isn.t" "aws fixture" FAKE_AZ_FX_POOLS="system\nplatformci\ninfra\nspare\n"
attack "Azure fixture pool list errors" "azure extra: couldn.t list the node groups or pools of setdrift-fixture" "aws fixture" FAKE_AZ_FX_POOLS=fail
attack "Azure fixture pool list leaves out a runner pool" "azure extra: the list of setdrift-fixture's node groups or pools left out infra" "aws fixture" \
  FAKE_AZ_FX_POOLS="system\nplatformci\n"
attack "a second pool on std" "azure extra: spare of setdrift-test-std" "aws fixture" FAKE_AZ_STD_POOLS="system\nspare\n"
reset
check "the backstop's az aks calls are reads, each naming the subscription and its group, the fixture's pools listed in the fixture's" \
  bash -c '"$0" backstop --dry-run >/dev/null 2>&1; ! grep "^az aks" "$FAKE_LOG" | grep -vE "^az aks (show|list|nodepool list) --subscription setdrift-mfs-sub --resource-group setdrift-(testclusters|fixtures|e2e-testing)-rg( |$)" &&
    grep -q "^az aks nodepool list --subscription setdrift-mfs-sub --resource-group setdrift-fixtures-rg --cluster-name setdrift-fixture " "$FAKE_LOG"' "$t"
check "az_aks passes nodepool list on the fixture and refuses any other nodepool verb, and another cluster's name" \
  bash -c 'src=$(sed -n "/^az_aks() {/,/^}/p" "$0"); eval "$src"; source "$(dirname "$0")/azure-guard.sh"; say() { echo "$*"; }
    group_of() { echo setdrift-fixtures-rg; }; az() { echo "az $*"; }; sub=setdrift-mfs-sub mode=fixture fixture_name=setdrift-fixture fixture_rg=setdrift-fixtures-rg
    az_aks nodepool list --cluster-name setdrift-fixture >/dev/null && ! az_aks nodepool scale --cluster-name setdrift-fixture -n infra -c 3 2>/dev/null &&
    ! az_aks nodepool delete --cluster-name setdrift-fixture 2>/dev/null && ! az_aks nodepool list --cluster-name platform >/dev/null 2>&1' "$t"
# a login that worked for status and ends before extras lists that cloud fails, never a quiet skip
attack "aws login ends between status and extras" "aws extra: couldn.t sign in" "gcp fixture" FAKE_STS_OK=1 E2E_RETRY_FIRST_PAUSE=0 E2E_CLI_DEADLINE=2
attack "gcp login ends between status and extras" "gcp extra: couldn.t sign in" "aws fixture" FAKE_PROJ_OK=1 E2E_RETRY_FIRST_PAUSE=0 E2E_CLI_DEADLINE=2
attack "a malformed aws region" "aws fixture: its state can.t be read" "gcp fixture" FIXTURE_AWS_REGION="us east"
# the places an e2e run makes clusters in are listed too, and a cluster past the idle time there fails
ago() { python3 -I -c 'import datetime, sys; print((datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(minutes=int(sys.argv[1]))).strftime("%Y-%m-%dT%H:%M:%SZ"))' "$1"; }
attack "an AKS cluster a run left in the e2e group" "azure extra: setdrift-e2e-aks-1 in setdrift-e2e-testing-rg isn.t in the inventory, up" "aws fixture" \
  FAKE_AZ_E2E_CLUSTERS="setdrift-e2e-aks-1\t2026-01-01T00:00:00Z\n"
attack "an AKS cluster in the e2e group with no created-at" "azure extra: shop in setdrift-e2e-testing-rg isn.t in the inventory, made at a time not known" "aws fixture" \
  FAKE_AZ_E2E_CLUSTERS="shop\tNone\n"
attack "the Azure fixture's name in the e2e group" "azure extra: setdrift-fixture in setdrift-e2e-testing-rg isn.t in the inventory" "aws fixture" \
  FAKE_AZ_E2E_CLUSTERS="setdrift-fixture\t$(ago 1)\n"
attack "e2e group list errors" "azure extra: couldn.t list the clusters of setdrift-e2e-testing-rg" "aws fixture" FAKE_AZ_E2E_CLUSTERS=fail
attack "a GKE cluster a run left in the e2e project" "gcp extra: setdrift-e2e-1 in us-central1-a of sd-e2e-stub isn.t in the inventory, up" "aws fixture" \
  FAKE_GKE_E2E="setdrift-e2e-1\tus-central1-a\t2026-01-01T00:00:00Z\n"
attack "the gcp fixture's name and zone in the e2e project" "gcp extra: sd-gcp-fixture-gke in us-central1-a of sd-e2e-stub isn.t the fixture" "aws fixture" \
  FAKE_GKE_E2E="sd-gcp-fixture-gke\tus-central1-a\t$(ago 1)\n"
attack "no e2e gcp project" "gcp extra: no e2e project set" "aws fixture" TESTCLUSTERS_GCP_E2E_PROJECT= GCP_PROJECT=sd-e2e-stub
attack "gke list with locations not answering" "gcp extra: some locations of sd-gcp-fixture-stub didn.t answer" "aws fixture" FAKE_GKE_PARTIAL=1
attack "an EKS cluster in another region" "aws extra: sd-e2e-0101abcd in us-west-2 isn.t in the inventory, up" "gcp fixture" \
  FAKE_AWS_WEST="sd-e2e-0101abcd\n"
attack "the aws fixture's name in another region" "aws extra: sd-aws-fixture-eks in us-west-2 isn.t the fixture" "gcp fixture" FAKE_AWS_WEST="sd-aws-fixture-eks\n"
attack "another region's list errors" "aws extra: couldn.t list the EKS clusters of us-west-2" "gcp fixture" FAKE_AWS_WEST=fail
attack "the region list errors" "aws extra: couldn.t list the regions" "gcp fixture" FAKE_AWS_REGIONS=fail
attack "a test cluster past the idle time but under twice it" "aws extra: sd-e2e-0101abcd isn.t in the inventory, up" "gcp fixture" \
  FAKE_AWS_CLUSTERS="sd-aws-fixture-eks\nsd-e2e-0101abcd\n" FAKE_AWS_CREATED="$(ago 90)"
check "az_aks takes a node pool's -n as the pool, not a cluster" \
  bash -c 'src=$(sed -n "/^az_aks() {/,/^}/p" "$0"); eval "$src"; say() { echo "$*"; }; guard_aks_op() { [[ $2 == setdrift-test-std ]]; }
    group_of() { echo setdrift-testclusters-rg; }; az() { :; }; sub=setdrift-mfs-sub mode=std fixture_name=setdrift-fixture
    az_aks nodepool show --cluster-name setdrift-test-std -n system >/dev/null && ! az_aks nodepool show --cluster-name platform -n system >/dev/null' "$t"
# the Makefile's e2e-ready and e2e-down take the cloud, a stub stands for each script
mk=$tmp/mk
mkdir -p "$mk/test/e2e"
cp "$here/../../Makefile" "$mk/"
for s in cluster testclusters populate; do printf '#!/bin/sh\necho %s "$@"\n' "$s" >"$mk/test/e2e/$s.sh"; chmod +x "$mk/test/e2e/$s.sh"; done
check "make e2e-ready and e2e-down run the cloud CLOUD names, EKS by default" \
  bash -c 'm() { env -u CLOUD MAKEFLAGS= make -s --no-print-directory -C "$0" "$@" 2>/dev/null; }
    [[ $(m e2e-ready) == "cluster ensure" && $(m e2e-down CLOUD=aws) == "cluster down" && $(m e2e-ready CLOUD=gcp) == "testclusters up gcp fixture" &&
      $(m e2e-down CLOUD=azure) == "testclusters down azure fixture" ]] && ! m e2e-down CLOUD=oci && ! m e2e-populate CLOUD=gcp' "$mk"

# the reads that must still pass, a count gcloud leaves out at 0, a missing std or auto, a young cluster a test made
pass_read() {
  local what=$1
  shift
  reset
  check "clean, $what: the run passes, 5 of 5" \
    bash -c 'out=$(env "${@:1}" "$0" backstop --dry-run 2>&1) && grep -q "checked 5 of 5 test clusters, 0 failed" <<<"$out" || { printf "    said: %s\n" "$out" | tail -4; exit 1; }' "$t" "$@"
}
pass_read "gcp count left out at 0" FAKE_GKE="RUNNING" FAKE_AWS="$(printf 'ACTIVE\t0')"
pass_read "std and auto missing" FAKE_STD=missing FAKE_AZ_CLUSTERS=" " FAKE_GKE="$(printf 'RUNNING\t0')" FAKE_AWS="$(printf 'ACTIVE\t0')"
pass_read "a young aws cluster a test made" FAKE_AWS_CLUSTERS="sd-aws-fixture-eks\nsd-e2e-0101abcd\n" FAKE_AWS_CREATED="$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  FAKE_GKE="$(printf 'RUNNING\t0')" FAKE_AWS="$(printf 'ACTIVE\t0')"
# a node group or pool that wants 0 but whose instances still bill is up, never down
reset
up_two_hours
check "aws at desiredSize 0 with 2 instances still running reads up" \
  bash -c 'out=$(FAKE_AWS=$(printf "ACTIVE\t0") FAKE_EC2_N=2 "$0" backstop --dry-run 2>&1); grep -q "aws fixture: up 120 minutes with no test running, would down it" <<<"$out"' "$t"
check "gcp with its count left out and 2 instances running reads up" \
  bash -c 'out=$(FAKE_GKE=RUNNING FAKE_GCE_N=2 "$0" backstop --dry-run 2>&1); grep -q "gcp fixture: up 120 minutes with no test running, would down it" <<<"$out"' "$t"
# after the scale, an Auto Scaling group that can't be found never counts as gone, and one found with no instance does
reset
check "down on aws fails when its Auto Scaling group can't be found after the scale" \
  bash -c 'out=$(TESTCLUSTERS_DOWN_WAIT=1 FAKE_ASG_FOUND=no FAKE_AWS=$(printf "ACTIVE\t3") "$0" down aws fixture 2>&1); rc=$?; ((rc != 0)) && grep -q "isn.t confirmed off" <<<"$out"' "$t"
reset
check "down on aws passes when its Auto Scaling group is found with no instance left" \
  bash -c 'FAKE_EC2_AFTER="" FAKE_AWS=$(printf "ACTIVE\t3") "$0" down aws fixture >/dev/null 2>&1' "$t"
reset
check "down on gcp fails while an instance of the pool still runs" \
  bash -c 'out=$(TESTCLUSTERS_DOWN_WAIT=1 FAKE_GCE_AFTER="gke-node-0\tRUNNING\n" FAKE_GKE=$(printf "RUNNING\t3") "$0" down gcp fixture 2>&1); rc=$?; ((rc != 0)) && grep -q "isn.t confirmed off" <<<"$out"' "$t"
# one cluster's read that dies (an unbound variable under set -u) is that cluster's unknown, and status still reads the rest
check "a status_line that dies reads that cluster unknown, and the others still print" \
  bash -c 'src=$(sed -n "/^status() {/,/^}/p" "$0"); eval "$src"; say() { :; }; use_cloud() { cloud=$1; }; check_login() { :; }; lock_held() { return 1; }
    cluster_of() { echo shop; }
    status_line() { set -u; if [[ $cloud == aws ]]; then echo "$nope"; fi; printf "%s\t%s\tdown\t\tno\n" "$cloud" "$1"; }
    out=$(status --tsv 2>/dev/null) && grep -q "$(printf "aws\tfixture\tunknown\t\tno")" <<<"$out" &&
    grep -q "$(printf "gcp\tfixture\tdown")" <<<"$out" && [[ $(grep -c . <<<"$out") == 5 ]]' "$t"
check "a status line that isnt clean reads unknown" \
  bash -c 'src=$(sed -n "/^status() {/,/^}/p" "$0"); eval "$src"; say() { :; }; use_cloud() { cloud=$1; }; check_login() { :; }; lock_held() { return 1; }
    cluster_of() { echo shop; }; status_line() { printf "%s\t%s\tbogus\t12x\tmaybe\n" "$cloud" "$1"; }
    out=$(status --tsv) && [[ $(grep -c "$(printf "\tunknown\t\tno")" <<<"$out") == 5 ]]' "$t"
check "a status that stops part way fails every cluster it didnt reach" \
  bash -c 'src=$(sed -n "/^backstop() {/,/^}/p" "$0"); eval "$src"; say() { echo "$*"; }; usage() { exit 2; }; check_down_wait() { :; }; extras() { :; }
    inventory="azure:std azure:auto azure:fixture aws:fixture gcp:fixture"
    status() { printf "azure\tstd\tdown\t\tno\n"; exit 1; }
    rc=0; out=$(backstop --dry-run) || rc=$?; ((rc != 0)) && grep -q "checked 1 of 5 test clusters, 4 failed" <<<"$out"' "$t"
check "a line for a cluster outside the inventory or with a bad field fails" \
  bash -c 'src=$(sed -n "/^backstop() {/,/^}/p" "$0"); eval "$src"; say() { echo "$*"; }; usage() { exit 2; }; check_down_wait() { :; }; extras() { :; }
    inventory="azure:std"
    status() { printf "azure\tstd\tdown\t\tno\noci\tfixture\tdown\t\tno\nazure\tstd\tweird\t\tno\n"; }
    rc=0; out=$(backstop --dry-run) || rc=$?; ((rc != 0)) && grep -q "FAILED: oci fixture: status gave a line that isn.t clean" <<<"$out" &&
    grep -q "FAILED: azure std: status read its power as weird" <<<"$out"' "$t"

# a lock folder with no pid yet is a run between its mkdir and its pid, held while its younger than 60 seconds, and so is a takeover
reset
up_two_hours
mkdir -p "$locks/testcluster-aws-fixture"
check "a lock folder made just now with no pid yet is held" \
  bash -c 'out=$("$0" status --tsv 2>/dev/null) && grep -qE "^aws.fixture.up.72[0-9]{2}.yes$" <<<"$out"' "$t"
touch -t 202601010000 "$locks/testcluster-aws-fixture"
check "a lock folder with no pid an hour old is free" \
  bash -c 'out=$("$0" status --tsv 2>/dev/null) && grep -qE "^aws.fixture.up.72[0-9]{2}.no$" <<<"$out"' "$t"
mkdir -p "$locks/testcluster-aws-fixture.takeover"
check "a takeover made just now with no pid yet is held" \
  bash -c 'out=$("$0" status --tsv 2>/dev/null) && grep -qE "^aws.fixture.up.72[0-9]{2}.yes$" <<<"$out"' "$t"
rm -rf "$locks/testcluster-aws-fixture" "$locks/testcluster-aws-fixture.takeover"
sleep 60 &
live=$!
mkdir -p "$locks/testcluster-aws-fixture.takeover"
echo "$live" >"$locks/testcluster-aws-fixture.takeover/pid"
check "a takeover a live run holds is held" \
  bash -c 'out=$("$0" status --tsv 2>/dev/null) && grep -qE "^aws.fixture.up.72[0-9]{2}.yes$" <<<"$out"' "$t"
rm -rf "$locks/testcluster-aws-fixture.takeover"

# the backstop reads the lock again and takes it around down, so a test that took it after status read it keeps its cluster
reset
up_two_hours
check "backstop leaves a fixture a live test locked after status read it" \
  bash -c 'out=$(FAKE_TAKE_LOCK=$1/testcluster-aws-fixture FAKE_LOCK_PID=$2 "$0" backstop 2>&1) &&
    grep -q "aws fixture: a test took its lock, left on" <<<"$out" && ! grep -q "update-nodegroup-config .*desiredSize=0" "$FAKE_LOG" &&
    grep -q "clusters resize .*--num-nodes 0" "$FAKE_LOG"' "$t" "$locks" "$live"
rm -rf "$locks/testcluster-aws-fixture"
reset
up_two_hours
check "backstop leaves a fixture a test is locking, its pid not yet written" \
  bash -c 'out=$(FAKE_TAKE_LOCK=$1/testcluster-aws-fixture "$0" backstop 2>&1) &&
    grep -q "aws fixture: a test took its lock, left on" <<<"$out" && ! grep -q "update-nodegroup-config .*desiredSize=0" "$FAKE_LOG"' "$t" "$locks"
rm -rf "$locks/testcluster-aws-fixture"
reset
up_two_hours
check "backstop gives back the lock it took around down" \
  bash -c '"$0" backstop 2>/dev/null && grep -q "update-nodegroup-config .*desiredSize=0" "$FAKE_LOG" && [[ -z $(ls -A "$1") ]]' "$t" "$locks"

# down by hand refuses while another live process holds the lock, and the test that holds it can still down its own cluster
reset
mkdir -p "$locks/testcluster-aws-fixture"
echo "$live" >"$locks/testcluster-aws-fixture/pid"
check "down by hand refuses while a test holds the lock" \
  bash -c 'out=$("$0" down aws fixture 2>&1); rc=$?; ((rc != 0)) && grep -q "REFUSED: a test holds the lock" <<<"$out" && ! grep -q "update-nodegroup-config" "$FAKE_LOG"' "$t"
rm -rf "$locks/testcluster-aws-fixture"
reset
check "down from the test that holds the lock goes ahead" \
  bash -c 'mkdir -p "$1/testcluster-aws-fixture" && echo $$ >"$1/testcluster-aws-fixture/pid" && "$0" down aws fixture 2>/dev/null; rc=$?; rm -rf "$1/testcluster-aws-fixture"; ((rc == 0)) && grep -q "update-nodegroup-config .*desiredSize=0" "$FAKE_LOG"' "$t" "$locks"
kill "$live" 2>/dev/null || true
wait "$live" 2>/dev/null || true

# up and the backstop start only on the Studio, since the locks and stamps they read are on the host, E2E_NOT_STUDIO=1 overrides with a warning
reset
check "up refuses on a host that isnt the Studio, before any call" \
  bash -c 'out=$(FAKE_HOST=laptop "$0" up aws fixture 2>&1); rc=$?; ((rc != 0)) && grep -q "REFUSED: up aws fixture starts only on the Studio, this is laptop" <<<"$out" && [[ ! -s $FAKE_LOG ]]' "$t"
check "the backstop refuses on a host that isnt the Studio" \
  bash -c 'out=$(FAKE_HOST=laptop "$0" backstop 2>&1); rc=$?; ((rc != 0)) && grep -q "REFUSED: backstop starts only on the Studio" <<<"$out"' "$t"
reset
up_two_hours
check "the backstop dry run reads from any host" bash -c 'FAKE_HOST=laptop "$0" backstop --dry-run >/dev/null 2>&1' "$t"
reset
check "E2E_NOT_STUDIO=1 lets up start on another host, with a warning" \
  bash -c 'out=$(FAKE_HOST=laptop E2E_NOT_STUDIO=1 FAKE_AWS=$(printf "ACTIVE\t0") FAKE_NODES=3 "$0" up aws fixture 2>&1) && grep -q "WARNING: up aws fixture on laptop, not the Studio" <<<"$out"' "$t"

# a failed read never turns into "off": not a node list, not a profile the aws cli cant find
reset
check "the backstop fails a scale whose nodes dont go, as the script has set -e off there" \
  bash -c 'src=$(sed -n "/^down_scaled() {/,/^}/p;/^still_billing() /p" "$0")
    say() { echo "$*" >&2; }; check_login() { :; }; cluster_of() { echo shop; }; kubeconfig() { :; }; settled() { :; }; nodes_gone() { return 1; }
    instances_gone() { return 1; }; check_down_wait() { :; }; show() { echo "ACTIVE 3"; }; scale() { :; }; unstamp() { echo unstamped; }; e2e_wait_until() { shift 2; "$@"; }
    eval "$src"; mode=fixture np=ng down_wait=60
    for cloud in aws gcp; do rc=0; out=$(down_scaled 2>&1) || rc=$?; ((rc != 0)) && grep -q "confirmed off" <<<"$out" && ! grep -qE "unstamped|has 0 nodes" <<<"$out" || exit 1; done' "$t"
check "auto nodes that cant be listed arent gone" \
  bash -c 'if grep -q "^auto_nodes_gone() {.*}\$" "$0"; then p="/^auto_nodes_gone() /p"; else p="/^auto_nodes_gone() {/,/^}/p"; fi
    src=$(sed -n "$p" "$0"); eval "$src"; kc() { return 1; }; pool=shop; ! auto_nodes_gone' "$t"
check "a profile the aws cli cant find doesnt make a cluster missing" \
  bash -c 'source "$1"; p="/^show() {/,/^}/p"; src=$(sed -n "$p" "$0"); eval "$src"; cloud=aws
    read_state() { echo "The config profile (setdrift) could not be found" >&2; return 255; }; ! show shop >/dev/null 2>&1' "$t" "$here/e2e-lib.sh"

# claims, a run's own clusters past the idle time, run a and run b are live, their claims written by e2e_claim
claim_two() {
  reset
  up_two_hours
  rm -rf "${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/claims"
}
# claimed_check takes a name, the claim file's line or nothing, and whether the backstop must alarm on setdrift-e2e-aks-1
claimed_check() {
  claim_two
  check "claim, $1" bash -c 'source "$1"; f=$(e2e_claim_file azure setdrift-e2e-aks-1); mkdir -p "$(dirname "$f")"
    [[ -z $2 ]] || echo "$2" >"$f"
    out=$(FAKE_AZ_E2E_CLUSTERS="setdrift-e2e-aks-1\t2026-01-01T00:00:00Z\n" "$0" backstop --dry-run azure 2>&1) || true
    if [[ $3 == alarms ]]; then grep -q "FAILED: azure extra: setdrift-e2e-aks-1 " <<<"$out"
    else grep -q "setdrift-e2e-aks-1 in .*claimed by a run still going" <<<"$out" && ! grep -q "FAILED: azure extra" <<<"$out"; fi' \
    "$t" "$here/e2e-lib.sh" "$2" "$3"
}
claimed_check "a live run's fresh claim suppresses the alert" "$$ run-a $(date +%s)" quiet
claimed_check "a stale heartbeat alarms" "$$ run-a $(($(date +%s) - 7200))" alarms
claimed_check "an ended run's claim alarms" "99999999 run-a $(date +%s)" alarms
claimed_check "no claim alarms" "" alarms
claimed_check "a claim with no heartbeat alarms" "$$ run-a" alarms
claim_two
check "claim, two runs never cover each other's clusters, and a given back or crashed one alarms" \
  bash -c 'source "$1"; e2e_spare() { :; }
    list="setdrift-e2e-aks-a\t2026-01-01T00:00:00Z\nsetdrift-e2e-aks-b\t2026-01-01T00:00:00Z\n"
    read_backstop() { FAKE_AZ_E2E_CLUSTERS=$list "$0" backstop --dry-run azure 2>&1 || true; }
    alarms() { grep -q "FAILED: azure extra: setdrift-e2e-aks-$1 " <<<"$out"; }
    e2e_claim run-a azure setdrift-e2e-aks-a
    out=$(read_backstop); ! alarms a && alarms b || exit 1
    # run b is another process, which claims its own and dies without giving it back
    bash -c "source \"\$0\"; e2e_spare() { :; }; e2e_claim run-b azure setdrift-e2e-aks-b; sleep 30" "$1" >/dev/null 2>&1 & b=$!
    for _ in $(seq 100); do [[ -s $(e2e_claim_file azure setdrift-e2e-aks-b) ]] && break; sleep 0.1; done
    out=$(read_backstop); ! alarms a && ! alarms b || exit 1
    kill -KILL $b; wait $b 2>/dev/null
    out=$(read_backstop); ! alarms a && alarms b || exit 1
    e2e_unclaim
    out=$(read_backstop); alarms a && alarms b' "$t" "$here/e2e-lib.sh"
claim_two
check "claim, the heartbeat is renewed while the run lives" \
  bash -c 'source "$1"; e2e_spare() { :; }; export E2E_CLAIM_BEAT=1
    e2e_claim run-a azure shop; f=$(e2e_claim_file azure shop); echo "$$ run-a 1" >"$f"; sleep 3
    e2e_claimed_by_run azure shop 60; rc=$?; e2e_unclaim; ((rc == 0)) && [[ ! -e $f ]]' "$t" "$here/e2e-lib.sh"

((fails == 0)) || { echo "$fails failed"; exit 1; }
echo "testclusters-test: ok"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
