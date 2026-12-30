#!/usr/bin/env bash
# checks what ExternalDNS and Config Connector leave on their objects and what export, provenance and restore do with them, against the real controllers on a one-node kind cluster, for free
# ExternalDNS runs from its official chart with the in-memory provider, so it writes records nowhere, and with its crd registry, so its ownership records are objects in the cluster
# Config Connector runs from its operator bundle in cluster mode with a key made up for the run, for an account that doesnt exist and a token address on the pod's own loopback,
# so every call it makes to Google Cloud fails inside the pod, its webhook and controller still act on each object
# a NetworkPolicy also blocks egress from cnrm-system to anything outside the cluster, it allows only cluster addresses (DNS, Services, pods) and the API server,
# kindnet enforces it, and a probe shows it's blocked before Config Connector starts, so Config Connector's pods cant reach Google Cloud even if the token step changed
# the operator in configconnector-operator-system and ExternalDNS arent under the policy, neither calls a cloud, ExternalDNS's in-memory provider writes nowhere
# it creates a DNSEndpoint, a Service with ExternalDNS's hostname annotation, and Config Connector DNS and Artifact Registry objects three ways (kubectl create, kubectl apply --server-side
# and helm install), plus a zone applied with the finalizers Config Connector puts on a resource it has reconciled, like one copied from a GKE cluster, exports the cluster with setdrift
# and checks each export, then follows the RESTORE.md cloud resources step with the same cluster as source and target, and creates the DNSEndpoint again from its export
# it also writes, for each object, the fields each field manager owns, the evidence managedfields.go relies on
#
#   kind-dns-operators.sh                                  create, install, export, check, delete
#   HELM3=/path/to/helm3 kind-dns-operators.sh             also installs the objects with Helm 3, which writes with Update, not Helm 4's Apply
#   SETDRIFT=/path/to/setdrift kind-dns-operators.sh       export with another build, like one from main, instead of building this checkout
#
# the cluster is deleted however the run ends, KEEP=1 leaves it up, and the evidence is kept in $OUT (default ~/.cache/setdrift-e2e/kind-dns-operators-<time>)
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
run=$(date -u +%m%d%H%M%S)
name=sd-dnsops-$run
context=kind-$name
work=$(mktemp -d)
out=${OUT:-$HOME/.cache/setdrift-e2e/kind-dns-operators-$run}
export KUBECONFIG=$work/kubeconfig

# the pinned ExternalDNS chart and Config Connector operator bundle, each with the digest of the file at its version, neither publishes a sum
externaldns_chart_pin=1.24.0
externaldns_chart_version=${EXTERNALDNS_CHART_VERSION:-$externaldns_chart_pin}
externaldns_chart_sha256=ebd3e13e32fca4aabf9d07090cca8c4bf4f73bcc89e5254e5650388bdac2e34a
kcc_pin=1.163.0
kcc_version=${KCC_VERSION:-$kcc_pin}
kcc_bundle_sha256=5b8c638286643426c3df8a8e15ed8543acb7c83fd40d7a43e7054da92319b811
pod_image=public.ecr.aws/docker/library/busybox:1.36
domain=shop.acme.example
project=acme-shop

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
# hows lists the ways the objects are made, and helm3_install adds Helm 3 when HELM3 is set, its defined in inject-helm3.sh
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

say "downloading ExternalDNS chart $externaldns_chart_version and Config Connector $kcc_version"
helm_in pull external-dns --repo https://kubernetes-sigs.github.io/external-dns/ --version "$externaldns_chart_version" -d "$work" >/dev/null
curl -fsSL -o "$work/kcc.tgz" "https://storage.googleapis.com/configconnector-operator/$kcc_version/release-bundle.tar.gz"
# each file at its pinned version is checked against its digest, a version set by hand has no digest to check, so only that file is skipped
sums=()
if [[ $externaldns_chart_version == "$externaldns_chart_pin" ]]; then
  sums+=("$externaldns_chart_sha256  external-dns-$externaldns_chart_version.tgz")
else
  echo "   not checking the ExternalDNS chart, $externaldns_chart_version isnt the pinned $externaldns_chart_pin"
fi
if [[ $kcc_version == "$kcc_pin" ]]; then
  sums+=("$kcc_bundle_sha256  kcc.tgz")
else
  echo "   not checking the Config Connector bundle, $kcc_version isnt the pinned $kcc_pin"
fi
if ((${#sums[@]} > 0)); then
  (cd "$work" && shasum -a 256 -c <(printf '%s\n' "${sums[@]}") >/dev/null)
fi
mkdir -p "$work/kcc"
tar xzf "$work/kcc.tgz" -C "$work/kcc"

say "creating $name"
kind create cluster --name "$name" --wait 180s >/dev/null

say "installing Config Connector $kcc_version"
k apply -f "$work/kcc/operator-system/configconnector-operator.yaml" >/dev/null
k -n configconnector-operator-system rollout status sts/configconnector-operator --timeout 4m >/dev/null
# the key, made up for the run, for an account that doesnt exist, its token address is the pod's own loopback, so a token is never asked for outside the pod
# the controller needs credentials to start, it reads them only when it calls Google Cloud
k create namespace cnrm-system >/dev/null
say "blocking egress from cnrm-system"
# Config Connector's pods may reach the API server and anything in the cluster, nothing outside it
# kindnet enforces NetworkPolicy, and the probe below shows it does before Config Connector starts
node_ip=$(k get node -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
k apply -f - >/dev/null <<EOF
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: no-egress, namespace: cnrm-system}
spec:
  podSelector: {}
  policyTypes: [Egress]
  egress:
  - to: [{ipBlock: {cidr: 10.0.0.0/8}}]
  - to: [{ipBlock: {cidr: $node_ip/32}}]
    ports: [{port: 6443, protocol: TCP}]
EOF
# a probe waits until the policy engine has seen its address, then connects to Google Cloud's DNS API, the one the zones and record sets call,
# in cnrm-system it must be blocked, and in a namespace with no policy it must connect, which shows the block is the policy's
probe() {
  k -n "$1" run egress-probe --image="$pod_image" --restart=Never --command -- \
    sh -c 'sleep 10; nc -w 5 -z dns.googleapis.com 443 && echo open || echo blocked' >/dev/null
  k -n "$1" wait --for=jsonpath='{.status.phase}'=Succeeded pod/egress-probe --timeout 2m >/dev/null
  k -n "$1" logs egress-probe
  k -n "$1" delete pod egress-probe --wait >/dev/null
}
k create namespace egress-control >/dev/null
if [[ $(probe cnrm-system) == blocked && $(probe egress-control) == open ]]; then
  ok "egress from cnrm-system is blocked"
else
  echo "egress from cnrm-system isnt shown blocked, stopping before Config Connector starts" >&2
  exit 1
fi
k delete namespace egress-control --wait >/dev/null
openssl genrsa -out "$work/fake.pem" 2048 2>/dev/null
jq -n --rawfile key "$work/fake.pem" --arg p "$project" \
  '{type: "service_account", project_id: $p, private_key_id: "kind", private_key: $key, client_email: "kcc@\($p).iam.gserviceaccount.com", client_id: "1", token_uri: "http://127.0.0.1:1/token"}' >"$work/key.json"
k -n cnrm-system create secret generic gsa-key --from-file=key.json="$work/key.json" >/dev/null
rm -f "$work/fake.pem" "$work/key.json"
# the webhook is OOM killed at its default 128Mi on kind, so its limit is raised the way Config Connector's docs say
k apply -f - >/dev/null <<EOF
apiVersion: customize.core.cnrm.cloud.google.com/v1beta1
kind: ControllerResource
metadata: {name: cnrm-webhook-manager}
spec:
  replicas: 1
  containers:
  - name: webhook
    resources: {limits: {memory: 512Mi}, requests: {memory: 128Mi}}
---
apiVersion: core.cnrm.cloud.google.com/v1beta1
kind: ConfigConnector
metadata: {name: configconnector.core.cnrm.cloud.google.com}
spec: {mode: cluster, credentialSecretName: gsa-key}
EOF
for _ in $(seq 60); do
  k -n cnrm-system get sts/cnrm-controller-manager deploy/cnrm-webhook-manager >/dev/null 2>&1 && break
  sleep 5
done
k -n cnrm-system rollout status deploy/cnrm-webhook-manager --timeout 5m >/dev/null
k -n cnrm-system rollout status sts/cnrm-controller-manager --timeout 5m >/dev/null
k -n cnrm-system get pods -o json | jq -r '[.items[].spec.containers[].image] | unique | join(" ")' >"$out/images.txt"

say "installing ExternalDNS chart $externaldns_chart_version"
cat >"$work/externaldns.yaml" <<EOF
provider: {name: inmemory}
sources: [service, crd]
registry: crd
txtOwnerId: shop-kind
domainFilters: [$domain]
policy: sync
interval: 10s
extraArgs: [--inmemory-zone=$domain]
EOF
helm_in install external-dns "$work/external-dns-$externaldns_chart_version.tgz" -n external-dns --create-namespace -f "$work/externaldns.yaml" --wait --timeout 4m >/dev/null
k -n external-dns get deploy external-dns -o jsonpath='{.spec.template.spec.containers[0].image}' >>"$out/images.txt"
echo "   images: $(cat "$out/images.txt")"

say "creating the shop objects"
k create namespace shop >/dev/null
k annotate namespace shop "cnrm.cloud.google.com/project-id=$project" >/dev/null

# zone writes a DNSManagedZone, its name, and extra metadata as YAML lines
zone() {
  cat <<EOF
apiVersion: dns.cnrm.cloud.google.com/v1beta1
kind: DNSManagedZone
metadata:
  name: $1
  namespace: shop
  annotations:
    acme.example/owner: shop
${2:-}
spec:
  dnsName: $1.$domain.
  visibility: public
EOF
}
# record writes a DNSRecordSet in the zone shop-create
record() {
  cat <<EOF
apiVersion: dns.cnrm.cloud.google.com/v1beta1
kind: DNSRecordSet
metadata:
  name: $1
  namespace: shop
spec:
  name: $1.shop-create.$domain.
  type: A
  ttl: 300
  managedZoneRef: {name: shop-create}
  rrdatas: [203.0.113.10]
EOF
}
# repository writes an ArtifactRegistryRepository
repository() {
  cat <<EOF
apiVersion: artifactregistry.cnrm.cloud.google.com/v1beta1
kind: ArtifactRegistryRepository
metadata:
  name: $1
  namespace: shop
spec:
  format: DOCKER
  location: us-central1
EOF
}

# the Config Connector objects, a zone, a record set and a repository made each way, and a zone copied with the finalizers of a reconciled one
objs=()
for how in "${hows[@]}"; do
  {
    zone "shop-$how"
    echo ---
    record "www-$how"
    echo ---
    repository "images-$how"
  } >"$work/kcc-$how.yaml"
  objs+=("dnsmanagedzone/shop-$how" "dnsrecordset/www-$how" "artifactregistryrepository/images-$how")
done
k create -f "$work/kcc-create.yaml" >/dev/null
k apply --server-side -f "$work/kcc-apply.yaml" >/dev/null
mkdir -p "$work/chart/templates"
printf 'apiVersion: v2\nname: shop-cloud\nversion: 0.1.0\n' >"$work/chart/Chart.yaml"
cp "$work/kcc-helm.yaml" "$work/chart/templates/objects.yaml"
helm_in install shop-cloud "$work/chart" -n shop >/dev/null
helm3_install "$work/kcc-helm3.yaml"
zone shop-copied "  finalizers: [cnrm.cloud.google.com/finalizer, cnrm.cloud.google.com/deletion-defender]" >"$work/kcc-copied.yaml"
k apply --server-side -f "$work/kcc-copied.yaml" >/dev/null
objs+=(dnsmanagedzone/shop-copied)

# the ExternalDNS sources, a DNSEndpoint and a Service with its hostname annotation, ExternalDNS 0.24 reads external-dns.kubernetes.io/ annotations
k apply --server-side -f - >/dev/null <<EOF
apiVersion: externaldns.k8s.io/v1alpha1
kind: DNSEndpoint
metadata:
  name: checkout
  namespace: shop
  annotations:
    acme.example/owner: shop
spec:
  endpoints:
  - dnsName: checkout.$domain
    recordType: A
    targets: [203.0.113.20]
---
apiVersion: v1
kind: Service
metadata:
  name: storefront
  namespace: shop
  annotations:
    external-dns.kubernetes.io/hostname: storefront.$domain
spec:
  type: NodePort
  selector: {app: storefront}
  ports: [{port: 80}]
EOF
k -n shop run storefront --image "$pod_image" -l app=storefront -- sleep 3600 >/dev/null

# waiting for Config Connector to try each object, its Ready condition says why it failed, and for ExternalDNS to own both records
# shellcheck disable=SC2016 # a jq program, its $x are jq's
tried='[.items[] | select(.status.observedGeneration != null)] | length'
for _ in $(seq 60); do
  [[ $(k -n shop get dnsmanagedzones,dnsrecordsets,artifactregistryrepositories -o json | jq "$tried") == "${#objs[@]}" &&
    $(k -n external-dns get dnsrecords -o name | wc -l | tr -d ' ') == 2 ]] && break
  sleep 3
done

say "recording the field managers"
k -n shop get dnsmanagedzones,dnsrecordsets,artifactregistryrepositories,dnsendpoints,services -o json --show-managed-fields >"$out/shop.json"
k -n external-dns get dnsrecords -o json --show-managed-fields >"$out/dnsrecords.json"
k get configconnector,controllerresource -o json --show-managed-fields >"$out/kcc-install.json"
k get mutatingwebhookconfigurations,validatingwebhookconfigurations -l cnrm.cloud.google.com/system=true -o json --show-managed-fields >"$out/kcc-webhooks.json"
for f in shop dnsrecords kcc-install kcc-webhooks; do
  jq -r '
    def items($o; $prefix): [($o // {}) | keys[] | select(startswith($prefix)) | ltrimstr($prefix)];
    .items[] | "\(.kind)/\(.metadata.name)" as $obj | .metadata.managedFields[] |
      (.fieldsV1 // {}) as $f |
      [$obj, "\(.manager) (\(.operation)\(if .subresource then " \(.subresource)" else "" end))",
       "annotations=\(items($f["f:metadata"]["f:annotations"]; "f:") | join(","))",
       "labels=\(items($f["f:metadata"]["f:labels"]; "f:") | join(","))",
       "finalizers=\(items($f["f:metadata"]["f:finalizers"]; "v:") | join(","))",
       "spec=\(items($f["f:spec"]; "f:") | join(","))",
       "status=\(items($f["f:status"]; "f:") | join(","))"] | join("\t")
  ' "$out/$f.json"
done >"$out/managers.txt"
echo "   in $out/managers.txt"

# obj takes a kind/name and a jq filter and runs it on the live object
obj() { jq -r --arg o "$1" ".items[] | select(\"\(.kind | ascii_downcase)/\(.metadata.name)\" == \$o) | $2" "$out/shop.json"; }

say "checking what Config Connector wrote"
for o in "${objs[@]}"; do
  # checking it tried the object and failed calling Google Cloud, so the checks below are of a controller that acted on it
  reason=$(obj "$o" '.status.conditions[0].reason // ""')
  case $reason in
    UpdateFailed | DependencyNotReady) ok "$o was reconciled and failed without a cloud, $reason" ;;
    *) fail "$o has Ready reason \"$reason\", Config Connector didnt try it" ;;
  esac
  # the controller writes only status, through the status subresource
  # shellcheck disable=SC2016 # a jq program, its $x are jq's
  writes=$(obj "$o" '[.metadata.managedFields[] | select(.manager == "cnrm-controller-manager") | "\(.subresource // "main"):\(.fieldsV1 | keys | join(","))"] | join(" ")')
  [[ $writes == "status:f:status" ]] || fail "$o: cnrm-controller-manager writes $writes, not status alone"
  # the webhook fills in the project from the Namespace, and the policies, the same for every object
  got=$(obj "$o" '[.metadata.annotations["cnrm.cloud.google.com/project-id"], .metadata.annotations["cnrm.cloud.google.com/state-into-spec"], .metadata.annotations["cnrm.cloud.google.com/management-conflict-prevention-policy"]] | join(",")')
  [[ $got == "$project,absent,none" ]] || fail "$o has Config Connector annotations $got, want $project,absent,none"
done

say "checking what ExternalDNS wrote"
# ExternalDNS writes the DNSEndpoint's observed generation through the status subresource and nothing else
# shellcheck disable=SC2016 # a jq program, its $x are jq's
writes=$(obj dnsendpoint/checkout '[.metadata.managedFields[] | select(.manager == "ExternalDNS") | "\(.subresource // "main"):\(.fieldsV1 | keys | join(","))"] | join(" ")')
if [[ $writes == "status:f:status" ]]; then ok "ExternalDNS writes only the DNSEndpoint's status"; else fail "ExternalDNS writes $writes on the DNSEndpoint"; fi
# nothing on the Service is ExternalDNS'
[[ $(obj service/storefront '[.metadata.managedFields[] | select(.manager == "ExternalDNS")] | length') == 0 ]] || fail "ExternalDNS writes the Service"
# its crd registry records, one per record it owns, made and written by ExternalDNS alone
for d in checkout storefront; do
  rec=$(jq -r --arg d "$d.$domain" '.items[] | select(.spec.endpoint.dnsName == $d) | "\(.metadata.labels["externaldns.k8s.io/owner"]) \([.metadata.managedFields[].manager] | unique | join(","))"' "$out/dnsrecords.json")
  if [[ $rec == "shop-kind ExternalDNS" ]]; then ok "ExternalDNS owns $d.$domain in a DNSRecord it alone writes"; else fail "the DNSRecord of $d.$domain is \"$rec\""; fi
done

say "exporting with $("$setdrift" version 2>/dev/null | head -1)"
"$setdrift" export --context "$context" --cluster-name dnsops -o "$out/export" --force=true \
  --snapshot-json "$out/snapshot.json" --snapshot "$out/snapshot.pb" >"$out/export.log" 2>&1 || {
  echo "the export failed, its log is in $out/export.log" >&2
  exit 1
}
dir=$out/export/clusters/dnsops

say "checking each export"
# held takes a kind/name and gives its file under cloud-resources/
held() { echo "$dir/cloud-resources/namespaces/shop/${1%%/*}.$(obj "$1" '.apiVersion | split("/")[0]')/${1#*/}.yaml"; }
for o in "${objs[@]}"; do
  file=$(held "$o")
  if [[ ! -f $file ]]; then
    fail "$o isnt in cloud-resources/ at $file"
    continue
  fi
  got=$(k create --dry-run=client -o json -f "$file")
  # the object's annotations as they were on the cluster, Config Connector's and Helm's included, its spec as sent, and no status or finalizers
  [[ $(jq -c .metadata.annotations <<<"$got") == "$(obj "$o" '.metadata.annotations | tojson')" ]] || fail "$o export annotations are $(jq -c .metadata.annotations <<<"$got")"
  [[ $(jq -c .spec <<<"$got") == "$(obj "$o" '.spec | tojson')" ]] || fail "$o export spec is $(jq -c .spec <<<"$got")"
  if [[ $(jq -c '[.status, .metadata.finalizers] | map(select(. != null))' <<<"$got") == "[]" ]]; then
    ok "$o export keeps its annotations and spec, without status or finalizers"
  else
    fail "$o export has $(jq -c '{status, finalizers: .metadata.finalizers}' <<<"$got")"
  fi
done
# Config Connector's own install isnt a cloud resource, its exported with the rest and without its operator's finalizer
for f in configconnector.core.cnrm.cloud.google.com/configconnector.core.cnrm.cloud.google.com controllerresource.customize.core.cnrm.cloud.google.com/cnrm-webhook-manager; do
  if [[ -f $dir/cluster-scoped/$f.yaml && ! -e $dir/cloud-resources/cluster-scoped/$f.yaml ]]; then
    ok "${f#*/} is exported with the rest, not as a cloud resource"
  else
    fail "${f#*/} isnt in cluster-scoped/, or is in cloud-resources/"
  fi
  [[ ! -f $dir/cluster-scoped/$f.yaml ]] || ! grep -q finalizer "$dir/cluster-scoped/$f.yaml" || fail "${f#*/} export keeps a finalizer"
done
if grep -q 'ConfigConnector configconnector' "$dir/RESTORE.md"; then fail "RESTORE.md moves ConfigConnector as a cloud resource"; fi
# the DNSEndpoint and the Service are exported with the rest, as they were sent
for f in dnsendpoint.externaldns.k8s.io/checkout service/storefront; do
  file=$dir/namespaces/shop/$f.yaml
  [[ -f $file ]] || {
    fail "$f has no export"
    continue
  }
  ! grep -q '^status:' "$file" || fail "$f export has a status"
done
grep -q "external-dns.kubernetes.io/hostname: storefront.$domain" "$dir/namespaces/shop/service/storefront.yaml" || fail "the Service export lost its hostname annotation"
grep -q "203.0.113.20" "$dir/namespaces/shop/dnsendpoint.externaldns.k8s.io/checkout.yaml" || fail "the DNSEndpoint export lost its target"
# the profile finds ExternalDNS by its image and its domain filter
edns=$(jq -r '[.components[] | select(.name == "external-dns") | .version] | join(",")' "$dir/cluster_profile/profile.json")
if [[ $edns == v* ]]; then ok "the profile finds ExternalDNS $edns"; else fail "the profile doesnt find ExternalDNS"; fi
[[ $(jq -r '.dns.managed_domains // [] | join(",")' "$dir/cluster_profile/profile.json") == "$domain" ]] || fail "the profile's managed domains arent $domain"

# the provenance export gives the objects the controllers write themselves, recorded for the owner, not checked
jq -r '.resources[] | select(.kind == "DNSRecord" or (.name | test("cnrm"))) | [.kind, (.namespace // ""), .name, .provenance.source] | join("\t")' "$out/snapshot.json" >"$out/provenance.txt"
say "provenance of what the controllers wrote themselves"
echo "   in $out/provenance.txt"

say "following RESTORE.md's cloud resources step, the cluster as source and target"
# each object's block sets the retain annotation on the source, deletes it there and applies the export on the target
SRC=$context DST=$context
export SRC DST
blocks=0
while IFS= read -r -d '' block; do
  [[ $block == *cnrm.cloud.google.com/deletion-policy* ]] || continue
  blocks=$((blocks + 1))
  (cd "$dir" && timeout 120 bash -euo pipefail -c "$block" >>"$out/restore.log" 2>&1) || fail "a RESTORE.md block failed, its output is in $out/restore.log"
done < <(awk '/^```sh$/ { inblock = 1; next } /^```$/ && inblock { inblock = 0; printf "%c", 0; next } inblock { print }' "$dir/RESTORE.md")
[[ $blocks == "${#objs[@]}" ]] || fail "RESTORE.md moves $blocks Config Connector objects, want ${#objs[@]}"
k -n shop get dnsmanagedzones,dnsrecordsets,artifactregistryrepositories -o json >"$out/again.json"
for o in "${objs[@]}"; do
  # checking the object is back, with the retain annotation gone, and Config Connector filled in the same annotations and tried it again
  again=$(jq -r --arg o "$o" '.items[] | select("\(.kind | ascii_downcase)/\(.metadata.name)" == $o) | [.metadata.annotations["cnrm.cloud.google.com/project-id"], .metadata.annotations["cnrm.cloud.google.com/deletion-policy"] // "-"] | join(",")' "$out/again.json")
  if [[ $again == "$project,-" ]]; then ok "$o is back from its export"; else fail "$o from its export is \"$again\""; fi
done

say "creating the DNSEndpoint again from its export"
k -n shop delete dnsendpoint checkout --wait >/dev/null
k apply --server-side -f "$dir/namespaces/shop/dnsendpoint.externaldns.k8s.io/checkout.yaml" >/dev/null
for _ in $(seq 30); do
  [[ $(k -n shop get dnsendpoint checkout -o jsonpath='{.status.observedGeneration}') == 1 ]] && break
  sleep 2
done
if [[ $(k -n shop get dnsendpoint checkout -o jsonpath='{.status.observedGeneration}') == 1 ]]; then ok "ExternalDNS read the DNSEndpoint from its export"; else fail "ExternalDNS didnt read the DNSEndpoint from its export"; fi

echo "evidence in $out"
if ((fails > 0)); then
  echo "$fails checks failed" >&2
  exit 1
fi
echo "all checks passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
