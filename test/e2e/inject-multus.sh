#!/usr/bin/env bash
# checks what the thick Multus plugin leaves on Pods that ask for a second network, against the real plugin on a one-node kind cluster, for free
# it installs Multus from the pinned release's thick daemonset, adds a NetworkAttachmentDefinition on kind's own ptp plugin, creates bare Pods
# three ways (kubectl create, kubectl apply --server-side and helm install) that ask for it with k8s.v1.cni.cncf.io/networks, exports the namespace with setdrift,
# and checks each Pod's export keeps the networks annotation and drops the network status Multus wrote
# it also writes, for each Pod, the fields each field manager owns, the evidence managedfields.go relies on
#
#   inject-multus.sh                                  create, install, export, check, delete
#   HELM3=/path/to/helm3 inject-multus.sh             also installs the Pods with Helm 3, which writes with Update, not Helm 4's Apply
#   SETDRIFT=/path/to/setdrift inject-multus.sh       export with another build, like one from main, instead of building this checkout
#
# the cluster is deleted however the run ends, KEEP=1 leaves it up, and the evidence is kept in $OUT (default ~/.cache/setdrift-e2e/inject-multus-<time>)
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-multus-$run
context=kind-$name
work=$(mktemp -d)
out=${OUT:-$HOME/.cache/setdrift-e2e/inject-multus-$run}
export KUBECONFIG=$work/kubeconfig

# the pinned release, its thick daemonset manifest with its digest, and the thick image by its index digest
# the release publishes no sum for the manifest, so the digest here is the one of the file at the tag
multus_version=v4.3.2
multus_manifest_sha256=5e25393b382931836b48a77a085c536b133d545dc2a1254702442ea4c0f2ed73
multus_image=ghcr.io/k8snetworkplumbingwg/multus-cni:$multus_version-thick@sha256:109b885d8752fe7a7bc3b2371750bfad6789b8b8e2d0b0820b337386ba9b93c9
pod_image=public.ecr.aws/docker/library/busybox:1.36

# the annotations Multus reads and writes
networks=k8s.v1.cni.cncf.io/networks
status=k8s.v1.cni.cncf.io/network-status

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

say "downloading Multus $multus_version"
curl -fsSL -o "$work/multus.yml" "https://raw.githubusercontent.com/k8snetworkplumbingwg/multus-cni/$multus_version/deployments/multus-daemonset-thick.yml"
(cd "$work" && shasum -a 256 -c <(echo "$multus_manifest_sha256  multus.yml") >/dev/null)
# the manifest runs the snapshot-thick image, the pinned release's is put in its place
sed "s|ghcr.io/k8snetworkplumbingwg/multus-cni:snapshot-thick|$multus_image|" "$work/multus.yml" >"$work/multus-pinned.yml"
grep -q "$multus_image" "$work/multus-pinned.yml" || {
  echo "the manifest has no snapshot-thick image to pin" >&2
  exit 1
}

say "creating $name"
kind create cluster --name "$name" --wait 180s >/dev/null

say "installing Multus $multus_version"
k apply -f "$work/multus-pinned.yml" >/dev/null
k -n kube-system rollout status ds/kube-multus-ds --timeout 4m >/dev/null
k -n kube-system get ds kube-multus-ds -o jsonpath='{.spec.template.spec.containers[0].image}' >"$out/images.txt"
echo "   multus image: $(cat "$out/images.txt")"

say "creating the shop Pods"
k create namespace shop >/dev/null
# the second network, on the ptp and host-local plugins kind's nodes already have, so nothing else is installed
k apply -f - >/dev/null <<EOF
apiVersion: k8s.cni.cncf.io/v1
kind: NetworkAttachmentDefinition
metadata: {name: storefront, namespace: shop}
spec:
  config: '{"cniVersion":"0.4.0","type":"ptp","ipam":{"type":"host-local","subnet":"10.10.0.0/24"}}'
EOF

# waiting until Multus is the node's CNI, the daemon writes its config after it starts, so a Pod made before then gets only kind's network
# a probe Pod asking for the second network shows it, once Multus writes its network status, then it goes
probe='{"metadata":{"annotations":{"'"$networks"'":"storefront"}}}'
for _ in $(seq 30); do
  k -n shop run probe --image "$pod_image" --overrides "$probe" -- sleep 3600 >/dev/null
  k -n shop wait --for=condition=Ready pod/probe --timeout 1m >/dev/null 2>&1 || true
  sleep 2
  probed=$(k -n shop get pod probe -o json | jq '.metadata.annotations["'"$status"'"] // "[]" | fromjson | [.[].name] | index("shop/storefront") != null')
  k -n shop delete pod probe --wait >/dev/null
  [[ $probed == true ]] && break
done

# pod writes a bare Pod asking for a second network: its name, the networks annotation's value, and extra annotations as YAML map entries
pod() {
  cat <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: shop
  labels: {app: $1}
  annotations:
    acme.example/owner: shop
    $networks: '$2'
${3:-}
spec:
  containers:
  - name: app
    image: $pod_image
    command: [sleep, "3600"]
    env:
    - {name: SHOP_MODE, value: live}
EOF
}

# the Pods, the plain request made three ways, and one in the JSON form naming its interface
pods=()
for how in "${hows[@]}"; do
  pod "multus-$how" storefront >"$work/multus-$how.yaml"
  pods+=("multus-$how")
done
pod multus-json '[{"name":"storefront","interface":"shop1"}]' >"$work/multus-json.yaml"
pods+=(multus-json)

for p in multus-create multus-json; do k create -f "$work/$p.yaml" >/dev/null; done
k apply --server-side -f "$work/multus-apply.yaml" >/dev/null
mkdir -p "$work/chart/templates"
printf 'apiVersion: v2\nname: shop-pods\nversion: 0.1.0\n' >"$work/chart/Chart.yaml"
cp "$work/multus-helm.yaml" "$work/chart/templates/pods.yaml"
helm_in install shop-pods "$work/chart" -n shop >/dev/null
helm3_install "$work/multus-helm3.yaml"

# and a Pod applied with a network status already set, like one copied from another cluster, Multus writes its own over it
pod multus-copied storefront "    $status: '[{\"name\":\"kindnet\",\"interface\":\"eth0\",\"ips\":[\"10.0.0.9\"],\"default\":true}]'" >"$work/multus-copied.yaml"
k apply --server-side -f "$work/multus-copied.yaml" >/dev/null

# waiting for the Pods to be ready, which shows Multus attached the second network, the Pod doesnt start until every attachment is made
for p in "${pods[@]}" multus-copied; do
  if k -n shop wait --for=condition=Ready "pod/$p" --timeout 3m >/dev/null 2>&1; then
    ok "$p is ready"
  else
    fail "$p isnt ready, Multus didnt attach its network"
  fi
done
# waiting for the network status, Multus writes it after the Pod's sandbox is up, so a Pod can be ready a little before it
# attached lists the networks a Pod's status annotation names
# shellcheck disable=SC2016 # a jq program, its $x are jq's
attached='[.items[] | select(.metadata.annotations["'"$status"'"] // "[]" | fromjson | [.[].name] | index("shop/storefront") != null) | .metadata.name] | length'
for _ in $(seq 60); do
  [[ $(k -n shop get pods -o json | jq "$attached") == $((${#pods[@]} + 1)) ]] && break
  sleep 2
done

# writing the evidence, for each Pod, the annotations, labels, containers, volumes and spec fields each field manager owns, with its subresource
say "recording the field managers"
# kubectl leaves managedFields out unless asked, setdrift reads them the same way any client does
k -n shop get pods -o json --show-managed-fields >"$out/pods.json"
jq -r '
  def items($o; $prefix): [($o // {}) | keys[] | select(startswith($prefix)) | ltrimstr($prefix)];
  def keyed($o; $field): [items($o; "k:")[] | fromjson | .[$field]];
  .items[] | .metadata.name as $pod | .metadata.managedFields[] |
    (.fieldsV1 // {}) as $f |
    [$pod, "\(.manager) (\(.operation)\(if .subresource then " \(.subresource)" else "" end))",
     "annotations=\(items($f["f:metadata"]["f:annotations"]; "f:") | join(","))",
     "labels=\(items($f["f:metadata"]["f:labels"]; "f:") | join(","))",
     "containers=\(keyed($f["f:spec"]["f:containers"]; "name") | join(","))",
     "volumes=\(keyed($f["f:spec"]["f:volumes"]; "name") | join(","))",
     "spec=\(items($f["f:spec"]; "f:") | join(","))"] | join("\t")
' "$out/pods.json" >"$out/managers.txt"
jq -r '.items[] | [.metadata.name,
  "annotations=\(.metadata.annotations | keys | join(","))",
  "labels=\(.metadata.labels | keys | join(","))",
  "initContainers=\([.spec.initContainers[]?.name] | join(","))",
  "containers=\([.spec.containers[].name] | join(","))",
  "volumes=\([.spec.volumes[]?.name] | join(","))"] | join("\t")' "$out/pods.json" >"$out/live.txt"
echo "   in $out/managers.txt"

inj() { jq -r --arg p "$1" ".items[] | select(.metadata.name==\$p) | $2" "$out/pods.json"; }
# owners gives the managers that own one of a Pod's annotations, with their subresource
# shellcheck disable=SC2016 # a jq program, its $x are jq's
owners() { inj "$1" '[.metadata.managedFields[] | select(.fieldsV1["f:metadata"]["f:annotations"] // {} | has("f:'"$2"'")) | "\(.manager)\(if .subresource then "/\(.subresource)" else "" end)"] | join(",")'; }
for p in "${pods[@]}" multus-copied; do
  # checking Multus attached the second network and wrote it in the status annotation, so the export check below means something
  if [[ $(inj "$p" '.metadata.annotations["'"$status"'"] // "[]" | fromjson | [.[].name] | index("shop/storefront") != null') == true ]]; then
    ok "$p has its storefront network in $status"
  else
    fail "$p has no storefront network in $status, Multus didnt attach it"
  fi
  # the status annotation is the only field Multus writes, and only through the status subresource
  if [[ $(owners "$p" "$status") == multus-daemon/status ]]; then
    ok "$p's $status is owned by multus-daemon through the status subresource alone"
  else
    fail "$p's $status is owned by $(owners "$p" "$status"), not multus-daemon alone"
  fi
  # nothing else on the Pod is Multus', no other annotation, label, container or volume is added, and the networks annotation is the sender's
  # Helm adds its release annotations on what it installs, theyre Helm's, not Multus'
  extra=$(comm -23 <(inj "$p" '.metadata.annotations | keys[]' | sort) <(printf '%s\n' acme.example/owner "$networks" "$status" meta.helm.sh/release-name meta.helm.sh/release-namespace | sort) | tr '\n' ' ')
  [[ -z $extra ]] || fail "$p has annotations no one sent, $extra"
  [[ $(inj "$p" '[.spec.initContainers[]?.name, .spec.containers[].name] | join(",")') == app ]] || fail "$p has containers no one sent"
  [[ $(inj "$p" '[.spec.volumes[]?.name | select(startswith("kube-api-access") | not)] | length') == 0 ]] || fail "$p has volumes no one sent"
  [[ $(inj "$p" '[.metadata.managedFields[] | select(.manager=="multus-daemon") | .fieldsV1 | paths(type == "object" and length == 0) | join(".")] | join(",")') == "f:metadata.f:annotations.f:$status" ]] ||
    fail "multus-daemon owns more on $p than $status"
  case $(owners "$p" "$networks") in
    multus-daemon* | *,multus-daemon*) fail "$p's $networks is owned by multus-daemon" ;;
    "") fail "$p's $networks is owned by no field manager" ;;
    *) ok "$p's $networks is owned by $(owners "$p" "$networks")" ;;
  esac
done

say "exporting with $("$setdrift" version 2>/dev/null | head -1)"
"$setdrift" export --context "$context" -n shop --cluster-name inject -o "$out/export" --force=true \
  --snapshot-json "$out/snapshot.json" --snapshot "$out/snapshot.pb" >"$out/export.log" 2>&1 || {
  echo "the export failed, its log is in $out/export.log" >&2
  exit 1
}

say "checking each Pod's export"
dir=$out/export/clusters/inject/namespaces/shop/pod
for p in "${pods[@]}" multus-copied; do
  file=$dir/$p.yaml
  if [[ ! -f $file ]]; then
    fail "$p has no export at $file"
    continue
  fi
  got=$(k create --dry-run=client -o json -f "$file" | jq -c '.metadata.annotations')
  # the Pod's annotations as they were on the cluster, Helm's release annotations included, which the export writes back, less the network status
  want=$(inj "$p" '.metadata.annotations | del(.["'"$status"'"]) | tojson')
  if [[ $got == "$want" ]]; then
    ok "$p export has its own annotations and no network status"
  else
    fail "$p export annotations are $got, want $want"
  fi
  for keep in SHOP_MODE "app: $p" "name: app"; do
    grep -q "$keep" "$file" || fail "$p export lost $keep"
  done
done
grep -q 'name: storefront' "$out/export/clusters/inject/namespaces/shop/networkattachmentdefinition.k8s.cni.cncf.io/storefront.yaml" ||
  fail "the storefront NetworkAttachmentDefinition wasnt exported"

say "creating the exported Pods again"
k -n shop delete pod "${pods[@]}" multus-copied --wait >/dev/null
for p in "${pods[@]}" multus-copied; do k apply --server-side -f "$dir/$p.yaml" >/dev/null; done
for p in "${pods[@]}" multus-copied; do
  k -n shop wait --for=condition=Ready "pod/$p" --timeout 3m >/dev/null 2>&1 || fail "$p from the export isnt ready"
done
k -n shop get pods -o json >"$out/again.json"
# shape gives a Pod's networks annotation and the networks and interfaces in its status annotation, which Multus writes again
# shellcheck disable=SC2016 # a jq program, its $x are jq's
shape='[.metadata.annotations["'"$networks"'"], (.metadata.annotations["'"$status"'"] // "[]" | fromjson | [.[] | [.name, .interface]])] | tojson'
for p in "${pods[@]}" multus-copied; do
  before=$(jq -r --arg p "$p" ".items[] | select(.metadata.name==\$p) | $shape" "$out/pods.json")
  after=$(jq -r --arg p "$p" ".items[] | select(.metadata.name==\$p) | $shape" "$out/again.json")
  if [[ -n $after && $after == "$before" ]]; then ok "$p from the export got the same networks again"; else fail "$p from the export differs, $before then $after"; fi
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
