#!/usr/bin/env bash
# checks the removal of cloud identity injection against the real webhooks on a one-node kind cluster, for free
# it installs amazon-eks-pod-identity-webhook (IRSA, EKS Pod Identity and its workload identity socket) and the azure-workload-identity webhook,
# creates bare Pods three ways (kubectl create, kubectl apply --server-side and helm install), exports the namespace with setdrift,
# and checks each Pod's export has none of what a webhook added, keeps what the user set, and carries the finding
# it also writes, for each Pod, the fields each field manager owns, the evidence eksidentity.go and azureidentity.go rely on
#
#   inject-webhooks.sh                     create, install, export, check, delete
#   AZWI_VERSION=1.6.3 inject-webhooks.sh  the same against another chart version of the Azure webhook
#   HELM3=/path/to/helm3 inject-webhooks.sh  also installs the Pods with Helm 3, which writes with Update, not Helm 4's Apply
#
# the cluster is deleted however the run ends, KEEP=1 leaves it up, and the evidence is kept in $OUT (default ~/.cache/setdrift-e2e/inject-<time>)
# only placeholders are used, AWS account 000000000000 and zero GUIDs for Azure, the webhooks never call a cloud
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-inject-$run
context=kind-$name
work=$(mktemp -d)
out=${OUT:-$HOME/.cache/setdrift-e2e/inject-$run}
export KUBECONFIG=$work/kubeconfig

# the pinned versions, AKS runs v1.5.1 of the Azure webhook
cert_manager_version=${CERT_MANAGER_VERSION:-v1.22.0}
eks_webhook_image=${EKS_WEBHOOK_IMAGE:-public.ecr.aws/eks/amazon-eks-pod-identity-webhook:v0.6.20}
azwi_version=${AZWI_VERSION:-1.5.1}
pod_image=public.ecr.aws/docker/library/busybox:1.36

account=000000000000
client_id=00000000-0000-0000-0000-000000000001
tenant_id=00000000-0000-0000-0000-000000000000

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
say "building setdrift"
make -C "$root" -s build
setdrift=$root/bin/setdrift

say "creating $name"
kind create cluster --name "$name" --wait 180s >/dev/null

say "installing cert-manager $cert_manager_version"
helm_in install cert-manager cert-manager --repo https://charts.jetstack.io --version "$cert_manager_version" \
  -n cert-manager --create-namespace --set crds.enabled=true --wait --timeout 5m >/dev/null

say "installing azure-workload-identity $azwi_version"
helm_in install workload-identity-webhook workload-identity-webhook --repo https://azure.github.io/azure-workload-identity/charts \
  --version "$azwi_version" -n azure-workload-identity-system --create-namespace \
  --set azureTenantID=$tenant_id --set replicaCount=1 --wait --timeout 5m >/dev/null

say "installing amazon-eks-pod-identity-webhook ${eks_webhook_image##*:}"
# the deploy manifests of the webhook's repository, with the image pinned, failurePolicy Fail so a Pod is never created unmutated,
# a region and regional STS set the way EKS sets them, and the container credentials config EKS writes for Pod Identity associations
# catalog gets EKS Pod Identity, search gets it with the workload identity socket
k apply -f - >/dev/null <<EOF
apiVersion: v1
kind: ServiceAccount
metadata: {name: pod-identity-webhook, namespace: default}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: pod-identity-webhook}
rules:
- {apiGroups: [""], resources: [serviceaccounts], verbs: [get, watch, list]}
- {apiGroups: [""], resources: [configmaps], verbs: [get, watch, list]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: pod-identity-webhook}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: pod-identity-webhook}
subjects: [{kind: ServiceAccount, name: pod-identity-webhook, namespace: default}]
---
apiVersion: v1
kind: ConfigMap
metadata: {name: pod-identity-webhook-credentials, namespace: default}
data:
  config.json: |
    {"identities": [
      {"namespace": "shop", "serviceAccount": "catalog"},
      {"namespace": "shop", "serviceAccount": "search", "workloadIdentityEnabled": true}
    ]}
---
apiVersion: cert-manager.io/v1
kind: Issuer
metadata: {name: selfsigned, namespace: default}
spec: {selfSigned: {}}
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: pod-identity-webhook, namespace: default}
spec:
  secretName: pod-identity-webhook-cert
  commonName: pod-identity-webhook.default.svc
  dnsNames: [pod-identity-webhook, pod-identity-webhook.default, pod-identity-webhook.default.svc]
  isCA: true
  issuerRef: {name: selfsigned, kind: Issuer}
---
apiVersion: v1
kind: Service
metadata: {name: pod-identity-webhook, namespace: default}
spec:
  ports: [{port: 443, targetPort: 443}]
  selector: {app: pod-identity-webhook}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: pod-identity-webhook, namespace: default}
spec:
  replicas: 1
  selector: {matchLabels: {app: pod-identity-webhook}}
  template:
    metadata:
      labels: {app: pod-identity-webhook, eks.amazonaws.com/skip-pod-identity-webhook: "true"}
    spec:
      serviceAccountName: pod-identity-webhook
      containers:
      - name: pod-identity-webhook
        image: $eks_webhook_image
        command:
        - /webhook
        - --in-cluster=false
        - --namespace=default
        - --service-name=pod-identity-webhook
        - --annotation-prefix=eks.amazonaws.com
        - --token-audience=sts.amazonaws.com
        - --aws-default-region=us-east-2
        - --sts-regional-endpoint=true
        - --watch-container-credentials-config=/etc/webhook/config/config.json
        - --logtostderr
        volumeMounts:
        - {name: cert, mountPath: /etc/webhook/certs, readOnly: true}
        - {name: config, mountPath: /etc/webhook/config, readOnly: true}
      volumes:
      - {name: cert, secret: {secretName: pod-identity-webhook-cert}}
      - {name: config, configMap: {name: pod-identity-webhook-credentials}}
---
apiVersion: admissionregistration.k8s.io/v1
kind: MutatingWebhookConfiguration
metadata:
  name: pod-identity-webhook
  annotations: {cert-manager.io/inject-ca-from: default/pod-identity-webhook}
webhooks:
- name: pod-identity-webhook.amazonaws.com
  failurePolicy: Fail
  clientConfig:
    service: {name: pod-identity-webhook, namespace: default, path: /mutate}
  objectSelector:
    matchExpressions: [{key: eks.amazonaws.com/skip-pod-identity-webhook, operator: DoesNotExist}]
  rules: [{operations: [CREATE], apiGroups: [""], apiVersions: [v1], resources: [pods]}]
  sideEffects: None
  admissionReviewVersions: [v1beta1]
EOF
k -n default rollout status deploy/pod-identity-webhook --timeout 3m >/dev/null
# waiting until cert-manager has put the CA into the webhook, a Pod created before then is refused
for _ in $(seq 60); do
  [[ -n $(k get mutatingwebhookconfiguration pod-identity-webhook -o jsonpath='{.webhooks[0].clientConfig.caBundle}') ]] && break
  sleep 2
done

say "creating the shop Pods"
k create namespace shop >/dev/null
k apply -f - >/dev/null <<EOF
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: shop
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::$account:role/shop-orders"}
---
apiVersion: v1
kind: ServiceAccount
metadata: {name: catalog, namespace: shop}
---
apiVersion: v1
kind: ServiceAccount
metadata: {name: search, namespace: shop}
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: reports
  namespace: shop
  annotations: {azure.workload.identity/client-id: "$client_id"}
EOF

# pod writes a bare Pod: its name, ServiceAccount, the extra labels and annotations as YAML maps, and extra env as YAML list items
pod() {
  cat <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: shop
  labels: {app: $1${3:+, $3}}
  annotations: {acme.example/owner: shop${4:+, $4}}
spec:
  serviceAccountName: $2
  containers:
  - name: app
    image: $pod_image
    command: [sleep, "3600"]
    env:
    - {name: SHOP_MODE, value: live}
${5:-}
EOF
}
azure_label='azure.workload.identity/use: "true"'

# the Pods, each kind of injection made three ways
pods=()
for how in "${hows[@]}"; do
  pod "irsa-$how" orders >"$work/irsa-$how.yaml"
  pod "podid-$how" catalog >"$work/podid-$how.yaml"
  pod "azure-$how" reports "$azure_label" >"$work/azure-$how.yaml"
  pods+=("irsa-$how" "podid-$how" "azure-$how")
done
# and the extras by kubectl create, AWS_REGION set by hand, the workload identity socket, and the Azure proxy sidecar
pod irsa-region orders "" "" '    - {name: AWS_REGION, value: eu-west-1}' >"$work/irsa-region.yaml"
pod podid-socket search >"$work/podid-socket.yaml"
pod azure-proxy reports "$azure_label" 'azure.workload.identity/inject-proxy-sidecar: "true"' >"$work/azure-proxy.yaml"
pods+=(irsa-region podid-socket azure-proxy)

for p in irsa-create podid-create azure-create irsa-region podid-socket azure-proxy; do k create -f "$work/$p.yaml" >/dev/null; done
# and one Azure Pod by generateName, the webhook sees no name yet, which from v1.6 changes the name of the token volume
pod azure-gen reports "$azure_label" | sed 's/^  name: azure-gen$/  generateName: azure-gen-/' >"$work/azure-gen.yaml"
generated=$(k create -f "$work/azure-gen.yaml" -o jsonpath='{.metadata.name}')
pods+=("$generated")
for p in irsa-apply podid-apply azure-apply; do k apply --server-side -f "$work/$p.yaml" >/dev/null; done
mkdir -p "$work/chart/templates"
printf 'apiVersion: v2\nname: shop-pods\nversion: 0.1.0\n' >"$work/chart/Chart.yaml"
cat "$work/irsa-helm.yaml" <(echo ---) "$work/podid-helm.yaml" <(echo ---) "$work/azure-helm.yaml" >"$work/chart/templates/pods.yaml"
helm_in install shop-pods "$work/chart" -n shop >/dev/null
helm3_install "$work/irsa-helm3.yaml" "$work/podid-helm3.yaml" "$work/azure-helm3.yaml"

# writing the evidence, for each Pod, the env vars, volumes, mounts, containers and labels each field manager owns
say "recording the field managers"
# kubectl leaves managedFields out unless asked, setdrift reads them the same way any client does
k -n shop get pods -o json --show-managed-fields >"$out/pods.json"
# each line is a Pod and a field manager, then what it owns, the status subresource left out
jq -r '
  def items($o; $prefix): [($o // {}) | keys[] | select(startswith($prefix)) | ltrimstr($prefix)];
  def keyed($o; $field): [items($o; "k:")[] | fromjson | .[$field]];
  .items[] | .metadata.name as $pod | .metadata.managedFields[] | select(.subresource == null) |
    (.fieldsV1 // {}) as $f |
    [($f["f:spec"]["f:containers"], $f["f:spec"]["f:initContainers"]) // {} | to_entries[] | .value] as $cs |
    [$pod, "\(.manager) (\(.operation))",
     "labels=\(items($f["f:metadata"]["f:labels"]; "f:") | join(","))",
     "containers=\([($f["f:spec"]["f:containers"], $f["f:spec"]["f:initContainers"]) | keyed(.; "name")[]] | join(","))",
     "env=\([$cs[] | keyed(.["f:env"]; "name")[]] | unique | join(","))",
     "mounts=\([$cs[] | keyed(.["f:volumeMounts"]; "mountPath")[]] | unique | join(","))",
     "volumes=\(keyed($f["f:spec"]["f:volumes"]; "name") | join(","))"] | join("\t")
' "$out/pods.json" >"$out/managers.txt"
# and what the webhooks and admission put in each Pod, to read next to it
jq -r '.items[] | [.metadata.name, "labels=\(.metadata.labels | keys | join(","))",
  "containers=\([.spec.initContainers[]?.name, .spec.containers[].name] | join(","))",
  "env=\([.spec.containers[] | select(.name == "app") | .env[]?.name] | join(","))",
  "volumes=\([.spec.volumes[]?.name] | join(","))"] | join("\t")' "$out/pods.json" >"$out/live.txt"
echo "   in $out/managers.txt"

# checking the webhooks injected, so the export check below means something
inj() { jq -r --arg p "$1" ".items[] | select(.metadata.name==\$p) | $2" "$out/pods.json"; }
for p in "${pods[@]}"; do
  case $p in
    irsa-*) want=AWS_ROLE_ARN ;;
    podid-*) want=AWS_CONTAINER_CREDENTIALS_FULL_URI ;;
    azure-*) want=AZURE_FEDERATED_TOKEN_FILE ;;
  esac
  if [[ $(inj "$p" '[.spec.containers[] | select(.name=="app") | .env[].name] | index("'"$want"'") != null') == true ]]; then
    ok "$p was injected with $want"
  else
    fail "$p has no $want, the webhook didnt inject it"
  fi
done

say "exporting"
"$setdrift" export --context "$context" -n shop --cluster-name inject -o "$out/export" --force=true \
  --snapshot-json "$out/snapshot.json" --snapshot "$out/snapshot.pb" >"$out/export.log" 2>&1 || {
  echo "the export failed, its log is in $out/export.log" >&2
  exit 1
}

say "checking each Pod's export"
injected_env='AWS_ROLE_ARN|AWS_WEB_IDENTITY_TOKEN_FILE|AWS_CONTAINER_CREDENTIALS_FULL_URI|AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE|AWS_STS_REGIONAL_ENDPOINTS|AWS_DEFAULT_REGION|SPIFFE_ENDPOINT_SOCKET|AZURE_CLIENT_ID|AZURE_TENANT_ID|AZURE_FEDERATED_TOKEN_FILE|AZURE_AUTHORITY_HOST'
injected_names='aws-iam-token|eks-pod-identity-token|eks-workload-identity-socket|azure-identity-token|azure-workload-identity-reserved-|azwi-proxy|eks.amazonaws.com/pod-identity'
for p in "${pods[@]}"; do
  file=$out/export/clusters/inject/namespaces/shop/pod/$p.yaml
  if [[ ! -f $file ]]; then
    fail "$p has no export at $file"
    continue
  fi
  left=$(grep -Eo "$injected_env|$injected_names" "$file" | sort -u | tr '\n' ' ' || true)
  if [[ -z $left ]]; then ok "$p export has no injection"; else fail "$p export still has $left"; fi
  app=$p
  [[ $p != "$generated" ]] || app=azure-gen
  for keep in SHOP_MODE "acme.example/owner" "app: $app"; do
    grep -q "$keep" "$file" || fail "$p export lost $keep"
  done
  case $p in
    irsa-region)
      if grep -q 'value: eu-west-1' "$file"; then ok "$p kept the AWS_REGION the user set"; else fail "$p lost the AWS_REGION the user set"; fi
      ;;
    irsa-* | podid-*) ! grep -q AWS_REGION "$file" || fail "$p export kept the AWS_REGION the webhook added" ;;
    azure-*) grep -q 'azure.workload.identity/use' "$file" || fail "$p export lost its azure.workload.identity/use label" ;;
  esac
  case $p in
    azure-*) code=AZURE_IDENTITY_REMOVED ;;
    *) code=EKS_IDENTITY_REMOVED ;;
  esac
  msg=$(jq -r --arg p "$p" --arg c "$code" '.resources[] | select(.kind=="Pod" and .name==$p) | .findings[]? | select(.code==$c) | "\(.severity) \(.message)"' "$out/snapshot.json")
  if [[ $msg == SEVERITY_INFO* ]]; then ok "$p has $code: ${msg#SEVERITY_INFO }"; else fail "$p has no info $code finding"; fi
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
