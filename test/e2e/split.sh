#!/usr/bin/env bash
# runs the agent's split topology end to end on a one-node kind cluster, for free: a collector that reaches only the API server and the gatekeeper,
# and a gatekeeper that checks every snapshot against its contract and is the only pod that reaches a stand-in ingest
#
# the cluster starts with a CNI that doesn't enforce NetworkPolicy, so the first check is that the collector refuses to run;
# then kind's own CNI, which enforces it, is installed and the rest runs: snapshots signed and chained by the gatekeeper, the collector's egress blocked,
# a forged submit from a pod with the collector's labels refused, a lockdown for an extra field, an oversized object and a planted fake credential, each with its event, condition and acknowledgment,
# the collector stopping when its policy is removed, and a switch back to the single agent and to split again with the key and the chain kept
#
#   test/e2e/split.sh         create, test, delete
#   E2E_KEEP=1 test/e2e/split.sh   leave the cluster for a look, kind delete cluster --name <name> removes it
#
# needs docker, kind, kubectl, helm and jq; it touches no cluster but the one it makes
# shellcheck disable=SC2016 # the jq programs keep their own $ variables in single quotes
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# every cloud CLI, kubectl and helm call gets a deadline, a child script sets its own, see e2e_bound_clis
e2e_bound_clis 120
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-split-$run
ns=setdrift
ins=setdrift-ingest
release=acme
gk=$release-gatekeeper
img=setdrift-split-e2e
# the chart tells which agent and gatekeeper fit by their versions, so the local images are tagged as builds of this appVersion
tag=$(awk '$1 == "appVersion:" {print $2}' "$root/charts/setdrift-agent/Chart.yaml")-e2e

say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
checks_ok=0
checks_failed=0
# check takes a description and a command that must succeed
check() {
  local what=$1
  shift
  if "$@" >/dev/null 2>&1; then
    checks_ok=$((checks_ok + 1))
    say "PASS  $what"
  else
    checks_failed=$((checks_failed + 1))
    say "FAIL  $what"
  fi
}
# until_ok takes a number of seconds and a command, and tries it every 2 seconds until it succeeds or the time is up
until_ok() {
  local left=$1
  shift
  until "$@" >/dev/null 2>&1; do
    left=$((left - 2))
    [ "$left" -gt 0 ] || return 1
    sleep 2
  done
}
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  if [ "${E2E_KEEP:-}" = 1 ]; then
    say "kept: KUBECONFIG=$KUBECONFIG, kind delete cluster --name $name removes it"
  else
    kind delete cluster --name "$name" >/dev/null 2>&1 || true
    rm -rf "$work"
  fi
  exit "$rc"
}
e2e_traps cleanup
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig

k() { kubectl "$@"; }
# state asks the stand-in ingest what it has, through the API server's proxy, with a jq filter
state() { k get --raw "/api/v1/namespaces/$ins/services/http:ingest:8081/proxy/state" | jq -r "$1"; }
snapshots() { state '.snapshots | length'; }
# more_snapshots tells if ingest has more snapshots than the number given
more_snapshots() { [ "$(snapshots)" -gt "$1" ]; }
# topology_is tells if the last health report ingest got names the topology given
topology_is() { [ "$(state .health.topology)" = "$1" ]; }
collector_pod() { k -n $ns get pod -l app.kubernetes.io/name=setdrift-agent,e2e!=crafted -o name | head -1; }
gk_pod() { k -n $ns get pod -l app.kubernetes.io/name=setdrift-gatekeeper -o name | head -1; }
gk_ready() { [ "$(k -n $ns get deploy $gk -o jsonpath='{.status.readyReplicas}')" = 1 ]; }
gk_unready() { [ "$(k -n $ns get deploy $gk -o jsonpath='{.status.conditions[?(@.type=="Available")].status}')" = False ]; }
# collector_running tells if the collector's pod is running and got past its checks, to the line it logs once it has started
collector_running() {
  [ "$(k -n $ns get deploy $release -o jsonpath='{.status.readyReplicas}')" = 1 ] && grep -q '"msg":"started"' <<<"$(k -n $ns logs "$(collector_pod)")"
}
# collector_stopped tells if the collector's container ended with the message given in its termination message
collector_stopped() {
  k -n $ns get pod -l app.kubernetes.io/name=setdrift-agent,e2e!=crafted -o json |
    jq -e --arg m "$1" '[.items[].status.containerStatuses[]? | (.lastState.terminated.message // "") + (.state.terminated.message // "")] | any(contains($m))'
}

# bare_refused tells if the tokens policy refuses a bare pod that runs as the collector's ServiceAccount, with the chart's own image, a server dry run makes nothing
bare_refused() {
  local out
  if out=$(k -n $ns run bare --image="$img/agent:$tag" --restart=Never --dry-run=server --overrides="{\"spec\":{\"serviceAccountName\":\"$release\"}}" 2>&1); then return 1; fi
  grep -q "ValidatingAdmissionPolicy '$release-tokens'.*runs as a SetDrift ServiceAccount" <<<"$out"
}
# crafted_apply makes the pod in the file given, the tokens policy refuses one as the collector's ServiceAccount,
# so its binding is lifted only until the pod is admitted and then put back, the exec policy stays on
crafted_apply() {
  local rc=0
  k get validatingadmissionpolicybinding $release-tokens -o json |
    jq 'del(.metadata.uid, .metadata.resourceVersion, .metadata.creationTimestamp, .metadata.generation, .metadata.managedFields)' >"$work/binding.json"
  k delete validatingadmissionpolicybinding $release-tokens >/dev/null
  # the API server drops a deleted binding a moment later
  until_ok 60 k -n $ns apply -f "$1" || rc=1
  k create -f "$work/binding.json" >/dev/null
  return "$rc"
}

# crafted runs splittest as a pod with the collector's labels, so the cluster's policies treat it as the collector, and prints its output
# CRAFTED_AS says whose token for the gatekeeper it carries: collector (the default) runs as the collector's ServiceAccount, a collector gone wrong;
# other runs as the namespace's default ServiceAccount with a token made for the gatekeeper; stranger carries no token
crafted() {
  local pod=crafted-$RANDOM as=${CRAFTED_AS:-collector} sa=default token=true args
  [ "$as" = collector ] && sa=$release
  [ "$as" = stranger ] && token=false
  args=$(printf '%s\n' "$@" | jq -R . | jq -sc .)
  cat >"$work/crafted.yaml" <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $pod
  labels: {app.kubernetes.io/name: setdrift-agent, app.kubernetes.io/instance: $release, e2e: crafted}
spec:
  restartPolicy: Never
  serviceAccountName: $sa
  automountServiceAccountToken: false
  containers:
    - name: splittest
      image: $img/splittest:$tag
      imagePullPolicy: Never
      resources: {requests: {cpu: 100m, memory: 64Mi}, limits: {cpu: 100m, memory: 64Mi}}
      args: $args
      env:
        - {name: GATE_ADDRESS, value: "$gate_ip:8080"}
        - {name: CLUSTER_FINGERPRINT, value: "$fingerprint"}
        - {name: PLANTED, value: "${PLANTED:-}"}
        - {name: TOKEN_FILE, value: /var/run/secrets/setdrift.io/gatekeeper/token}
      volumeMounts:
        - {name: gatekeeper-token, mountPath: /var/run/secrets/setdrift.io/gatekeeper, readOnly: true}
  volumes:
    - name: gatekeeper-token
      projected:
        sources:
$(if $token; then echo "          - serviceAccountToken: {audience: setdrift-gatekeeper, expirationSeconds: 600, path: token}"; else echo "          - downwardAPI: {items: [{path: none, fieldRef: {fieldPath: metadata.name}}]}"; fi)
YAML
  if [ "$as" = collector ]; then crafted_apply "$work/crafted.yaml"; else k -n $ns apply -f "$work/crafted.yaml" >/dev/null; fi
  until_ok 120 sh -c "kubectl --request-timeout=60s -n $ns get pod $pod -o jsonpath='{.status.phase}' | grep -Eq 'Succeeded|Failed'" || true
  k -n $ns logs "$pod"
  k -n $ns delete pod "$pod" --wait=false >/dev/null
}

# install runs helm upgrade --install with the values every step shares, then the ones given
install() {
  helm upgrade --install $release "$root/charts/setdrift-agent" -n $ns -f "$e2e_capped_values" \
    --set image.repository=$img/agent --set image.tag="$tag" --set image.pullPolicy=Never \
    --set gatekeeper.image.repository=$img/gatekeeper --set gatekeeper.image.tag="$tag" --set gatekeeper.image.digest= --set gatekeeper.image.pullPolicy=Never \
    --set clusterName=acme --set destination.type=ingest --set ingest.url=https://ingest.$ins.svc:8443 \
    --set-file ingest.caBundle="$work/ca.pem" --set capture.settle=3s --set capture.interval=20s --set health.interval=5s \
    --set buffer.persistence.enabled=true --set "networkPolicy.destination.cidrs={$pod_cidr}" --set-file gatekeeper.serviceAccountKeys="$work/keys.json" "$@" >/dev/null
}

for tool in docker kind kubectl helm jq; do
  type -P "$tool" >/dev/null || { say "install docker, kind, kubectl, helm and jq"; exit 1; }
done

say "run $run: building the agent, gatekeeper and test images for linux/$(docker version -f '{{.Server.Arch}}')"
arch=$(docker version -f '{{.Server.Arch}}')
for bin in agent gatekeeper; do
  ctx=$work/$bin
  mkdir -p "$ctx/linux/$arch"
  (cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w -X setdrift.io/setdrift-engine/internal/version.Version=v0.0.0-e2e" \
    -o "$ctx/linux/$arch/setdrift-$bin" ./cmd/$bin)
  cp "$root"/{LICENSE,NOTICE,THIRD_PARTY_NOTICES} "$ctx/"
  docker build -q --platform "linux/$arch" --build-arg "TARGETPLATFORM=linux/$arch" -f "$root/deploy/$bin/Dockerfile" -t "$img/$bin:$tag" "$ctx" >/dev/null
done
mkdir -p "$work/splittest"
(cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -o "$work/splittest/splittest" ./test/e2e/split/splittest)
printf 'FROM gcr.io/distroless/static-debian12:nonroot\nCOPY splittest /splittest\nENTRYPOINT ["/splittest"]\n' >"$work/splittest/Dockerfile"
docker build -q --platform "linux/$arch" -t "$img/splittest:$tag" "$work/splittest" >/dev/null

say "creating kind cluster $name without its default CNI"
printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnetworking:\n  disableDefaultCNI: true\n' >"$work/kind.yaml"
e2e_kind_create --name "$name" --config "$work/kind.yaml" ${KIND_NODE_IMAGE:+--image "$KIND_NODE_IMAGE"} >/dev/null 2>&1
node=$name-control-plane
# the node gets its pod range a moment after it registers
node_cidr() { grep -q / <<<"$(k get node "$node" -o jsonpath='{.spec.podCIDR}')"; }
until_ok 120 node_cidr
pod_cidr=$(k get node "$node" -o jsonpath='{.spec.podCIDR}')
# a CNI that gives pods a network and enforces nothing: the ptp and host-local plugins the node image ships, set up the way kind's own CNI sets them up
docker exec -i "$node" sh -c 'cat > /etc/cni/net.d/10-kindnet.conflist' <<CNI
{"cniVersion":"0.3.1","name":"kindnet","plugins":[
 {"type":"ptp","ipMasq":false,"ipam":{"type":"host-local","dataDir":"/run/cni-ipam-state","routes":[{"dst":"0.0.0.0/0"}],"ranges":[[{"subnet":"$pod_cidr"}]]},"mtu":1500},
 {"type":"portmap","capabilities":{"portMappings":true}}]}
CNI
until_ok 120 k wait --for=condition=Ready "node/$node" --timeout=5s
kind load docker-image --name "$name" "$img/agent:$tag" "$img/gatekeeper:$tag" "$img/splittest:$tag" >/dev/null 2>&1
pod_subnet=$(k -n kube-system get cm kubeadm-config -o jsonpath='{.data.ClusterConfiguration}' | awk '/podSubnet/ {print $2}')
fingerprint=$(k get ns kube-system -o jsonpath='{.metadata.uid}')
# the cluster's public signing keys, the gatekeeper tells the collector's token by them
k get --raw /openid/v1/jwks >"$work/keys.json"

say "installing the stand-in ingest"
k create ns $ns >/dev/null
k create ns $ins >/dev/null
# the token goes from the generator straight into both Secrets, never to a file, a log or the screen
head -c 24 /dev/urandom | base64 | k -n $ns create secret generic setdrift-agent-enrollment --from-file=token=/dev/stdin >/dev/null
# the stand-in ingest gets a copy of the same Secret
k -n $ns get secret setdrift-agent-enrollment -o json | jq 'del(.metadata.namespace,.metadata.uid,.metadata.resourceVersion,.metadata.creationTimestamp)' |
  k -n $ins create -f - >/dev/null
k -n $ins apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: ingest}
spec:
  selector: {matchLabels: {app: ingest}}
  template:
    metadata: {labels: {app: ingest}}
    spec:
      containers:
        - name: ingest
          image: $img/splittest:$tag
          imagePullPolicy: Never
          resources: {requests: {cpu: 250m, memory: 256Mi}, limits: {cpu: 250m, memory: 256Mi}}
          args: [ingest]
          env:
            - {name: INGEST_HOSTS, value: "ingest.$ins.svc"}
            - name: ENROLLMENT_TOKEN
              valueFrom: {secretKeyRef: {name: setdrift-agent-enrollment, key: token}}
---
apiVersion: v1
kind: Service
metadata: {name: ingest}
spec:
  selector: {app: ingest}
  ports:
    - {name: tls, port: 8443}
    - {name: http, port: 8081}
YAML
until_ok 180 k -n $ins rollout status deploy/ingest --timeout=5s
until_ok 60 k get --raw "/api/v1/namespaces/$ins/services/http:ingest:8081/proxy/ca"
k get --raw "/api/v1/namespaces/$ins/services/http:ingest:8081/proxy/ca" >"$work/ca.pem"
ingest_pod_ip=$(k -n $ins get pod -l app=ingest -o jsonpath='{.items[0].status.podIP}')
ingest_svc_ip=$(k -n $ins get svc ingest -o jsonpath='{.spec.clusterIP}')
dns_ip=$(k -n kube-system get svc kube-dns -o jsonpath='{.spec.clusterIP}')

say "1. split on a cluster whose CNI doesn't enforce NetworkPolicy"
install --set topology=split
gate_ip=$(k -n $ns get svc $gk -o jsonpath='{.spec.clusterIP}')
check "the collector stops, and its termination message says its NetworkPolicy isn't enforced" until_ok 180 collector_stopped "NetworkPolicy isn't enforced"
check "the collector never got as far as reading the cluster" sh -c "! kubectl --request-timeout=60s -n $ns logs $(collector_pod) --previous | grep -q '\"msg\":\"started\"'"
check "nothing reached ingest" test "$(snapshots)" = 0

say "2. installing kind's own CNI, which enforces NetworkPolicy"
# the manifest kind itself applies, with the cluster's pod range filled in as kind fills it
docker exec "$node" sh -c "sed 's|{{ .PodSubnet }}|$pod_subnet|g' /kind/manifests/default-cni.yaml | kubectl --request-timeout=60s --kubeconfig /etc/kubernetes/admin.conf apply -f -" >/dev/null
until_ok 180 k -n kube-system rollout status ds/kindnet --timeout=5s
k -n $ns delete pod -l app.kubernetes.io/name=setdrift-agent --wait=false >/dev/null
check "the collector runs" until_ok 240 collector_running
check "the collector's log says the policy is enforced, with the canary and DNS blocked" \
  sh -c "kubectl --request-timeout=60s -n $ns logs deploy/$release | grep 'NetworkPolicy is enforced' | grep -q '$gate_ip:8081,$dns_ip:53'"
check "the gatekeeper is ready" until_ok 120 gk_ready
check "ingest has a snapshot" until_ok 180 more_snapshots 0
k create ns shop >/dev/null
k -n shop create configmap web --from-literal=color=teal >/dev/null
check "a change in the cluster brings a second snapshot" until_ok 120 more_snapshots 1
check "the gatekeeper enrolled once" test "$(state .enrolls)" = 1
check "ingest's health says the topology is split" until_ok 60 topology_is split
check "sequences start at 1 and each snapshot names the one before" \
  test "$(state '[.snapshots[0].sequence == 1, (.snapshots[0].previous == ""), ([range(1; .snapshots|length) as $i | .snapshots[$i].sequence == $i + 1 and .snapshots[$i].previous == .snapshots[$i-1].sha256] | all)] | all')" = true
check "no snapshot holds a Secret" test "$(state '[.snapshots[].secrets] | add')" = 0
check "the snapshots are the collector's, hundreds of objects" test "$(state '.snapshots[0].objects > 50')" = true
check "the gatekeeper pod has no ServiceAccount token" \
  test "$(k -n $ns get "$(gk_pod)" -o jsonpath='{.spec.automountServiceAccountToken}{.spec.volumes[*].projected}')" = false
check "the collector pod mounts no enrollment token, and its state is in memory" \
  sh -c "kubectl --request-timeout=60s -n $ns get $(collector_pod) -o json | jq -e '([.spec.volumes[].secret] | all(. == null)) and (.spec.containers[0].args | index(\"--state-file=\"))'"

check "the chart's default policies refuse a bare pod that runs as the collector's ServiceAccount" until_ok 60 bare_refused

say "3. what the collector's NetworkPolicy lets it reach"
probes=$(crafted probe "$gate_ip:8080" "$gate_ip:8081" "$dns_ip:53" "$ingest_pod_ip:8443" "$ingest_svc_ip:8443" "$ingest_pod_ip:8081")
check "the gatekeeper's submit port connects" grep -q "PROBE $gate_ip:8080 connects" <<<"$probes"
check "the canary port is blocked" grep -q "PROBE $gate_ip:8081 blocked" <<<"$probes"
check "DNS is blocked" grep -q "PROBE $dns_ip:53 blocked" <<<"$probes"
check "ingest is blocked, by pod address and by Service address" sh -c "grep -q 'PROBE $ingest_pod_ip:8443 blocked' <<<'$probes' && grep -q 'PROBE $ingest_svc_ip:8443 blocked' <<<'$probes' && grep -q 'PROBE $ingest_pod_ip:8081 blocked' <<<'$probes'"

# lockdown posts a crafted snapshot as the collector and checks the lockdown, its event and its condition, then acknowledges it
lockdown() {
  local mode=$1 rule=$2 before out id
  out=$(crafted post "$mode")
  id=$(awk '/^RESULT 423/ {print $3}' <<<"$out")
  check "$mode: the gatekeeper answers 423 with a lockdown id" test -n "$id"
  check "$mode: the gatekeeper's Deployment is unavailable" until_ok 60 gk_unready
  check "$mode: the pod is not ready" sh -c "kubectl --request-timeout=60s -n $ns get $(gk_pod) -o jsonpath='{.status.conditions[?(@.type==\"Ready\")].status}' | grep -q False"
  check "$mode: a Warning event on the pod names the lockdown, the rule $rule and how to acknowledge" until_ok 60 \
    sh -c "kubectl --request-timeout=60s -n $ns get events --field-selector type=Warning,reason=Unhealthy -o json | jq -e --arg id '$id' --arg rule '$rule' '[.items[].message] | any(contains(\"lockdown \" + \$id) and contains(\$rule) and contains(\"gatekeeper.acknowledge=\" + \$id))'"
  check "$mode: ingest's health names the lockdown and the rule, not the object" until_ok 60 \
    sh -c "kubectl --request-timeout=60s get --raw /api/v1/namespaces/$ins/services/http:ingest:8081/proxy/state | jq -e --arg id '$id' --arg rule '$rule' '.health.last_error | (contains(\"gatekeeper lockdown \" + \$id) and contains(\$rule) and (contains(\"shop\") | not))'"
  # counted once the lockdown holds, since a snapshot of the collector's already in flight when the crafted one came may still land
  before=$(snapshots)
  # a change in the cluster while locked down: the collector's snapshot is held too
  k -n shop create configmap "held-$mode" --from-literal=a=b >/dev/null
  sleep 15
  check "$mode: nothing reached ingest during the lockdown" test "$(snapshots)" = "$before"
  # only the first time: after a few refusals the collector waits up to two minutes between tries, longer than this step
  if [ "$mode" = extra-field ]; then
    check "$mode: the collector's log says the gatekeeper is locked down" grep -q "locked down (lockdown $id)" <<<"$(k -n $ns logs deploy/$release --since=2m)"
  fi
  if [ "$mode" = credential ]; then
    printf %s "$PLANTED" >"$work/needle"
    check "$mode: the planted value is in no gatekeeper log" sh -c "! kubectl --request-timeout=60s -n $ns logs $(gk_pod) | grep -qF '$PLANTED'"
    check "$mode: the planted value is in no event" sh -c "! kubectl --request-timeout=60s get events -A -o json | grep -qF '$PLANTED'"
    check "$mode: the planted value never reached ingest" \
      test "$(k create --raw "/api/v1/namespaces/$ins/services/http:ingest:8081/proxy/contains" -f "$work/needle")" = false
    rm -f "$work/needle"
  fi
  install --set topology=split --set gatekeeper.acknowledge="$id"
  check "$mode: after the acknowledgment the gatekeeper is ready" until_ok 180 sh -c "kubectl --request-timeout=60s -n $ns rollout status deploy/$gk --timeout=5s && kubectl --request-timeout=60s -n $ns get deploy $gk -o jsonpath='{.status.readyReplicas}' | grep -q 1"
  # the collector tries again within two minutes, its longest wait after a refusal
  check "$mode: the held snapshot arrives" until_ok 240 more_snapshots "$before"
  check "$mode: the gatekeeper didn't enroll again, its key is on the claim" test "$(state .enrolls)" = 1
}

say "4. a forged submit, from a pod that wears the collector's labels and so passes the NetworkPolicy"
before=$(snapshots)
check "without a token the gatekeeper answers 401" grep -q "^RESULT 401" <<<"$(CRAFTED_AS=stranger crafted post clean)"
check "with another ServiceAccount's token for the gatekeeper it answers 401" grep -q "^RESULT 401" <<<"$(CRAFTED_AS=other crafted post clean)"
PLANTED="AKIA""SHOPDEMO7""KEY2345"
check "a forged snapshot that breaks the contract gets 401 too, and no lockdown id" grep -q "^RESULT 401 *$" <<<"$(CRAFTED_AS=stranger crafted post credential)"
PLANTED=""
check "the gatekeeper is still ready, a forged submit locks nothing down" gk_ready
check "the gatekeeper's log says a submit that isn't the collector's was refused" grep -q "isn't the collector's" <<<"$(k -n $ns logs "$(gk_pod)")"
k -n shop create configmap after-forgery --from-literal=a=b >/dev/null
check "the collector's own snapshots still arrive" until_ok 120 more_snapshots "$before"
check "nothing forged reached ingest: every snapshot is the collector's" test "$(state '[.snapshots[].producer | contains("crafted")] | any')" = false

say "5. the contract, each deviation posted as a collector gone wrong"
check "a clean crafted snapshot is forwarded" grep -q "^RESULT 200" <<<"$(crafted post clean)"
lockdown extra-field extra-field
lockdown oversized object-too-large
# an AWS access key id that is no one's, put together here so no file holds it, AWS's documented example isnt a credential
PLANTED="AKIA""SHOPDEMO7""KEY2345"
lockdown credential credential:aws-key
PLANTED=""

check "after the crafted pods the tokens policy refuses a bare pod again" until_ok 60 bare_refused
check "and the install is healthy, the collector running and the gatekeeper ready" until_ok 240 sh -c "kubectl --request-timeout=60s -n $ns rollout status deploy/$release --timeout=5s && kubectl --request-timeout=60s -n $ns rollout status deploy/$gk --timeout=5s"

say "6. the collector's NetworkPolicy removed"
k -n $ns delete networkpolicy $release >/dev/null
k -n shop create configmap after-policy --from-literal=a=b >/dev/null
check "the collector stops, and its termination message says its NetworkPolicy isn't enforced" until_ok 180 collector_stopped "NetworkPolicy isn't enforced"
install --set topology=split
k -n $ns delete pod -l app.kubernetes.io/name=setdrift-agent --wait=false >/dev/null
check "with the policy back the collector runs" until_ok 240 collector_running

say "7. back to the single agent"
before=$(snapshots)
install --set topology=single
check "the gatekeeper's Deployment, Service and NetworkPolicy are gone" until_ok 120 \
  sh -c "! kubectl --request-timeout=60s -n $ns get deploy,svc,networkpolicy -o name | grep -q gatekeeper"
check "the single agent runs" until_ok 240 collector_running
check "the single agent's snapshots arrive" until_ok 180 more_snapshots "$before"
check "ingest's health says the topology is single" until_ok 60 topology_is single
check "it kept the gatekeeper's key and chain: no new enrollment, sequences still in order" \
  test "$(state '[.enrolls == 1, ([range(1; .snapshots|length) as $i | .snapshots[$i].sequence == $i + 1 and .snapshots[$i].previous == .snapshots[$i-1].sha256] | all), ([.snapshots[].key_id] | unique | length == 1)] | all')" = true

say "8. and to split again"
before=$(snapshots)
install --set topology=split
k -n $ns delete pod -l app.kubernetes.io/name=setdrift-agent --wait=false >/dev/null 2>&1 || true
check "the collector and the gatekeeper run" until_ok 240 sh -c "kubectl --request-timeout=60s -n $ns get deploy $gk -o jsonpath='{.status.readyReplicas}' | grep -q 1"
check "the collector got past its checks" until_ok 240 collector_running
check "snapshots arrive through the gatekeeper" until_ok 180 more_snapshots "$before"
check "still one enrollment, one key and an unbroken chain" \
  test "$(state '[.enrolls == 1, ([range(1; .snapshots|length) as $i | .snapshots[$i].sequence == $i + 1 and .snapshots[$i].previous == .snapshots[$i-1].sha256] | all), ([.snapshots[].key_id] | unique | length == 1)] | all')" = true

e2e_caps_check "every pod the test runs is Guaranteed, each request equal to its limit" e2e_guaranteed "kind-$name" $ns $ins
e2e_caps_check "every node of the cluster has a CPU and a memory cap" e2e_kind_capped "$name"

say "$checks_ok passed, $checks_failed failed, $(snapshots) snapshots at ingest"
[ "$checks_failed" = 0 ]
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
