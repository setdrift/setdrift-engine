#!/usr/bin/env bash
# checks the removal of Dapr sidecar injection against the real injector on a one-node kind cluster, for free
# it installs Dapr with the official chart, creates bare Pods three ways (kubectl create, kubectl apply --server-side and helm install)
# plus Pods for the injector's options, as a deployer service account the injector allows, exports the namespace with setdrift, and checks each Pod's export has none of what the injector added,
# keeps what the user set, and carries the finding
# it also writes, for each Pod, the fields each field manager owns, the evidence dapr.go relies on
#
#   inject-dapr.sh                                    create, install, export, check, delete
#   DAPR_CHART_VERSION=1.18.12 inject-dapr.sh         the same against another chart version
#   HELM3=/path/to/helm3 inject-dapr.sh  also installs the Pods with Helm 3, which writes with Update, not Helm 4's Apply
#   SETDRIFT=/path/to/setdrift inject-dapr.sh         export with another build, like one from main, instead of building this checkout
#
# the cluster is deleted however the run ends, KEEP=1 leaves it up, and the evidence is kept in $OUT (default ~/.cache/setdrift-e2e/inject-dapr-<time>)
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-dapr-$run
context=kind-$name
work=$(mktemp -d)
out=${OUT:-$HOME/.cache/setdrift-e2e/inject-dapr-$run}
export KUBECONFIG=$work/kubeconfig

# the pinned chart, its version is the Dapr version it runs
dapr_chart_version=${DAPR_CHART_VERSION:-1.19.3}
pod_image=public.ecr.aws/docker/library/busybox:1.36

# cleanup deletes the cluster and the run's folder however the run ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  [[ -n ${KEEP:-} ]] || kind delete cluster --name "$name" >/dev/null 2>&1 || true
  rm -rf "$work"
  e2e_raw_tidy "$rc"
  exit "$rc"
}
trap cleanup EXIT

fails=0
say() { echo "== $*"; }
ok() { echo "ok   $*"; }
fail() {
  echo "FAIL $*" >&2
  fails=$((fails + 1))
}

# helm_in runs helm with its own config, data and cache folders, so it never reads or changes your repositories
helm_in() {
  HELM_CONFIG_HOME=$work/helm/config HELM_DATA_HOME=$work/helm/data HELM_CACHE_HOME=$work/helm/cache helm --kube-context "$context" "$@"
}
k() { kubectl --context "$context" "$@"; }
# hows lists the ways the Pods are made, and helm3_install adds Helm 3 when HELM3 is set, its defined in inject-helm3.sh
source "$here/inject-helm3.sh"

# readable by the user alone, since its logs name the cluster's objects
(umask 077 && mkdir -p "$out") && chmod 700 "$out"
# every file the run writes is readable by the user alone too, its output names the cluster's objects
umask 077
if [[ -n ${SETDRIFT:-} ]]; then
  setdrift=$SETDRIFT
else
  say "building setdrift"
  make -C "$root" -s build
  setdrift=$root/bin/setdrift
fi

say "creating $name"
kind create cluster --name "$name" --wait 180s >/dev/null

say "installing Dapr, chart $dapr_chart_version"
# the injector injects a Pod only when system:masters, a workload controller or a service account it allows creates it,
# so a bare Pod is injected only when the identity creating it is allowed, here shop's deployer, the way a CI account would be
# failurePolicy stays Ignore as the chart sets it, so the injector is checked ready first
helm_in install dapr dapr --repo https://dapr.github.io/helm-charts --version "$dapr_chart_version" \
  -n dapr-system --create-namespace --set global.ha.enabled=false --set dapr_sidecar_injector.allowedServiceAccounts=shop:deployer \
  --wait --timeout 8m >/dev/null
for d in dapr-sidecar-injector dapr-sentry dapr-operator; do k -n dapr-system rollout status "deploy/$d" --timeout 4m >/dev/null; done
# waiting until the injector answers, a Pod created before then is let through unmutated
for _ in $(seq 60); do
  [[ -n $(k get endpoints -n dapr-system dapr-sidecar-injector -o jsonpath='{.subsets[0].addresses[0].ip}' 2>/dev/null) ]] && break
  sleep 2
done
images=$(k -n dapr-system get deploy dapr-sidecar-injector -o jsonpath='{.spec.template.spec.containers[0].image} {.spec.template.spec.containers[0].env[?(@.name=="SIDECAR_IMAGE")].value}')
echo "   injector and sidecar images: $images"
echo "$images" >"$out/images.txt"

say "creating the shop Pods"
k create namespace shop >/dev/null
# the deployer creates the Pods, and Helm keeps its release in a Secret
k -n shop create serviceaccount deployer >/dev/null
k -n shop create role deployer --verb=create,get,list,watch,delete,patch,update --resource=pods,secrets >/dev/null
k -n shop create rolebinding deployer --role=deployer --serviceaccount=shop:deployer >/dev/null
as_deployer=system:serviceaccount:shop:deployer
kd() { k --as "$as_deployer" "$@"; }

# pod writes a bare Pod: its name, then extra annotations as YAML map entries, extra labels, and extra containers as YAML list items
pod() {
  cat <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: shop
  labels:
    app: $1
${3:-}
  annotations:
    acme.example/owner: shop
    dapr.io/enabled: "true"
    dapr.io/app-id: $1
${2:-}
spec:
  containers:
  - name: app
    image: $pod_image
    command: [sleep, "3600"]
    env:
    - {name: SHOP_MODE, value: live}
${4:-}
EOF
}

# the Pods, the plain injection made three ways
pods=()
for how in "${hows[@]}"; do
  pod "dapr-$how" >"$work/dapr-$how.yaml"
  pods+=("dapr-$how")
done
# the app's Unix domain socket, a volume and a mount in each app container
pod dapr-socket '    dapr.io/unix-domain-socket-path: /tmp/dapr-sockets' "" \
  "  - {name: worker, image: $pod_image, command: [sleep, \"3600\"]}" >"$work/dapr-socket.yaml"
# daprd as a native sidecar among the init containers, gRPC with APP_PROTOCOL, and the user's own app-id label and DAPR_HTTP_PORT, which stay
pod dapr-native '    dapr.io/enable-native-sidecar: "true"
    dapr.io/app-protocol: grpc' '    dapr.io/app-id: dapr-native' \
  "  - name: worker
    image: $pod_image
    command: [sleep, \"3600\"]
    env:
    - {name: DAPR_HTTP_PORT, value: \"3600\"}" >"$work/dapr-native.yaml"
# a pluggable component container, which gets the shared sockets volume, its mount and DAPR_COMPONENT_SOCKETS_FOLDER
pod dapr-components '    dapr.io/pluggable-components: store' "" \
  "  - {name: store, image: $pod_image, command: [sleep, \"3600\"]}" >"$work/dapr-components.yaml"
# a container that mounts the socket volume itself, so that mount is the user's and the volume stays with it
pod dapr-shared '    dapr.io/unix-domain-socket-path: /tmp/dapr-sockets' "" \
  "  - name: reader
    image: $pod_image
    command: [sleep, \"3600\"]
    volumeMounts:
    - {name: dapr-unix-domain-socket, mountPath: /var/run/shop}" >"$work/dapr-shared.yaml"
pods+=(dapr-socket dapr-native dapr-components dapr-shared)

for p in dapr-create dapr-socket dapr-native dapr-components dapr-shared; do kd create -f "$work/$p.yaml" >/dev/null; done
kd apply --server-side -f "$work/dapr-apply.yaml" >/dev/null
mkdir -p "$work/chart/templates"
printf 'apiVersion: v2\nname: shop-pods\nversion: 0.1.0\n' >"$work/chart/Chart.yaml"
cp "$work/dapr-helm.yaml" "$work/chart/templates/pods.yaml"
helm_in install shop-pods "$work/chart" -n shop --kube-as-user "$as_deployer" >/dev/null
helm3_install "$work/dapr-helm3.yaml" -- --kube-as-user "$as_deployer"

# and a Pod applied with the injected label and a daprd container already set, like one copied from another cluster
# the injector skips it, and the export must keep it as sent
pod dapr-copied "" '    dapr.io/sidecar-injected: "true"' \
  "  - {name: daprd, image: $pod_image, command: [sleep, \"3600\"]}" >"$work/dapr-copied.yaml"
kd apply --server-side -f "$work/dapr-copied.yaml" >/dev/null

# waiting for the sidecar to come up, which shows the injection is a working one
if k -n shop wait --for=condition=Ready pod/dapr-create --timeout 3m >/dev/null 2>&1; then
  ok "dapr-create is ready, the sidecar came up"
else
  fail "dapr-create isnt ready, the sidecar didnt come up"
fi

# writing the evidence, for each Pod, the labels, containers, env vars, mounts, volumes and spec fields each field manager owns
say "recording the field managers"
# kubectl leaves managedFields out unless asked, setdrift reads them the same way any client does
k -n shop get pods -o json --show-managed-fields >"$out/pods.json"
# each line is a Pod and a field manager, then what it owns, the status subresource left out
jq -r '
  def items($o; $prefix): [($o // {}) | keys[] | select(startswith($prefix)) | ltrimstr($prefix)];
  def keyed($o; $field): [items($o; "k:")[] | fromjson | .[$field]];
  .items[] | select(.metadata.name | startswith("dapr-")) | .metadata.name as $pod | .metadata.managedFields[] | select(.subresource == null) |
    (.fieldsV1 // {}) as $f |
    [($f["f:spec"]["f:containers"], $f["f:spec"]["f:initContainers"]) // {} | to_entries[] | .value] as $cs |
    [$pod, "\(.manager) (\(.operation))",
     "labels=\(items($f["f:metadata"]["f:labels"]; "f:") | join(","))",
     "initContainers=\(keyed($f["f:spec"]["f:initContainers"]; "name") | join(","))",
     "containers=\(keyed($f["f:spec"]["f:containers"]; "name") | join(","))",
     "env=\([$cs[] | keyed(.["f:env"]; "name")[]] | unique | join(","))",
     "mounts=\([$cs[] | keyed(.["f:volumeMounts"]; "mountPath")[]] | unique | join(","))",
     "volumes=\(keyed($f["f:spec"]["f:volumes"]; "name") | join(","))"] | join("\t")
' "$out/pods.json" >"$out/managers.txt"
# and what the injector and admission put in each Pod, to read next to it
jq -r '.items[] | select(.metadata.name | startswith("dapr-")) | [.metadata.name,
  "labels=\(.metadata.labels | keys | join(","))",
  "initContainers=\([.spec.initContainers[]?.name] | join(","))",
  "containers=\([.spec.containers[].name] | join(","))",
  "env=\([(.spec.initContainers // [])[], .spec.containers[] | select(.name != "daprd") | .name as $c | .env[]? | "\($c):\(.name)=\(.value)"] | join(","))",
  "mounts=\([(.spec.initContainers // [])[], .spec.containers[] | .name as $c | .volumeMounts[]? | "\($c):\(.name)@\(.mountPath)"] | join(","))",
  "volumes=\([.spec.volumes[]?.name] | join(","))"] | join("\t")' "$out/pods.json" >"$out/live.txt"
echo "   in $out/managers.txt"

# checking the injector injected, so the export check below means something
inj() { jq -r --arg p "$1" ".items[] | select(.metadata.name==\$p) | $2" "$out/pods.json"; }
for p in "${pods[@]}"; do
  if [[ $(inj "$p" '.metadata.labels["dapr.io/sidecar-injected"]') == true ]] &&
    [[ $(inj "$p" '[.spec.initContainers[]?.name, .spec.containers[].name] | index("daprd") != null') == true ]]; then
    ok "$p was injected"
  else
    fail "$p has no daprd, the injector didnt inject it"
  fi
done
[[ $(inj dapr-native '[.spec.initContainers[]?.name] | index("daprd") != null') == true ]] || fail "dapr-native has no native sidecar"
[[ $(inj dapr-copied '.spec.volumes[]?.name | select(. == "dapr-identity-token")') == "" ]] || fail "dapr-copied was injected, it shouldnt be"

say "exporting with $("$setdrift" version 2>/dev/null | head -1)"
"$setdrift" export --context "$context" -n shop --cluster-name inject -o "$out/export" --force=true \
  --snapshot-json "$out/snapshot.json" --snapshot "$out/snapshot.pb" >"$out/export.log" 2>&1 || {
  echo "the export failed, its log is in $out/export.log" >&2
  exit 1
}

say "checking each Pod's export"
dir=$out/export/clusters/inject/namespaces/shop/pod
injected_names='name: daprd|dapr-identity-token|dapr-components-unix-domain-socket|sidecar-injected|metrics-enabled|DAPR_GRPC_PORT|APP_PROTOCOL|DAPR_COMPONENT_SOCKETS_FOLDER|mountPath: /tmp/dapr-sockets'
for p in "${pods[@]}"; do
  file=$dir/$p.yaml
  if [[ ! -f $file ]]; then
    fail "$p has no export at $file"
    continue
  fi
  left=$(grep -Eo "$injected_names" "$file" | sort -u | tr '\n' ' ' || true)
  if [[ -z $left ]]; then ok "$p export has no injection"; else fail "$p export still has $left"; fi
  for keep in SHOP_MODE "acme.example/owner" "app: $p" "dapr.io/enabled: \"true\"" "dapr.io/app-id: $p"; do
    grep -q "$keep" "$file" || fail "$p export lost $keep"
  done
  case $p in
    dapr-shared)
      # the reader's own mount and the volume it mounts stay, the mount the injector gave app goes
      if grep -q 'mountPath: /var/run/shop' "$file" && grep -q 'name: dapr-unix-domain-socket' "$file"; then
        ok "$p kept the reader's own socket mount and its volume"
      else
        fail "$p lost the reader's own socket mount or its volume"
      fi
      ;;
    dapr-native)
      # the app-id label and DAPR_HTTP_PORT the user sent stay, the injector's DAPR_HTTP_PORT in app goes
      # the label and the annotation both read dapr.io/app-id: dapr-native, the user sent both
      [[ $(grep -c 'dapr.io/app-id: dapr-native' "$file") == 2 ]] || fail "$p export lost its own app-id label"
      if [[ $(grep -c 'name: DAPR_HTTP_PORT' "$file") != 1 ]] || ! grep -q 'value: "3600"' "$file"; then
        fail "$p export lost the worker's own DAPR_HTTP_PORT or kept the injector's"
      fi
      grep -q 'dapr.io/app-protocol: grpc' "$file" || fail "$p export lost its app-protocol annotation"
      ;;
    dapr-components)
      grep -q 'name: store' "$file" || fail "$p export lost its component container"
      grep -q 'dapr.io/pluggable-components: store' "$file" || fail "$p export lost its pluggable-components annotation"
      ;;
    *) ! grep -q 'dapr-unix-domain-socket\|DAPR_HTTP_PORT' "$file" || fail "$p export kept a socket volume, mount or DAPR_HTTP_PORT" ;;
  esac
  msg=$(jq -r --arg p "$p" '.resources[] | select(.kind=="Pod" and .name==$p) | .findings[]? | select(.code=="DAPR_SIDECAR_REMOVED") | "\(.severity) \(.message)"' "$out/snapshot.json")
  if [[ $msg == SEVERITY_INFO* ]]; then ok "$p has DAPR_SIDECAR_REMOVED: ${msg#SEVERITY_INFO }"; else fail "$p has no info DAPR_SIDECAR_REMOVED finding"; fi
done
# the copied Pod keeps its daprd container and injected label, both sent by the user
if grep -q 'name: daprd' "$dir/dapr-copied.yaml" && grep -q 'dapr.io/sidecar-injected: "true"' "$dir/dapr-copied.yaml"; then
  ok "dapr-copied kept the daprd container and injected label it was sent with"
else
  fail "dapr-copied lost what it was sent with"
fi

say "creating the exported Pods again"
# shape gives a Pod's labels, containers, env names, mounts and volumes by name, the generated kube-api-access volume left out
# shellcheck disable=SC2016 # a jq program, its $c is jq's
shape='[(.metadata.labels | keys),
  ([(.spec.initContainers // [])[], .spec.containers[] | .name as $c | "\($c)", (.env[]? | "\($c):\(.name)=\(.value // "")"),
    (.volumeMounts[]? | select(.name | startswith("kube-api-access") | not) | "\($c):\(.name)@\(.mountPath)")] | sort),
  ([.spec.volumes[]?.name | select(startswith("kube-api-access") | not)] | sort)] | tojson'
k -n shop delete pod "${pods[@]}" --wait >/dev/null
for p in "${pods[@]}"; do kd apply --server-side -f "$dir/$p.yaml" >/dev/null; done
k -n shop get pods -o json >"$out/again.json"
for p in "${pods[@]}"; do
  # the sidecar's env holds the Pod's own name and IP, so it's compared by name only
  before=$(jq -r --arg p "$p" ".items[] | select(.metadata.name==\$p) | del(.spec.containers[]?, .spec.initContainers[]? | select(.name == \"daprd\") | .env) | $shape" "$out/pods.json")
  after=$(jq -r --arg p "$p" ".items[] | select(.metadata.name==\$p) | del(.spec.containers[]?, .spec.initContainers[]? | select(.name == \"daprd\") | .env) | $shape" "$out/again.json")
  if [[ -n $after && $after == "$before" ]]; then ok "$p from the export was injected the same way"; else fail "$p from the export differs, $before then $after"; fi
done

echo "evidence in $out"
if ((fails > 0)); then
  echo "$fails checks failed" >&2
  exit 1
fi
echo "all checks passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
