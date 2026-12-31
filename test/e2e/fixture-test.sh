#!/usr/bin/env bash
# tests fixture-lib.sh and fixture-cloud.sh without a cluster or a cloud, with a fake kubectl, curl, aws, gcloud and az on PATH
# it checks a fixture run renames and labels what it applies, refuses to apply over what isnt its own, finds only its own findings,
# never puts the API token in an argument, and that the cloud sweep finds and deletes only what the cloud made for the run
#
#   fixture-test.sh   prints ok or FAILED for each case, and exits 1 when any failed
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# shellcheck source=fixture-lib.sh
source "$here/fixture-lib.sh"
# shellcheck source=fixture-cloud.sh
source "$here/fixture-cloud.sh"
# shellcheck source=azure-guard.sh
source "$here/azure-guard.sh"
export E2E_RETRY_FIRST_PAUSE=0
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
export FAKE_LOG=$tmp/log FAKE_DIR=$tmp
: >"$FAKE_LOG"
fails=0

# expect takes a description and a command, and counts a failure when the command fails
expect() {
  local what=$1
  shift
  if "$@"; then say "ok: $what"; else say "FAILED: $what"; fails=$((fails + 1)); fi
}

# sh_eval takes code and, after a placeholder _, its arguments, and runs it in a subshell that has every function of this test
sh_eval() {
  local code=$1
  shift
  shift || true
  (eval "$code")
}

# the fake kubectl answers get -f with the objects in $FAKE_DIR/existing, a json list, logs every apply, and labels offline with the real kubectl
real_kubectl=$(command -v kubectl)
export real_kubectl
cat >"$tmp/bin/kubectl" <<'SH'
#!/usr/bin/env bash
echo "kubectl $*" >>"$FAKE_LOG"
case " $* " in
  *" label --local "*) exec "$real_kubectl" "$@" ;;
  *" get -f "*) cat "$FAKE_DIR/existing" ;;
  *" get namespace argocd "*) cat "$FAKE_DIR/argocd" 2>/dev/null ;;
  *" get namespace "* | *" get crd "*) ;;
  *" apply "*" -f - "*) cat >/dev/null ;;
  *" apply "*) ;;
  *" logs "*" --previous "*) cat "$FAKE_DIR/agent-prev.log" 2>/dev/null ;;
  *" logs "*) cat "$FAKE_DIR/agent.log" ;;
  *" get cronjobs,jobs,pods,configmaps -A -o json "*) cat "$FAKE_DIR/cronjobs" 2>/dev/null || echo '{"items": []}' ;;
  *" get services -A -o json "*) cat "$FAKE_DIR/services" 2>/dev/null || echo '{"items": []}' ;;
  *" get namespaces -o json "*) cat "$FAKE_DIR/namespaces" 2>/dev/null || echo '{"items": []}' ;;
  *) echo "unexpected kubectl $*" >&2; exit 9 ;;
esac
SH
# the fake curl logs its arguments, keeps the header it reads from stdin apart, and writes the CSV in $FAKE_DIR/findings.csv
cat >"$tmp/bin/curl" <<'SH'
#!/usr/bin/env bash
echo "curl $*" >>"$FAKE_LOG"
[[ $* == *"-H @-"* ]] && cat >"$FAKE_DIR/header"
out=$(sed -n 's/.*-o \([^ ]*\).*/\1/p' <<<"$*")
cp "$FAKE_DIR/findings.csv" "$out"
SH
# the fake hostname is the Studio's, studio, or the one in FAKE_HOST
cat >"$tmp/bin/hostname" <<'SH'
#!/usr/bin/env bash
echo "${FAKE_HOST:-studio}"
SH
chmod +x "$tmp/bin/"*
export PATH=$tmp/bin:$PATH
e2e_ctx=fake

export E2E_FIXTURE_RUN=0101abcd
p=sd-e2e-0101abcd-

# names and rendering
expect "e2e_ns renames a fixture namespace on a fixture run" test "$(e2e_ns sd-apps)" = "${p}apps"
expect "e2e_ns leaves any other namespace" test "$(e2e_ns shop)" = shop
expect "e2e_ns leaves sd-apps off a fixture run" test "$(E2E_FIXTURE_RUN='' e2e_ns sd-apps)" = sd-apps
cat >"$tmp/m.yaml" <<'YAML'
apiVersion: v1
kind: Namespace
metadata: {name: sd-apps}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: sd-apps-config, namespace: sd-apps}
data: {peer: "web.sd-apps.svc.cluster.local", other: "xsd-apps", both: "sd-apps sd-ssa"}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: sd-reader}
YAML
out=$(fx_render "$tmp/m.yaml")
docs=$(python3 -I -c 'import json,sys; print("\n".join(json.dumps(json.loads(d)) for d in sys.stdin.read().split("---\n") if d.strip()))' <<<"$out")
expect "fx_render prints one document per object, in their order" \
  test "$(jq -r '.kind' <<<"$docs" | tr '\n' ' ')" = "Namespace ConfigMap ClusterRole "
expect "fx_render renames whole names, in a host name and twice in a row too" \
  test "$(jq -r 'select(.kind == "ConfigMap") | [.metadata.namespace, .data.peer, .data.both] | join(" ")' <<<"$docs")" = "${p}apps web.${p}apps.svc.cluster.local ${p}apps ${p}ssa"
expect "fx_render renames the namespace itself" test "$(jq -r 'select(.kind == "Namespace") | .metadata.name' <<<"$docs")" = "${p}apps"
expect "fx_render leaves a longer name alone" \
  test "$(jq -r 'select(.kind == "ConfigMap") | [.metadata.name, .data.other] | join(" ")' <<<"$docs")" = "sd-apps-config xsd-apps"
expect "fx_render labels every object with the run" test "$(jq -r '.metadata.labels["setdrift.io/e2e-run"]' <<<"$docs" | sort -u)" = 0101abcd
expect "fx_render prints the file as it is off a fixture run" sh_eval 'diff <(E2E_FIXTURE_RUN= fx_render "$1") "$1" >/dev/null' _ "$tmp/m.yaml"
expect "fx_render refuses an odd run id" sh_eval '! E2E_FIXTURE_RUN="x y" fx_render "$1" >/dev/null 2>&1' _ "$tmp/m.yaml"

# the EKS storage class of a fixture run: named for the run, the provisioner the cluster runs, never a default, and named by the run's claims
sc=$(fx_eks_storage "$here/fixtures/05-storage-eks.yaml" ebs.csi.aws.com)
expect "the run's StorageClass is named for the run, with the provisioner given, labeled, not a default, and deletes its volumes with its claims" \
  test "$(jq -r '[.kind, .metadata.name, .provisioner, .metadata.labels["setdrift.io/e2e-run"], (.metadata.annotations | has("storageclass.kubernetes.io/is-default-class")), .reclaimPolicy] | join(" ")' <<<"$sc")" \
    = "StorageClass ${p}gp3 ebs.csi.aws.com 0101abcd false Delete"
expect "the run's StorageClass renders as it is" sh_eval 'fx_render - <<<"$1" | grep -q "\"name\": \"${p}gp3\""' _ "$sc"
expect "a fixture run refuses a default StorageClass, like the storage fixture as it is, and prints nothing of it" \
  sh_eval 'out=$(fx_render "$1" 2>&1); rc=$?; ((rc != 0)) && grep -q "REFUSED: the StorageClass gp3 would be a default class" <<<"$out" && ! grep -q "\"kind\"" <<<"$out"' _ "$here/fixtures/05-storage-eks.yaml"
expect "a fixture run refuses a StorageClass with the beta default annotation too" \
  sh_eval '! fx_render - >/dev/null 2>&1 <<<"{\"apiVersion\": \"storage.k8s.io/v1\", \"kind\": \"StorageClass\", \"metadata\": {\"name\": \"x\", \"annotations\": {\"storageclass.beta.kubernetes.io/is-default-class\": \"true\"}}, \"provisioner\": \"p\"}"'
claims=$(FX_STORAGE_CLASS=${p}gp3 fx_render "$here/fixtures/20-apps.yaml" | grep -v '^---$')
expect "with the run's class set, every claim and claim template of the apps fixture names it" \
  test "$(jq -r 'select(.kind == "PersistentVolumeClaim") | .spec.storageClassName, (select(.kind == "StatefulSet") | .spec.volumeClaimTemplates[]?.spec.storageClassName)' <<<"$claims"; \
    jq -r 'select(.kind == "StatefulSet") | .spec.volumeClaimTemplates[]?.spec.storageClassName' <<<"$claims" | sort -u)" = "$(printf '%s\n' "${p}gp3" "${p}gp3")"
expect "a claim that names its class keeps it" \
  test "$(FX_STORAGE_CLASS=${p}gp3 fx_render - <<<'{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": {"name": "c", "namespace": "sd-apps"}, "spec": {"storageClassName": "managed-csi"}}' | grep -v '^---$' | jq -r '.spec.storageClassName')" = managed-csi
expect "without the run's class, a claim names none, so AKS and GKE fixtures use the cluster's own default" \
  test "$(fx_render "$here/fixtures/20-apps.yaml" | grep -v '^---$' | jq -r 'select(.kind == "PersistentVolumeClaim") | .spec.storageClassName // "none"')" = none
# every cluster-scoped object a fixture run applies, on any cloud, carries the run's label, so fx_apply refuses one that isnt the run's,
# fx_record records it and the cleanup deletes it, and none is a default StorageClass
cluster_kinds="Namespace PriorityClass ClusterRole ClusterRoleBinding IngressClass CustomResourceDefinition StorageClass ValidatingWebhookConfiguration MutatingWebhookConfiguration"
all_cluster_scoped_run() {
  local f out
  for f in "$here"/fixtures/*.yaml; do
    if [[ $f == */05-storage-eks.yaml ]]; then out=$(fx_eks_storage "$f" ebs.csi.aws.com | fx_render -) || return 1
    else out=$(fx_render "$f") || return 1; fi
    grep -v '^---$' <<<"$out" | jq -e --arg k "$cluster_kinds" --arg run 0101abcd '($k | split(" ")) as $ks | select(.kind as $x | $ks | index($x))
      | (.metadata.labels["setdrift.io/e2e-run"] // "") != $run
        or ((.metadata.annotations // {})["storageclass.kubernetes.io/is-default-class"] == "true")' >/dev/null && { say "not the run's: $f"; return 1; }
  done
  return 0
}
expect "every cluster-scoped object of every fixture file carries the run's label, and none is a default StorageClass" all_cluster_scoped_run

# applying over what isnt the run's
echo '{"kind":"List","items":[{"kind":"ClusterRole","metadata":{"name":"sd-reader","labels":{}}}]}' >"$FAKE_DIR/existing"
: >"$FAKE_LOG"
expect "fx_apply refuses a file naming an object the run didnt make, and applies nothing" \
  sh_eval '! fx_apply "$1" 2>/dev/null && ! grep -q " apply " "$FAKE_LOG"' _ "$tmp/m.yaml"
echo '{"kind":"ClusterRole","metadata":{"name":"sd-reader","labels":{"setdrift.io/e2e-run":"0101abcd"}}}' >"$FAKE_DIR/existing"
: >"$FAKE_LOG"
expect "fx_apply applies over an object of the run" sh_eval 'fx_apply "$1" --server-side && grep -q " apply --server-side -f " "$FAKE_LOG"' _ "$tmp/m.yaml"
: >"$FAKE_DIR/existing"
: >"$FAKE_LOG"
expect "fx_apply applies a file with nothing of it in the cluster, the check given its -n" \
  sh_eval 'fx_apply "$1" -n argocd -- -n argocd && grep -q "get -f .* -n argocd --ignore-not-found" "$FAKE_LOG" && grep -q " apply -n argocd -f " "$FAKE_LOG"' _ "$tmp/m.yaml"
: >"$FAKE_LOG"
expect "fx_apply off a fixture run is kubectl apply of the file, unchecked" \
  sh_eval 'E2E_FIXTURE_RUN= fx_apply "$1" && ! grep -q "get -f" "$FAKE_LOG" && grep -q " apply -f $1$" "$FAKE_LOG"' _ "$tmp/m.yaml"
echo "|argocd" >"$FAKE_DIR/argocd"
expect "fx_free says the fixture's own argocd isnt free" sh_eval '! fx_free argocd applications.argoproj.io'
echo "0101abcd|argocd" >"$FAKE_DIR/argocd"
expect "fx_free says an argocd of this run is free" fx_free argocd applications.argoproj.io

# ownership of a load balancer's address
expect "an address serving only the run's Services is the run's" fx_owned_by_run "${p}apps/web,${p}apps/api"
expect "an address shared with a Service of the fixture isnt" sh_eval '! fx_owned_by_run "$1"' _ "${p}apps/web,shop/front"
expect "an address with no Service isnt" sh_eval '! fx_owned_by_run ""'

# the run started at 10:00, see fx_record_start
start=2026-12-29T10:00:00Z
# the cluster's volumes: pvc-1 a provisioner made for a claim of the run, pvc-2 one for the fixture's shop,
# and pv-static a static volume with the Retain policy someone made by hand, bound to a claim of the run, neither labeled nor provisioned
# and one of each cloud a provisioner made for a claim before the run, Available with the Retain policy, that a claim of the run bound since,
# named for the old claim's uid, not the run's, and made before the run, so neither it nor its disk is ever the run's
# pvc-c-new, named for the run's claim but made before the run, and pvc-late, made since but not named for its claim, are neither
pv_prior() { # name, claim uid, made at, provisioner, handle
  echo "{\"metadata\": {\"name\": \"$1\", \"creationTimestamp\": \"$3\", \"annotations\": {\"pv.kubernetes.io/provisioned-by\": \"$4\"}},
    \"spec\": {\"persistentVolumeReclaimPolicy\": \"Retain\", \"claimRef\": {\"namespace\": \"${p}apps\", \"name\": \"$1\", \"uid\": \"$2\"}, \"csi\": {\"volumeHandle\": \"$5\"}}},"
}
pv_json() {
  cat <<JSON
{"items": [$(pv_prior pvc-0ld-aws new-aws 2026-11-02T08:00:00Z ebs.csi.aws.com vol-0prior)
  $(pv_prior pvc-0ld-gcp new-gcp 2026-11-02T08:00:00Z pd.csi.storage.gke.io projects/example-project/zones/us-central1-a/disks/pvc-0ld-gcp)
  $(pv_prior pvc-0ld-az new-az 2026-11-02T08:00:00Z disk.csi.azure.com /subscriptions/x/resourceGroups/mc/providers/Microsoft.Compute/disks/pvc-0ld-az)
  $(pv_prior pvc-c-new c-new 2026-12-29T09:59:59Z ebs.csi.aws.com vol-0cnew)
  $(pv_prior pvc-late c-late 2026-12-29T10:30:00Z ebs.csi.aws.com vol-0late)
  {"metadata": {"name": "pvc-1", "creationTimestamp": "2026-12-29T10:05:00Z", "annotations": {"pv.kubernetes.io/provisioned-by": "ebs.csi.aws.com"}},
    "spec": {"claimRef": {"namespace": "${p}apps", "name": "data", "uid": "1"}, "csi": {"volumeHandle": "vol-1"}}},
  {"metadata": {"name": "pvc-2", "annotations": {"pv.kubernetes.io/provisioned-by": "ebs.csi.aws.com"}}, "spec": {"claimRef": {"namespace": "shop", "name": "data"}, "csi": {"volumeHandle": "vol-2"}}},
  {"metadata": {"name": "pv-static"}, "spec": {"persistentVolumeReclaimPolicy": "Retain", "claimRef": {"namespace": "${p}apps", "name": "kept"},
    "csi": {"volumeHandle": "projects/example-project/zones/us-central1-a/disks/static-disk"}}},
  {"metadata": {"name": "pv-static-aws"}, "spec": {"claimRef": {"namespace": "${p}apps", "name": "kept-aws"}, "csi": {"volumeHandle": "vol-0static"}}}]}
JSON
}

# the record of what the run made, read with a kc that answers from fixed lists
rec2=$tmp/rec2.txt
echo "start $start" >"$rec2"
expect "fx_record keeps the run's namespaces, load balancer Services and their addresses, provisioned volumes and cluster-wide objects, none of the fixture's, no static volume" sh_eval '
  kc() {
    case "$*" in
      "get namespaces -o json") echo "{\"items\": [{\"metadata\": {\"name\": \"${p}apps\"}}, {\"metadata\": {\"name\": \"shop\"}}, {\"metadata\": {\"name\": \"argocd\", \"labels\": {\"setdrift.io/e2e-run\": \"0101abcd\"}}}]}" ;;
      "get services -A -o json") echo "{\"items\": [{\"metadata\": {\"namespace\": \"${p}apps\", \"name\": \"web\", \"uid\": \"u-1\"}, \"spec\": {\"type\": \"LoadBalancer\"},
          \"status\": {\"loadBalancer\": {\"ingress\": [{\"ip\": \"10.224.0.50\"}]}}},
        {\"metadata\": {\"namespace\": \"shop\", \"name\": \"front\", \"uid\": \"u-2\"}, \"spec\": {\"type\": \"LoadBalancer\"}, \"status\": {\"loadBalancer\": {\"ingress\": [{\"ip\": \"10.224.0.9\"}]}}},
        {\"metadata\": {\"namespace\": \"${p}apps\", \"name\": \"db\", \"uid\": \"u-3\"}, \"spec\": {\"type\": \"ClusterIP\"}}]}" ;;
      "get pv -o json") pv_json ;;
      *) echo "unexpected kc $*" >&2; return 9 ;;
    esac
  }
  fx_labeled() { echo "clusterroles.rbac.authorization.k8s.io -/sd-reader"; }
  fx_record "$1" && [[ $(cat "$1") == "$(printf "%s\n" "ns argocd" "ns ${p}apps" "ip 10.224.0.50" "obj clusterroles.rbac.authorization.k8s.io sd-reader" "pv pvc-1 ${p}apps/data vol-1" "svc ${p}apps/web u-1" "start $start" | sort)" ]]' _ "$rec2"
expect "fx_record without a start time takes no provisioned volume as the run's" sh_eval '
  kc() { case "$*" in "get namespaces -o json") echo "{\"items\": [{\"metadata\": {\"name\": \"${p}apps\"}}]}" ;; "get services -A -o json") echo "{\"items\": []}" ;; "get pv -o json") pv_json ;; *) return 9 ;; esac; }
  fx_labeled() { :; }
  fx_record "$1" && ! grep -q "^pv " "$1"' _ "$tmp/rec-nostart.txt"
# the volume from before the run is in no cloud's sweep, its disk stays
expect "the AWS sweep never takes the disk of a volume from before the run that a claim of the run bound" \
  sh_eval 'out=$(fx_recorded "$1" pv) && grep -q "vol-1" <<<"$out" && ! grep -qE "vol-0prior|vol-0cnew|vol-0late" <<<"$out"' _ "$rec2"
expect "the Azure sweep never takes the disk of a volume from before the run that a claim of the run bound" sh_eval '[[ $(fx_disks "$1" | tr "\n" " ") == "pvc-1 vol-1 " ]]' _ "$rec2"

# a volume of the run is deleted only when it carries the run's label or a provisioner made it for a claim of the run, never by its claim alone
printf '%s\n' "start $start" "ns ${p}apps" "pv pvc-dyn ${p}apps/data vol-1" "pv pvc-lab ${p}apps/logs vol-2" "pv pv-hand ${p}apps/cache vol-3" "pv pvc-moved ${p}apps/old vol-4" \
  "pv pvc-0ld-aws ${p}apps/pvc-0ld-aws vol-0prior" "pv pvc-0ld-gcp ${p}apps/pvc-0ld-gcp pvc-0ld-gcp" "pv pvc-0ld-az ${p}apps/pvc-0ld-az pvc-0ld-az" >"$tmp/rec-pv.txt"
expect "fx_delete_volumes deletes a provisioned or labeled volume of the run, never one made by hand, bound elsewhere since, or from before the run" sh_eval '
  kc() {
    case "$*" in
      "get pv pvc-dyn --ignore-not-found -o json") echo "{\"metadata\": {\"name\": \"pvc-dyn\", \"creationTimestamp\": \"2026-12-29T10:00:00Z\", \"annotations\": {\"pv.kubernetes.io/provisioned-by\": \"disk.csi.azure.com\"}}, \"spec\": {\"claimRef\": {\"namespace\": \"${p}apps\", \"uid\": \"dyn\"}}}" ;;
      "get pv pvc-0ld-"*) pv_json | jq -c ".items[] | select(.metadata.name == \"$3\")" ;;
      "get pv pvc-lab --ignore-not-found -o json") echo "{\"metadata\": {\"name\": \"pvc-lab\", \"labels\": {\"setdrift.io/e2e-run\": \"0101abcd\"}}, \"spec\": {}}" ;;
      "get pv pv-hand --ignore-not-found -o json") echo "{\"metadata\": {\"name\": \"pv-hand\"}, \"spec\": {\"claimRef\": {\"namespace\": \"${p}apps\"}}}" ;;
      "get pv pvc-moved --ignore-not-found -o json") echo "{\"metadata\": {\"name\": \"pvc-moved\", \"annotations\": {\"pv.kubernetes.io/provisioned-by\": \"disk.csi.azure.com\"}}, \"spec\": {\"claimRef\": {\"namespace\": \"shop\"}}}" ;;
      "delete pv "*) echo "$*" >>"$FAKE_DIR/pv-deletes" ;;
      *) echo "unexpected kc $*" >&2; return 9 ;;
    esac
  }
  : >"$FAKE_DIR/pv-deletes"
  fx_delete_volumes "$1" 2>/dev/null && [[ $(awk "{print \$3}" "$FAKE_DIR/pv-deletes" | sort | tr "\n" " ") == "pvc-dyn pvc-lab " ]]' _ "$tmp/rec-pv.txt"

# a helm release of the run whose install failed partway is uninstalled before its namespace goes, and what it made is checked gone
cat >"$tmp/bin/helm" <<'SH'
#!/usr/bin/env bash
echo "helm $*" >>"$FAKE_LOG"
case " $* " in
  *" list -n external-secrets -a -q "*) echo external-secrets ;;
  *" list "*) ;;
  *" get manifest external-secrets -n external-secrets "*) printf '%s\n' "apiVersion: apiextensions.k8s.io/v1" "kind: CustomResourceDefinition" "metadata: {name: externalsecrets.external-secrets.io}" ;;
  *" uninstall "*) ;;
  *) echo "unexpected helm $*" >&2; exit 9 ;;
esac
SH
chmod +x "$tmp/bin/helm"
echo '{"items": [{"metadata": {"name": "external-secrets", "labels": {"setdrift.io/e2e-run": "0101abcd"}}}, {"metadata": {"name": "shop"}}]}' >"$FAKE_DIR/namespaces"
rec3=$tmp/rec3.txt
: >"$rec3"
: >"$FAKE_LOG"
expect "fx_helm_uninstall keeps the manifest of each helm release in the run's namespaces, then uninstalls it, failed ones too" \
  sh_eval 'fx_helm_uninstall "$1" 2>/dev/null && grep -qx "helm external-secrets external-secrets" "$1" && grep -q "kind: CustomResourceDefinition" "$(fx_helm_file "$1" external-secrets external-secrets)" &&
    grep -q "helm --kube-context fake list -n external-secrets -a -q" "$FAKE_LOG" && grep -q "helm --kube-context fake uninstall external-secrets -n external-secrets --wait" "$FAKE_LOG" &&
    ! grep -q "list -n shop" "$FAKE_LOG"' _ "$rec3"
rm -f "$FAKE_DIR/namespaces"
expect "what a helm release of the run made that is still there fails the end check, unlabeled as it is" sh_eval '
  kc() {
    case "$*" in
      "get namespaces -o json") echo "{\"items\": []}" ;;
      "-n external-secrets get -f "*" --ignore-not-found -o name") echo "customresourcedefinition.apiextensions.k8s.io/externalsecrets.external-secrets.io" ;;
      "get pv -o json") echo "{\"items\": []}" ;;
      *) echo "unexpected kc $*" >&2; return 9 ;;
    esac
  }
  fx_labeled() { :; }
  [[ $(fx_cluster_left "$1") == "helm external-secrets/external-secrets customresourcedefinition.apiextensions.k8s.io/externalsecrets.external-secrets.io" ]]' _ "$rec3"
expect "once what the release made is gone, the end check finds nothing" sh_eval '
  kc() { case "$*" in "get namespaces -o json" | "get pv -o json") echo "{\"items\": []}" ;; *"get -f "*) ;; *) return 9 ;; esac; }
  fx_labeled() { :; }
  out=$(fx_cluster_left "$1") && [[ -z $out ]]' _ "$rec3"
echo '{"items": [{"kind": "Job", "metadata": {"name": "report", "namespace": "'"$p"'apps", "uid": "j1", "ownerReferences": [{"kind": "CronJob", "uid": "c1"}]}, "spec": {"template": {"spec": {}}}}]}' >"$FAKE_DIR/cronjobs"
expect "a Job a CronJob left in a namespace of the run fails the end check" sh_eval '
  kc() { case "$*" in "get namespaces -o json" | "get pv -o json") echo "{\"items\": []}" ;; *"get -f "*) ;; *) return 9 ;; esac; }
  fx_labeled() { :; }
  [[ $(fx_cluster_left "$1") == "cronjob-garbage Job ${p}apps/report is still in a namespace of the run" ]]' _ "$rec3"
rm "$FAKE_DIR/cronjobs"

# a cleanup without a record deletes nothing, a failed read of the resource types or of the helm releases is never taken for none
expect "fx_labeled fails when the cluster cant list its resource types" sh_eval '
  kc() { [[ $1 == api-resources ]] && return 1; echo "{\"items\": []}"; }
  ! fx_labeled cluster 2>/dev/null'
expect "fx_clean_cluster deletes nothing and returns 2 when what the run made cant be recorded" sh_eval '
  kc() { case "$*" in "get namespaces -o json") echo "{\"items\": [{\"metadata\": {\"name\": \"${p}apps\"}}]}" ;; "get services -A -o json") return 1 ;; *) echo "kc $*" >>"$FAKE_DIR/cc-calls" ;; esac; }
  # one try of each wait, so a cleanup that goes on past the record fails here, never waits
  e2e_wait_until() { "${@:3}"; }
  : >"$FAKE_DIR/cc-calls"
  fx_clean_cluster "$1" 2>/dev/null; rc=$?
  ((rc == 2)) && ! grep -q "delete\|patch" "$FAKE_DIR/cc-calls"' _ "$tmp/rec-cc.txt"
expect "fx_clean_cluster deletes no namespace and returns 2 when the helm releases of one cant be listed" sh_eval '
  kc() { case "$*" in "get namespaces -o json") echo "{\"items\": [{\"metadata\": {\"name\": \"${p}apps\"}}]}" ;; "get services -A -o json" | "get pv -o json") echo "{\"items\": []}" ;; *) echo "kc $*" >>"$FAKE_DIR/cc-calls" ;; esac; }
  fx_labeled() { :; }
  helm() { [[ " $* " == *" list "* ]] && { echo "Error: Kubernetes cluster unreachable" >&2; return 1; }; return 0; }
  e2e_wait_until() { "${@:3}"; }
  : >"$FAKE_DIR/cc-calls"
  E2E_RETRY_SECONDS=0 fx_clean_cluster "$1" 2>/dev/null; rc=$?
  ((rc == 2)) && ! grep -q "delete namespace" "$FAKE_DIR/cc-calls"' _ "$tmp/rec-cc.txt"

# the findings of the fixture org
rec=$tmp/made.txt
# argocd is a namespace the run installed and labeled, its Service argocd/x is recorded, but the clouds tag only what sits in sd-e2e-<run>- namespaces
printf '%s\n' "ns ${p}apps" "ns argocd" "obj clusterroles.rbac.authorization.k8s.io sd-reader" "svc ${p}apps/web 0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0" \
  "svc argocd/x 99998888-7777-6666-5555-444433332222" >"$rec"
fx_org_cluster=azure-fixture
export SETDRIFT_TOKEN=sdt_fake_token_value
cat >"$FAKE_DIR/findings.csv" <<CSV
api_group,kind,namespace,name,api_version,first_seen_at,last_changed_at,last_writer,present,deleted
apps,Deployment,${p}apps,web,v1,2026-12-29T10:00:00Z,,kubectl,true,false
,ConfigMap,shop,front,v1,2026-12-29T10:00:00Z,,kubectl,true,false
rbac.authorization.k8s.io,ClusterRole,,sd-reader,v1,2026-12-29T10:00:00Z,,kubectl,true,false
rbac.authorization.k8s.io,ClusterRole,,shop-reader,v1,2026-12-29T10:00:00Z,,kubectl,true,false
apps,Deployment,argocd,argocd-server,v1,2026-12-29T10:00:00Z,,kubectl,true,false
CSV
: >"$FAKE_LOG"
out=$(fx_findings_open "$rec")
expect "the run's findings are its namespaces' and its cluster-wide objects', none of the fixture's" \
  test "$out" = "$(printf '%s\n' "Deployment ${p}apps/web" "ClusterRole -/sd-reader" "Deployment argocd/argocd-server")"
expect "the token is sent in a header read from stdin, never in an argument" \
  sh_eval '! grep -q sdt_fake_token_value "$FAKE_LOG" && grep -q "Authorization: Bearer sdt_fake_token_value" "$FAKE_DIR/header"'
expect "the cluster's findings CSV is the one read" grep -q "https://app.setdrift.io/api/v1/clusters/azure-fixture/findings/export.csv" "$FAKE_LOG"
# the agent's log, its snapshot and sent lines paired by id, times as slog writes them, the agent's newest snapshot is the one judged
agent_line() { printf '{"time":"%s","level":"%s","msg":"%s","id":"%s"%s}\n' "$@"; }
agent_line 2026-12-01T21:07:00.123456789-06:00 INFO snapshot a ',"seq":4,"objects":10,"trigger":"watch"' >"$FAKE_DIR/agent.log"
agent_line 2026-12-01T21:07:01.5-06:00 INFO sent a ',"seq":4,"to":"ingest"' >>"$FAKE_DIR/agent.log"
export E2E_AGENT_QUIET=0 E2E_AGENT_POLL=0
expect "open findings of the run fail the check, within its time" \
  sh_eval '! E2E_FINDINGS_SECONDS=0 E2E_FINDINGS_POLL=0 fx_findings_check "$1" 0 0 2>/dev/null' _ "$rec"
expect "open findings fail at the deadline the check began with, the poll starts no wait of its own" \
  sh_eval 's=$(date +%s); fx_findings_end=$((s - 1)) E2E_FINDINGS_POLL=60; ! fx_findings_poll "$1" 2>/dev/null && (( $(date +%s) - s < 5 ))' _ "$rec"
head -1 "$FAKE_DIR/findings.csv" >"$FAKE_DIR/clean.csv"
grep shop "$FAKE_DIR/findings.csv" >>"$FAKE_DIR/clean.csv"
cp "$FAKE_DIR/findings.csv" "$FAKE_DIR/findings-open.csv"
mv "$FAKE_DIR/clean.csv" "$FAKE_DIR/findings.csv"
cp "$FAKE_DIR/findings.csv" "$FAKE_DIR/findings-clean.csv"
: >"$FAKE_LOG"
expect "after the agent sent its newest snapshot and no open finding of the run, the check passes" \
  sh_eval 'E2E_FINDINGS_SECONDS=5 fx_findings_check "$1" 0 0 2>/dev/null' _ "$rec"
expect "the agent's log is read whole, never since a time, so a snapshot sent before the check began counts, with its age" \
  sh_eval '! grep -q -- "--since" "$FAKE_LOG" && e2e_agent_sent 0 "$(date +%s)" <"$FAKE_DIR/agent.log" | grep -q "snapshot a, taken [0-9]*s before"'
agent_line 2026-12-02T03:00:00Z INFO snapshot b ',"seq":3' | cat - "$FAKE_DIR/agent.log" >"$FAKE_DIR/agent-tz.log"
expect "the newest snapshot is found by its time, whatever its offset" sh_eval 'e2e_agent_sent 0 0 <"$FAKE_DIR/agent-tz.log" | grep -q "snapshot a,"'
agent_line 2026-12-02T03:09:00Z INFO snapshot b ',"seq":5' >>"$FAKE_DIR/agent.log"
expect "a sent line of an older snapshot doesnt send the newest" sh_eval 'rc=0; e2e_agent_sent 0 0 <"$FAKE_DIR/agent.log" >/dev/null || rc=$?; ((rc == 3))'
expect "the newest snapshot not sent by the deadline fails the check, saying why" \
  sh_eval 'out=$(E2E_FINDINGS_SECONDS=0 fx_findings_check "$1" 0 0 2>&1) && exit 1; grep -q "FAILED: the agent sent no snapshot of the cleaned cluster by the findings check.s deadline, the agent.s newest snapshot b" <<<"$out"' _ "$rec"
agent_line 2026-12-02T03:09:02Z WARN sent b ',"seq":5,"note":"held by policy shop-7"' >>"$FAKE_DIR/agent.log"
expect "a sent line with a note, quarantined, is refused and fails at once, before the deadline" \
  sh_eval 's=$(date +%s); rc=0; out=$(E2E_FINDINGS_SECONDS=600 fx_findings_check "$1" 0 0 2>&1) || rc=$?; (( rc != 0 && $(date +%s) - s < 5 )) && grep -q "was sent with a note" <<<"$out" && ! grep -q "shop-7" <<<"$out"' _ "$rec"
agent_line 2026-12-01T21:09:00Z INFO snapshot b ',"seq":5' >"$FAKE_DIR/agent-drop.log"
agent_line 2026-12-01T21:09:02Z ERROR dropped b ',"seq":5,"reason":"the destination refused it for good"' >>"$FAKE_DIR/agent-drop.log"
expect "a dropped snapshot is refused" sh_eval 'rc=0; e2e_agent_sent 0 0 <"$FAKE_DIR/agent-drop.log" >/dev/null || rc=$?; ((rc == 2))'
expect "no snapshot counts while the agent may still take one after the run's objects went" \
  sh_eval 'rc=0; E2E_AGENT_QUIET=600 e2e_agent_sent 0 "$(date +%s)" <"$FAKE_DIR/agent-tz.log" >/dev/null || rc=$?; ((rc == 3))'
# a container restart during the cleanup, the snapshot and its sent line are in the log before it, the new container hasnt taken one yet
mv "$FAKE_DIR/agent.log" "$FAKE_DIR/agent-prev.log"
agent_line 2026-12-02T03:10:00Z INFO started "" >"$FAKE_DIR/agent.log"
sed -i.bak '/WARN/d' "$FAKE_DIR/agent-prev.log"
agent_line 2026-12-02T03:09:03Z INFO sent b ',"seq":5,"to":"ingest"' >>"$FAKE_DIR/agent-prev.log"
expect "a container restart keeps the lines the check pairs, read from the log before it" \
  sh_eval 'out=$(E2E_FINDINGS_SECONDS=5 fx_findings_check "$1" 0 0 2>&1) && grep -q "ok: the agent sent its newest snapshot b" <<<"$out"' _ "$rec"
rm -f "$FAKE_DIR/agent-prev.log" "$FAKE_DIR/agent-prev.log.bak"
# the axis of when the agent's snapshot was taken, against the cleanup that began at 12:00 and the run's objects gone at 12:10, 2026-12-01 UTC
B=1796126400 G=1796127000
# agent_case takes the log lines as time level msg id extra, five words each, and prints e2e_agent_sent's exit and line
agent_case() {
  local rc=0 out
  out=$(while (($# >= 5)); do agent_line "$1" "$2" "$3" "$4" "$5"; shift 5; done | e2e_agent_sent "$B" "$G") || rc=$?
  echo "$rc $out"
}
expect "a snapshot from before the cleanup never counts, however it was sent" sh_eval '
  [[ $(agent_case 2026-12-01T11:50:00Z INFO snapshot p "" 2026-12-01T11:50:01Z INFO sent p "") == "3 the agent took no snapshot since the cleanup began"* ]]'
expect "a 2020 snapshot then a capture that fails never counts" sh_eval '
  [[ $(agent_case 2020-01-01T00:00:00Z INFO snapshot p "" 2020-01-01T00:00:01Z INFO sent p "" 2026-12-01T12:05:00Z ERROR capture "" ",\"error\":\"x\"") == 3\ * ]]'
expect "a snapshot taken in the cleanup, before the objects were gone, counts with its age" sh_eval '
  [[ $(agent_case 2026-12-01T12:05:00Z INFO snapshot c "" 2026-12-01T12:05:01Z INFO sent c "") == "0 the agent sent its newest snapshot c, taken 300s before"* ]]'
expect "a snapshot taken after the objects were gone counts" sh_eval '
  [[ $(agent_case 2026-12-01T12:05:00Z INFO snapshot c "" 2026-12-01T12:05:01Z INFO sent c "" 2026-12-01T12:11:00Z INFO snapshot d "" 2026-12-01T12:11:01Z INFO sent d "") == "0 the agent sent its newest snapshot d, taken 60s after"* ]]'
expect "a capture that failed after the newest snapshot holds the check" sh_eval '
  [[ $(agent_case 2026-12-01T12:05:00Z INFO snapshot c "" 2026-12-01T12:05:01Z INFO sent c "" 2026-12-01T12:06:00Z ERROR capture "" ",\"error\":\"x\"") == "3 the agent'"'"'s capture failed at capture after its newest snapshot c"* ]]'
expect "a capture that failed before the newest snapshot doesnt" sh_eval '
  [[ $(agent_case 2026-12-01T12:04:00Z ERROR capture "" ",\"error\":\"x\"" 2026-12-01T12:05:00Z INFO snapshot c "" 2026-12-01T12:05:01Z INFO sent c "") == 0\ * ]]'
# a capture still going at the deadline, the newest snapshot shows the run's objects, so the poll fails the check red
agent_line 2026-12-01T12:05:00Z INFO snapshot c "" >"$FAKE_DIR/agent.log"
agent_line 2026-12-01T12:05:01Z INFO sent c "" >>"$FAKE_DIR/agent.log"
cp "$FAKE_DIR/findings-open.csv" "$FAKE_DIR/findings.csv"
expect "a capture still going at the deadline leaves the findings open, a red check, never a green one" \
  sh_eval '! E2E_FINDINGS_SECONDS=0 E2E_FINDINGS_POLL=0 fx_findings_check "$1" "$B" "$G" 2>/dev/null' _ "$rec"
cp "$FAKE_DIR/findings-clean.csv" "$FAKE_DIR/findings.csv"
expect "the check is skipped with a note without a token" sh_eval 'SETDRIFT_TOKEN= fx_findings_check "$1" 0 0 2>&1 | grep -q "SKIPPED: the fixture org findings check needs SETDRIFT_TOKEN"' _ "$rec"
expect "E2E_FINDINGS=require fails a run that cant check" sh_eval '! SETDRIFT_TOKEN= E2E_FINDINGS=require fx_findings_check "$1" 0 0 2>/dev/null' _ "$rec"
expect "E2E_FINDINGS=off skips the check" sh_eval 'SETDRIFT_TOKEN= E2E_FINDINGS=off fx_findings_check "$1" 0 0 2>/dev/null' _ "$rec"
unset SETDRIFT_TOKEN E2E_AGENT_QUIET E2E_AGENT_POLL

# the AWS sweep: the run's NLB and volume found by their tags, one of the fixture's never asked for
uid_arn=arn:aws:elasticloadbalancing:us-east-2:000000000000:loadbalancer/net/k8s-sde2e-web-1a2b/0123456789abcdef
printf '%s\n' "pv pvc-1 ${p}apps/data-db-0 vol-0aaa" >>"$rec"
cat >"$tmp/bin/aws" <<SH
#!/usr/bin/env bash
echo "aws \$*" >>"\$FAKE_LOG"
case "\$*" in
  *"Key=kubernetes.io/service-name,Values=${p}apps/web"*) echo "$uid_arn" ;;
  *"Key=service.k8s.aws/stack,Values=${p}apps/web"*) cat "\$FAKE_DIR/run-sg" 2>/dev/null || true ;;
  *"Values=argocd/"*) echo "arn:aws:elasticloadbalancing:us-east-2:000000000000:loadbalancer/net/argocd-x/1111" ;;
  *"eks describe-cluster --name sd-aws-fixture-eks "*) echo vpc-0f1e ;;
  *"ec2 describe-security-groups --filters Name=vpc-id,Values=vpc-0f1e "*) cat "\$FAKE_DIR/sgs.json" ;;
  *"ec2 describe-security-group-rules --filters Name=group-id,Values="*) cat "\$FAKE_DIR/sgrules.json" ;;
  *"ec2 describe-security-groups --group-ids"*) [[ -e "\$FAKE_DIR/sg-gone" ]] && { echo "An error occurred (InvalidGroup.NotFound)" >&2; exit 254; }; echo sg ;;
  *"delete-security-group"*) touch "\$FAKE_DIR/sg-gone" ;;
  *"Key=kubernetes.io/created-for/pvc/namespace,Values=${p}apps"*) echo "arn:aws:ec2:us-east-2:000000000000:volume/vol-0aaa" ;;
  *"resourcegroupstaggingapi"*) ;;
  *"describe-load-balancers"*) [[ -e "\$FAKE_DIR/lb-gone" ]] && { echo "An error occurred (LoadBalancerNotFound)" >&2; exit 254; }; echo lb ;;
  *"describe-volumes"*) [[ -e "\$FAKE_DIR/vol-gone" ]] && { echo "An error occurred (InvalidVolume.NotFound)" >&2; exit 254; }; echo vol ;;
  *"describe-network-interfaces"*) ;;
  *"delete-load-balancer"*) touch "\$FAKE_DIR/lb-gone" ;;
  *"delete-volume"*) touch "\$FAKE_DIR/vol-gone" ;;
  *) echo "unexpected aws \$*" >&2; exit 9 ;;
esac
SH
chmod +x "$tmp/bin/aws"
fx_cloud=aws fx_region=us-east-2 fx_profile=setdrift fx_cluster=sd-aws-fixture-eks
# the fixture's VPC at the start: the nodes' and the cluster's security groups, the cluster's open to the nodes'
echo '["sg-node", "sg-cluster"]' >"$FAKE_DIR/sgs.json"
echo '[{"id": "sgr-1", "group": "sg-node", "ref": null}, {"id": "sgr-2", "group": "sg-cluster", "ref": "sg-node"}]' >"$FAKE_DIR/sgrules.json"
: >"$FAKE_LOG"
expect "without the start list of the VPC's security groups the AWS sweep cant say its clean" sh_eval '! fx_cloud_left "$1" >/dev/null 2>&1' _ "$rec"
fx_aws_start "$rec" 2>/dev/null
left=$(fx_cloud_left "$rec")
expect "the AWS sweep finds the run's load balancer and volume by their tags and the claim's volume id" \
  test "$(sort <<<"$left")" = "$(printf '%s\n' "$uid_arn" arn:aws:ec2:us-east-2:000000000000:volume/vol-0aaa vol-0aaa | sort)"
expect "the AWS sweep asks only for the run's own sd-e2e-<run>- Services and namespaces, never argocd, a namespace the run labeled" \
  sh_eval 'grep -q "resourcegroupstaggingapi" "$FAKE_LOG" && ! grep "resourcegroupstaggingapi" "$FAKE_LOG" | grep -vE "Values='"$p"'"'
expect "the AWS sweep never takes the volume of a static volume bound to a claim of the run, only a provisioned one" \
  sh_eval '[[ $(fx_aws_found "$1" | grep "^vol-") == vol-1 ]]' _ "$rec2"
# while a namespace of the run is still terminating the sweep waits, deleting nothing
echo "{\"items\": [{\"metadata\": {\"name\": \"${p}apps\"}}]}" >"$FAKE_DIR/namespaces"
: >"$FAKE_LOG"
expect "the cloud sweep deletes nothing while a namespace of the run is still terminating" \
  sh_eval 'out=$(fx_cloud_sweep "$1" 2>&1); rc=$?; ((rc != 0)) && grep -q "SKIPPED: the cloud sweep, namespaces of run" <<<"$out" && ! grep -q "delete" "$FAKE_LOG"' _ "$rec"
rm -f "$FAKE_DIR/namespaces"
fx_cloud_sweep "$rec" 2>/dev/null
expect "the AWS sweep deletes the run's load balancer and volume, then finds nothing" \
  sh_eval 'grep -q "elbv2 delete-load-balancer --load-balancer-arn '"$uid_arn"'" "$FAKE_LOG" && grep -q "ec2 delete-volume --volume-id vol-0aaa" "$FAKE_LOG" && [[ -z $(fx_cloud_left "$1") ]]' _ "$rec"
expect "every aws call names the profile and the region" sh_eval 'grep -q "^aws" "$FAKE_LOG" && ! grep "^aws" "$FAKE_LOG" | grep -v -- "--profile setdrift --region us-east-2"'
# the run's NLB of the AWS Load Balancer Controller: its own frontend group sg-run, tagged for the run's Service, which the nodes' group opened to,
# the controller's shared backend group sg-backend, new since the start and tagged for no Service, and a rule of the nodes' group for it
arn_sg=arn:aws:ec2:us-east-2:000000000000:security-group/sg-run
echo "$arn_sg" >"$FAKE_DIR/run-sg"
rm -f "$FAKE_DIR/sg-gone"
echo '["sg-node", "sg-cluster", "sg-run", "sg-backend"]' >"$FAKE_DIR/sgs.json"
echo '[{"id": "sgr-1", "group": "sg-node", "ref": null}, {"id": "sgr-2", "group": "sg-cluster", "ref": "sg-node"}, {"id": "sgr-3", "group": "sg-node", "ref": "sg-run"},
  {"id": "sgr-4", "group": "sg-node", "ref": "sg-backend"}, {"id": "sgr-5", "group": "sg-node", "ref": null}, {"id": "sgr-6", "group": "sg-run", "ref": null}]' >"$FAKE_DIR/sgrules.json"
left=$(fx_cloud_left "$rec")
expect "the AWS sweep finds what the run added to the security groups it shares, a rule for its group, a rule and a group new since the start" \
  test "$(sort <<<"$left")" = "$(printf '%s\n' "$arn_sg" sg-new:sg-backend "sg-rule:sg-node|sg-run" "sg-rule:sg-node|sgr-4" "sg-rule:sg-node|sgr-5" | sort)"
: >"$FAKE_LOG"
expect "the AWS sweep fails loudly on them and deletes no security group, its own one waiting on the shared rule" \
  sh_eval 'out=$(fx_cloud_sweep "$1" 2>&1); rc=$?; ((rc != 0)) && grep -q "STOP: sg-run waits on a rule" <<<"$out" && grep -q "STOP: sg-new:sg-backend" <<<"$out" &&
    grep -q "STOP: sg-rule:sg-node|sgr-4" <<<"$out" && ! grep -qE "delete-security-group|revoke-security-group" "$FAKE_LOG"' _ "$rec"
# the controller takes its rules out as the run's target groups go, the backend group stays as the owner's
echo '["sg-node", "sg-cluster", "sg-run"]' >"$FAKE_DIR/sgs.json"
echo '[{"id": "sgr-1", "group": "sg-node", "ref": null}, {"id": "sgr-2", "group": "sg-cluster", "ref": "sg-node"}, {"id": "sgr-6", "group": "sg-run", "ref": null}]' >"$FAKE_DIR/sgrules.json"
: >"$FAKE_LOG"
expect "once nothing of the run is in a shared group the sweep deletes the run's own group, and only it" \
  sh_eval 'fx_cloud_sweep "$1" 2>/dev/null && [[ $(grep -c "delete-security-group" "$FAKE_LOG") == 1 ]] && grep -q "delete-security-group --group-id sg-run" "$FAKE_LOG"' _ "$rec"
rm -f "$FAKE_DIR/run-sg"

# the GCP sweep: the run's forwarding rule by its description and its firewall by the Service's uid, the fixture's own never
cat >"$tmp/bin/gcloud" <<SH
#!/usr/bin/env bash
echo "gcloud \$*" >>"\$FAKE_LOG"
link=https://www.googleapis.com/compute/v1/projects/example-project
case "\$*" in
  "compute forwarding-rules list"*) [[ -e "\$FAKE_DIR/fr-gone" ]] && { echo "[]"; exit 0; }
    echo "[{\"name\": \"a0f1e2d3c4b5a69788796a5b4c3d2e1f\", \"description\": \"{\\\\\"kubernetes.io/service-name\\\\\":\\\\\"${p}apps/web\\\\\"}\", \"selfLink\": \"\$link/regions/us-central1/forwardingRules/run\"},
      {\"name\": \"shop\", \"description\": \"{\\\\\"kubernetes.io/service-name\\\\\":\\\\\"shop/front\\\\\"}\", \"selfLink\": \"\$link/regions/us-central1/forwardingRules/shop\"}]" ;;
  "compute firewall-rules list"*) [[ -e "\$FAKE_DIR/fw-gone" ]] && { echo "[]"; exit 0; }
    echo "[{\"name\": \"k8s-fw-a0f1e2d3c4b5a69788796a5b4c3d2e1f\", \"description\": \"\", \"selfLink\": \"\$link/global/firewalls/k8s-fw-a0f1e2d3c4b5a69788796a5b4c3d2e1f\"},
      {\"name\": \"k8s-fw-shop\", \"selfLink\": \"\$link/global/firewalls/k8s-fw-shop\"}]" ;;
  "compute network-endpoint-groups list"*) [[ -e "\$FAKE_DIR/neg-gone" ]] && { echo "[]"; exit 0; }
    echo "[{\"name\": \"k8s1-0f1e2d3c-sd-e2e-0101abcd-apps-web-80-4a5b6c7d\", \"description\": \"{\\\\\"cluster-uid\\\\\":\\\\\"c1\\\\\",\\\\\"namespace\\\\\":\\\\\"${p}apps\\\\\",\\\\\"service-name\\\\\":\\\\\"web\\\\\",\\\\\"port\\\\\":\\\\\"80\\\\\"}\", \"selfLink\": \"\$link/zones/us-central1-a/networkEndpointGroups/run-neg\"},
      {\"name\": \"k8s1-0f1e2d3c-shop-front-80-1a2b3c4d\", \"description\": \"{\\\\\"cluster-uid\\\\\":\\\\\"c1\\\\\",\\\\\"namespace\\\\\":\\\\\"shop\\\\\",\\\\\"service-name\\\\\":\\\\\"front\\\\\",\\\\\"port\\\\\":\\\\\"80\\\\\"}\", \"selfLink\": \"\$link/zones/us-central1-a/networkEndpointGroups/shop-neg\"}]" ;;
  "compute disks list"*) echo "[{\"name\": \"pvc-shop\", \"description\": \"{\\\\\"kubernetes.io/created-for/pvc/namespace\\\\\":\\\\\"shop\\\\\"}\", \"selfLink\": \"\$link/zones/us-central1-a/disks/pvc-shop\"},
    {\"name\": \"static-disk\", \"description\": \"\", \"selfLink\": \"\$link/zones/us-central1-a/disks/static-disk\"},
    {\"name\": \"pvc-0ld-gcp\", \"description\": \"{\\\\\"kubernetes.io/created-for/pvc/namespace\\\\\":\\\\\"shop\\\\\"}\", \"selfLink\": \"\$link/zones/us-central1-a/disks/pvc-0ld-gcp\"}]" ;;
  "compute "*" list"*) echo "[]" ;;
  "compute forwarding-rules delete"*) touch "\$FAKE_DIR/fr-gone" ;;
  "compute firewall-rules delete"*) touch "\$FAKE_DIR/fw-gone" ;;
  "compute network-endpoint-groups delete"*) touch "\$FAKE_DIR/neg-gone" ;;
  *) echo "unexpected gcloud \$*" >&2; exit 9 ;;
esac
SH
chmod +x "$tmp/bin/gcloud"
fx_cloud=gcp fx_project=example-project
: >"$FAKE_LOG"
left=$(fx_cloud_left "$rec")
expect "the GCP sweep finds the run's forwarding rule, NEG and firewall, not the fixture's own" \
  test "$left" = "$(printf '%s\n' https://www.googleapis.com/compute/v1/projects/example-project/regions/us-central1/forwardingRules/run \
    https://www.googleapis.com/compute/v1/projects/example-project/zones/us-central1-a/networkEndpointGroups/run-neg \
    https://www.googleapis.com/compute/v1/projects/example-project/global/firewalls/k8s-fw-a0f1e2d3c4b5a69788796a5b4c3d2e1f)"
expect "the GCP sweep never takes the disk of a static volume, or of one from before the run, bound to a claim of the run" \
  sh_eval 'fx_cloud=gcp out=$(fx_gcp_found "$1") && ! grep -qE "disks/(static-disk|pvc-0ld-gcp)" <<<"$out"' _ "$rec2"
expect "the GCP sweep would take that disk were it recorded, so the record is what keeps it" \
  sh_eval 'echo "pv pvc-0ld-gcp ${p}apps/x projects/example-project/zones/us-central1-a/disks/pvc-0ld-gcp" >>"$1" && fx_cloud=gcp out=$(fx_gcp_found "$1") && grep -q "disks/pvc-0ld-gcp" <<<"$out"' _ "$tmp/rec2-copy.txt"
fx_cloud_sweep "$rec" 2>/dev/null
expect "the GCP sweep deletes them, forwarding rule first, the NEG before the firewall, then finds nothing" \
  sh_eval 'awk "/forwarding-rules delete/ { f = NR } /network-endpoint-groups delete/ { n = NR } /firewall-rules delete/ { w = NR } END { exit !(f && n && w && f < n && n < w) }" "$FAKE_LOG" &&
    ! grep -q "delete .*shop" "$FAKE_LOG" && [[ -z $(fx_cloud_left "$1") ]]' _ "$rec"

# the Azure sweep in the fixture's node resource group, every delete through the guard
account=00000000-0000-0000-0000-000000000001
run=$E2E_FIXTURE_RUN
name=setdrift-fixture
fixture_name=setdrift-fixture
fixture_rg=setdrift-fixtures-rg
fixture_node_rg=MC_setdrift-fixtures-rg_setdrift-fixture_eastus
fixture_uids=$(fx_uids "$rec" | tr '\n' ' ')
mcg=/subscriptions/$account/resourceGroups/$fixture_node_rg/providers
lmcg=$(lower "$mcg")
u31=a0f1e2d3c4b5a69788796a5b4c3d2e1f
lb=$mcg/Microsoft.Network/loadBalancers/kubernetes
nsgid=$mcg/Microsoft.Network/networkSecurityGroups/aks-agentpool-nsg
# the run recorded a volume, pvc-run, whose disk AKS made with no claim tags, so its tied to the run by its name
echo "pv pvc-run ${p}apps/data $mcg/Microsoft.Compute/disks/pvc-run" >>"$rec"
fixture_disks=$(fx_disks "$rec" | tr '\n' ' ')
# the run's Service web had the address 10.224.0.50, which AKS puts in a k8s-azure-lb_ security rule
echo "ip 10.224.0.50" >>"$rec"
fixture_ips=$(fx_ips "$rec" | tr '\n' ' ')
e2e_ctx=fake
# the fake Azure holds the node resource group in $FAKE_DIR/azw, res.json, lb.json and nsg.json, and every delete takes the item out of it
azw=$FAKE_DIR/azw
mkdir -p "$azw"
az() {
  echo "az $*" >>"$FAKE_LOG"
  local id n t
  id=$(printf '%s\n' "$@" | sed -n '/^--ids$/{n;p;}')
  n=$(printf '%s\n' "$@" | sed -n '/^--name$/{n;p;}; /^-n$/{n;p;}')
  case "$1 $2 $3" in
    "resource list "*) cat "$azw/res.json" ;;
    "network lb list") cat "$azw/lb.json" ;;
    "network nsg list") cat "$azw/nsg.json" ;;
    "resource show "*)
      t=$(jq -c --arg id "$(lower "$id")" '.[] | select((.id | ascii_downcase) == $id) | .tags // {}' "$azw/res.json")
      [[ -n $t ]] || { echo "(ResourceNotFound)" >&2; return 3; }
      echo "$t" ;;
    "resource delete "*) jq --arg id "$(lower "$id")" 'map(select((.id | ascii_downcase) != $id))' "$azw/res.json" >"$azw/t" && mv "$azw/t" "$azw/res.json" ;;
    "network private-link-service list") echo "${FAKE_PLS:-[]}" ;;
    # the fixture names its node resource group, and that group's managedBy is the fixture, in Azure's other casing, as guard_node_rg_proof reads them
    "aks show --subscription") printf '{"id": "/subscriptions/%s/resourcegroups/%s/providers/Microsoft.ContainerService/managedClusters/%s", "nodeResourceGroup": "%s"}\n' \
      "$account" "$fixture_rg" "$fixture_name" MC_setdrift-fixtures-rg_setdrift-fixture_eastus ;;
    "group show --subscription") printf '{"managedBy": "/subscriptions/%s/resourceGroups/%s/providers/microsoft.containerservice/managedClusters/%s"}\n' "$account" "$fixture_rg" "$fixture_name" ;;
    rest* ) az_rest "$@" ;;
    *) echo "unexpected az $*" >&2; return 9 ;;
  esac
}
# az_rest answers az rest on a security rule of nsg.json as ARM does, its etag the rule's priority and a count of its changes, in $azw/etags
# a PUT or DELETE whose If-Match isnt the rule's etag now fails as ARM's precondition does
az_rest() {
  local method url body hdr n e t
  method=$(printf '%s\n' "$@" | sed -n '/^--method$/{n;p;}')
  url=$(printf '%s\n' "$@" | sed -n '/^--url$/{n;p;}')
  body=$(printf '%s\n' "$@" | sed -n '/^--body$/{n;p;}')
  hdr=$(printf '%s\n' "$@" | sed -n '/^--headers$/{n;p;}')
  n=${url%%\?*}
  n=${n##*/}
  # a load balancer of lb.json, read and written whole, its etag counting its writes
  if [[ $url == */loadBalancers/* ]]; then
    t=$(jq -c --arg n "$n" '[.[] | select((.id | split("/") | last) == $n)][0] // empty' "$azw/lb.json")
    [[ -n $t ]] || { echo "(NotFound) The load balancer was not found" >&2; return 3; }
    e="W/\"lb-$n-$(grep -cx "lb-$n" "$azw/etags" 2>/dev/null || true)\""
    case $method in
      get) jq -c --arg e "$e" --arg n "$n" '{name: $n, id, etag: $e, properties: (del(.id) + {provisioningState: "Succeeded"})}' <<<"$t" ;;
      put)
        [[ $(jq -r '.["If-Match"] // ""' <<<"${hdr:-{\}}") == "$e" ]] || { echo "(PreconditionFailed) The etag doesnt match" >&2; return 3; }
        echo "lb-$n" >>"$azw/etags"
        jq --arg n "$n" --argjson b "$body" 'map(if (.id | split("/") | last) == $n then {id} + ($b.properties | del(.provisioningState)) else . end)' "$azw/lb.json" >"$azw/t"
        mv "$azw/t" "$azw/lb.json" ;;
      *) echo "unexpected az rest $method on a load balancer" >&2; return 9 ;;
    esac
    return 0
  fi
  t=$(jq -c --arg n "$n" '[.[].securityRules[] | select(.name == $n)][0] // empty' "$azw/nsg.json")
  [[ -n $t ]] || { echo "(NotFound) The security rule was not found" >&2; return 3; }
  e="W/\"$n-$(grep -cx "$n" "$azw/etags" 2>/dev/null || true)\""
  case $method in
    get) jq -c --arg e "$e" '{name, etag: $e, properties: (del(.name) + {provisioningState: "Succeeded"})}' <<<"$t" ;;
    put | delete)
      [[ $(jq -r '.["If-Match"] // ""' <<<"${hdr:-{\}}") == "$e" ]] || { echo "(PreconditionFailed) The etag doesnt match" >&2; return 3; }
      echo "$n" >>"$azw/etags"
      if [[ $method == delete ]]; then
        jq --arg n "$n" 'map(.securityRules |= map(select(.name != $n)))' "$azw/nsg.json" >"$azw/t"
      else
        jq --arg n "$n" --argjson b "$body" 'map(.securityRules |= map(if .name == $n then {name: $n} + $b.properties else . end))' "$azw/nsg.json" >"$azw/t"
      fi
      mv "$azw/t" "$azw/nsg.json" ;;
  esac
}
# the group before the run: the fixture's own Service shop/front with its address, rules and disk, its outbound frontend and a shared security rule
# and four that look like what a run left, an address tagged for a Service of this run, a rule named for its uid, one of an older run and one of a ground-truth run
cat >"$azw/res.json" <<JSON
[{"id": "$mcg/Microsoft.Network/publicIPAddresses/shop", "name": "shop", "type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": "shop/front"}},
 {"id": "$mcg/Microsoft.Network/publicIPAddresses/left", "name": "left", "type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": "${p}apps/web"}},
 {"id": "$mcg/Microsoft.Network/publicIPAddresses/older", "name": "older", "type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": "sd-e2e-0099ffff-apps/web"}},
 {"id": "$mcg/Microsoft.Network/publicIPAddresses/gtleft", "name": "gtleft", "type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": "sd-gt-abcd1234-lb-x/shop"}},
 {"id": "$mcg/Microsoft.Compute/disks/shop", "name": "shop", "type": "Microsoft.Compute/disks", "tags": {"kubernetes.io-created-for-pvc-namespace": "shop"}},
 {"id": "$lb", "name": "kubernetes", "type": "Microsoft.Network/loadBalancers", "tags": {}},
 {"id": "$nsgid", "name": "aks-agentpool-nsg", "type": "Microsoft.Network/networkSecurityGroups", "tags": {}},
 {"id": "$mcg/Microsoft.Compute/virtualMachineScaleSets/aks-platformci-12345678-vmss", "name": "aks-platformci-12345678-vmss",
  "type": "Microsoft.Compute/virtualMachineScaleSets", "sku": {"name": "Standard_D4s_v5", "tier": "Standard", "capacity": 1}, "tags": {}}]
JSON
cat >"$azw/lb.json" <<JSON
[{"id": "$lb", "frontendIPConfigurations": [{"name": "kubernetes"}, {"name": "ashop"}, {"name": "a1111222233334444555566667777888"}],
  "loadBalancingRules": [{"name": "ashop-TCP-80", "protocol": "Tcp", "frontendPort": 80, "backendPort": 80}, {"name": "$u31-TCP-8080", "protocol": "Tcp", "frontendPort": 8080, "backendPort": 8080},
    {"name": "a9999888877776666555544443333222-TCP-81", "protocol": "Tcp", "frontendPort": 81, "backendPort": 81}],
  "probes": [{"name": "ashop-TCP-80", "protocol": "Tcp", "port": 30080}]}]
JSON
cat >"$azw/nsg.json" <<JSON
[{"id": "$nsgid", "securityRules": [{"name": "k8s-azure-lb_allow_IPv4_0123abcd", "priority": 500, "direction": "Inbound", "access": "Allow", "protocol": "Tcp",
  "destinationPortRanges": ["80"], "destinationAddressPrefixes": ["10.224.0.9"], "sourceAddressPrefix": "Internet"}]}]
JSON
fx_cloud=azure
: >"$FAKE_LOG"
fixture_start=$(fx_start_file "$rec")
# what looks like an earlier run left stops the run before it lists the group, naming the command that cleans each run
mkdir -p "$tmp/keep/fixture-azure-20261228T000000Z"
echo "ns sd-e2e-0099ffff-apps" >"$tmp/keep/fixture-azure-20261228T000000Z/made.txt"
# the fixture's live Service shop/internal has the uid its frontend a1111... is named for, the rule a9999... is of a Service that is gone
echo '{"items": [{"metadata": {"namespace": "shop", "name": "internal", "uid": "11112222-3333-4444-5555-666677778888"}}]}' >"$FAKE_DIR/services"
expect "the run refuses to start on what looks like an earlier run left, naming the command that cleans it, and lists nothing" \
  sh_eval 'out=$(E2E_KEEP_DIR=$3/keep fx_azure_start "$1" 2>&1); rc=$?; ((rc != 0)) && [[ ! -e $2 ]] &&
    grep -q "REFUSED: .* holds what looks like an earlier run left" <<<"$out" && grep -q "publicipaddresses/left sd-e2e-0101abcd-apps/web" <<<"$out" &&
    grep -q "E2E_FIXTURE_RUN=0099ffff E2E_FIXTURE_RECORD=$3/keep/fixture-azure-20261228T000000Z/made.txt test/e2e/testclusters.sh empty azure fixture" <<<"$out" &&
    grep -q "E2E_FIXTURE_RUN=0101abcd E2E_FIXTURE_RECORD=<the made.txt" <<<"$out" && grep -q "E2E_FIXTURE_ACCEPT_LEFTOVERS=1" <<<"$out" &&
    grep -q "ground-truth run abcd1234 left these, the owner deletes them" <<<"$out"' _ "$rec" "$fixture_start" "$tmp"
expect "an untagged load balancer part named for a Service that is gone is a leftover, one of a live Service isnt" \
  sh_eval 'out=$(fx_azure_start "$1" 2>&1); grep -q "rule|.*|a9999888877776666555544443333222-TCP-81 orphan" <<<"$out" && ! grep -q a1111 <<<"$out"' _ "$rec"
expect "E2E_FIXTURE_ACCEPT_LEFTOVERS=1 keeps them as found, with a warning, and lists every resource, load balancer part and security rule" \
  sh_eval 'out=$(E2E_FIXTURE_ACCEPT_LEFTOVERS=1 fx_azure_start "$1" 2>&1) && [[ $(grep -c . "$2") == 16 ]] &&
    grep -q "WARNING: E2E_FIXTURE_ACCEPT_LEFTOVERS=1, keeping .*publicipaddresses/left.*publicipaddresses/older" <<<"$out"' _ "$rec" "$fixture_start"
expect "the group matches its start inventory before the run makes anything" fx_azure_matches "$rec"
rm -f "$FAKE_DIR/services"
# the platformci pool autoscales, so AKS changes its node count by itself during a run, which isnt a change of the group
jq 'map(if .name == "aks-platformci-12345678-vmss" then .sku.capacity = 3 else . end)' "$azw/res.json" >"$azw/t" && mv "$azw/t" "$azw/res.json"
expect "the node count of an autoscaled pool isnt a change of the group" fx_azure_matches "$rec"
# what the run made: its address, frontend, rule, probe and security rule, its disk, an address it shares with shop/front, a new rule
# named with the uid's full 32 hex, a new address tied to nothing, a change to the fixture's own rule, a new security rule its address
# shares with another Service's, and its address added to the fixture's own shared security rule
jq --arg m "$mcg" --arg p "$p" '. + [
  {id: "\($m)/Microsoft.Network/publicIPAddresses/run", name: "run", type: "Microsoft.Network/publicIPAddresses", tags: {"k8s-azure-service": "\($p)apps/web"}},
  {id: "\($m)/Microsoft.Network/publicIPAddresses/shared", name: "shared", type: "Microsoft.Network/publicIPAddresses", tags: {"k8s-azure-service": "\($p)apps/api,shop/front"}},
  {id: "\($m)/Microsoft.Network/publicIPAddresses/mystery", name: "mystery", type: "Microsoft.Network/publicIPAddresses", tags: {}},
  {id: "\($m)/Microsoft.Compute/disks/pvc-run", name: "pvc-run", type: "Microsoft.Compute/disks", tags: {}}]' "$azw/res.json" >"$azw/t" && mv "$azw/t" "$azw/res.json"
jq --arg u "$u31" 'map(.frontendIPConfigurations += [{name: $u}]
  | .loadBalancingRules = (.loadBalancingRules | map(if .name == "ashop-TCP-80" then .backendPort = 8080 else . end))
  | .loadBalancingRules += [{name: "\($u)-TCP-80", protocol: "Tcp", frontendPort: 80, backendPort: 80}, {name: "\($u)0-TCP-443", protocol: "Tcp", frontendPort: 443, backendPort: 443}]
  | .probes += [{name: "\($u)-TCP-80", protocol: "Tcp", port: 30081}])' "$azw/lb.json" >"$azw/t" && mv "$azw/t" "$azw/lb.json"
jq 'map(.securityRules = (.securityRules | map(.destinationAddressPrefixes += ["10.224.0.50"]))
  | .securityRules += [{name: "k8s-azure-lb_allow_IPv4_run1", priority: 501, direction: "Inbound", access: "Allow", protocol: "Tcp", destinationAddressPrefixes: ["10.224.0.50"]},
    {name: "k8s-azure-lb_allow_IPv4_mix", priority: 502, direction: "Inbound", access: "Allow", protocol: "Udp", destinationAddressPrefixes: ["10.224.0.50", "10.224.0.99"]}])' "$azw/nsg.json" >"$azw/t" && mv "$azw/t" "$azw/nsg.json"
left=$(fx_cloud_left "$rec")
# the parts are named a and the first 31 of the uid's hex, so a name with all 32 after the a isnt the run's and is left
expect "the Azure sweep finds only what is new and tied to the run, never what was there before" \
  test "$(sort <<<"$left")" = "$(sort <<EOF2
$(printf '%s\n' "resource $lmcg/microsoft.compute/disks/pvc-run" "resource $lmcg/microsoft.network/publicipaddresses/run" \
    "resource $lmcg/microsoft.network/publicipaddresses/shared" \
    "lb-part $lmcg/microsoft.network/loadbalancers/kubernetes|frontend-ip|$u31" \
    "nsg-rule $lmcg/microsoft.network/networksecuritygroups/aks-agentpool-nsg|k8s-azure-lb_allow_IPv4_run1" \
    "nsg-rule $lmcg/microsoft.network/networksecuritygroups/aks-agentpool-nsg|k8s-azure-lb_allow_IPv4_mix" \
    "nsg-rule $lmcg/microsoft.network/networksecuritygroups/aks-agentpool-nsg|k8s-azure-lb_allow_IPv4_0123abcd" \
    "lb-part $lmcg/microsoft.network/loadbalancers/kubernetes|probe|$u31-TCP-80" \
    "lb-part $lmcg/microsoft.network/loadbalancers/kubernetes|rule|$u31-TCP-80")
EOF2
)"
expect "the Azure sweep doesnt take a name with the uid's full 32 hex for the run's" sh_eval '! grep -q "${1}0" <<<"$2"' _ "$u31" "$left"
expect "the Azure sweep deletes the run's own and fails on the shared address the guard refuses" \
  sh_eval '! fx_cloud_sweep "$1" 2>/dev/null' _ "$rec"
expect "the Azure sweep deleted the run's own, in the fixture's node resource group" \
  sh_eval 'grep -q "rest --method put --url https://management.azure.com/subscriptions/$2/resourceGroups/'"$fixture_node_rg"'/providers/Microsoft.Network/loadBalancers/kubernetes?api-version=[0-9-]* --headers {\"If-Match\":" "$FAKE_LOG" &&
    ! jq -e --arg u "$1" "[.[].loadBalancingRules[].name] | index(\"\(\$u)-TCP-80\")" "$3" >/dev/null && ! grep -q "network lb .* delete" "$FAKE_LOG" &&
    grep -q "rest --method delete --url https://management.azure.com/subscriptions/$2/resourceGroups/'"$fixture_node_rg"'/providers/Microsoft.Network/networkSecurityGroups/aks-agentpool-nsg/securityRules/k8s-azure-lb_allow_IPv4_run1?api-version=[0-9-]* --headers {\"If-Match\":" "$FAKE_LOG" &&
    grep -q "rest --method put --url .*/securityRules/k8s-azure-lb_allow_IPv4_mix?.* --headers {\"If-Match\":.* --body .*\"destinationAddressPrefixes\":\[\"10.224.0.99\"\]" "$FAKE_LOG" &&
    grep -q "resource delete .*publicipaddresses/run" "$FAKE_LOG" && grep -q "resource delete .*disks/pvc-run" "$FAKE_LOG"' _ "$u31" "$account" "$azw/lb.json"
expect "the Azure sweep deleted nothing that was there before, nothing shared and nothing not tied to the run" \
  sh_eval '! grep -E "delete |--method put " "$FAKE_LOG" | grep -v "securityRules/k8s-azure-lb_allow_IPv4_0123abcd?.*--method\|--method put .*securityRules/k8s-azure-lb_allow_IPv4_0123abcd\|--method put .*/loadBalancers/kubernetes?" |
      grep -qiE "(shared|shop|left|older|mystery|a1111|a9999|vmss|${1}0|$1-TCP-8080|k8s-azure-lb_allow_IPv4_0123abcd)" &&
    ! grep -q "method delete .*k8s-azure-lb_allow_IPv4_0123abcd" "$FAKE_LOG" &&
    jq -e --arg u "$1" ".[0] | ([.frontendIPConfigurations[].name] | sort) == ([\"a1111222233334444555566667777888\", \"ashop\", \"kubernetes\"] | sort)
      and ([.loadBalancingRules[].name] | sort) == ([\"ashop-TCP-80\", \"\(\$u)-TCP-8080\", \"a9999888877776666555544443333222-TCP-81\", \"\(\$u)0-TCP-443\"] | sort)
      and [.probes[].name] == [\"ashop-TCP-80\"] and (.loadBalancingRules[] | select(.name == \"ashop-TCP-80\") | .backendPort) == 8080" "$2" >/dev/null' _ "$u31" "$azw/lb.json"
expect "the shared security rule kept the other Service's address and the fixture's own shared rule lost only the run's, back as found" \
  sh_eval 'jq -e "[.[].securityRules[] | {(.name): .destinationAddressPrefixes}] | add | .[\"k8s-azure-lb_allow_IPv4_mix\"] == [\"10.224.0.99\"] and .[\"k8s-azure-lb_allow_IPv4_0123abcd\"] == [\"10.224.0.9\"] and (has(\"k8s-azure-lb_allow_IPv4_run1\") | not)" "$1" >/dev/null' _ "$azw/nsg.json"
expect "what the guard refused is still listed, so the verify fails loudly" \
  test "$(fx_cloud_left "$rec")" = "resource $lmcg/microsoft.network/publicipaddresses/shared"
left=$(fx_azure_left "$rec")
expect "the end check names the shared address as the run's, the new rules and address tied to nothing, and the changed rules" \
  test "$left" = "$(printf '%s\n' "changed rule|$lmcg/microsoft.network/loadbalancers/kubernetes|ashop-TCP-80, from before the run" \
    "new nsg-rule|$lmcg/microsoft.network/networksecuritygroups/aks-agentpool-nsg|k8s-azure-lb_allow_IPv4_mix, not tied to the run, left for the owner" \
    "new resource|$lmcg/microsoft.network/publicipaddresses/mystery, not tied to the run, left for the owner" \
    "new resource|$lmcg/microsoft.network/publicipaddresses/shared, the run's, left by the sweep" \
    "new rule|$lmcg/microsoft.network/loadbalancers/kubernetes|${u31}0-TCP-443, not tied to the run, left for the owner")"
expect "the run fails while the group doesnt match its start" sh_eval '! FX_AZURE_VERIFY_SECONDS=0 fx_azure_verify "$1" 2>/dev/null' _ "$rec"
# the owner clears what wasnt the run's to delete, and the fixture's rule goes back, then something there before goes missing
jq 'map(select(.name != "shared" and .name != "mystery"))' "$azw/res.json" >"$azw/t" && mv "$azw/t" "$azw/res.json"
jq --arg u "$u31" 'map(.loadBalancingRules = (.loadBalancingRules | map(select(.name != "\($u)0-TCP-443") | if .name == "ashop-TCP-80" then .backendPort = 80 else . end)))' "$azw/lb.json" >"$azw/t" && mv "$azw/t" "$azw/lb.json"
jq 'map(.securityRules = (.securityRules | map(select(.name != "k8s-azure-lb_allow_IPv4_mix") | .destinationAddressPrefixes -= ["10.224.0.50"])))' "$azw/nsg.json" >"$azw/t" && mv "$azw/t" "$azw/nsg.json"
expect "the run passes once the group matches its start, the leftovers it accepted still there" \
  sh_eval 'FX_AZURE_VERIFY_SECONDS=0 fx_azure_verify "$1" 2>/dev/null && jq -e "map(.name) | index(\"left\") and index(\"older\")" "$2" >/dev/null' _ "$rec" "$azw/res.json"
jq 'map(select(.name != "older"))' "$azw/res.json" >"$azw/t" && mv "$azw/t" "$azw/res.json"
expect "an item there before the run that is gone fails the run" \
  sh_eval '[[ $(fx_azure_left "$1") == "missing resource|$2/microsoft.network/publicipaddresses/older, from before the run" ]] && ! FX_AZURE_VERIFY_SECONDS=0 fx_azure_verify "$1" 2>/dev/null' _ "$rec" "$lmcg"
expect "without a start inventory the sweep finds nothing it may delete and the check fails" \
  sh_eval 'rm -f "$2" && ! fx_cloud_left "$1" >/dev/null 2>&1 && ! fx_azure_left "$1" >/dev/null 2>&1' _ "$rec" "$fixture_start"

# fixture.sh refuses a cloud it doesnt know and the per-run EKS before any call, and hands azure --per-run to aks.sh
: >"$FAKE_LOG"
expect "fixture.sh refuses another cloud before any call" \
  sh_eval 'out=$("$1" oci 2>&1); rc=$?; ((rc != 0)) && grep -q "the cloud is azure, aws or gcp, not oci" <<<"$out" && [[ ! -s $FAKE_LOG ]]' _ "$here/fixture.sh"
expect "fixture.sh refuses a fixture run off the Studio before it takes the lock" \
  sh_eval 'out=$(FAKE_HOST=laptop XDG_CACHE_HOME=$2/cache "$1" aws 2>&1); rc=$?; ((rc != 0)) && grep -q "REFUSED: a fixture run on aws starts only on the Studio" <<<"$out" && [[ ! -e $2/cache/setdrift-e2e/locks ]]' _ "$here/fixture.sh" "$tmp"
expect "fixture.sh aws --per-run points to cluster.sh" sh_eval 'out=$("$1" aws --per-run 2>&1 || true); grep -q "make e2e-populate" <<<"$out"' _ "$here/fixture.sh"
expect "fixture.sh azure --per-run is aks.sh" grep -q 'azure) exec "$here/aks.sh"' "$here/fixture.sh"

# a cloud read that fails is never read as gone, as nothing left or as a match of the start
# take takes a script and a function name and defines that function, the sed program in a variable since bash 3.2 expands its braces inside "$(...)"
take() {
  local prog src
  if grep -q "^$2() {.*}\$" "$here/$1"; then prog="/^$2() {.*}\$/p"; else prog="/^$2() {/,/^}/p"; fi
  src=$(sed -n "$prog" "$here/$1")
  eval "$src"
  # checking if the function came out of the script, if not every case on it would pass or fail for the wrong reason, so the test stops
  declare -F "$2" >/dev/null || { say "FAILED: take found no function $2 in $1"; exit 1; }
}
export E2E_CLI_DEADLINE=1
expect "an inventory that cant be listed doesnt match the start" \
  sh_eval 'fx_azure_left() { return 1; }; ! fx_azure_matches shop'
expect "network interfaces that cant be listed arent gone" \
  sh_eval 'fx_aws() { return 1; }; ! fx_aws_no_enis arn:aws:ec2:us-east-2:1:security-group/sg-1'
expect "network interfaces listed as none are gone" \
  sh_eval 'fx_aws() { echo None; }; fx_aws_no_enis arn:aws:ec2:us-east-2:1:security-group/sg-1'
expect "a network interface listed isnt gone" \
  sh_eval 'fx_aws() { echo eni-1; }; ! fx_aws_no_enis arn:aws:ec2:us-east-2:1:security-group/sg-1'
expect "an aws command that isnt found doesnt say a volume is gone" \
  sh_eval 'fx_aws() { echo "aws: command not found" >&2; return 127; }; fx_aws_exists vol-1'
take fixture-azure.sh az_gone
expect "the fixture's identity isnt gone when az cant find the subscription" \
  sh_eval 'az() { echo "ERROR: (SubscriptionNotFound) The subscription could not be found." >&2; return 1; }; ! az_gone shop-id'
expect "the fixture's identity Azure says doesnt exist is gone" \
  sh_eval 'az() { echo "ERROR: (ResourceNotFound) The Resource was not found." >&2; return 1; }; az_gone shop-id'
take fixture-gcp.sh gsa_gone
expect "a service account isnt gone when the accounts cant be listed" \
  sh_eval 'gcloud() { return 1; }; gsa=shop project=shop; ! gsa_gone 2>/dev/null'
expect "a service account the list leaves out is gone" \
  sh_eval 'gcloud() { echo shop-other-sa; }; gsa=shop-sa project=shop; gsa_gone 2>/dev/null'
expect "a service account the list names isnt gone" \
  sh_eval 'gcloud() { echo shop-sa; }; gsa=shop-sa project=shop; ! gsa_gone 2>/dev/null'
expect "an object that cant be read isnt gone" sh_eval 'kc() { return 1; }; ! fx_none_left_of "kustomizations sd-e2e-shop/app"'
expect "an object the cluster doesnt have is gone" sh_eval 'kc() { :; }; fx_none_left_of "kustomizations sd-e2e-shop/app"'
expect "an object the cluster has isnt gone" sh_eval 'kc() { echo kustomization/app; }; ! fx_none_left_of "kustomizations sd-e2e-shop/app"'
unset E2E_CLI_DEADLINE

# the AWS SSO sign-in must outlast the run and its cleanup, else its deletes and the down would fail with the nodes billing
# sso_cache takes the seconds until the token ends and whether it has a refresh token, and writes a fresh HOME with a config and the token
# of the sso-session shop, which the profile setdrift and, through source_profile, admin use, legacy has a start URL of its own
sso_cache() {
  local h=$tmp/home-$RANDOM
  mkdir -p "$h/.aws/sso/cache"
  printf '%s\n' '[sso-session shop]' 'sso_start_url = https://shop.example' '[profile setdrift]' 'sso_session = shop' \
    '[profile admin]' 'role_arn = arn:aws:iam::000000000000:role/shop' 'source_profile = setdrift' \
    '[profile legacy]' 'sso_start_url = https://acme.example' '[profile other]' 'sso_session = acme' '[profile keys]' 'region = us-east-2' >"$h/.aws/config"
  sso_token "$h" shop "$1" "$2"
  echo "$h"
}
# sso_token takes a HOME, the sso-session or start URL, the seconds left and 1 for a refresh token, and writes the token as the CLI names it
sso_token() {
  python3 -I -c 'import datetime,hashlib,json,sys; t=datetime.datetime.now(datetime.timezone.utc)+datetime.timedelta(seconds=int(sys.argv[1])); d={"accessToken":"x","expiresAt":t.strftime("%Y-%m-%dT%H:%M:%SZ")}; d.update({"refreshToken":"r"} if sys.argv[2]=="1" else {}); json.dump(d,open(sys.argv[3]+"/"+hashlib.sha1(sys.argv[4].encode()).hexdigest()+".json","w"))' "$3" "$4" "$1/.aws/sso/cache" "$2"
}
# lasts takes a HOME, the seconds needed and a profile, setdrift by default
lasts() { (source "$here/fixture-aws.sh"; unset AWS_CONFIG_FILE AWS_ACCESS_KEY_ID; HOME=$1 AWS_PROFILE=${3-setdrift} fx_aws_login_lasts "$2"); }
expect "an SSO sign-in ending in 10 minutes fails a 4-hour run before anything is made" sh_eval '! lasts "$(sso_cache 600 0)" 14400'
expect "an SSO sign-in lasting 8 hours passes a 4-hour run" lasts "$(sso_cache 28800 0)" 14400
expect "an SSO sign-in with a refresh token renews itself and passes" lasts "$(sso_cache 600 1)" 14400
expect "a profile that isn't SSO passes" lasts "$(sso_cache 600 0)" 14400 keys
expect "a login with no config passes" sh_eval 'mkdir -p "$tmp/nosso" && lasts "$tmp/nosso" 14400'
source_token() { local h; h=$(sso_cache 600 0); ! lasts "$h" 14400 admin; }
expect "a profile with a source_profile is judged by that one's sign-in" source_token
other_token() { local h; h=$(sso_cache 600 0); sso_token "$h" acme 28800 1; ! lasts "$h" 14400; }
expect "another session's token never passes for the profile's" other_token
legacy_token() { local h; h=$(sso_cache 28800 1); sso_token "$h" https://acme.example 600 0; ! lasts "$h" 14400 legacy; }
expect "a profile with a start URL of its own is judged by its token" legacy_token
no_token() { ! lasts "$(sso_cache 28800 1)" 14400 other; }
expect "an SSO profile with no token fails" no_token
login_stops() {
  (
    source "$here/fixture-aws.sh"
    retry() { echo 000000000000; }
    AWS_PROFILE=setdrift HOME=$(sso_cache 600 0) fixture_login 2>"$tmp/login.err"
  ) && return 1
  grep -q "sign in again first" "$tmp/login.err"
}
expect "fixture_login on AWS stops a run whose sign-in ends before it could" login_stops

# a leftover of a kind or a form the sweep doesn't handle is named and fails the sweep, on each cloud, never passed over in silence,
# and one id in each of its forms, an ARN or a bare id, is deleted the same way
unknown_named() {
  (
    fx_cloud=$1
    fx_no_namespaces() { return 0; }
    leftover=$2
    fx_cloud_left() { printf '%s\n' "$leftover"; }
    fx_aws_delete() { return 0; }
    fx_gcp_delete() { return 0; }
    guard_delete() { return 0; }
    e2e_wait_until() { return 0; }
    fx_cloud_sweep rec 2>"$tmp/unknown.err"
  ) && return 1
  grep -qF "STOP: $2 is a kind the sweep doesn't delete" "$tmp/unknown.err"
}
expect "an AWS leftover of a kind the sweep doesnt know is named and fails it" unknown_named aws "arn:aws:ec2:us-east-2:000000000000:elastic-ip/eipalloc-0run"
expect "a GCP leftover of a kind the sweep doesnt know is named and fails it" unknown_named gcp "https://www.googleapis.com/compute/v1/projects/shop/global/urlMaps/k8s-um-run"
expect "an Azure load balancer part the sweep doesnt know is named and fails it" unknown_named azure "lb-part /subscriptions/x/loadBalancers/kubernetes|backend-pool|run"
known_passes() {
  (
    fx_cloud=aws
    fx_no_namespaces() { return 0; }
    fx_cloud_left() { printf '%s\n' vol-0abc sg-0abc snap-0abc eni-0abc; }
    fx_aws_delete() { echo "$1" >>"$tmp/known.log"; }
    e2e_wait_until() { return 0; }
    rm -f "$tmp/known.log"
    fx_cloud_sweep rec 2>/dev/null
  ) && test "$(sort "$tmp/known.log" | tr '\n' ' ')" = "sg-0abc snap-0abc vol-0abc "
}
expect "bare AWS ids are swept like their ARNs, and an interface is left to its load balancer" known_passes
bare_forms() {
  (
    retry() { shift 3; echo "$*" >>"$tmp/bare.log"; }
    rm -f "$tmp/bare.log"
    fx_aws_delete sg-0run && fx_aws_delete snap-0run && fx_aws_delete arn:aws:ec2:us-east-2:000000000000:security-group/sg-0run &&
      ! fx_aws_delete arn:aws:ec2:us-east-2:000000000000:elastic-ip/eipalloc-0run
  ) 2>/dev/null && test "$(grep -c "delete-security-group --group-id sg-0run" "$tmp/bare.log")" = 2 && grep -q "delete-snapshot --snapshot-id snap-0run" "$tmp/bare.log"
}
expect "fx_aws_delete takes an id as an ARN or bare, and refuses a kind it doesnt know" bare_forms

# fx_earlier_runs names an earlier run's namespaces, never this run's, and touches none of them
earlier_named() {
  (
    kc() { echo '{"items": [{"metadata": {"labels": {"setdrift.io/e2e-run": "0101abcd"}}}, {"metadata": {"labels": {"setdrift.io/e2e-run": "0000dead"}}}, {"metadata": {"labels": {}}}]}'; }
    E2E_FIXTURE_RUN=0101abcd e2e_ctx=shop fx_earlier_runs 2>"$tmp/earlier.err"
  ) && grep -q "leaves them as they are: 0000dead$" "$tmp/earlier.err"
}
expect "a fixture run names an earlier run's namespaces and leaves them" earlier_named
expect "a fixture run with no earlier namespaces says nothing" sh_eval 'kc() { echo "{\"items\": []}"; }; E2E_FIXTURE_RUN=0101abcd e2e_ctx=shop fx_earlier_runs 2>&1 | grep -q . && exit 1 || exit 0'

# the cleanup after a failure at every phase of a fixture run, on each cloud, run through fx_cleanup itself with every cloud step a stand-in that logs
# what it cleans follows how far the run got: nothing of the run before up, the down once the nodes were asked for, everything once the cluster was up
# each failure is a failed step, a TERM, a ctrl-c, an unset variable and a hung step the watchdog stops, and a second ctrl-c in the cleanup changes nothing
mkdir -p "$tmp/fxbin"
printf '#!/usr/bin/env bash\necho "testclusters $*" >>"$FX_LOG"\n[[ ${FX_FAIL:-} == down && $1 == down ]] && exit 1\nexit 0\n' >"$tmp/fxbin/testclusters.sh"
chmod +x "$tmp/fxbin/testclusters.sh"
cat >"$tmp/fxrun.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
lib=$1 cloud=$2 phase_at=$3 how=$4
source "$lib/e2e-lib.sh"
source "$lib/fixture-lib.sh"
say() { printf '%s\n' "$*" >&2; }
log() { echo "$*" >>"$FX_LOG"; }
here=$FX_BIN run=0101abcd fx_cluster=shop-fixture rec=$FX_REC work=$(mktemp -d) e2e_keep=$FX_KEEP
export E2E_FIXTURE_RUN=$run XDG_CACHE_HOME=$FX_CACHE
# the steps of the cleanup, each logging, one failing when FX_FAIL names it
step() { log "$1"; [[ ${FX_FAIL:-} != "$1" ]]; }
e2e_snapshot() { log snapshot; }
diag_dump() { log "diag $1"; }
fx_clean_cluster() { step clean-cluster; }
fx_record() { :; }
fixture_cleanup() { step cloud-cleanup; }
fx_uids() { :; }
fx_ips() { :; }
fx_disks() { :; }
fx_cloud_clean() { step cloud-clean; }
fx_cloud_sweep() { log sweep; }
fx_cluster_clean() { step cluster-clean; }
fx_cluster_left() { echo "namespace sd-e2e-0101abcd-apps"; }
fx_cloud_left() { echo "loadbalancer of the run"; }
fx_azure_verify() { step azure-verify; }
fx_findings_begin() { fx_findings_go=""; step findings && fx_findings_go=1; }
fx_findings_poll() { step findings-poll; }
e2e_wait_until() { shift 2; "$@"; }
e2e_lock "testcluster-$cloud-fixture"
started=$(date +%s)
upped=""
up_started=""
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  # a second ctrl-c in the cleanup, which it ignores
  [[ $how != second-int ]] || kill -INT $$
  fx_cleanup "$rc"
}
e2e_traps cleanup
e2e_watchdog "${FX_DOG:-30}"
echo "$work" >"$FX_LOG.work"
# the phases of fixture.sh after the lock, in its order, the failure at the one phase_at names
fail_here() {
  case $how in
    fail | second-int) false ;;
    term) kill -TERM $$; sleep 5 ;;
    int) kill -INT $$; sleep 5 ;;
    unset) echo "$shop_unset_variable" ;;
    hang) sleep 300 ;;
  esac
}
[[ $phase_at != login ]] || fail_here
[[ $phase_at != build ]] || fail_here
up_started=1
[[ $phase_at != up ]] || fail_here
[[ $phase_at != inventory ]] || fail_here
upped=1
[[ $phase_at != ready ]] || fail_here
[[ $phase_at != test ]] || fail_here
e2e_done=1
SH
# fx_matrix takes a cloud, a phase, a failure, what the cleanup must log in order, and FX_FAIL, a cleanup step that fails, and succeeds when the run
# fails, its cleanup logs just that, the lock is given back and the run's scratch folder is gone
fx_matrix() {
  local cloud=$1 at=$2 how=$3 want=$4 rc=0 work
  rm -rf "$tmp/fxcache" "$tmp/fx.log" "$tmp/fx.log.work"
  mkdir -p "$tmp/fxkeep"
  FX_LOG=$tmp/fx.log FX_BIN=$tmp/fxbin FX_REC=$tmp/fxrec FX_KEEP=$tmp/fxkeep FX_CACHE=$tmp/fxcache FX_DOG=2 E2E_KILL_GRACE=1 \
    "$BASH" "$tmp/fxrun.sh" "$here" "$cloud" "$at" "$how" >/dev/null 2>&1 || rc=$?
  work=$(cat "$tmp/fx.log.work" 2>/dev/null || true)
  ((rc != 0)) && test "$(grep -v '^diag ' "$tmp/fx.log" | tr '\n' ' ')" = "$want" &&
    [[ ! -d $tmp/fxcache/setdrift-e2e/locks/testcluster-$cloud-fixture ]] && [[ -n $work && ! -d $work ]]
}
full_azure="snapshot clean-cluster cloud-cleanup cloud-clean cluster-clean cloud-clean azure-verify findings findings-poll testclusters backstop azure "
for how in fail term int unset hang second-int; do
  for at in login build; do
    for c in azure aws gcp; do
      expect "a $how at $at on $c cleans nothing of the run, gives the lock back and runs the backstop" fx_matrix "$c" "$at" "$how" "testclusters backstop $c "
    done
  done
  for at in up inventory; do
    expect "a $how at $at on azure, whose fixture stays on, runs only the backstop" fx_matrix azure "$at" "$how" "testclusters backstop azure "
    for c in aws gcp; do
      expect "a $how at $at on $c downs the nodes and runs the backstop" fx_matrix "$c" "$at" "$how" "testclusters down $c fixture testclusters backstop $c "
    done
  done
  for at in ready test; do
    expect "a $how at $at on azure cleans, verifies and checks the findings" fx_matrix azure "$at" "$how" "$full_azure"
    for c in aws gcp; do
      expect "a $how at $at on $c cleans, verifies, waits for the agent's snapshot, downs, then polls the findings" fx_matrix "$c" "$at" "$how" \
        "snapshot clean-cluster cloud-cleanup cloud-clean cluster-clean cloud-clean findings testclusters down $c fixture findings-poll testclusters backstop $c "
    done
  done
done
# a cleanup step that fails never stops the ones after it, and fails the run, even when the run itself passed
for f in clean-cluster cloud-cleanup cluster-clean azure-verify findings-poll; do
  expect "a failed $f in the cleanup goes on to every later step" sh_eval 'FX_FAIL=$1 fx_matrix azure test fail "$2"' _ "$f" "$full_azure"
done
expect "a failed wait for the agent's snapshot skips the findings poll, and the nodes still go down" \
  sh_eval 'FX_FAIL=findings fx_matrix aws test fail "snapshot clean-cluster cloud-cleanup cloud-clean cluster-clean cloud-clean findings testclusters down aws fixture testclusters backstop aws "'

expect "a cloud resource still there after the sweep is a loud leftover, and the cleanup goes on" \
  sh_eval 'FX_FAIL=cloud-clean fx_matrix aws test fail "snapshot clean-cluster cloud-cleanup cloud-clean sweep cluster-clean cloud-clean findings testclusters down aws fixture findings-poll testclusters backstop aws "'
expect "a failed down fails the run, and the backstop still runs" \
  sh_eval 'FX_FAIL=down fx_matrix gcp test fail "snapshot clean-cluster cloud-cleanup cloud-clean cluster-clean cloud-clean findings testclusters down gcp fixture findings-poll testclusters backstop gcp "'
# pass_run_fails_on_step takes a cloud and a cleanup step, and succeeds when a run that passed fails because that step did
pass_run_fails_on_step() {
  local rc=0
  rm -rf "$tmp/fxcache"
  FX_FAIL=$2 FX_LOG=$tmp/fx.log FX_BIN=$tmp/fxbin FX_REC=$tmp/fxrec FX_KEEP=$tmp/fxkeep FX_CACHE=$tmp/fxcache \
    "$BASH" "$tmp/fxrun.sh" "$here" "$1" none fail >/dev/null 2>&1 || rc=$?
  ((rc != 0))
}
for f in cloud-cleanup cluster-clean cloud-clean findings findings-poll down; do
  expect "a run that passed fails when $f in its cleanup did, on aws" pass_run_fails_on_step aws "$f"
done
expect "a run that passed fails when the Azure verify in its cleanup did" pass_run_fails_on_step azure azure-verify
# fx_gate names earlier runs' namespaces before the run makes anything
gate_names_earlier() {
  (
    e2e_api_host() { echo shop; }
    e2e_wait_until() { return 0; }
    e2e_api_steady() { return 0; }
    e2e_dns_probe() { return 0; }
    kc() { [[ " $* " != *" -f - "* ]] || cat >/dev/null; }
    fx_render() { cat; }
    fx_earlier_runs() { echo earlier >"$tmp/gate.log"; }
    rm -f "$tmp/gate.log"
    E2E_PROBE_NS=sd-e2e-0101abcd-probe e2e_ctx=shop fx_gate 2>/dev/null
  ) && grep -qx earlier "$tmp/gate.log"
}
expect "the fixture gate names earlier runs' namespaces" gate_names_earlier
pass_run_passes() {
  rm -rf "$tmp/fxcache"
  FX_LOG=$tmp/fx.log FX_BIN=$tmp/fxbin FX_REC=$tmp/fxrec FX_KEEP=$tmp/fxkeep FX_CACHE=$tmp/fxcache \
    "$BASH" "$tmp/fxrun.sh" "$here" aws none fail >/dev/null 2>&1
}
expect "a run that passed and whose cleanup left nothing passes" pass_run_passes

[[ $fails == 0 ]] || { say "$fails cases failed"; exit 1; }
say "all cases passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
