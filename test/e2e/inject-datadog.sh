#!/usr/bin/env bash
# checks the removal of the Datadog admission controller's injection against the real Cluster Agent on a one-node kind cluster, for free
# it installs the Cluster Agent alone with the official chart, a placeholder API key and egress from its namespace blocked, so nothing leaves the cluster,
# creates bare Pods three ways (kubectl create, kubectl apply --server-side and helm install) plus Pods for the webhooks' options,
# and three Pods the same three ways for each other mode and source, library injection's csi and image_volume modes, config injection's service mode,
# the <lang>-lib.config.v1 annotations, a single step instrumentation target and the agent sidecar webhook as on EKS Fargate, plus two sidecar Pods it skips, one with no library,
# exports the namespace with setdrift, and checks each Pod's export has none of what config injection, standard tags, library injection and the agent sidecar added,
# keeps what the user set, and carries the finding, then creates the exported Pods again and checks they're injected the same way
# it also writes, for each Pod, the fields each field manager owns, the evidence datadog.go relies on
#
#   inject-datadog.sh                                       create, install, export, check, delete
#   DATADOG_CHART_VERSION=3.292.0 inject-datadog.sh         the same against another chart version
#   HELM3=/path/to/helm3 inject-datadog.sh  also installs the Pods with Helm 3, which writes with Update, not Helm 4's Apply
#   CLUSTER_AGENT_TAG=7.86.3 inject-datadog.sh              the same against another Cluster Agent
#   SETDRIFT=/path/to/setdrift inject-datadog.sh            export with another build, like one from main, instead of building this checkout
#
# the cluster is deleted however the run ends, KEEP=1 leaves it up, and the evidence is kept in $OUT (default ~/.cache/setdrift-e2e/inject-datadog-<time>)
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-datadog-$run
context=kind-$name
work=$(mktemp -d)
out=${OUT:-$HOME/.cache/setdrift-e2e/inject-datadog-$run}
export KUBECONFIG=$work/kubeconfig

# the pinned chart and Cluster Agent, datadog.go reads the names from datadog-agent 7.87.0
chart_version=${DATADOG_CHART_VERSION:-3.293.1}
agent_tag=${CLUSTER_AGENT_TAG:-7.87.0}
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

say "blocking egress from the datadog namespace"
# the Cluster Agent may reach the API server and anything in the cluster, nothing outside it
# kindnet enforces NetworkPolicy, and the probe below shows it does before anything is installed
node_ip=$(k get node -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
k create namespace datadog >/dev/null
k apply -f - >/dev/null <<EOF
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: no-egress, namespace: datadog}
spec:
  podSelector: {}
  policyTypes: [Egress]
  egress:
  - to: [{ipBlock: {cidr: 10.0.0.0/8}}]
  - to: [{ipBlock: {cidr: $node_ip/32}}]
    ports: [{port: 6443, protocol: TCP}]
EOF
# a probe waits until the policy engine has seen its address, then connects to the registry the images come from,
# in the datadog namespace it must be blocked, and in a namespace with no policy it must connect, which shows the block is the policy's
probe() {
  k -n "$1" run egress-probe --image="$pod_image" --restart=Never --command -- \
    sh -c 'sleep 10; nc -w 5 -z registry.datadoghq.com 443 && echo open || echo blocked' >/dev/null
  k -n "$1" wait --for=jsonpath='{.status.phase}'=Succeeded pod/egress-probe --timeout 2m >/dev/null
  k -n "$1" logs egress-probe
  k -n "$1" delete pod egress-probe --wait >/dev/null
}
k create namespace egress-control >/dev/null
if [[ $(probe datadog) == blocked && $(probe egress-control) == open ]]; then
  ok "egress from the datadog namespace is blocked"
else
  echo "egress from the datadog namespace isnt shown blocked, stopping before anything is installed" >&2
  exit 1
fi
k delete namespace egress-control --wait >/dev/null

say "installing the Cluster Agent $agent_tag, chart $chart_version"
# a placeholder API key, never a real one, in a Secret on this kind cluster only
k -n datadog create secret generic datadog-placeholder --from-literal=api-key=00000000000000000000000000000000 >/dev/null
# the node Agent, the operator, remote config and telemetry are off, the intake URL points nowhere, and the image resolver, which looks up digests in the registry, is off
# failurePolicy Fail so a Pod is never created unmutated while the webhooks start
cat >"$work/values.yaml" <<'EOF'
datadog:
  apiKeyExistingSecret: datadog-placeholder
  clusterName: inject
  kubeStateMetricsEnabled: false
  kubeStateMetricsCore: {enabled: false}
  orchestratorExplorer: {enabled: false}
  remoteConfiguration: {enabled: false}
  processAgent: {enabled: false}
  operator: {enabled: false}
  # single step instrumentation, for the Pods with the acme.example/ssi label only, every other Pod is left to its annotations
  apm:
    instrumentation:
      enabled: true
      targets:
      - name: shop-ssi
        podSelector: {matchLabels: {acme.example/ssi: "true"}}
        ddTraceVersions: {python: v3}
        ddTraceConfigs: [{name: DD_PROFILING_ENABLED, value: auto}]
remoteConfiguration: {enabled: false}
agents: {enabled: false}
clusterAgent:
  enabled: true
  metricsProvider: {enabled: false}
  admissionController:
    enabled: true
    mutateUnlabelled: false
    failurePolicy: Fail
    validation: {enabled: false}
    # the agent sidecar webhook as on EKS Fargate, for the Pods with the agent.datadoghq.com/sidecar: fargate label only, with a read only root filesystem,
    # which adds an init container and its volumes; the sidecar image is busybox (the chart writes the tag unquoted, so not one that reads as a number), so nothing Datadog's runs in the shop namespace and nothing leaves it
    agentSidecarInjection:
      enabled: true
      provider: fargate
      containerRegistry: public.ecr.aws/docker/library
      imageName: busybox
      imageTag: 1.36.1
      profiles:
      - env: [{name: DD_DD_URL, value: "http://127.0.0.1:9"}]
        securityContext: {readOnlyRootFilesystem: true}
  env:
  - {name: DD_ADMISSION_CONTROLLER_AGENT_SIDECAR_KUBELET_API_LOGGING_ENABLED, value: "true"}
  - {name: DD_DD_URL, value: "http://127.0.0.1:9"}
  - {name: DD_INSTRUMENTATION_TELEMETRY_ENABLED, value: "false"}
  - {name: DD_AGENT_TELEMETRY_ENABLED, value: "false"}
  - {name: DD_ADMISSION_CONTROLLER_AUTO_INSTRUMENTATION_GRADUAL_ROLLOUT_ENABLED, value: "false"}
EOF
helm_in install datadog datadog --repo https://helm.datadoghq.com --version "$chart_version" -n datadog \
  -f "$work/values.yaml" --set clusterAgent.image.tag="$agent_tag" --wait --timeout 6m >/dev/null
k -n datadog rollout status deploy/datadog-cluster-agent --timeout 4m >/dev/null
# waiting until the webhooks answer, a Pod created before then is refused, a server-side dry run goes through every webhook and stores nothing
k create namespace shop >/dev/null
ready=
for _ in $(seq 90); do
  if k -n shop run webhook-probe --image="$pod_image" --labels=admission.datadoghq.com/enabled=true --dry-run=server -o name >/dev/null 2>&1; then
    ready=1
    break
  fi
  sleep 2
done
[[ -n $ready ]] || {
  echo "the Datadog webhooks never answered" >&2
  exit 1
}
image=$(k -n datadog get deploy datadog-cluster-agent -o jsonpath='{.spec.template.spec.containers[0].image}')
echo "   Cluster Agent image: $image"
echo "$image" >"$out/images.txt"

say "creating the shop Pods"

# pod writes a bare Pod: its name, then extra labels and extra annotations as YAML map entries, extra init containers and containers as YAML list items, and extra volumes
# every Pod asks for the admission controller, its standard tags, and the Python library, and has an init container of its own
pod() {
  cat <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: shop
  labels:
    app: $1
    admission.datadoghq.com/enabled: "true"
    tags.datadoghq.com/env: prod
    tags.datadoghq.com/service: shop
    tags.datadoghq.com/version: "1.2"
${2:-}
  annotations:
    acme.example/owner: shop
    admission.datadoghq.com/python-lib.version: v3
${3:-}
spec:
  initContainers:
  - {name: setup, image: $pod_image, command: ["true"]}
${4:-}
  containers:
  - name: app
    image: $pod_image
    command: [sleep, "3600"]
    env:
    - {name: SHOP_MODE, value: live}
${5:-}
${6:-}
EOF
}

# the Pods, the plain injection made three ways, config in socket mode, the chart's default
pods=()
for how in "${hows[@]}"; do
  pod "dd-$how" >"$work/dd-$how.yaml"
  pods+=("dd-$how")
done
# config in hostip mode, DD_AGENT_HOST from the node's IP and no socket volume
pod dd-hostip '    admission.datadoghq.com/config.mode: hostip' >"$work/dd-hostip.yaml"
# config with a socket volume for each socket, and a second container the library isnt for, which gets the injector but not the library mount
pod dd-sockets '    admission.datadoghq.com/config.type_socket_volumes: "true"' \
  '    admission.datadoghq.com/app.python-lib.version: v3' "" \
  "  - {name: worker, image: $pod_image, command: [sleep, \"3600\"]}" |
  sed '/^    admission.datadoghq.com\/python-lib.version: v3$/d' >"$work/dd-sockets.yaml"
# tracer configs and debug, each an env var library injection adds to every container
pod dd-tracer "" "    admission.datadoghq.com/apm-inject.debug: \"true\"
    admission.datadoghq.com/apm-inject.tracer-configs: '[{\"name\":\"DD_PROFILING_ENABLED\",\"value\":\"true\"}]'" >"$work/dd-tracer.yaml"
# the user's own DD_ENV, DD_AGENT_HOST and DD_TRACE_DEBUG, which the webhooks skip and which stay, the others go
pod dd-user "" "" "" "    - {name: DD_ENV, value: staging}
    - {name: DD_AGENT_HOST, value: agent.shop}
    - {name: DD_TRACE_DEBUG, value: \"false\"}" >"$work/dd-user.yaml"
pods+=(dd-hostip dd-sockets dd-tracer dd-user)


# the other modes and sources, each made three ways like the plain injection, the mode Pods are named dd-<mode>-<how>
# library injection in csi mode, CSI volumes and no init containers, the Datadog CSI driver isnt installed so the Pods never start, the admission is all that's checked
# library injection in image_volume mode, image volumes and one init container, Kubernetes 1.33 or later
# config injection in service mode, DD_AGENT_HOST naming the node Agent's Service
# library config from the <lang>-lib.config.v1 annotations, the Python one and the one for all languages, each an env var in every container
# and single step instrumentation, the shop-ssi target picks the Pod by label, with no library annotation
python_config='{"library_language":"python","library_version":"v3","tracing_sampling_rate":0.5,"tracing_tags":["team:shop","tier:web"],"runtime_metrics_enabled":true,"tracing_service_mapping":[{"from_key":"postgres","to_name":"shop-db"}]}'
all_config='{"library_language":"all","library_version":"latest","log_injection_enabled":true,"tracing_rate_limit":100,"runtime_metrics_enabled":false}'
modes=()
for how in create apply helm; do
  pod "dd-csi-$how" "" '    admission.datadoghq.com/apm-inject.injection-mode: csi' >"$work/dd-csi-$how.yaml"
  pod "dd-imgvol-$how" "" '    admission.datadoghq.com/apm-inject.injection-mode: image_volume' >"$work/dd-imgvol-$how.yaml"
  pod "dd-service-$how" '    admission.datadoghq.com/config.mode: service' >"$work/dd-service-$how.yaml"
  pod "dd-libconfig-$how" "" "    admission.datadoghq.com/python-lib.config.v1: '$python_config'
    admission.datadoghq.com/all-lib.config.v1: '$all_config'" >"$work/dd-libconfig-$how.yaml"
  pod "dd-ssi-$how" '    acme.example/ssi: "true"' |
    sed '/^    admission.datadoghq.com\/python-lib.version: v3$/d' >"$work/dd-ssi-$how.yaml"
  # and the agent sidecar, the label picks the Pod
  pod "dd-sidecar-$how" '    agent.datadoghq.com/sidecar: fargate' >"$work/dd-sidecar-$how.yaml"
  modes+=("dd-csi-$how" "dd-imgvol-$how" "dd-service-$how" "dd-libconfig-$how" "dd-ssi-$how" "dd-sidecar-$how")
done
# a sidecar Pod created before the namespace has the datadog-secret Secret the sidecar reads its keys from, the webhook skips it and records why
pod dd-sidecar-skipped '    agent.datadoghq.com/sidecar: fargate' >"$work/dd-sidecar-skipped.yaml"
# and one with no library, library injection runs config injection again after the sidecar webhook, so only with no library does the skip leave the socket env vars with no socket volume
pod dd-sidecar-skipped-nolib '    agent.datadoghq.com/sidecar: fargate' |
  sed '/^    admission.datadoghq.com\/python-lib.version: v3$/d' >"$work/dd-sidecar-skipped-nolib.yaml"
skipped=(dd-sidecar-skipped dd-sidecar-skipped-nolib)
modes+=("${skipped[@]}")
for p in "${skipped[@]}"; do k create -f "$work/$p.yaml" >/dev/null; done
# then the Secret, placeholder keys, never real ones, so the other sidecar Pods are injected
sidecar_secret() { k -n shop create secret generic datadog-secret --from-literal=api-key=00000000000000000000000000000000 --from-literal=token=00000000000000000000000000000000 >/dev/null; }
sidecar_secret

for p in dd-create dd-hostip dd-sockets dd-tracer dd-user dd-{csi,imgvol,service,libconfig,ssi,sidecar}-create; do k create -f "$work/$p.yaml" >/dev/null; done
for p in dd-apply dd-{csi,imgvol,service,libconfig,ssi,sidecar}-apply; do k apply --server-side -f "$work/$p.yaml" >/dev/null; done
mkdir -p "$work/chart/templates"
printf 'apiVersion: v2\nname: shop-pods\nversion: 0.1.0\n' >"$work/chart/Chart.yaml"
for p in dd-helm dd-{csi,imgvol,service,libconfig,ssi,sidecar}-helm; do
  cat "$work/$p.yaml"
  echo ---
done >"$work/chart/templates/pods.yaml"
helm_in install shop-pods "$work/chart" -n shop >/dev/null
helm3_install "$work/dd-helm3.yaml"

# a Pod applied with the library's init container and volume already set, like one copied from another cluster
# library injection skips it and the export must keep them as sent, config and tags still inject it and go
pod dd-copied "" "" "  - {name: datadog-lib-python-init, image: $pod_image, command: [\"true\"]}" "" "  volumes:
  - {name: datadog-auto-instrumentation, emptyDir: {}}" >"$work/dd-copied.yaml"
k apply --server-side -f "$work/dd-copied.yaml" >/dev/null
# and a Pod that turns the admission controller off, nothing is injected and the export keeps it as sent
pod dd-off | sed 's|admission.datadoghq.com/enabled: "true"|admission.datadoghq.com/enabled: "false"|' >"$work/dd-off.yaml"
k create -f "$work/dd-off.yaml" >/dev/null

# waiting for the library to be copied in, which shows the injection is a working one
if k -n shop wait --for=condition=Ready pod/dd-create --timeout 3m >/dev/null 2>&1; then
  ok "dd-create is ready, the injector and library init containers ran"
else
  fail "dd-create isnt ready, the init containers didnt run"
fi

# writing the evidence, for each Pod, the annotations, containers, env vars, mounts, volumes and spec fields each field manager owns
say "recording the field managers"
# kubectl leaves managedFields out unless asked, setdrift reads them the same way any client does
k -n shop get pods -o json --show-managed-fields >"$out/pods.json"
# each line is a Pod and a field manager, then what it owns, the status subresource left out
jq -r '
  def items($o; $prefix): [($o // {}) | keys[] | select(startswith($prefix)) | ltrimstr($prefix)];
  def keyed($o; $field): [items($o; "k:")[] | fromjson | .[$field]];
  .items[] | select(.metadata.name | startswith("dd-")) | .metadata.name as $pod | .metadata.managedFields[] | select(.subresource == null) |
    (.fieldsV1 // {}) as $f |
    [($f["f:spec"]["f:containers"], $f["f:spec"]["f:initContainers"]) // {} | to_entries[] | .value] as $cs |
    [$pod, "\(.manager) (\(.operation))",
     "annotations=\(items($f["f:metadata"]["f:annotations"]; "f:") | join(","))",
     "initContainers=\(keyed($f["f:spec"]["f:initContainers"]; "name") | join(","))",
     "containers=\(keyed($f["f:spec"]["f:containers"]; "name") | join(","))",
     "env=\([$cs[] | keyed(.["f:env"]; "name")[]] | unique | join(","))",
     "mounts=\([$cs[] | keyed(.["f:volumeMounts"]; "mountPath")[]] | unique | join(","))",
     "volumes=\(keyed($f["f:spec"]["f:volumes"]; "name") | join(","))"] | join("\t")
' "$out/pods.json" >"$out/managers.txt"
# and what the webhooks and admission put in each Pod, to read next to it
jq -r '.items[] | select(.metadata.name | startswith("dd-")) | [.metadata.name,
  "annotations=\(.metadata.annotations | keys | join(","))",
  "initContainers=\([.spec.initContainers[]?.name] | join(","))",
  "containers=\([.spec.containers[].name] | join(","))",
  "env=\([(.spec.initContainers // [])[], .spec.containers[] | .name as $c | .env[]? | "\($c):\(.name)=\(.value // .valueFrom.fieldRef.fieldPath)"] | join(","))",
  "mounts=\([(.spec.initContainers // [])[], .spec.containers[] | .name as $c | .volumeMounts[]? | "\($c):\(.name)@\(.mountPath)"] | join(","))",
  "volumes=\([.spec.volumes[]?.name] | join(","))"] | join("\t")' "$out/pods.json" >"$out/live.txt"
echo "   in $out/managers.txt"

# checking each webhook injected, so the export check below means something
inj() { jq -r --arg p "$1" ".items[] | select(.metadata.name==\$p) | $2" "$out/pods.json"; }
for p in "${pods[@]}"; do
  if [[ $(inj "$p" '.metadata.annotations["internal.apm.datadoghq.com/injection-status"]') == injected ]] &&
    [[ $(inj "$p" '[.spec.initContainers[].name] | index("datadog-init-apm-inject") != null') == true ]] &&
    [[ $(inj "$p" '[.spec.containers[0].env[].name] | (index("DD_ENTITY_ID") != null) and (index("DD_SERVICE") != null)') == true ]]; then
    ok "$p was injected by all three webhooks"
  else
    fail "$p is missing an injection"
  fi
done
[[ $(inj dd-hostip '.spec.containers[0].env[] | select(.name=="DD_AGENT_HOST") | .valueFrom.fieldRef.fieldPath') == status.hostIP ]] || fail "dd-hostip has no DD_AGENT_HOST from the node's IP"
[[ $(inj dd-sockets '[.spec.volumes[].name] | (index("datadog-trace-agent") != null) and (index("datadog-dogstatsd") != null)') == true ]] || fail "dd-sockets has no socket volumes"
[[ $(inj dd-copied '.metadata.annotations["internal.apm.datadoghq.com/injection-status"] // ""') == "" ]] || fail "dd-copied was injected a library, it shouldnt be"
[[ $(inj dd-off '[.spec.containers[0].env[].name] | length') == 1 ]] || fail "dd-off was injected, it shouldnt be"
# and each of the other modes and sources, checked for what sets it apart
# has tells if the Pod's JSON passes a jq test
has() { [[ $(inj "$1" "$2") == true ]]; }
for how in create apply helm; do
  p=dd-csi-$how
  if has "$p" '.metadata.annotations["internal.apm.datadoghq.com/effective-injection-mode"] == "csi" and
    ([.spec.volumes[] | select(.name == "datadog-auto-instrumentation") | .csi.driver] == ["k8s.csi.datadoghq.com"]) and
    ([.spec.volumes[].name] | index("dd-lib-python") != null) and ([(.spec.initContainers // [])[].name | select(startswith("datadog"))] == [])'; then
    ok "$p was injected in csi mode"
  else fail "$p wasnt injected in csi mode"; fi
  p=dd-imgvol-$how
  if has "$p" '.metadata.annotations["internal.apm.datadoghq.com/effective-injection-mode"] == "image_volume" and
    ([.spec.volumes[] | select(.name == "datadog-auto-instrumentation") | .image.reference | startswith("registry.datadoghq.com/apm-inject")] == [true]) and
    ([.spec.initContainers[].name] | index("datadog-apm-inject-preload") != null)'; then
    ok "$p was injected in image_volume mode"
  else
    inj "$p" '.metadata.annotations["internal.apm.datadoghq.com/injection-error"] // ""' >"$out/$p-injection-error.txt" || true
    fail "$p wasnt injected in image_volume mode, the Cluster Agent may have seen Kubernetes older than 1.33, its injection error is in $out/$p-injection-error.txt"
  fi
  p=dd-service-$how
  if has "$p" '[.spec.containers[0].env[] | select(.name == "DD_AGENT_HOST") | .value | endswith(".svc.cluster.local")] == [true]'; then
    ok "$p has DD_AGENT_HOST from service mode"
  else fail "$p has no DD_AGENT_HOST from service mode"; fi
  p=dd-libconfig-$how
  if has "$p" '[.spec.containers[0].env[] | select(.name == "DD_TRACE_SAMPLE_RATE" or .name == "DD_TRACE_RATE_LIMIT") | .value] | sort == ["0.50", "100"]'; then
    ok "$p has env vars from both library configs"
  else fail "$p is missing env vars from its library configs"; fi
  p=dd-sidecar-$how
  if has "$p" '([.spec.containers[].name] | index("datadog-agent-injected") != null) and ([.spec.initContainers[].name] | index("init-copy-agent-config") != null) and
    ([.spec.volumes[].name] | (index("ddsockets") != null) and (index("agent-config") != null) and (index("datadog") == null)) and .spec.shareProcessNamespace == true and
    ([.spec.containers[] | select(.name == "datadog-agent-injected") | .env[] | select(.name == "DD_EKS_FARGATE") | .value] == ["true"])'; then
    ok "$p was injected the agent sidecar for Fargate"
  else fail "$p wasnt injected the agent sidecar"; fi
  p=dd-ssi-$how
  if has "$p" '.metadata.annotations["internal.apm.datadoghq.com/injection-source"] == "static" and
    ([.spec.containers[0].env[] | select(.name == "DD_INSTRUMENTATION_INSTALL_TYPE") | .value] == ["k8s_single_step"]) and
    ([.spec.containers[0].env[].name] | index("DD_INSTRUMENTATION_APPLIED_TARGET") != null)'; then
    ok "$p was picked by the shop-ssi target"
  else fail "$p wasnt picked by the shop-ssi target"; fi
done
if has dd-sidecar-skipped '.metadata.annotations["internal.agent.datadoghq.com/sidecar-injection-status"] == "skipped" and ([.spec.containers[].name] | index("datadog-agent-injected") == null)'; then
  ok "dd-sidecar-skipped was skipped by the agent sidecar webhook"
else fail "dd-sidecar-skipped wasnt skipped by the agent sidecar webhook"; fi
if has dd-sidecar-skipped-nolib '.metadata.annotations["internal.agent.datadoghq.com/sidecar-injection-status"] == "skipped" and ([.spec.volumes[].name] | index("datadog") == null) and
  ([.spec.containers[0].env[].name] | index("DD_TRACE_AGENT_URL") != null)'; then
  ok "dd-sidecar-skipped-nolib was skipped and its socket volume removed, its socket env vars left"
else fail "dd-sidecar-skipped-nolib wasnt skipped with its socket volume removed"; fi

say "exporting with $("$setdrift" version 2>/dev/null | head -1)"
"$setdrift" export --context "$context" -n shop --cluster-name inject -o "$out/export" --force=true \
  --snapshot-json "$out/snapshot.json" --snapshot "$out/snapshot.pb" >"$out/export.log" 2>&1 || {
  echo "the export failed, its log is in $out/export.log" >&2
  exit 1
}

say "checking each Pod's export"
dir=$out/export/clusters/inject/namespaces/shop/pod
injected_names='internal.apm.datadoghq.com|safe-to-evict|datadog-init-apm-inject|datadog-apm-inject-preload|datadog-auto-instrumentation|dd-lib-python|k8s.csi.datadoghq.com|LD_PRELOAD|DD_TRACE_SAMPLE_RATE|DD_TRACE_RATE_LIMIT|DD_TAGS|DD_TRACE_SERVICE_MAPPING|DD_TRACE_ENABLED|DD_LOGS_INJECTION|DD_TRACE_HEALTH_METRICS_ENABLED|DD_RUNTIME_METRICS_ENABLED|DD_SERVICE_K8S_ENV_SOURCE|DD_INJECT_|DD_INSTRUMENTATION_|DD_ENTITY_ID|DD_EXTERNAL_ENV|DD_INTERNAL_POD_UID|DD_TRACE_AGENT_URL|DD_DOGSTATSD_URL|DD_SERVICE|DD_VERSION|name: DD_PROFILING_ENABLED|DD_TRACE_STARTUP_LOGS|DD_APM_INSTRUMENTATION_DEBUG|name: datadog$|name: datadog-(dsd|apm|trace-agent|dogstatsd)$|datadog-agent-injected|init-copy-agent-config|ddsockets|internal.agent.datadoghq.com|shareProcessNamespace|DD_EKS_FARGATE|name: agent-(config|option|tmp|log|ca-cert)$'
for p in "${pods[@]}" dd-copied "${modes[@]}"; do
  file=$dir/$p.yaml
  if [[ ! -f $file ]]; then
    fail "$p has no export at $file"
    continue
  fi
  left=$(grep -Eo "$injected_names" "$file" | sort -u | tr '\n' ' ' || true)
  # the copied Pod keeps the init container and volume it was sent with
  [[ $p == dd-copied ]] && left=$(tr ' ' '\n' <<<"$left" | grep -v '^datadog-auto-instrumentation$' | tr '\n' ' ' | sed 's/ *$//' || true)
  if [[ -z ${left// /} ]]; then ok "$p export has no injection"; else fail "$p export still has $left"; fi
  # the Pod's own annotations and labels, the ones that asked for each mode and source among them
  keeps=(SHOP_MODE "acme.example/owner" "app: $p" "admission.datadoghq.com/enabled: \"true\"" "tags.datadoghq.com/service: shop" "name: setup")
  case $p in
    dd-ssi-*) keeps+=('acme.example/ssi: "true"') ;;
    dd-sidecar-skipped-nolib) keeps+=("agent.datadoghq.com/sidecar: fargate") ;;
    dd-sidecar-*) keeps+=("agent.datadoghq.com/sidecar: fargate" "python-lib.version: v3") ;;
    *) keeps+=("python-lib.version: v3") ;;
  esac
  case $p in
    dd-csi-*) keeps+=("injection-mode: csi") ;;
    dd-imgvol-*) keeps+=("injection-mode: image_volume") ;;
    dd-service-*) keeps+=("config.mode: service") ;;
    dd-libconfig-*) keeps+=("python-lib.config.v1:" "all-lib.config.v1:") ;;
  esac
  for keep in "${keeps[@]}"; do
    grep -q "$keep" "$file" || fail "$p export lost $keep"
  done
  case $p in
    dd-user)
      # the user's DD_ENV, DD_AGENT_HOST and DD_TRACE_DEBUG stay, with their values
      for keep in "value: staging" "value: agent.shop" 'value: "false"'; do
        grep -q "$keep" "$file" || fail "$p export lost the user's $keep"
      done
      [[ $(grep -c 'name: DD_ENV' "$file") == 1 ]] || fail "$p export has the injector's DD_ENV next to the user's"
      ;;
    dd-copied)
      if grep -q 'name: datadog-lib-python-init' "$file" && grep -q 'name: datadog-auto-instrumentation' "$file"; then
        ok "$p kept the init container and volume it was sent with"
      else
        fail "$p lost what it was sent with"
      fi
      ;;
    *) ! grep -q 'DD_ENV\|DD_AGENT_HOST\|DD_TRACE_DEBUG' "$file" || fail "$p export kept DD_ENV, DD_AGENT_HOST or DD_TRACE_DEBUG" ;;
  esac
  msg=$(jq -r --arg p "$p" '.resources[] | select(.kind=="Pod" and .name==$p) | .findings[]? | select(.code=="DATADOG_INJECTION_REMOVED") | "\(.severity) \(.message)"' "$out/snapshot.json")
  if [[ $msg == SEVERITY_INFO* ]]; then ok "$p has DATADOG_INJECTION_REMOVED: ${msg#SEVERITY_INFO }"; else fail "$p has no info DATADOG_INJECTION_REMOVED finding"; fi
done
# the Pod that turned the admission controller off is exported as sent, with no finding
! grep -Eq 'DD_|datadog-' "$dir/dd-off.yaml" || fail "dd-off export has something Datadog's, it was sent with none"
[[ -z $(jq -r '.resources[] | select(.kind=="Pod" and .name=="dd-off") | .findings[]? | select(.code=="DATADOG_INJECTION_REMOVED") | .code' "$out/snapshot.json") ]] ||
  fail "dd-off has a DATADOG_INJECTION_REMOVED finding"

say "creating the exported Pods again"
# shape gives a Pod's annotations and labels, containers, env vars, mounts and volumes by name, the generated kube-api-access volume left out
# the injection's start time is the moment of each injection, so it's compared by name only
# shellcheck disable=SC2016 # a jq program, its $c is jq's
shape='[(.metadata.annotations | keys), (.metadata.labels | keys),
  ([(.spec.initContainers // [])[], .spec.containers[] | .name as $c | "\($c)",
    (.env[]? | "\($c):\(.name)=\(if .name == "DD_INJECT_START_TIME" then "" else .value // .valueFrom.fieldRef.fieldPath end)"),
    (.volumeMounts[]? | select(.name | startswith("kube-api-access") | not) | "\($c):\(.name)@\(.mountPath)")] | sort),
  ([.spec.volumes[]?.name | select(startswith("kube-api-access") | not)] | sort)] | tojson'
again=("${pods[@]}" dd-copied dd-off "${modes[@]}")
k -n shop delete pod "${again[@]}" --wait >/dev/null
# the skipped sidecar Pods are made again without the Secret, so the webhook skips them the same way
k -n shop delete secret datadog-secret >/dev/null
for p in "${skipped[@]}"; do k apply --server-side -f "$dir/$p.yaml" >/dev/null; done
sidecar_secret
for p in "${again[@]}"; do [[ " ${skipped[*]} " == *" $p "* ]] || k apply --server-side -f "$dir/$p.yaml" >/dev/null; done
k -n shop get pods -o json >"$out/again.json"
for p in "${again[@]}"; do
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
