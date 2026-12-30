#!/usr/bin/env bash
# checks the removal of OpenTelemetry Operator injection against the real operator on a one-node kind cluster, for free
# it installs cert-manager and the operator with its official chart, an Instrumentation and a sidecar OpenTelemetryCollector,
# creates bare Pods three ways (kubectl create, kubectl apply --server-side and helm install) plus Pods for each language and option,
# and Pods in a checkout namespace whose own inject annotation asks for Java, exports both namespaces with setdrift, and checks each Pod's export has none of what the operator added, keeps what the user set,
# and carries the finding, then creates the exported Pods again and checks the operator injects them the same way
# it also writes, for each Pod, the fields each field manager owns, the evidence otel.go relies on
#
#   inject-otel.sh                                   create, install, export, check, delete
#   OTEL_CHART_VERSION=0.131.0 inject-otel.sh        the same against another chart version
#   HELM3=/path/to/helm3 inject-otel.sh  also installs the Pods with Helm 3, which writes with Update, not Helm 4's Apply
#   SETDRIFT=/path/to/setdrift inject-otel.sh        export with another build, like one from main, instead of building this checkout
#
# the cluster is deleted however the run ends, KEEP=1 leaves it up, and the evidence is kept in $OUT (default ~/.cache/setdrift-e2e/inject-otel-<time>)
# the Pods send telemetry nowhere, the exporter endpoint is a Service that doesnt exist
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-otel-$run
context=kind-$name
work=$(mktemp -d)
out=${OUT:-$HOME/.cache/setdrift-e2e/inject-otel-$run}
export KUBECONFIG=$work/kubeconfig

# the pinned versions, chart 0.132.0 runs operator 0.165.0
cert_manager_version=${CERT_MANAGER_VERSION:-v1.22.0}
otel_chart_version=${OTEL_CHART_VERSION:-0.132.0}
pod_image=public.ecr.aws/docker/library/busybox:1.36
httpd_image=public.ecr.aws/docker/library/httpd:2.4
nginx_image=public.ecr.aws/docker/library/nginx:1.27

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

say "installing cert-manager $cert_manager_version"
helm_in install cert-manager cert-manager --repo https://charts.jetstack.io --version "$cert_manager_version" \
  -n cert-manager --create-namespace --set crds.enabled=true --wait --timeout 5m >/dev/null

say "installing the OpenTelemetry Operator, chart $otel_chart_version"
# Go and nginx are turned on, they're off by default
helm_in install opentelemetry-operator opentelemetry-operator --repo https://open-telemetry.github.io/opentelemetry-helm-charts \
  --version "$otel_chart_version" -n opentelemetry-operator-system --create-namespace \
  --set manager.autoInstrumentation.go.enabled=true \
  --set 'manager.extraArgs={--enable-nginx-instrumentation=true}' --wait --timeout 5m >/dev/null
# then the Pod webhook fails closed, so a shop Pod is never created unmutated; set at install it would refuse the operator's own Pod
idx=$(k get mutatingwebhookconfiguration opentelemetry-operator-mutation -o json | jq '[.webhooks[].name] | index("mpod.kb.io")')
k patch mutatingwebhookconfiguration opentelemetry-operator-mutation --type json \
  -p "[{\"op\": \"replace\", \"path\": \"/webhooks/$idx/failurePolicy\", \"value\": \"Fail\"}]" >/dev/null
images=$(k -n opentelemetry-operator-system get deploy -o jsonpath='{.items[*].spec.template.spec.containers[*].image}')
echo "   operator images: $images"
echo "$images" >"$out/images.txt"

say "creating the Instrumentation and the sidecar collector"
k create namespace shop >/dev/null
# the webhook refuses a CR until its endpoint is serving, so this retries for a while
for i in $(seq 30); do
  k apply -f - >/dev/null 2>&1 <<EOF && break
apiVersion: opentelemetry.io/v1alpha1
kind: Instrumentation
metadata: {name: shop, namespace: shop}
spec:
  exporter: {endpoint: "http://otel-collector.shop:4318"}
  propagators: [tracecontext, baggage]
  sampler: {type: parentbased_traceidratio, argument: "1"}
---
apiVersion: opentelemetry.io/v1beta1
kind: OpenTelemetryCollector
metadata: {name: sidecar, namespace: shop}
spec:
  mode: sidecar
  config:
    receivers: {otlp: {protocols: {grpc: {endpoint: "0.0.0.0:4317"}}}}
    exporters: {debug: {}}
    service: {pipelines: {traces: {receivers: [otlp], exporters: [debug]}}}
EOF
  [[ $i == 30 ]] && {
    echo "the operator never took the Instrumentation" >&2
    exit 1
  }
  sleep 5
done

# the checkout namespace asks for Java on its Namespace, the common setup, with its own Instrumentation
k create namespace checkout >/dev/null
k annotate namespace checkout instrumentation.opentelemetry.io/inject-java=true >/dev/null
k apply -f - >/dev/null <<EOF
apiVersion: opentelemetry.io/v1alpha1
kind: Instrumentation
metadata: {name: checkout, namespace: checkout}
spec:
  exporter: {endpoint: "http://otel-collector.shop:4318"}
  propagators: [tracecontext, baggage]
EOF

say "creating the shop and checkout Pods"
# pod writes a bare Pod: its name, its annotations as YAML map entries, then the app container's image, extra env and extra containers as YAML list items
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
$2
spec:
  containers:
  - name: app
    image: ${3:-$pod_image}
    command: [sleep, "3600"]
    env:
    - {name: SHOP_MODE, value: live}
${4:-}
${5:-}
EOF
}
# the plain Java injection made three ways
pods=()
for how in "${hows[@]}"; do
  pod "otel-$how" '    instrumentation.opentelemetry.io/inject-java: "true"' >"$work/otel-$how.yaml"
  pods+=("otel-$how")
done
# each other language, and the SDK alone
for lang in nodejs python dotnet sdk; do
  pod "otel-$lang" "    instrumentation.opentelemetry.io/inject-$lang: \"true\"" >"$work/otel-$lang.yaml"
  pods+=("otel-$lang")
done
pod otel-go '    instrumentation.opentelemetry.io/inject-go: "true"
    instrumentation.opentelemetry.io/otel-go-auto-target-exe: /bin/sleep' >"$work/otel-go.yaml"
# Apache and nginx need their own images, the operator copies their config from them
pod otel-apache '    instrumentation.opentelemetry.io/inject-apache-httpd: "true"' "$httpd_image" >"$work/otel-apache.yaml"
pod otel-nginx '    instrumentation.opentelemetry.io/inject-nginx: "true"' "$nginx_image" >"$work/otel-nginx.yaml"
# the user's own JAVA_TOOL_OPTIONS, service name and resource attributes, the operator adds to the first and keeps the others
pod otel-userenv '    instrumentation.opentelemetry.io/inject-java: "true"' "" \
  '    - {name: JAVA_TOOL_OPTIONS, value: "-Xmx64m"}
    - {name: OTEL_SERVICE_NAME, value: shop-api}
    - {name: OTEL_RESOURCE_ATTRIBUTES, value: "team=shop"}' >"$work/otel-userenv.yaml"
# two containers named for Java, each gets its own mount
pod otel-two '    instrumentation.opentelemetry.io/inject-java: "true"
    instrumentation.opentelemetry.io/java-container-names: app,worker' "" "" \
  "  - {name: worker, image: $pod_image, command: [sleep, \"3600\"]}" >"$work/otel-two.yaml"
# the collector sidecar
pod otel-sidecar '    sidecar.opentelemetry.io/inject: "true"' >"$work/otel-sidecar.yaml"
pods+=(otel-go otel-apache otel-nginx otel-userenv otel-two otel-sidecar)
# in checkout, a Pod the Namespace's annotation alone asks for Java, one turning it off with its own, and one asking for Python itself as well
pod otel-ns '' | sed 's/namespace: shop/namespace: checkout/' >"$work/otel-ns.yaml"
pod otel-ns-off '    instrumentation.opentelemetry.io/inject-java: "false"' | sed 's/namespace: shop/namespace: checkout/' >"$work/otel-ns-off.yaml"
# the chart turns on multi-instrumentation, so each language names its container
pod otel-ns-mixed '    instrumentation.opentelemetry.io/inject-python: "true"
    instrumentation.opentelemetry.io/java-container-names: app
    instrumentation.opentelemetry.io/python-container-names: worker' "" "" \
  "  - {name: worker, image: $pod_image, command: [sleep, \"3600\"]}" | sed 's/namespace: shop/namespace: checkout/' >"$work/otel-ns-mixed.yaml"
pods+=(otel-ns otel-ns-off otel-ns-mixed)
# podns gives back a Pod's namespace
podns() { case $1 in otel-ns*) echo checkout ;; *) echo shop ;; esac; }

for p in "${pods[@]}"; do
  case $p in otel-apply | otel-helm | otel-helm3) ;; *) k create -f "$work/$p.yaml" >/dev/null ;; esac
done
k apply --server-side -f "$work/otel-apply.yaml" >/dev/null
mkdir -p "$work/chart/templates"
printf 'apiVersion: v2\nname: shop-pods\nversion: 0.1.0\n' >"$work/chart/Chart.yaml"
cp "$work/otel-helm.yaml" "$work/chart/templates/pods.yaml"
helm_in install shop-pods "$work/chart" -n shop >/dev/null
helm3_install "$work/otel-helm3.yaml"

# and a Pod applied with the Java init container, volume, mount and env already set, like one copied from another cluster
# the operator skips it, and the export must keep it as sent
cat >"$work/otel-copied.yaml" <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: otel-copied
  namespace: shop
  labels: {app: otel-copied}
  annotations: {instrumentation.opentelemetry.io/inject-java: "true"}
spec:
  initContainers:
  - {name: opentelemetry-auto-instrumentation-java, image: $pod_image, command: ["true"],
     volumeMounts: [{name: opentelemetry-auto-instrumentation-java, mountPath: /otel-auto-instrumentation-java}]}
  containers:
  - name: app
    image: $pod_image
    command: [sleep, "3600"]
    env:
    - {name: JAVA_TOOL_OPTIONS, value: " -javaagent:/otel-auto-instrumentation-java-app/javaagent.jar"}
    - name: OTEL_RESOURCE_ATTRIBUTES_POD_NAME
      valueFrom: {fieldRef: {fieldPath: metadata.name}}
    volumeMounts: [{name: opentelemetry-auto-instrumentation-java, mountPath: /otel-auto-instrumentation-java-app}]
  volumes:
  - {name: opentelemetry-auto-instrumentation-java, emptyDir: {}}
EOF
k apply --server-side -f "$work/otel-copied.yaml" >/dev/null

# waiting for the Java Pod, its init container copying the agent shows the injection is a working one
if k -n shop wait --for=condition=Ready pod/otel-create --timeout 4m >/dev/null 2>&1; then
  ok "otel-create is ready, the agent was copied in"
else
  fail "otel-create isnt ready"
fi

# writing the evidence, for each Pod, the labels, containers, env vars, mounts, volumes and spec fields each field manager owns
say "recording the field managers"
# kubectl leaves managedFields out unless asked, setdrift reads them the same way any client does
k get pods -A -o json --show-managed-fields >"$out/pods.json"
k get namespace checkout -o json --show-managed-fields >"$out/namespace.json"
# each line is a Pod and a field manager, then what it owns, the status subresource left out
jq -r '
  def items($o; $prefix): [($o // {}) | keys[] | select(startswith($prefix)) | ltrimstr($prefix)];
  def keyed($o; $field): [items($o; "k:")[] | fromjson | .[$field]];
  .items[] | select(.metadata.name | startswith("otel-")) | .metadata.name as $pod | .metadata.managedFields[] | select(.subresource == null) |
    (.fieldsV1 // {}) as $f |
    [($f["f:spec"]["f:containers"], $f["f:spec"]["f:initContainers"]) // {} | to_entries[] | .value] as $cs |
    [$pod, "\(.manager) (\(.operation))",
     "labels=\(items($f["f:metadata"]["f:labels"]; "f:") | join(","))",
     "initContainers=\(keyed($f["f:spec"]["f:initContainers"]; "name") | join(","))",
     "containers=\(keyed($f["f:spec"]["f:containers"]; "name") | join(","))",
     "env=\([$cs[] | keyed(.["f:env"]; "name")[]] | unique | join(","))",
     "mounts=\([$cs[] | keyed(.["f:volumeMounts"]; "mountPath")[]] | unique | join(","))",
     "volumes=\(keyed($f["f:spec"]["f:volumes"]; "name") | join(","))",
     "spec=\(items($f["f:spec"]; "f:") | join(","))"] | join("\t")
' "$out/pods.json" >"$out/managers.txt"
# and what the operator and admission put in each Pod, to read next to it
jq -r '.items[] | select(.metadata.name | startswith("otel-")) | [.metadata.name,
  "labels=\(.metadata.labels | keys | join(","))",
  "initContainers=\([.spec.initContainers[]?.name] | join(","))",
  "containers=\([.spec.containers[].name] | join(","))",
  "env=\([(.spec.initContainers // [])[], .spec.containers[] | .name as $c | .env[]? | "\($c):\(.name)"] | join(","))",
  "mounts=\([(.spec.initContainers // [])[], .spec.containers[] | .name as $c | .volumeMounts[]? | "\($c):\(.name)@\(.mountPath)"] | join(","))",
  "volumes=\([.spec.volumes[]?.name] | join(","))",
  "shareProcessNamespace=\(.spec.shareProcessNamespace // "unset")"] | join("\t")' "$out/pods.json" >"$out/live.txt"
echo "   in $out/managers.txt"

# checking the operator injected, so the export check below means something
inj() { jq -r --arg p "$1" ".items[] | select(.metadata.name==\$p) | $2" "$out/pods.json"; }
for p in "${pods[@]}"; do
  case $p in
    otel-sidecar) q='[.spec.initContainers[]?.name, .spec.containers[].name] | index("otc-container") != null' ;;
    otel-sdk) q='[.spec.containers[0].env[].name] | index("OTEL_RESOURCE_ATTRIBUTES_NODE_NAME") != null' ;;
    otel-go) q='[.spec.containers[].name] | index("opentelemetry-auto-instrumentation") != null' ;;
    # the Pod's own false wins over the Namespace's ask, the operator leaves it alone
    otel-ns-off) q='[.spec.initContainers[]?.name] | length == 0' ;;
    otel-ns-mixed) q='[.spec.initContainers[]?.name] | index("opentelemetry-auto-instrumentation-java") != null and index("opentelemetry-auto-instrumentation-python") != null' ;;
    otel-apache | otel-nginx) q='[.spec.initContainers[]?.name] | index("otel-agent-source-container-clone") != null' ;;
    *) q='[.spec.initContainers[]?.name | startswith("opentelemetry-auto-instrumentation-")] | any' ;;
  esac
  if [[ $(inj "$p" "$q") == true ]]; then ok "$p was injected as asked"; else fail "$p wasnt injected as asked"; fi
done
[[ $(inj otel-copied '[.spec.containers[0].env[].name] | index("OTEL_SERVICE_NAME")') == null ]] || fail "otel-copied was injected, it shouldnt be"

say "exporting with $("$setdrift" version 2>/dev/null | head -1)"
"$setdrift" export --context "$context" -n shop -n checkout --cluster-name inject -o "$out/export" --force=true \
  --snapshot-json "$out/snapshot.json" --snapshot "$out/snapshot.pb" >"$out/export.log" 2>&1 || {
  echo "the export failed, its log is in $out/export.log" >&2
  exit 1
}

say "checking each Pod's export"
dir=$out/export/clusters/inject/namespaces/shop/pod
# the checkout Namespace must keep its annotation, the operator needs it to inject the checkout Pods again
nsfile=$(grep -l 'kind: Namespace' -r "$out/export/clusters/inject" | xargs grep -l 'name: checkout' | head -1 || true)
if [[ -n $nsfile ]] && grep -q 'instrumentation.opentelemetry.io/inject-java: "true"' "$nsfile"; then
  ok "checkout Namespace export kept its inject annotation"
else
  fail "checkout Namespace export lost its inject annotation"
fi
injected_names='opentelemetry-auto-instrumentation|otel-auto-instrumentation|otel-agent-|otel-apache-|otel-nginx-|otc-container|sidecar.opentelemetry.io/injected|OTEL_[A-Z_]+|CORECLR_|DOTNET_|NODE_OPTIONS|PYTHONPATH|javaagent|kernel-debug|shareProcessNamespace|LD_LIBRARY_PATH'
for p in "${pods[@]}"; do
  file=$out/export/clusters/inject/namespaces/$(podns "$p")/pod/$p.yaml
  if [[ ! -f $file ]]; then
    fail "$p has no export at $file"
    continue
  fi
  left=$(grep -Eo "$injected_names" "$file" | sort -u | tr '\n' ' ' || true)
  case $p in
    # the user's own env vars stay, and JAVA_TOOL_OPTIONS goes back to what the user sent
    otel-userenv) want="OTEL_RESOURCE_ATTRIBUTES OTEL_SERVICE_NAME " ;;
    *) want="" ;;
  esac
  if [[ $left == "$want" ]]; then ok "$p export has no injection"; else fail "$p export still has $left"; fi
  for keep in SHOP_MODE "acme.example/owner" "app: $p"; do
    grep -q "$keep" "$file" || fail "$p export lost $keep"
  done
  case $p in
    otel-userenv)
      grep -q 'value: -Xmx64m$' "$file" || fail "$p export lost the user's JAVA_TOOL_OPTIONS"
      grep -q 'value: shop-api$' "$file" || fail "$p export lost the user's OTEL_SERVICE_NAME"
      ;;
    otel-two | otel-ns-mixed) grep -q 'name: worker' "$file" || fail "$p export lost its worker container" ;;
    otel-sidecar) grep -q 'sidecar.opentelemetry.io/inject: "true"' "$file" || fail "$p export lost its inject annotation" ;;
    # asked for by the Namespace alone, the Pod has no annotation of its own
    otel-ns) ;;
    *) grep -q 'instrumentation.opentelemetry.io/inject-' "$file" || fail "$p export lost its inject annotation" ;;
  esac
  case $p in otel-sidecar) code=OTEL_SIDECAR_REMOVED ;; *) code=OTEL_INSTRUMENTATION_REMOVED ;; esac
  msg=$(jq -r --arg p "$p" --arg c "$code" '.resources[] | select(.kind=="Pod" and .name==$p) | .findings[]? | select(.code==$c) | "\(.severity) \(.message)"' "$out/snapshot.json")
  if [[ $p == otel-ns-off ]]; then
    # nothing was injected, so theres nothing to note
    if [[ -z $msg ]]; then ok "$p has no $code finding"; else fail "$p has $code, it shouldnt: $msg"; fi
  elif [[ $msg == SEVERITY_INFO* ]]; then ok "$p has $code: ${msg#SEVERITY_INFO }"; else fail "$p has no info $code finding"; fi
done
# the copied Pod keeps everything it was sent with
if grep -q 'name: opentelemetry-auto-instrumentation-java' "$dir/otel-copied.yaml" && grep -q 'javaagent' "$dir/otel-copied.yaml" &&
  grep -q 'OTEL_RESOURCE_ATTRIBUTES_POD_NAME' "$dir/otel-copied.yaml"; then
  ok "otel-copied kept the init container, volume and env it was sent with"
else
  fail "otel-copied lost what it was sent with"
fi

say "creating the exported Pods again"
# shape gives a Pod's labels, containers, mounts, env and volumes, the generated kube-api-access volume left out
# shellcheck disable=SC2016 # a jq program, its $c is jq's
shape='[(.metadata.labels | keys),
  ([(.spec.initContainers // [])[], .spec.containers[] | .name as $c | "\($c)",
    (.volumeMounts[]? | select(.name | startswith("kube-api-access") | not) | "\($c):\(.name)@\(.mountPath)"),
    (.env[]? | "\($c):\(.name)=\(.value // .valueFrom.fieldRef.fieldPath)")]),
  [.spec.volumes[]?.name | select(startswith("kube-api-access") | not)], .spec.shareProcessNamespace] | tojson'
# deleting each namespace's Pods together, so their grace periods run at once
for n in shop checkout; do
  in=()
  for p in "${pods[@]}"; do if [[ $(podns "$p") == "$n" ]]; then in+=("$p"); fi; done
  k -n "$n" delete pod "${in[@]}" --wait >/dev/null
done
for p in "${pods[@]}"; do k apply --server-side -f "$out/export/clusters/inject/namespaces/$(podns "$p")/pod/$p.yaml" >/dev/null; done
k get pods -A -o json >"$out/again.json"
for p in "${pods[@]}"; do
  before=$(jq -r --arg p "$p" ".items[] | select(.metadata.name==\$p) | $shape" "$out/pods.json")
  after=$(jq -r --arg p "$p" ".items[] | select(.metadata.name==\$p) | $shape" "$out/again.json")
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
