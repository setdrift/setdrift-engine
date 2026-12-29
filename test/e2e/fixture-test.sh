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
  *" logs "*) cat "$FAKE_DIR/agent.log" ;;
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

# the record of what the run made, read with a kc that answers from fixed lists
rec2=$tmp/rec2.txt
: >"$rec2"
expect "fx_record keeps the run's namespaces, load balancer Services, claimed volumes and cluster-wide objects, none of the fixture's" sh_eval '
  kc() {
    case "$*" in
      "get namespaces -o json") echo "{\"items\": [{\"metadata\": {\"name\": \"${p}apps\"}}, {\"metadata\": {\"name\": \"shop\"}}, {\"metadata\": {\"name\": \"argocd\", \"labels\": {\"setdrift.io/e2e-run\": \"0101abcd\"}}}]}" ;;
      "get services -A -o json") echo "{\"items\": [{\"metadata\": {\"namespace\": \"${p}apps\", \"name\": \"web\", \"uid\": \"u-1\"}, \"spec\": {\"type\": \"LoadBalancer\"}},
        {\"metadata\": {\"namespace\": \"shop\", \"name\": \"front\", \"uid\": \"u-2\"}, \"spec\": {\"type\": \"LoadBalancer\"}},
        {\"metadata\": {\"namespace\": \"${p}apps\", \"name\": \"db\", \"uid\": \"u-3\"}, \"spec\": {\"type\": \"ClusterIP\"}}]}" ;;
      "get pv -o json") echo "{\"items\": [{\"metadata\": {\"name\": \"pvc-1\"}, \"spec\": {\"claimRef\": {\"namespace\": \"${p}apps\", \"name\": \"data\"}, \"csi\": {\"volumeHandle\": \"vol-1\"}}},
        {\"metadata\": {\"name\": \"pvc-2\"}, \"spec\": {\"claimRef\": {\"namespace\": \"shop\", \"name\": \"data\"}, \"csi\": {\"volumeHandle\": \"vol-2\"}}}]}" ;;
      *) echo "unexpected kc $*" >&2; return 9 ;;
    esac
  }
  fx_labeled() { echo "clusterroles.rbac.authorization.k8s.io -/sd-reader"; }
  fx_record "$1" && [[ $(cat "$1") == "$(printf "%s\n" "ns argocd" "ns ${p}apps" "obj clusterroles.rbac.authorization.k8s.io sd-reader" "pv pvc-1 ${p}apps/data vol-1" "svc ${p}apps/web u-1" | sort)" ]]' _ "$rec2"

# the findings of the fixture org
rec=$tmp/made.txt
printf '%s\n' "ns ${p}apps" "ns argocd" "obj clusterroles.rbac.authorization.k8s.io sd-reader" "svc ${p}apps/web 0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0" >"$rec"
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
expect "open findings of the run fail the check, within its time" \
  sh_eval '! E2E_FINDINGS_SECONDS=0 E2E_FINDINGS_POLL=0 fx_findings_check "$1" 0 2>/dev/null' _ "$rec"
head -1 "$FAKE_DIR/findings.csv" >"$FAKE_DIR/clean.csv"
grep shop "$FAKE_DIR/findings.csv" >>"$FAKE_DIR/clean.csv"
mv "$FAKE_DIR/clean.csv" "$FAKE_DIR/findings.csv"
printf '%s\n' '{"time":"x","level":"INFO","msg":"snapshot","objects":10}' '{"time":"x","level":"INFO","msg":"sent","id":"a"}' >"$FAKE_DIR/agent.log"
expect "after a snapshot sent since the cleanup and no open finding of the run, the check passes" \
  sh_eval 'E2E_FINDINGS_SECONDS=5 fx_findings_check "$1" 0 2>/dev/null' _ "$rec"
printf '%s\n' '{"time":"x","level":"INFO","msg":"sent","id":"a"}' '{"time":"x","level":"INFO","msg":"snapshot","objects":10}' >"$FAKE_DIR/agent.log"
expect "a snapshot taken but not yet sent isnt enough" sh_eval '! fx_snapshot_after 0'
expect "the check is skipped with a note without a token" sh_eval 'SETDRIFT_TOKEN= fx_findings_check "$1" 0 2>&1 | grep -q "SKIPPED: the fixture org findings check needs SETDRIFT_TOKEN"' _ "$rec"
expect "E2E_FINDINGS=require fails a run that cant check" sh_eval '! SETDRIFT_TOKEN= E2E_FINDINGS=require fx_findings_check "$1" 0 2>/dev/null' _ "$rec"
expect "E2E_FINDINGS=off skips the check" sh_eval 'SETDRIFT_TOKEN= E2E_FINDINGS=off fx_findings_check "$1" 0 2>/dev/null' _ "$rec"
unset SETDRIFT_TOKEN

# the AWS sweep: the run's NLB and volume found by their tags, one of the fixture's never asked for
uid_arn=arn:aws:elasticloadbalancing:us-east-2:000000000000:loadbalancer/net/k8s-sde2e-web-1a2b/0123456789abcdef
printf '%s\n' "pv pvc-1 ${p}apps/data-db-0 vol-0aaa" >>"$rec"
cat >"$tmp/bin/aws" <<SH
#!/usr/bin/env bash
echo "aws \$*" >>"\$FAKE_LOG"
case "\$*" in
  *"Key=kubernetes.io/service-name,Values=${p}apps/web"*) echo "$uid_arn" ;;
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
fx_cloud=aws fx_region=us-east-2 fx_profile=setdrift
: >"$FAKE_LOG"
left=$(fx_cloud_left "$rec")
expect "the AWS sweep finds the run's load balancer and volume by their tags and the claim's volume id" \
  test "$(sort <<<"$left")" = "$(printf '%s\n' "$uid_arn" arn:aws:ec2:us-east-2:000000000000:volume/vol-0aaa vol-0aaa | sort)"
expect "the AWS sweep asks only for the run's Services and namespaces" sh_eval '! grep "resourcegroupstaggingapi" "$FAKE_LOG" | grep -vE "Values=('"$p"'|argocd )"'
fx_cloud_sweep "$rec" 2>/dev/null
expect "the AWS sweep deletes the run's load balancer and volume, then finds nothing" \
  sh_eval 'grep -q "elbv2 delete-load-balancer --load-balancer-arn '"$uid_arn"'" "$FAKE_LOG" && grep -q "ec2 delete-volume --volume-id vol-0aaa" "$FAKE_LOG" && [[ -z $(fx_cloud_left "$1") ]]' _ "$rec"
expect "every aws call names the profile and the region" sh_eval '! grep "^aws" "$FAKE_LOG" | grep -v -- "--profile setdrift --region us-east-2"'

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
  "compute disks list"*) echo "[{\"name\": \"pvc-shop\", \"description\": \"{\\\\\"kubernetes.io/created-for/pvc/namespace\\\\\":\\\\\"shop\\\\\"}\", \"selfLink\": \"\$link/zones/us-central1-a/disks/pvc-shop\"}]" ;;
  "compute "*" list"*) echo "[]" ;;
  "compute forwarding-rules delete"*) touch "\$FAKE_DIR/fr-gone" ;;
  "compute firewall-rules delete"*) touch "\$FAKE_DIR/fw-gone" ;;
  *) echo "unexpected gcloud \$*" >&2; exit 9 ;;
esac
SH
chmod +x "$tmp/bin/gcloud"
fx_cloud=gcp fx_project=example-project
: >"$FAKE_LOG"
left=$(fx_cloud_left "$rec")
expect "the GCP sweep finds the run's forwarding rule and firewall, not the fixture's own" \
  test "$left" = "$(printf '%s\n' https://www.googleapis.com/compute/v1/projects/example-project/regions/us-central1/forwardingRules/run https://www.googleapis.com/compute/v1/projects/example-project/global/firewalls/k8s-fw-a0f1e2d3c4b5a69788796a5b4c3d2e1f)"
fx_cloud_sweep "$rec" 2>/dev/null
expect "the GCP sweep deletes them, forwarding rule first, then finds nothing" \
  sh_eval 'awk "/forwarding-rules delete/ { f = NR } /firewall-rules delete/ { w = NR } END { exit !(f && w && f < w) }" "$FAKE_LOG" && ! grep -q "delete .*shop" "$FAKE_LOG" && [[ -z $(fx_cloud_left "$1") ]]' _ "$rec"

# the Azure sweep in the fixture's node resource group, every delete through the guard
account=00000000-0000-0000-0000-000000000001
run=$E2E_FIXTURE_RUN
name=setdrift-fixture
fixture_name=setdrift-fixture
fixture_rg=setdrift-fixtures-rg
fixture_node_rg=MC_setdrift-fixtures-rg_setdrift-fixture_eastus
fixture_uids=$(fx_uids "$rec" | tr '\n' ' ')
mcg=/subscriptions/$account/resourceGroups/$fixture_node_rg/providers
az() {
  echo "az $*" >>"$FAKE_LOG"
  case "$1 $2" in
    "resource list")
      [[ -e $FAKE_DIR/ip-gone ]] && { echo "[{\"id\": \"$mcg/Microsoft.Network/publicIPAddresses/shared\", \"tags\": {\"k8s-azure-service\": \"${p}apps/api,shop/front\"}}]"; return 0; }
      echo "[{\"id\": \"$mcg/Microsoft.Network/publicIPAddresses/run\", \"tags\": {\"k8s-azure-service\": \"${p}apps/web\"}},
        {\"id\": \"$mcg/Microsoft.Network/publicIPAddresses/shop\", \"tags\": {\"k8s-azure-service\": \"shop/front\"}},
        {\"id\": \"$mcg/Microsoft.Network/publicIPAddresses/shared\", \"tags\": {\"k8s-azure-service\": \"${p}apps/api,shop/front\"}},
        {\"id\": \"$mcg/Microsoft.Compute/disks/shop\", \"tags\": {\"kubernetes.io-created-for-pvc-namespace\": \"shop\"}}]" ;;
    "network lb")
      if [[ $3 == list ]]; then
        [[ -e $FAKE_DIR/rule-gone ]] && { echo "[]"; return 0; }
        echo "[{\"id\": \"$mcg/Microsoft.Network/loadBalancers/kubernetes\", \"loadBalancingRules\": [{\"name\": \"a0f1e2d3c4b5a69788796a5b4c3d2e1f0-TCP-80\"}, {\"name\": \"a1111-TCP-80\"}], \"probes\": [], \"frontendIPConfigurations\": [{\"name\": \"kubernetes\"}]}]"
      else
        touch "$FAKE_DIR/rule-gone"
      fi ;;
    "resource show")
      case "$*" in
        *"publicIPAddresses/run"*) echo "{\"k8s-azure-service\": \"${p}apps/web\"}" ;;
        *"publicIPAddresses/shared"*) echo "{\"k8s-azure-service\": \"${p}apps/api,shop/front\"}" ;;
        *) echo "(ResourceNotFound)" >&2; return 3 ;;
      esac ;;
    "resource delete") touch "$FAKE_DIR/ip-gone" ;;
    *) echo "unexpected az $*" >&2; return 9 ;;
  esac
}
fx_cloud=azure
: >"$FAKE_LOG"
left=$(fx_cloud_left "$rec")
expect "the Azure sweep finds the run's address, the one it shares, and its rule, never the fixture's own" \
  test "$left" = "$(printf '%s\n' "resource $mcg/Microsoft.Network/publicIPAddresses/run" "resource $mcg/Microsoft.Network/publicIPAddresses/shared" "lb-part $mcg/Microsoft.Network/loadBalancers/kubernetes|rule|a0f1e2d3c4b5a69788796a5b4c3d2e1f0-TCP-80")"
expect "the Azure sweep deletes the run's rule and address, and fails on the shared address the guard refuses" \
  sh_eval '! fx_cloud_sweep "$1" 2>/dev/null' _ "$rec"
expect "the Azure sweep deleted only the run's own, in the fixture's node resource group" \
  sh_eval 'grep -q "network lb rule delete .*--resource-group '"$fixture_node_rg"' --lb-name kubernetes --name a0f1e2d3c4b5a69788796a5b4c3d2e1f0-TCP-80" "$FAKE_LOG" &&
    grep -q "resource delete .*publicIPAddresses/run" "$FAKE_LOG" && ! grep -qE "delete .*(shared|shop|a1111)" "$FAKE_LOG"'
expect "what the guard refused is still listed, so the verify fails loudly" \
  test "$(fx_cloud_left "$rec")" = "resource $mcg/Microsoft.Network/publicIPAddresses/shared"

# fixture.sh refuses a cloud it doesnt know and the per-run EKS before any call, and hands azure --per-run to aks.sh
: >"$FAKE_LOG"
expect "fixture.sh refuses another cloud before any call" sh_eval '! "$1" oci 2>/dev/null && [[ ! -s $FAKE_LOG ]]' _ "$here/fixture.sh"
expect "fixture.sh aws --per-run points to cluster.sh" sh_eval 'out=$("$1" aws --per-run 2>&1 || true); grep -q "make e2e-populate" <<<"$out"' _ "$here/fixture.sh"
expect "fixture.sh azure --per-run is aks.sh" grep -q 'azure) exec "$here/aks.sh"' "$here/fixture.sh"

[[ $fails == 0 ]] || { say "$fails cases failed"; exit 1; }
say "all cases passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
