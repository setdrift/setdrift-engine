#!/usr/bin/env bash
# checks the removal of Istio sidecar injection against the real injector on a one-node kind cluster, for free
# it installs Istio's base and istiod charts from the pinned release, creates bare Pods three ways
# (kubectl create, kubectl apply --server-side and helm install) plus Pods for the injector's options, exports the namespace with setdrift,
# and checks each Pod's export has none of what the injector added, has its own probes and scrape annotations back, and carries the finding
# it also writes, for each Pod, the fields each field manager owns, the evidence injection.go relies on
#
#   inject-istio.sh                                  create, install, export, check, delete
#   ISTIO_VERSION=1.31.6 inject-istio.sh             the same against another Istio release
#   HELM3=/path/to/helm3 inject-istio.sh             also installs the Pods with Helm 3, which writes with Update, not Helm 4's Apply
#   ISTIO_CNI=1 inject-istio.sh                      installs the istio-cni chart too, so the injector adds istio-validation and its traffic annotations, not istio-init
#   SETDRIFT=/path/to/setdrift inject-istio.sh       export with another build, like one from main, instead of building this checkout
#
# the cluster is deleted however the run ends, KEEP=1 leaves it up, and the evidence is kept in $OUT (default ~/.cache/setdrift-e2e/inject-istio-<time>)
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
cni=${ISTIO_CNI:-}
name=sd-istio${cni:+-cni}-$run
context=kind-$name
work=$(mktemp -d)
out=${OUT:-$HOME/.cache/setdrift-e2e/inject-istio${cni:+-cni}-$run}
export KUBECONFIG=$work/kubeconfig

# the pinned release, 1.32 puts the sidecar in initContainers as a native sidecar unless a Pod opts out
istio_version=${ISTIO_VERSION:-1.32.2}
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

say "downloading Istio $istio_version"
# the charts are the same in every platform's archive, the linux-amd64 one is used and checked against its published sum
tarball=istio-$istio_version-linux-amd64.tar.gz
base_url=https://github.com/istio/istio/releases/download/$istio_version
curl -fsSL -o "$work/$tarball" "$base_url/$tarball"
curl -fsSL -o "$work/$tarball.sha256" "$base_url/$tarball.sha256"
(cd "$work" && shasum -a 256 -c <(awk '{print $1 "  " $2}' "$tarball.sha256") >/dev/null)
tar xzf "$work/$tarball" -C "$work"
charts=$work/istio-$istio_version/manifests/charts

say "creating $name"
kind create cluster --name "$name" --wait 180s >/dev/null

say "installing Istio $istio_version"
helm_in install istio-base "$charts/base" -n istio-system --create-namespace --wait --timeout 5m >/dev/null
# checking if CNI mode was asked for, if so the CNI node agent sets up each Pod's traffic redirect and istiod is told so,
# then the injector adds istio-validation in place of istio-init and writes the redirect settings as traffic annotations for the agent to read
istiod_args=()
if [[ -n $cni ]]; then
  helm_in install istio-cni "$charts/istio-cni" -n istio-system --wait --timeout 5m >/dev/null
  istiod_args=(--set pilot.cni.enabled=true)
fi
helm_in install istiod "$charts/istio-control/istio-discovery" -n istio-system ${istiod_args[@]+"${istiod_args[@]}"} --wait --timeout 5m >/dev/null
k -n istio-system rollout status deploy/istiod --timeout 3m >/dev/null
images=$(k -n istio-system get deploy istiod -o jsonpath='{.spec.template.spec.containers[0].image}')
echo "   istiod image: $images"
echo "$images" >"$out/images.txt"

say "creating the shop Pods"
k create namespace shop >/dev/null
k label namespace shop istio-injection=enabled >/dev/null
# waiting until the injector answers, a dry run Pod comes back with the sidecar once it does, the webhook fails closed before then
for _ in $(seq 60); do
  k -n shop run probe --image "$pod_image" --dry-run=server -o json 2>/dev/null | jq -e '.metadata.annotations["sidecar.istio.io/status"]' >/dev/null && break
  sleep 2
done

# pod writes a bare Pod: its name, then extra annotations as YAML map entries, extra init containers, extra containers as YAML list items,
# and extra fields of the app container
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
${2:-}
spec:
${3:+  initContainers:
$3}
  containers:
  - name: app
    image: $pod_image
    command: [httpd, -f, -p, "8080", -h, /etc]
    ports:
    - {name: http, containerPort: 8080}
    env:
    - {name: SHOP_MODE, value: live}
${5:-}
${4:-}
EOF
}
# the annotations line used where a Pod sets none of its own
none='    acme.example/tier: web'

# the Pods, the plain injection made three ways, as native sidecars, each with probes on its named port, which only a client-side apply records as a name
named_probes='    readinessProbe:
      httpGet: {path: /hostname, port: http}
      periodSeconds: 5
    livenessProbe:
      tcpSocket: {port: http}
      periodSeconds: 10'
pods=()
for how in "${hows[@]}"; do
  pod "istio-$how" "$none" "" "" "$named_probes" >"$work/istio-$how.yaml"
  pods+=("istio-$how")
done
# the sidecar as a regular container, next to the user's own init container
pod istio-classic '    sidecar.istio.io/nativeSidecar: "false"' \
  "  - {name: migrate, image: $pod_image, command: [\"true\"]}" >"$work/istio-classic.yaml"
# probes and scrape annotations, which the injector points at the sidecar's agent, and a second container of the user's
pod istio-probes '    prometheus.io/scrape: "true"
    prometheus.io/port: "8080"
    prometheus.io/path: /metrics' "" \
  "  - {name: worker, image: $pod_image, command: [sleep, \"3600\"]}" \
  '    readinessProbe:
      httpGet: {path: /hostname, port: 8080}
      periodSeconds: 5
    livenessProbe:
      tcpSocket: {port: 8080}
      periodSeconds: 10
    startupProbe:
      httpGet: {path: /hostname, port: http}
      periodSeconds: 2' >"$work/istio-probes.yaml"
# the probes again, sent by a client-side kubectl apply, whose last-applied annotation is the only record of the ports the Pod named
pod istio-probes-applied "$none" "" "" \
  '    readinessProbe:
      httpGet: {path: /hostname, port: 8080}
      periodSeconds: 5
    livenessProbe:
      tcpSocket: {port: http}
      periodSeconds: 10
    startupProbe:
      httpGet: {path: /hostname, port: http}
      periodSeconds: 2' >"$work/istio-probes-applied.yaml"
# the same in classic mode, the probes are rewritten the same way but the sidecar lives in containers
pod istio-probes-classic '    sidecar.istio.io/nativeSidecar: "false"
    prometheus.io/scrape: "true"
    prometheus.io/port: "8080"' "" "" \
  '    readinessProbe:
      httpGet: {path: /hostname, port: 8080}
      periodSeconds: 5' >"$work/istio-probes-classic.yaml"
# traffic annotations the Pod sets itself, which the injector reads and in CNI mode writes back with the same value, so they stay
pod istio-traffic '    sidecar.istio.io/interceptionMode: REDIRECT
    traffic.sidecar.istio.io/excludeOutboundPorts: "5432"' >"$work/istio-traffic.yaml"
pods+=(istio-classic istio-probes istio-probes-applied istio-probes-classic istio-traffic)

for p in istio-create istio-classic istio-probes istio-probes-classic istio-traffic; do k create -f "$work/$p.yaml" >/dev/null; done
k apply --server-side -f "$work/istio-apply.yaml" >/dev/null
k apply -f "$work/istio-probes-applied.yaml" >/dev/null
mkdir -p "$work/chart/templates"
printf 'apiVersion: v2\nname: shop-pods\nversion: 0.1.0\n' >"$work/chart/Chart.yaml"
cp "$work/istio-helm.yaml" "$work/chart/templates/pods.yaml"
helm_in install shop-pods "$work/chart" -n shop >/dev/null
helm3_install "$work/istio-helm3.yaml"

# and a Pod applied with the status annotation, an istio-proxy container and an istio-envoy volume already set, like one copied from another cluster
# Istio 1.32 injects it again over what it was sent, and since the user sent the status annotation the export must keep the whole set
pod istio-copied '    sidecar.istio.io/status: '"'"'{"initContainers":["istio-init"],"containers":["istio-proxy"],"volumes":["istio-envoy"],"imagePullSecrets":null}'"'" \
  "  - {name: istio-init, image: $pod_image, command: [\"true\"]}" \
  "  - name: istio-proxy
    image: $pod_image
    command: [sleep, \"3600\"]
    volumeMounts:
    - {name: istio-envoy, mountPath: /etc/istio/proxy}
  volumes:
  - {name: istio-envoy, emptyDir: {}}" >"$work/istio-copied.yaml"
k apply --server-side -f "$work/istio-copied.yaml" >/dev/null

# waiting for the injected Pods to be ready, which shows the injection is a working one and the probes go through the agent
for p in istio-create istio-classic istio-probes istio-probes-applied istio-traffic; do
  if k -n shop wait --for=condition=Ready "pod/$p" --timeout 3m >/dev/null 2>&1; then
    ok "$p is ready, its sidecar started"
  else
    fail "$p isnt ready, its sidecar or probes didnt start"
  fi
done

# writing the evidence, for each Pod, the annotations, labels, containers, volumes and spec fields each field manager owns
say "recording the field managers"
# kubectl leaves managedFields out unless asked, setdrift reads them the same way any client does
k -n shop get pods -o json --show-managed-fields >"$out/pods.json"
# each line is a Pod and a field manager, then what it owns, the status subresource left out
jq -r '
  def items($o; $prefix): [($o // {}) | keys[] | select(startswith($prefix)) | ltrimstr($prefix)];
  def keyed($o; $field): [items($o; "k:")[] | fromjson | .[$field]];
  .items[] | select(.metadata.name | startswith("istio-")) | .metadata.name as $pod | .metadata.managedFields[] | select(.subresource == null) |
    (.fieldsV1 // {}) as $f |
    [$pod, "\(.manager) (\(.operation))",
     "annotations=\(items($f["f:metadata"]["f:annotations"]; "f:") | join(","))",
     "labels=\(items($f["f:metadata"]["f:labels"]; "f:") | join(","))",
     "initContainers=\(keyed($f["f:spec"]["f:initContainers"]; "name") | join(","))",
     "containers=\(keyed($f["f:spec"]["f:containers"]; "name") | join(","))",
     "volumes=\(keyed($f["f:spec"]["f:volumes"]; "name") | join(","))",
     "spec=\(items($f["f:spec"]; "f:") | join(","))"] | join("\t")
' "$out/pods.json" >"$out/managers.txt"
# and what the injector and admission put in each Pod, to read next to it
jq -r '.items[] | select(.metadata.name | startswith("istio-")) | [.metadata.name,
  "status=\(.metadata.annotations["sidecar.istio.io/status"] // "unset")",
  "annotations=\(.metadata.annotations | keys | join(","))",
  "labels=\(.metadata.labels | keys | join(","))",
  "initContainers=\([.spec.initContainers[]? | "\(.name)\(if .restartPolicy then "(\(.restartPolicy))" else "" end)"] | join(","))",
  "containers=\([.spec.containers[].name] | join(","))",
  "volumes=\([.spec.volumes[]?.name] | join(","))"] | join("\t")' "$out/pods.json" >"$out/live.txt"
echo "   in $out/managers.txt"

# checking the injector injected, so the export check below means something
inj() { jq -r --arg p "$1" ".items[] | select(.metadata.name==\$p) | $2" "$out/pods.json"; }
for p in "${pods[@]}"; do
  if [[ $(inj "$p" '.metadata.annotations["sidecar.istio.io/status"] // empty') != "" ]] &&
    [[ $(inj "$p" '[.spec.initContainers[]?.name, .spec.containers[].name] | index("istio-proxy") != null') == true ]]; then
    ok "$p was injected"
  else
    fail "$p has no sidecar, the injector didnt inject it"
  fi
done
# the native and classic modes put the sidecar where each should be
[[ $(inj istio-create '[.spec.initContainers[]? | select(.name=="istio-proxy") | .restartPolicy] | first') == Always ]] ||
  fail "istio-create has no native sidecar, istio-proxy isnt an init container with restartPolicy Always"
[[ $(inj istio-classic '[.spec.containers[].name] | index("istio-proxy") != null') == true ]] ||
  fail "istio-classic has no classic sidecar, istio-proxy isnt a container"
# the init container that sets up or checks the traffic redirect, istio-init without CNI and istio-validation with it
want_init=istio-init
[[ -z $cni ]] || want_init=istio-validation
[[ $(inj istio-create '[.spec.initContainers[]?.name] | first') == "$want_init" ]] ||
  fail "istio-create's first init container isnt $want_init"
# checking in CNI mode the injector wrote its traffic annotations and no field manager owns them, the evidence the rule relies on
if [[ -n $cni ]]; then
  # shellcheck disable=SC2016 # a jq program, its $x are jq's
  traffic='[.metadata.annotations | keys[] | select(test("^traffic.sidecar.istio.io/|^sidecar.istio.io/interceptionMode$"))]'
  added=$(inj istio-create "$traffic | join(\",\")")
  owned=$(inj istio-create "$traffic as \$t | [.metadata.managedFields[] | .fieldsV1[\"f:metadata\"][\"f:annotations\"] // {} | keys[] | ltrimstr(\"f:\") | select(. as \$k | \$t | index(\$k))] | unique | join(\",\")")
  echo "$added" >"$out/cni-annotations.txt"
  if [[ -n $added && -z $owned ]]; then
    ok "istio-create has the CNI traffic annotations $added, owned by no field manager"
  else
    fail "istio-create's CNI traffic annotations are ${added:-missing}, owned ${owned:-by none}"
  fi
fi
[[ $(inj istio-probes '.spec.containers[0].readinessProbe.httpGet.port') == 15020 ]] ||
  fail "istio-probes readiness probe wasnt rewritten to the agent, the restore check below means nothing"
[[ $(inj istio-probes-applied '.spec.containers[0].startupProbe.httpGet.port') == 15020 ]] ||
  fail "istio-probes-applied startup probe wasnt rewritten to the agent, the restore check below means nothing"
# the copied Pod's status annotation is the user's by managedFields, whatever the injector wrote into it
[[ $(inj istio-copied '[.metadata.managedFields[] | select(.manager=="kubectl") | .fieldsV1["f:metadata"]["f:annotations"] | has("f:sidecar.istio.io/status")] | any') == true ]] ||
  fail "istio-copied's status annotation isnt owned by kubectl, the check below means nothing"

say "exporting with $("$setdrift" version 2>/dev/null | head -1)"
"$setdrift" export --context "$context" -n shop --cluster-name inject -o "$out/export" --force=true \
  --snapshot-json "$out/snapshot.json" --snapshot "$out/snapshot.pb" >"$out/export.log" 2>&1 || {
  echo "the export failed, its log is in $out/export.log" >&2
  exit 1
}

say "checking each Pod's export"
dir=$out/export/clusters/inject/namespaces/shop/pod
# the labels and annotations the injector adds next to what the status annotation lists, and the agent's port and metrics path
# and the traffic annotations, which the injector writes in CNI mode, a name the Pod sent itself isnt counted
injected_names='sidecar.istio.io/status|istio.io/rev|security.istio.io/tlsMode|service.istio.io/canonical-|kubectl.kubernetes.io/default-|15020|/stats/prometheus|ISTIO_|traffic.sidecar.istio.io/[A-Za-z]+|sidecar.istio.io/interceptionMode'
for p in "${pods[@]}"; do
  file=$dir/$p.yaml
  if [[ ! -f $file ]]; then
    fail "$p has no export at $file"
    continue
  fi
  left=$(comm -23 <(grep -Eo "$injected_names" "$file" | sort -u) <(grep -Eo "$injected_names" "$work/$p.yaml" | sort -u) | tr '\n' ' ' || true)
  # every name the status annotation lists, init containers, containers, volumes and pull secrets
  for n in $(inj "$p" '.metadata.annotations["sidecar.istio.io/status"] | fromjson | [.initContainers, .containers, .volumes, .imagePullSecrets][] // [] | .[]'); do
    grep -Eq "name: $n\$" "$file" && left+="$n "
  done
  if [[ -z $left ]]; then ok "$p export has no injection"; else fail "$p export still has $left"; fi
  for keep in SHOP_MODE "acme.example/owner" "app: $p" "name: app"; do
    grep -q "$keep" "$file" || fail "$p export lost $keep"
  done
  case $p in
    istio-classic)
      grep -q 'name: migrate' "$file" || fail "$p export lost its own init container"
      grep -q 'sidecar.istio.io/nativeSidecar: "false"' "$file" || fail "$p export lost its nativeSidecar annotation"
      ;;
    istio-probes)
      grep -q 'name: worker' "$file" || fail "$p export lost its worker container"
      # the probes are back on the ports the Pod set, httpGet to the app's port, tcpSocket, and httpGet to a named port
      # Istio keeps the named port's number, not its name, in ISTIO_KUBE_APP_PROBERS, and kubectl create leaves no record of which was sent,
      # so each gets the name of the container's one port with that number, the same port
      got=$(jq -c '[.readinessProbe.httpGet, .livenessProbe.tcpSocket, .startupProbe.httpGet]' <<<"$(k create --dry-run=client -o json -f "$file" | jq '.spec.containers[] | select(.name=="app")')")
      if [[ $got == '[{"path":"/hostname","port":"http"},{"port":"http"},{"path":"/hostname","port":"http"}]' ]]; then
        ok "$p has its probes back on the ports it set"
      else
        fail "$p probes arent on the ports it set, $got"
      fi
      if grep -q 'prometheus.io/port: "8080"' "$file" && grep -q 'prometheus.io/path: /metrics' "$file" && grep -q 'prometheus.io/scrape: "true"' "$file"; then
        ok "$p has its scrape annotations back as it set them"
      else
        fail "$p lost its scrape annotations or kept the agent's"
      fi
      ;;
    istio-probes-applied)
      # the client-side apply's last-applied annotation records the named ports, so they come back as names, and the numbered one as its number
      got=$(jq -c '[.readinessProbe.httpGet, .livenessProbe.tcpSocket, .startupProbe.httpGet]' <<<"$(k create --dry-run=client -o json -f "$file" | jq '.spec.containers[] | select(.name=="app")')")
      if [[ $got == '[{"path":"/hostname","port":8080},{"port":"http"},{"path":"/hostname","port":"http"}]' ]]; then
        ok "$p has its probes back with the port names it set"
      else
        fail "$p probes arent as it set them, $got"
      fi
      ! grep -q 'last-applied-configuration' "$file" || fail "$p export kept the last-applied annotation"
      ;;
    istio-probes-classic)
      # kubectl create leaves no record of the number it was sent with, so it gets the name of the container's one port with that number, the same port
      got=$(k create --dry-run=client -o json -f "$file" | jq -c '.spec.containers[] | select(.name=="app") | .readinessProbe.httpGet')
      [[ $got == '{"path":"/hostname","port":"http"}' ]] || fail "$p readiness probe isnt on the port it set, $got"
      grep -q 'prometheus.io/port: "8080"' "$file" || fail "$p lost its scrape port"
      ! grep -q 'prometheus.io/path' "$file" || fail "$p kept the scrape path the injector added"
      ;;
    istio-traffic)
      if grep -q 'sidecar.istio.io/interceptionMode: REDIRECT' "$file" && grep -q 'traffic.sidecar.istio.io/excludeOutboundPorts: "5432"' "$file"; then
        ok "$p kept the traffic annotations it set"
      else
        fail "$p lost the traffic annotations it set"
      fi
      ;;
    istio-create | istio-apply | istio-helm | istio-helm3)
      # no record of the named port, so it comes back as the name of the container's one port with that number
      got=$(jq -c '[.readinessProbe.httpGet, .livenessProbe.tcpSocket]' <<<"$(k create --dry-run=client -o json -f "$file" | jq '.spec.containers[] | select(.name=="app")')")
      if [[ $got == '[{"path":"/hostname","port":"http"},{"port":"http"}]' ]]; then
        ok "$p has its probes back with their port name"
      else
        fail "$p probes arent back with their port name, $got"
      fi
      ! grep -q 'prometheus.io/' "$file" || fail "$p kept the scrape annotations the injector added"
      ;;
    *) ! grep -q 'prometheus.io/' "$file" || fail "$p kept the scrape annotations the injector added" ;;
  esac
  msg=$(jq -r --arg p "$p" '.resources[] | select(.kind=="Pod" and .name==$p) | .findings[]? | select(.code=="ISTIO_SIDECAR_REMOVED") | "\(.severity) \(.message)"' "$out/snapshot.json")
  if [[ $msg == SEVERITY_INFO* ]]; then ok "$p has ISTIO_SIDECAR_REMOVED: ${msg#SEVERITY_INFO }"; else fail "$p has no info ISTIO_SIDECAR_REMOVED finding"; fi
done
# the copied Pod keeps its status annotation and everything it lists, the user sent the annotation so nothing proves the injector added any of it
file=$dir/istio-copied.yaml
missing=""
for n in $(inj istio-copied '.metadata.annotations["sidecar.istio.io/status"] | fromjson | [.initContainers, .containers, .volumes, .imagePullSecrets][] // [] | .[]'); do
  grep -Eq "name: $n\$" "$file" || missing+="$n "
done
if grep -q 'sidecar.istio.io/status' "$file" && [[ -z $missing ]]; then
  ok "istio-copied kept the status annotation and the whole set it lists"
else
  fail "istio-copied lost its status annotation or ${missing}"
fi
[[ -z $(jq -r '.resources[] | select(.kind=="Pod" and .name=="istio-copied") | .findings[]? | select(.code=="ISTIO_SIDECAR_REMOVED") | .code' "$out/snapshot.json") ]] ||
  fail "istio-copied has an ISTIO_SIDECAR_REMOVED finding, nothing was removed"

say "creating the exported Pods again"
# shape gives a Pod's containers with their restart policy and probes, its volumes, the injector's labels and annotations, and the status annotation,
# the generated kube-api-access volume left out
# shellcheck disable=SC2016 # a jq program, its $x are jq's
shape='[.metadata.annotations["sidecar.istio.io/status"],
  (.metadata.annotations | with_entries(select(.key | test("^prometheus.io/|^istio.io/rev$|^kubectl.kubernetes.io/default-|^traffic.sidecar.istio.io/|^sidecar.istio.io/interceptionMode$"))) | tojson),
  (.metadata.labels | with_entries(select(.key | test("istio.io/"))) | tojson),
  [(.spec.initContainers // [])[], .spec.containers[] | [.name, .restartPolicy, .readinessProbe, .livenessProbe, .startupProbe]],
  [.spec.volumes[]?.name | select(startswith("kube-api-access") | not)]] | tojson'
k -n shop delete pod "${pods[@]}" istio-copied --wait >/dev/null
for p in "${pods[@]}" istio-copied; do k apply --server-side -f "$dir/$p.yaml" >/dev/null; done
k -n shop get pods -o json >"$out/again.json"
for p in "${pods[@]}" istio-copied; do
  before=$(jq -r --arg p "$p" ".items[] | select(.metadata.name==\$p) | $shape" "$out/pods.json")
  after=$(jq -r --arg p "$p" ".items[] | select(.metadata.name==\$p) | $shape" "$out/again.json")
  if [[ -n $after && $after == "$before" ]]; then ok "$p from the export came back the same"; else fail "$p from the export differs, $before then $after"; fi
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
