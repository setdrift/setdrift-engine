#!/usr/bin/env bash
# checks testclusters.sh against a fake az, aws, gcloud and kubectl on PATH, so nothing reaches a cloud or a cluster
# it checks the script refuses any other group, names the subscription and the group on every az aks call, and reads power state right
# and that on aws and gcp up and down scale the std node group or pool, refuse a missing cluster, and empty deletes the test namespaces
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
export XDG_CACHE_HOME=$tmp/cache HOME=$tmp/home AZURE_CONFIG_DIR=$tmp/azure
# the fake az logs every call, answers the subscription check, and gives std the power state in FAKE_STD and auto none
cat >"$tmp/bin/az" <<'SH'
#!/usr/bin/env bash
echo "az $*" >>"$FAKE_LOG"
case "$1 $2" in
  "account show") echo setdrift-mfs-sub ;;
  "aks show")
    case "$*" in
      *setdrift-test-std*) printf '%s\tSucceeded\n' "$FAKE_STD" ;;
      *) echo "(ResourceNotFound) The Resource was not found" >&2; exit 3 ;;
    esac ;;
  "aks stop") ;;
  "monitor activity-log") echo "" ;;
  *) echo "unexpected az $*" >&2; exit 9 ;;
esac
SH
# the fake aws gives the node group the state and size in FAKE_AWS, or none when its missing
cat >"$tmp/bin/aws" <<'SH'
#!/usr/bin/env bash
echo "aws $*" >>"$FAKE_LOG"
case "$1 $2" in
  "sts get-caller-identity") echo arn:aws:iam::000000000000:user/stub ;;
  "eks describe-nodegroup")
    [[ $FAKE_AWS == missing ]] && { echo "An error occurred (ResourceNotFoundException): No cluster found for name: setdrift-test-std." >&2; exit 254; }
    printf '%s\n' "$FAKE_AWS" ;;
  "eks update-nodegroup-config") echo update ;;
  "eks update-kubeconfig") file=$(sed -n 's/.*--kubeconfig \([^ ]*\).*/\1/p' <<<"$*"); echo "apiVersion: v1" >"$file" ;;
  "ec2 describe-volumes") ;;
  *) echo "unexpected aws $*" >&2; exit 9 ;;
esac
SH
# the fake gcloud gives the cluster the status and node count in FAKE_GKE, or none when its missing
cat >"$tmp/bin/gcloud" <<'SH'
#!/usr/bin/env bash
echo "gcloud $*" >>"$FAKE_LOG"
case "$1 $2 $3" in
  "projects describe "*) echo "$3" ;;
  "container clusters describe")
    [[ $FAKE_GKE == missing ]] && { echo "ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: setdrift-test-std. NOT_FOUND" >&2; exit 1; }
    case "$*" in *'value(id)'*) echo 0123abcd ;; *) printf '%s\n' "$FAKE_GKE" ;; esac ;;
  "container clusters resize") ;;
  "container clusters get-credentials") echo "apiVersion: v1" >"$KUBECONFIG" ;;
  "compute disks list") ;;
  *) echo "unexpected gcloud $*" >&2; exit 9 ;;
esac
SH
# the fake kubectl has FAKE_NODES Ready nodes and a test namespace shop until its deleted
cat >"$tmp/bin/kubectl" <<'SH'
#!/usr/bin/env bash
echo "kubectl $*" >>"$FAKE_LOG"
case "$*" in
  *"get nodes"*) for ((i = 0; i < ${FAKE_NODES:-0}; i++)); do echo "node-$i Ready <none> 1m v1.37.0"; done ;;
  *"get namespaces"*) if [[ -e $FAKE_LOG.shop-gone ]]; then echo "default kube-system"; else echo "default kube-system shop"; fi ;;
  *"delete namespace shop"*) touch "$FAKE_LOG.shop-gone" ;;
  *"get services -n default -o name"*) echo service/kubernetes ;;
  *"config rename-context"* | *" get "* | *" delete "*) ;;
  *) echo "unexpected kubectl $*" >&2; exit 9 ;;
esac
SH
chmod +x "$tmp/bin/az" "$tmp/bin/aws" "$tmp/bin/gcloud" "$tmp/bin/kubectl"
export PATH=$tmp/bin:$PATH FAKE_LOG=$tmp/az.log
fails=0

# check takes a description and a command, and counts a failure when the command fails
check() {
  local what=$1
  shift
  if "$@"; then echo "ok: $what"; else echo "FAIL: $what"; fails=$((fails + 1)); fi
}

: >"$FAKE_LOG"
check "another group is refused before any az call" \
  bash -c '! TESTCLUSTERS_RESOURCE_GROUP=setdrift-platform-rg "$0" status 2>/dev/null && [[ ! -s $FAKE_LOG ]]' "$here/testclusters.sh"

check "another cloud is refused" bash -c '! "$0" up oci std 2>/dev/null' "$here/testclusters.sh"
check "auto is refused on aws and gcp" bash -c '! "$0" up aws auto 2>/dev/null && ! GCP_PROJECT_ID=setdrift-test "$0" up gcp auto 2>/dev/null' "$here/testclusters.sh"
check "gcp needs GCP_PROJECT_ID" bash -c '! GCP_PROJECT_ID= "$0" up gcp std 2>/dev/null' "$here/testclusters.sh"
check "gcp refuses a project that isnt SetDrift's" bash -c '! GCP_PROJECT_ID=acme-shop "$0" up gcp std 2>/dev/null' "$here/testclusters.sh"
check "another mode is refused" bash -c '! "$0" down azure big 2>/dev/null' "$here/testclusters.sh"

export FAKE_STD=Stopped
check "a stopped std reads as down, a missing auto is left out" \
  bash -c '[[ $("$0" status --tsv 2>/dev/null) == "$(printf "azure\tstd\tdown\t\tno")" ]]' "$here/testclusters.sh"

export FAKE_STD=Running
: >"$FAKE_LOG"
check "down stops a running std" bash -c '"$0" down azure std 2>/dev/null && grep -q "^az aks stop .*-n setdrift-test-std" "$FAKE_LOG"' "$here/testclusters.sh"
check "every az aks call names the subscription and the group" \
  bash -c '! grep "^az aks" "$FAKE_LOG" | grep -v -- "--subscription setdrift-mfs-sub --resource-group setdrift-testclusters-rg"'

# aws, the node group in FAKE_AWS as state and desired size
: >"$FAKE_LOG"
check "up on a missing aws cluster fails clearly and scales nothing" \
  bash -c '! FAKE_AWS=missing "$0" up aws std 2>"$FAKE_LOG.err" && grep -q "doesn.t exist on aws yet" "$FAKE_LOG.err" && ! grep -q update-nodegroup-config "$FAKE_LOG"' "$here/testclusters.sh"
check "down on a missing aws cluster is a no-op" bash -c 'FAKE_AWS=missing "$0" down aws std 2>/dev/null' "$here/testclusters.sh"
: >"$FAKE_LOG"
check "up scales the aws node group to 3 and writes its kubeconfig" \
  bash -c 'FAKE_AWS=$(printf "ACTIVE\t0") FAKE_NODES=3 "$0" up aws std 2>/dev/null &&
    grep -q "^aws eks update-nodegroup-config .*--cluster-name setdrift-test-std --nodegroup-name std --scaling-config desiredSize=3" "$FAKE_LOG" &&
    [[ -s $HOME/.kube/setdrift-test-aws-std ]] && [[ -e $XDG_CACHE_HOME/setdrift-e2e/testclusters/aws-std.up ]]' "$here/testclusters.sh"
check "up leaves an aws node group already at 3" \
  bash -c ': >"$FAKE_LOG"; FAKE_AWS=$(printf "ACTIVE\t3") FAKE_NODES=3 "$0" up aws std 2>/dev/null && ! grep -q update-nodegroup-config "$FAKE_LOG"' "$here/testclusters.sh"
: >"$FAKE_LOG"
check "empty deletes the test namespace on aws" \
  bash -c 'rm -f "$FAKE_LOG.shop-gone"; FAKE_AWS=$(printf "ACTIVE\t3") FAKE_NODES=3 "$0" empty aws std 2>/dev/null && grep -q "delete namespace shop" "$FAKE_LOG" && ! grep -q "delete namespace kube-system" "$FAKE_LOG"' "$here/testclusters.sh"
check "empty refuses an aws cluster at 0 nodes" bash -c '! FAKE_AWS=$(printf "ACTIVE\t0") "$0" empty aws std 2>/dev/null' "$here/testclusters.sh"
check "down scales the aws node group to 0 and waits for its nodes" \
  bash -c 'FAKE_AWS=$(printf "ACTIVE\t3") FAKE_NODES=0 "$0" down aws std 2>/dev/null &&
    grep -q "^aws eks update-nodegroup-config .*--scaling-config desiredSize=0" "$FAKE_LOG" && [[ ! -e $XDG_CACHE_HOME/setdrift-e2e/testclusters/aws-std.up ]]' "$here/testclusters.sh"
check "every aws eks call names the profile and the region, and none uses --debug" \
  bash -c '! grep "^aws eks" "$FAKE_LOG" | grep -v -- "--profile setdrift --region us-east-2" && ! grep -q -- "--debug" "$FAKE_LOG"'

# gcp, the cluster in FAKE_GKE as status and node count
export GCP_PROJECT_ID=setdrift-test-stub
: >"$FAKE_LOG"
check "up on a missing gcp cluster fails clearly and resizes nothing" \
  bash -c '! FAKE_GKE=missing "$0" up gcp std 2>"$FAKE_LOG.err" && grep -q "doesn.t exist on gcp yet" "$FAKE_LOG.err" && ! grep -q "clusters resize" "$FAKE_LOG"' "$here/testclusters.sh"
: >"$FAKE_LOG"
check "up resizes the gcp pool to 3 and names the context for the cluster" \
  bash -c 'FAKE_GKE=RUNNING FAKE_NODES=3 "$0" up gcp std 2>/dev/null &&
    grep -q "^gcloud container clusters resize setdrift-test-std --project setdrift-test-stub --zone us-central1-a --node-pool std --num-nodes 3" "$FAKE_LOG" &&
    grep -q "config rename-context gke_setdrift-test-stub_us-central1-a_setdrift-test-std setdrift-test-std" "$FAKE_LOG" &&
    [[ -s $HOME/.kube/setdrift-test-gcp-std ]]' "$here/testclusters.sh"
check "empty deletes the test namespace on gcp" \
  bash -c 'rm -f "$FAKE_LOG.shop-gone"; : >"$FAKE_LOG"; FAKE_GKE=$(printf "RUNNING\t3") FAKE_NODES=3 "$0" empty gcp std 2>/dev/null && grep -q "delete namespace shop" "$FAKE_LOG"' "$here/testclusters.sh"
check "down resizes the gcp pool to 0" \
  bash -c 'FAKE_GKE=$(printf "RUNNING\t3") FAKE_NODES=0 "$0" down gcp std 2>/dev/null && grep -q "^gcloud container clusters resize .*--num-nodes 0" "$FAKE_LOG"' "$here/testclusters.sh"
check "every gcloud container call names the project and the zone" \
  bash -c '! grep "^gcloud container" "$FAKE_LOG" | grep -v -- "--project setdrift-test-stub --zone us-central1-a"'

((fails == 0)) || { echo "$fails failed"; exit 1; }
echo "testclusters-test: ok"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
