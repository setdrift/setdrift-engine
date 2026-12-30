#!/usr/bin/env bash
# checks the removal of Vault agent injection against the real injector on a one-node kind cluster, for free
# it installs Vault in dev mode and its agent injector (vault-k8s) with the official chart, creates bare Pods three ways
# (kubectl create, kubectl apply --server-side and helm install) plus Pods for the injector's options, exports the namespace with setdrift,
# and checks each Pod's export has none of what the injector added, keeps what the user set, and carries the finding
# it also writes, for each Pod, the fields each field manager owns, the evidence vault.go relies on
#
#   inject-vault.sh                                   create, install, export, check, delete
#   VAULT_CHART_VERSION=0.34.1 inject-vault.sh        the same against another chart version
#   HELM3=/path/to/helm3 inject-vault.sh  also installs the Pods with Helm 3, which writes with Update, not Helm 4's Apply
#   SETDRIFT=/path/to/setdrift inject-vault.sh        export with another build, like one from main, instead of building this checkout
#
# the cluster is deleted however the run ends, KEEP=1 leaves it up, and the evidence is kept in $OUT (default ~/.cache/setdrift-e2e/inject-vault-<time>)
# the secret it stores is a placeholder, and Vault's dev token stays inside the Vault Pod, the script never reads or prints it
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-vault-$run
context=kind-$name
work=$(mktemp -d)
out=${OUT:-$HOME/.cache/setdrift-e2e/inject-vault-$run}
export KUBECONFIG=$work/kubeconfig

# the pinned chart, 0.35.0 runs vault-k8s 1.8.0 and Vault 2.2.2
vault_chart_version=${VAULT_CHART_VERSION:-0.35.0}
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

say "installing Vault in dev mode with the agent injector, chart $vault_chart_version"
# failurePolicy Fail so a Pod is never created unmutated while the injector starts
helm_in install vault vault --repo https://helm.releases.hashicorp.com --version "$vault_chart_version" \
  -n vault --create-namespace --set server.dev.enabled=true --set injector.enabled=true --set injector.failurePolicy=Fail \
  --wait --timeout 5m >/dev/null
k -n vault rollout status deploy/vault-agent-injector --timeout 3m >/dev/null
k -n vault wait --for=condition=Ready pod/vault-0 --timeout 3m >/dev/null
# waiting until the injector has put its CA into the webhook, a Pod created before then is refused
for _ in $(seq 60); do
  [[ -n $(k get mutatingwebhookconfiguration vault-agent-injector-cfg -o jsonpath='{.webhooks[0].clientConfig.caBundle}') ]] && break
  sleep 2
done
images=$(k -n vault get deploy vault-agent-injector -o jsonpath='{.spec.template.spec.containers[0].image} {.spec.template.spec.containers[0].env[?(@.name=="AGENT_INJECT_VAULT_IMAGE")].value}')
echo "   injector and agent images: $images"
echo "$images" >"$out/images.txt"

say "configuring Kubernetes auth and a placeholder secret"
# the dev token is read from the Vault Pod's own env inside the Pod and never leaves it
k -n vault exec vault-0 -- sh -ec '
  export VAULT_TOKEN=$VAULT_DEV_ROOT_TOKEN_ID
  vault auth enable kubernetes
  vault write auth/kubernetes/config kubernetes_host=https://$KUBERNETES_SERVICE_HOST:$KUBERNETES_SERVICE_PORT
  vault kv put secret/shop/config mode=placeholder
  vault kv put secret/shop/tls cert=placeholder
  echo "path \"secret/data/shop/*\" { capabilities = [\"read\"] }" | vault policy write shop -
  vault write auth/kubernetes/role/shop bound_service_account_names=shop bound_service_account_namespaces=shop policies=shop ttl=1h
' >/dev/null

say "creating the shop Pods"
k create namespace shop >/dev/null
k -n shop create serviceaccount shop >/dev/null

# pod writes a bare Pod: its name, then extra annotations as YAML map entries, extra init containers and extra containers as YAML list items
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
    vault.hashicorp.com/agent-inject: "true"
    vault.hashicorp.com/role: shop
    vault.hashicorp.com/agent-inject-secret-config: secret/data/shop/config
${2:-}
spec:
  serviceAccountName: shop
${3:+  initContainers:
$3}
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
  pod "vault-$how" >"$work/vault-$how.yaml"
  pods+=("vault-$how")
done
# only the init container, home-init and no sidecar
pod vault-init-only '    vault.hashicorp.com/agent-pre-populate-only: "true"' >"$work/vault-init-only.yaml"
# the user's own init container with the agent's put first, shareProcessNamespace, a second secret at its own path, and the persistent cache
pod vault-extras '    vault.hashicorp.com/agent-init-first: "true"
    vault.hashicorp.com/agent-share-process-namespace: "true"
    vault.hashicorp.com/agent-inject-secret-tls: secret/data/shop/tls
    vault.hashicorp.com/secret-volume-path-tls: /etc/shop
    vault.hashicorp.com/agent-cache-enable: "true"' \
  "  - {name: migrate, image: $pod_image, command: [\"true\"]}" >"$work/vault-extras.yaml"
# a second container the injector skips that mounts the secrets volume itself, so that mount is the user's and the volume the injector's
pod vault-shared '    vault.hashicorp.com/agent-inject-containers: app' "" \
  "  - name: reader
    image: $pod_image
    command: [sleep, \"3600\"]
    volumeMounts:
    - {name: vault-secrets, mountPath: /vault/secrets, readOnly: true}" >"$work/vault-shared.yaml"
pods+=(vault-init-only vault-extras vault-shared)

for p in vault-create vault-init-only vault-extras vault-shared; do k create -f "$work/$p.yaml" >/dev/null; done
k apply --server-side -f "$work/vault-apply.yaml" >/dev/null
mkdir -p "$work/chart/templates"
printf 'apiVersion: v2\nname: shop-pods\nversion: 0.1.0\n' >"$work/chart/Chart.yaml"
cp "$work/vault-helm.yaml" "$work/chart/templates/pods.yaml"
helm_in install shop-pods "$work/chart" -n shop >/dev/null
helm3_install "$work/vault-helm3.yaml"

# and a Pod applied with the status annotation and an agent container already set, like one copied from another cluster
# the injector skips it, and the export must keep it as sent
pod vault-copied '    vault.hashicorp.com/agent-inject-status: injected' "" \
  "  - {name: vault-agent, image: $pod_image, command: [sleep, \"3600\"]}" >"$work/vault-copied.yaml"
k apply --server-side -f "$work/vault-copied.yaml" >/dev/null

# waiting for the agent to render the secret, which shows the injection is a working one
if k -n shop wait --for=condition=Ready pod/vault-create --timeout 3m >/dev/null 2>&1; then
  ok "vault-create is ready, the agent rendered its secret"
else
  fail "vault-create isnt ready, the agent didnt render its secret"
fi

# writing the evidence, for each Pod, the annotations, containers, mounts, volumes and spec fields each field manager owns
say "recording the field managers"
# kubectl leaves managedFields out unless asked, setdrift reads them the same way any client does
k -n shop get pods -o json --show-managed-fields >"$out/pods.json"
# each line is a Pod and a field manager, then what it owns, the status subresource left out
jq -r '
  def items($o; $prefix): [($o // {}) | keys[] | select(startswith($prefix)) | ltrimstr($prefix)];
  def keyed($o; $field): [items($o; "k:")[] | fromjson | .[$field]];
  .items[] | select(.metadata.name | startswith("vault-")) | .metadata.name as $pod | .metadata.managedFields[] | select(.subresource == null) |
    (.fieldsV1 // {}) as $f |
    [($f["f:spec"]["f:containers"], $f["f:spec"]["f:initContainers"]) // {} | to_entries[] | .value] as $cs |
    [$pod, "\(.manager) (\(.operation))",
     "annotations=\(items($f["f:metadata"]["f:annotations"]; "f:") | join(","))",
     "initContainers=\(keyed($f["f:spec"]["f:initContainers"]; "name") | join(","))",
     "containers=\(keyed($f["f:spec"]["f:containers"]; "name") | join(","))",
     "mounts=\([$cs[] | keyed(.["f:volumeMounts"]; "mountPath")[]] | unique | join(","))",
     "volumes=\(keyed($f["f:spec"]["f:volumes"]; "name") | join(","))",
     "spec=\(items($f["f:spec"]; "f:") | join(","))"] | join("\t")
' "$out/pods.json" >"$out/managers.txt"
# and what the injector and admission put in each Pod, to read next to it
jq -r '.items[] | select(.metadata.name | startswith("vault-")) | [.metadata.name,
  "annotations=\(.metadata.annotations | keys | join(","))",
  "initContainers=\([.spec.initContainers[]?.name] | join(","))",
  "containers=\([.spec.containers[].name] | join(","))",
  "mounts=\([(.spec.initContainers // [])[], .spec.containers[] | .name as $c | .volumeMounts[]? | "\($c):\(.name)@\(.mountPath)"] | join(","))",
  "volumes=\([.spec.volumes[]?.name] | join(","))",
  "shareProcessNamespace=\(.spec.shareProcessNamespace // "unset")"] | join("\t")' "$out/pods.json" >"$out/live.txt"
echo "   in $out/managers.txt"

# checking the injector injected, so the export check below means something
inj() { jq -r --arg p "$1" ".items[] | select(.metadata.name==\$p) | $2" "$out/pods.json"; }
for p in "${pods[@]}"; do
  if [[ $(inj "$p" '.metadata.annotations["vault.hashicorp.com/agent-inject-status"]') == injected ]] &&
    [[ $(inj "$p" '[.spec.initContainers[]?.name, .spec.containers[].name] | index("vault-agent-init") != null or index("vault-agent") != null') == true ]]; then
    ok "$p was injected"
  else
    fail "$p has no agent, the injector didnt inject it"
  fi
done
[[ $(inj vault-copied '[.spec.initContainers[]?.name] | index("vault-agent-init")') == null ]] || fail "vault-copied was injected, it shouldnt be"

say "exporting with $("$setdrift" version 2>/dev/null | head -1)"
"$setdrift" export --context "$context" -n shop --cluster-name inject -o "$out/export" --force=true \
  --snapshot-json "$out/snapshot.json" --snapshot "$out/snapshot.pb" >"$out/export.log" 2>&1 || {
  echo "the export failed, its log is in $out/export.log" >&2
  exit 1
}

say "checking each Pod's export"
dir=$out/export/clusters/inject/namespaces/shop/pod
injected_names='name: vault-agent-init|name: vault-agent$|name: home-init|name: home-sidecar|name: vault-secrets-custom-|name: vault-agent-cache|agent-inject-status|shareProcessNamespace'
for p in "${pods[@]}"; do
  file=$dir/$p.yaml
  if [[ ! -f $file ]]; then
    fail "$p has no export at $file"
    continue
  fi
  left=$(grep -Eo "$injected_names" "$file" | sort -u | tr '\n' ' ' || true)
  if [[ -z $left ]]; then ok "$p export has no injection"; else fail "$p export still has $left"; fi
  for keep in SHOP_MODE "acme.example/owner" "app: $p" "vault.hashicorp.com/agent-inject: \"true\"" "vault.hashicorp.com/role: shop" \
    "vault.hashicorp.com/agent-inject-secret-config"; do
    grep -q "$keep" "$file" || fail "$p export lost $keep"
  done
  case $p in
    vault-shared)
      # the reader's own mount stays, the mount the injector gave app and the volume go, the injector adds the volume again
      if [[ $(grep -c 'mountPath: /vault/secrets' "$file") == 1 ]] && ! grep -q 'emptyDir' "$file"; then
        ok "$p kept the reader's own secrets mount and left out the injector's volume"
      else
        fail "$p lost the reader's own secrets mount, or kept the injector's mount or volume"
      fi
      ;;
    vault-extras)
      grep -q 'name: migrate' "$file" || fail "$p export lost its own init container"
      grep -q 'secret-volume-path-tls: /etc/shop' "$file" || fail "$p export lost its secret-volume-path-tls annotation"
      ! grep -q 'vault-secrets' "$file" || fail "$p export kept a secrets volume or mount"
      ;;
    *) ! grep -q 'vault-secrets' "$file" || fail "$p export kept a secrets volume or mount" ;;
  esac
  msg=$(jq -r --arg p "$p" '.resources[] | select(.kind=="Pod" and .name==$p) | .findings[]? | select(.code=="VAULT_AGENT_REMOVED") | "\(.severity) \(.message)"' "$out/snapshot.json")
  if [[ $msg == SEVERITY_INFO* ]]; then ok "$p has VAULT_AGENT_REMOVED: ${msg#SEVERITY_INFO }"; else fail "$p has no info VAULT_AGENT_REMOVED finding"; fi
done
# the copied Pod keeps its agent container and status annotation, both sent by the user
if grep -q 'name: vault-agent$' "$dir/vault-copied.yaml" && grep -q 'agent-inject-status: injected' "$dir/vault-copied.yaml"; then
  ok "vault-copied kept the agent container and status annotation it was sent with"
else
  fail "vault-copied lost what it was sent with"
fi

say "creating the exported Pods again"
# shape gives a Pod's containers, mounts and volumes by name, the generated kube-api-access volume left out
# shellcheck disable=SC2016 # a jq program, its $c is jq's
shape='[.metadata.annotations["vault.hashicorp.com/agent-inject-status"],
  ([(.spec.initContainers // [])[], .spec.containers[] | .name as $c | "\($c)", (.volumeMounts[]? | select(.name | startswith("kube-api-access") | not) | "\($c):\(.name)@\(.mountPath)")]),
  [.spec.volumes[]?.name | select(startswith("kube-api-access") | not)], .spec.shareProcessNamespace] | tojson'
k -n shop delete pod "${pods[@]}" --wait >/dev/null
for p in "${pods[@]}"; do k apply --server-side -f "$dir/$p.yaml" >/dev/null; done
k -n shop get pods -o json >"$out/again.json"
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
