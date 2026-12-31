#!/usr/bin/env bash
# holds the steps of a Guarded install (topology=split) e2e on a cloud cluster, sourced by aks.sh, gke.sh or split-cloud.sh once the cluster is up
# it installs the agent and gatekeeper built from this checkout, each by digest from a registry of the run's own (split-images.sh), from the chart in this checkout,
# the three that ship together at the tag, against a stand-in ingest in the cluster,
# and checks what kind can't: that the gatekeeper accepts the collector's token by the keys the cloud's API server publishes at /openid/v1/jwks,
# that the cloud's CNI matches the policies as written (the API server by its Service address and by its endpoints, the gatekeeper's two ports,
# DNS and the stand-in ingest blocked for the collector), a forged submit and a lockdown, and that the collector still reads the cluster
# after a control plane upgrade, with the API server's addresses the chart read at install
#
# the caller sets context to the kubeconfig context and distribution to eks, aks or gke, and for the upgrade
# account, rg and name (aks), project, zone and name (gke), or E2E_CLUSTER (eks)
# the caller has also sourced cloud-run.sh for say, check and kc
# the stand-in ingest and the crafted pods run splittest, built here, copied into a busybox pod, so the run needs no registry
# SPLIT_ARCH is the architecture of the splittest pods, amd64 by default
# SPLIT_UPGRADE_TO names the Kubernetes minor the control plane goes to, empty skips the upgrade
# shellcheck disable=SC2154 # those are set by the caller
# shellcheck disable=SC2016 # the jq programs keep their own $ variables in single quotes

split_ns=setdrift
split_ins=setdrift-ingest
split_release=acme
split_gk=$split_release-gatekeeper
# SPLIT_ARCH is the architecture the splittest pods run on, amd64 unless set
split_arch=${SPLIT_ARCH:-amd64}
split_busybox=mirror.gcr.io/library/busybox:1.37.0
# split_agent and split_gatekeeper, repository@digest, are set by split_images_push
# shellcheck source=split-images.sh
source "$(dirname "${BASH_SOURCE[0]}")/split-images.sh"
# steps_cleanup is called by the cleanup of the script that sourced this one, before the cluster is deleted, and deletes the run's registry
steps_cleanup() { split_images_cleanup; }

sk() { kubectl --context "$context" --request-timeout=60s "$@"; }
# split_own_cluster succeeds only when the context is this run's own e2e cluster: the cluster is named setdrift-e2e-<run>, never a fixture
# (setdrift-fixture, sd-aws-fixture-eks, sd-gcp-fixture-gke), and both the context and the kubeconfig cluster it points at name it
split_own_cluster() {
  local c entry
  if [ "$distribution" = eks ]; then c=${E2E_CLUSTER:-}; else c=${name:-}; fi
  entry=$(kubectl config view -o jsonpath="{.contexts[?(@.name==\"$context\")].context.cluster}" 2>/dev/null || true)
  [[ $c =~ ^setdrift-e2e-[a-z0-9-]+$ ]] || return 1
  case $c in *fixture*) return 1 ;; esac
  e2e_not_fixture "$context" || return 1
  case $context in "$c" | "$c-admin" | gke_*_"$c") ;; *) return 1 ;; esac
  case $entry in "$c" | *[/_]"$c") ;; *) return 1 ;; esac
}

split_until() {
  local left=$1
  shift
  until "$@" >/dev/null 2>&1; do
    left=$((left - 5))
    [ "$left" -gt 0 ] || return 1
    sleep 5
  done
}
# split_volumes prints the PersistentVolumes bound to a claim in the install's namespace
split_volumes() { sk get pv -o jsonpath="{range .items[?(@.spec.claimRef.namespace==\"$split_ns\")]}{.metadata.name}{\"\\n\"}{end}"; }
# split_remove uninstalls the install, deletes the test's own objects, its claim and both namespaces, with the footprint's leftovers checks
# between, and fails when a volume of its claim is still there after 5 minutes, or the volumes cant be read, a failed read is never read
# as none left; the namespaces are deleted and the cluster's leftovers checked whether or not the volumes went
split_remove() {
  local rc=0
  say "split: removing the install and its claim, so no disk outlives the cluster"
  helm --kube-context "$context" uninstall $split_release -n $split_ns --wait >/dev/null 2>&1 || true
  # the test's own objects in the release namespace go first, its policy for the stand-in and the crafted pods, so what's left is the uninstall's
  sk -n $split_ns delete networkpolicy gatekeeper-stand-in-ingest --ignore-not-found >/dev/null 2>&1 || true
  sk -n $split_ns delete pod -l e2e=crafted --ignore-not-found --wait=true >/dev/null 2>&1 || true
  ! declare -F footprint_leftovers >/dev/null || footprint_leftovers namespace "$split_ns"
  sk -n $split_ns delete pvc --all --wait=true >/dev/null 2>&1 || true
  split_until 300 e2e_none_left '' split_volumes || { say "split: a volume of the install's claim is still there, or the volumes couldn't be read"; rc=1; }
  # the namespaces go too, the enrollment Secret and the stand-in with them, then the leftovers check looks at the whole cluster
  sk delete namespace $split_ns $split_ins --ignore-not-found --timeout 180s >/dev/null 2>&1 || say "split: a namespace is still there"
  ! declare -F footprint_leftovers >/dev/null || footprint_leftovers cluster "$split_ns"
  return "$rc"
}
split_state() { sk get --raw "/api/v1/namespaces/$split_ins/services/http:ingest:8081/proxy/state" | jq -r "$1"; }
split_snapshots() { split_state '.snapshots | length'; }
split_more() { [ "$(split_snapshots)" -gt "$1" ]; }
split_collector() { sk -n $split_ns get pod -l app.kubernetes.io/name=setdrift-agent,e2e!=crafted -o name | head -1; }
split_gk_pod() { sk -n $split_ns get pod -l app.kubernetes.io/name=setdrift-gatekeeper -o name | head -1; }
split_gk_ready() { [ "$(sk -n $split_ns get deploy $split_gk -o jsonpath='{.status.readyReplicas}')" = 1 ]; }
split_gk_unready() { [ "$(sk -n $split_ns get deploy $split_gk -o jsonpath='{.status.conditions[?(@.type=="Available")].status}')" = False ]; }
split_running() {
  [ "$(sk -n $split_ns get deploy $split_release -o jsonpath='{.status.readyReplicas}')" = 1 ] &&
    grep -q '"msg":"started"' <<<"$(sk -n $split_ns logs "$(split_collector)")"
}
split_stopped() {
  sk -n $split_ns get pod -l app.kubernetes.io/name=setdrift-agent,e2e!=crafted -o json |
    jq -e --arg m "$1" '[.items[].status.containerStatuses[]? | (.lastState.terminated.message // "") + (.state.terminated.message // "")] | any(contains($m))'
}
# split_endpoints prints the API server's endpoint addresses, one per line, sorted
split_endpoints() { sk get endpointslice -n default kubernetes -o json | jq -r '[.endpoints[].addresses[]] | sort | .[]'; }
# split_policy_cidrs prints the API server addresses in the collector's policy, one per line, sorted
split_policy_cidrs() { sk -n $split_ns get networkpolicy $split_release -o json | jq -r '[.spec.egress[0].to[].ipBlock.cidr] | sort | .[]'; }
# split_covered takes a file of CIDRs and addresses, and tells if each address is in one of the CIDRs
split_covered() {
  python3 -I -c 'import ipaddress,sys
nets=[ipaddress.ip_network(l.strip()) for l in open(sys.argv[1]) if l.strip()]
sys.exit(0 if all(any(ipaddress.ip_address(a) in n for n in nets) for a in sys.argv[2:]) else 1)' "$@"
}

# split_all_connect takes probe output, a port and addresses, and tells if each address connected on that port
split_all_connect() {
  local probes=$1 port=$2 a
  shift 2
  [ $# -gt 0 ] || return 1
  for a in "$@"; do grep -q "^PROBE $a:$port connects" <<<"$probes" || return 1; done
}

# split_load takes a pod and copies splittest into it, then tells the pod's shell to run it
split_load() {
  local pod=$1 ns=$2
  split_until 300 sh -c "kubectl --context '$context' --request-timeout=60s -n $ns get pod $pod -o jsonpath='{.status.phase}' | grep -q Running"
  sk -n "$ns" cp "$split_work/splittest" "$pod:/opt/t/splittest" -c splittest >/dev/null
  sk -n "$ns" exec "$pod" -c splittest -- sh -c 'chmod +x /opt/t/splittest && touch /opt/t/ready'
}

# the container spec every splittest pod shares: busybox waiting for the binary, then running it with the arguments given
split_container() {
  local args=$1
  cat <<YAML
    - name: splittest
      image: $split_busybox
      command: ["/bin/sh", "-c", "while [ ! -f /opt/t/ready ]; do sleep 1; done; exec /opt/t/splittest \"\$@\"", "--"]
      args: $args
      volumeMounts:
        - {name: t, mountPath: /opt/t}
YAML
}

# split_bare_refused tells if the tokens policy refuses a bare pod that runs as the collector's ServiceAccount, with the chart's own image, a server dry run makes nothing
split_bare_refused() {
  local out
  if out=$(sk -n $split_ns run bare --image="$split_agent" --restart=Never --dry-run=server --overrides="{\"spec\":{\"serviceAccountName\":\"$split_release\"}}" 2>&1); then return 1; fi
  grep -q "ValidatingAdmissionPolicy '$split_release-tokens'.*runs as a SetDrift ServiceAccount" <<<"$out"
}
# split_crafted_apply makes the pod in the file given, the tokens policy refuses one as the collector's ServiceAccount,
# so its binding is lifted only until the pod is admitted and then put back, the exec policy stays on
split_crafted_apply() {
  local rc=0
  sk get validatingadmissionpolicybinding $split_release-tokens -o json |
    jq 'del(.metadata.uid, .metadata.resourceVersion, .metadata.creationTimestamp, .metadata.generation, .metadata.managedFields)' >"$split_work/binding.json"
  sk delete validatingadmissionpolicybinding $split_release-tokens >/dev/null
  # the API server drops a deleted binding a moment later
  split_until 60 sk -n $split_ns apply -f "$1" || rc=1
  sk create -f "$split_work/binding.json" >/dev/null
  return "$rc"
}

# split_crafted runs splittest as a pod with the collector's labels and prints its output, CRAFTED_AS as in split.sh
split_crafted() {
  local pod=crafted-$RANDOM as=${CRAFTED_AS:-collector} sa=default token=true args
  [ "$as" = collector ] && sa=$split_release
  [ "$as" = stranger ] && token=false
  args=$(printf '%s\n' "$@" | jq -R . | jq -sc .)
  cat >"$split_work/crafted.yaml" <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $pod
  labels: {app.kubernetes.io/name: setdrift-agent, app.kubernetes.io/instance: $split_release, e2e: crafted}
spec:
  restartPolicy: Never
  serviceAccountName: $sa
  automountServiceAccountToken: false
  nodeSelector: {kubernetes.io/arch: $split_arch}
  containers:
$(split_container "$args")
        - {name: gatekeeper-token, mountPath: /var/run/secrets/setdrift.io/gatekeeper, readOnly: true}
      env:
        - {name: GATE_ADDRESS, value: "$split_gate_ip:8080"}
        - {name: CLUSTER_FINGERPRINT, value: "$split_fingerprint"}
        - {name: PLANTED, value: "${PLANTED:-}"}
        - {name: TOKEN_FILE, value: /var/run/secrets/setdrift.io/gatekeeper/token}
  volumes:
    - {name: t, emptyDir: {}}
    - name: gatekeeper-token
      projected:
        sources:
$(if $token; then echo "          - serviceAccountToken: {audience: setdrift-gatekeeper, expirationSeconds: 600, path: token}"; else echo "          - downwardAPI: {items: [{path: none, fieldRef: {fieldPath: metadata.name}}]}"; fi)
YAML
  if [ "$as" = collector ]; then split_crafted_apply "$split_work/crafted.yaml"; else sk -n $split_ns apply -f "$split_work/crafted.yaml" >/dev/null; fi
  split_load "$pod" $split_ns
  split_until 120 sh -c "kubectl --context '$context' --request-timeout=60s -n $split_ns get pod $pod -o jsonpath='{.status.phase}' | grep -Eq 'Succeeded|Failed'" || true
  sk -n $split_ns logs "$pod" -c splittest
  sk -n $split_ns delete pod "$pod" --wait=false >/dev/null
}

# split_install runs helm upgrade --install from this checkout's chart with the values every step shares, then the ones given
split_install() {
  helm --kube-context "$context" upgrade --install $split_release "$e2e_root/charts/setdrift-agent" -n $split_ns \
    --set image.digest="${split_agent#*@}" \
    --set clusterName=acme --set destination.type=ingest --set ingest.url=https://ingest.$split_ins.svc:8443 \
    --set-file ingest.caBundle="$split_work/ca.pem" --set capture.settle=3s --set capture.interval=20s --set health.interval=5s \
    --set buffer.persistence.enabled=true --set "networkPolicy.destination.cidrs={$split_ingest_ip/32,$split_ingest_svc/32}" \
    --set-file gatekeeper.serviceAccountKeys="$split_work/keys.json" --set topology=split \
    ${split_api_cidrs:+--set "networkPolicy.apiServer.cidrs={$split_api_cidrs}"} --set image.repository="${split_agent%@*}" \
    --set gatekeeper.image.repository="${split_gatekeeper%@*}" --set gatekeeper.image.digest="${split_gatekeeper#*@}" --set gatekeeper.image.tag="$(split_images_tag)" "$@" >/dev/null
}

# split_upgrade takes the control plane to SPLIT_UPGRADE_TO with the cloud's own command and waits until it's done
split_upgrade() {
  local to=$SPLIT_UPGRADE_TO next
  case $distribution in
    aks)
      next=$(az aks get-upgrades --subscription "$account" -g "$rg" -n "$name" --query 'controlPlaneProfile.upgrades[].kubernetesVersion' -o tsv |
        grep "^$to\." | sort -V | tail -1)
      [ -n "$next" ] || { say "AKS offers no upgrade to $to"; return 1; }
      az aks upgrade --subscription "$account" -g "$rg" -n "$name" --control-plane-only --kubernetes-version "$next" --yes --output none
      ;;
    gke) gcloud container clusters upgrade "$name" --project "$project" --zone "$zone" --master --cluster-version "$to" --quiet >/dev/null ;;
    eks)
      e2e_timed aws --region "${E2E_REGION:-us-east-2}" eks update-cluster-version --name "$E2E_CLUSTER" --kubernetes-version "$to" >/dev/null
      sleep 60
      E2E_CLI_DEADLINE=3600 e2e_timed aws --region "${E2E_REGION:-us-east-2}" eks wait cluster-active --name "$E2E_CLUSTER"
      ;;
  esac
}

# steps_run takes the cluster of the script that sourced it, runs the split checks and returns 1 when one failed
# it refuses any cluster but the run's own before its first call, since its steps create namespaces, delete pods, uninstall and delete namespaces
steps_run() {
  local started probes public before api_svc api_eps api_port dns_ip id out pre
  if ! split_own_cluster; then
    check "split: $context is this run's own e2e cluster, so the split steps may change it" false
    return 1
  fi
  started=$(date +%s)
  split_work=$(mktemp -d)
  say "split: building splittest for linux/$split_arch"
  (cd "$e2e_root" && CGO_ENABLED=0 GOOS=linux GOARCH=$split_arch go build -trimpath -o "$split_work/splittest" ./test/e2e/split/splittest)

  split_fingerprint=$(sk get ns kube-system -o jsonpath='{.metadata.uid}')
  sk get --raw /openid/v1/jwks >"$split_work/keys.json"
  check "split: the API server publishes its ServiceAccount signing keys" sh -c "jq -e '.keys | length > 0' '$split_work/keys.json' >/dev/null"
  api_svc=$(sk get svc -n default kubernetes -o jsonpath='{.spec.clusterIP}')
  api_eps=$(split_endpoints)
  api_port=$(sk get endpointslice -n default kubernetes -o jsonpath='{.ports[0].port}')
  say "split: API server at $api_svc, endpoints $(tr '\n' ' ' <<<"$api_eps")"
  # the cluster's DNS address, the kube-dns Service, else the .10 of the Service range, where EKS Auto Mode's node-local CoreDNS answers
  dns_ip=$(sk -n kube-system get svc kube-dns -o jsonpath='{.spec.clusterIP}' 2>/dev/null || true)
  dns_ip=${dns_ip:-${api_svc%.*}.10}
  # on EKS the API server's endpoints are network interfaces in the cluster's subnets, and an upgrade replaces them, so the policy names the subnets, as the docs say
  split_api_cidrs=
  if [ "$distribution" = eks ]; then
    local region=${E2E_REGION:-${AWS_REGION:-us-east-2}} subnets
    subnets=$(aws eks describe-cluster --region "$region" --name "$E2E_CLUSTER" --query 'cluster.resourcesVpcConfig.subnetIds' --output text)
    # shellcheck disable=SC2086
    split_api_cidrs=$(aws ec2 describe-subnets --region "$region" --subnet-ids $subnets --query 'Subnets[].CidrBlock' --output text | tr '\t' ','),$api_svc/32
    say "split: the collector's policy names the cluster's subnets and the API Service, $split_api_cidrs"
  fi

  say "split: installing the stand-in ingest"
  sk create ns $split_ns >/dev/null
  sk create ns $split_ins >/dev/null
  split_until 60 sk -n $split_ns get sa default
  # the agent and gatekeeper of this checkout, pushed to the run's registry and pulled once by a probe, nothing else can pass without them
  say "split: pushing this checkout's agent and gatekeeper to a registry of the run's own"
  pre=$fails
  check "split: this checkout's agent and gatekeeper are in the run's registry" split_images_push "$distribution"
  [ "$fails" = "$pre" ] && check "split: the nodes pull both images" split_images_probe $split_ns
  [ "$fails" = "$pre" ] || { say "split: stopping, the run can't install without both images"; rm -rf "$split_work"; return 1; }
  split_until 60 sk -n $split_ins get sa default
  # the token goes from the generator into both Secrets, held only in this shell, never read back from the cluster, written to a file, a log or the screen
  local token
  token=$(head -c 24 /dev/urandom | base64)
  printf '%s' "$token" | sk -n $split_ns create secret generic setdrift-agent-enrollment --from-file=token=/dev/stdin >/dev/null
  printf '%s' "$token" | sk -n $split_ins create secret generic setdrift-agent-enrollment --from-file=token=/dev/stdin >/dev/null
  token=""
  sk -n $split_ins apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: ingest, labels: {app: ingest}}
spec:
  nodeSelector: {kubernetes.io/arch: $split_arch}
  containers:
$(split_container '[ingest]')
      env:
        - {name: INGEST_HOSTS, value: "ingest.$split_ins.svc"}
        - name: ENROLLMENT_TOKEN
          valueFrom: {secretKeyRef: {name: setdrift-agent-enrollment, key: token}}
  volumes:
    - {name: t, emptyDir: {}}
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
  split_load ingest $split_ins
  split_until 120 sk get --raw "/api/v1/namespaces/$split_ins/services/http:ingest:8081/proxy/ca"
  sk get --raw "/api/v1/namespaces/$split_ins/services/http:ingest:8081/proxy/ca" >"$split_work/ca.pem"
  split_ingest_ip=$(sk -n $split_ins get pod ingest -o jsonpath='{.status.podIP}')
  split_ingest_svc=$(sk -n $split_ins get svc ingest -o jsonpath='{.spec.clusterIP}')
  # the stand-in ingest is a pod, and Cilium (AKS, GKE Dataplane V2) never matches a pod's address by ipBlock, so the gatekeeper's
  # destination rule can't name it there; a test policy lets the gatekeeper reach it by its labels. SetDrift's ingest is a public address,
  # which ipBlock does match, and the collector's policy, under test here, is left as the chart wrote it
  sk -n $split_ns apply -f - >/dev/null <<YAML
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: gatekeeper-stand-in-ingest}
spec:
  podSelector: {matchLabels: {app.kubernetes.io/name: setdrift-gatekeeper}}
  policyTypes: [Egress]
  egress:
    - to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: $split_ins}}, podSelector: {matchLabels: {app: ingest}}}]
      ports: [{port: 8443, protocol: TCP}]
YAML

  # EKS Auto Mode has no StorageClass of its own, the gatekeeper's claim gets the one the EKS fixtures use
  if [ "$distribution" = eks ]; then sk apply -f "$e2e_root/test/e2e/fixtures/05-storage-eks.yaml" >/dev/null; fi
  if [ "$distribution" = eks ]; then
    say "split: EKS Auto Mode enforces no NetworkPolicy until its controller is turned on"
    split_install
    split_gate_ip=$(sk -n $split_ns get svc $split_gk -o jsonpath='{.spec.clusterIP}')
    check "split: the collector stops, and says its NetworkPolicy isn't enforced" split_until 300 split_stopped "NetworkPolicy isn't enforced"
    check "split: nothing reached ingest" test "$(split_snapshots)" = 0
    sk apply -f - >/dev/null <<YAML
apiVersion: v1
kind: ConfigMap
metadata: {name: amazon-vpc-cni, namespace: kube-system}
data: {enable-network-policy-controller: "true"}
YAML
    sleep 30
    sk -n $split_ns delete pod -l app.kubernetes.io/name=setdrift-agent --wait=false >/dev/null
  else
    split_install
    split_gate_ip=$(sk -n $split_ns get svc $split_gk -o jsonpath='{.spec.clusterIP}')
  fi

  # where no pod carries k8s-app=kube-dns (EKS Auto Mode answers DNS on each node), the chart's DNS rule names the cluster's DNS address, with no policy of the customer's
  if [ -z "$(sk -n kube-system get pod -l k8s-app=kube-dns -o name)" ]; then
    say "split: no pod in kube-system has k8s-app=kube-dns, so DNS rides the chart's rule for $dns_ip"
    check "split: the gatekeeper's DNS rule names $dns_ip" sh -c "kubectl --context '$context' --request-timeout=60s -n $split_ns get networkpolicy $split_gk -o json | jq -e --arg c '$dns_ip/32' '[.spec.egress[0].to[].ipBlock.cidr // empty] | index(\$c) != null' >/dev/null"
  fi

  say "split: 1. the Guarded install on $distribution"
  check "split: the collector runs" split_until 400 split_running
  check "split: the collector's log says its NetworkPolicy is enforced" sh -c "kubectl --context '$context' --request-timeout=60s -n $split_ns logs deploy/$split_release | grep -q 'NetworkPolicy is enforced'"
  check "split: the gatekeeper is ready" split_until 300 split_gk_ready
  # the footprint's inventory with the collector and gatekeeper running, see footprint.sh
  footprint_mark after-install
  check "split: ingest has a snapshot, so the gatekeeper took the collector's token by the published keys" split_until 300 split_more 0
  sk create ns shop >/dev/null
  sk -n shop create configmap web --from-literal=color=teal >/dev/null
  check "split: a change in the cluster brings a second snapshot" split_until 180 split_more 1
  check "split: the gatekeeper enrolled once" test "$(split_state .enrolls)" = 1
  check "split: ingest's health says the topology is split" split_until 60 sh -c "[ \"\$(kubectl --context '$context' --request-timeout=60s get --raw /api/v1/namespaces/$split_ins/services/http:ingest:8081/proxy/state | jq -r .health.topology)\" = split ]"
  check "split: no snapshot holds a Secret" test "$(split_state '[.snapshots[].secrets] | add')" = 0
  check "split: the snapshots are the collector's, hundreds of objects" test "$(split_state '.snapshots[0].objects > 50')" = true

  check "split: the chart's default policies refuse a bare pod that runs as the collector's ServiceAccount" split_until 60 split_bare_refused

  say "split: 2. what $distribution's CNI lets the collector reach"
  # a public address that answers on 443, looked up here since the collector has no DNS
  public=$(python3 -I -c 'import socket; print(socket.gethostbyname("github.com"))')
  # shellcheck disable=SC2046 # one address per word
  probes=$(split_crafted probe "$api_svc:443" $(sed "s/\$/:$api_port/" <<<"$api_eps") "$split_gate_ip:8080" "$split_gate_ip:8081" "$dns_ip:53" \
    "$split_ingest_ip:8443" "$split_ingest_svc:8443" "$public:443")
  say "split: $(tr '\n' ' ' <<<"$probes")"
  check "split: the API server's Service address connects" grep -q "PROBE $api_svc:443 connects" <<<"$probes"
  check "split: each API server endpoint connects" split_all_connect "$probes" "$api_port" $api_eps
  check "split: the gatekeeper's submit port connects" grep -q "PROBE $split_gate_ip:8080 connects" <<<"$probes"
  check "split: the canary port is blocked" grep -q "PROBE $split_gate_ip:8081 blocked" <<<"$probes"
  check "split: DNS is blocked" grep -q "PROBE $dns_ip:53 blocked" <<<"$probes"
  check "split: ingest is blocked, by pod address and by Service address" sh -c "grep -q 'PROBE $split_ingest_ip:8443 blocked' <<<'$probes' && grep -q 'PROBE $split_ingest_svc:8443 blocked' <<<'$probes'"
  check "split: the internet is blocked" grep -q "PROBE $public:443 blocked" <<<"$probes"

  say "split: 3. a forged submit, from a pod with the collector's labels"
  before=$(split_snapshots)
  check "split: without a token the gatekeeper answers 401" grep -q "^RESULT 401" <<<"$(CRAFTED_AS=stranger split_crafted post clean)"
  check "split: with another ServiceAccount's token it answers 401" grep -q "^RESULT 401" <<<"$(CRAFTED_AS=other split_crafted post clean)"
  check "split: the gatekeeper is still ready" split_gk_ready

  say "split: 4. a planted credential, posted as the collector"
  # an AWS access key id that is no one's, put together here so no file holds it, AWS's documented example isnt a credential
  PLANTED="AKIA""SHOPDEMO7""KEY2345"
  out=$(split_crafted post credential)
  id=$(awk '/^RESULT 423/ {print $3}' <<<"$out")
  PLANTED=""
  check "split: the gatekeeper answers 423 with a lockdown id" test -n "$id"
  check "split: the gatekeeper's Deployment is unavailable" split_until 60 split_gk_unready
  # counted once the lockdown holds, since a snapshot of the collector's own could land between the count and the post
  before=$(split_snapshots)
  sk -n shop create configmap held --from-literal=a=b >/dev/null
  sleep 20
  check "split: nothing reached ingest during the lockdown" test "$(split_snapshots)" = "$before"
  split_install --set gatekeeper.acknowledge="$id"
  check "split: after the acknowledgment the gatekeeper is ready" split_until 240 split_gk_ready
  check "split: the held snapshot arrives" split_until 300 split_more "$before"
  check "split: the gatekeeper didn't enroll again" test "$(split_state .enrolls)" = 1

  check "split: after the crafted pods the tokens policy refuses a bare pod again" split_until 60 split_bare_refused
  check "split: and the install is healthy, the collector running" split_until 240 split_running
  check "split: and the gatekeeper ready" split_until 240 split_gk_ready

  if [ -n "${SPLIT_UPGRADE_TO:-}" ]; then
    say "split: 5. the control plane to $SPLIT_UPGRADE_TO"
    split_policy_cidrs >"$split_work/policy-before"
    if split_upgrade; then
      check "split: the control plane upgraded" true
      split_until 600 sk get --raw /readyz
      say "split: API server endpoints after the upgrade $(split_endpoints | tr '\n' ' '), the collector's policy names $(tr '\n' ' ' <"$split_work/policy-before")"
      if [ "$(split_endpoints)" = "$api_eps" ]; then
        say "split: the API server's endpoints are the same after the upgrade"
      else
        say "split: the API server's endpoints changed in the upgrade"
      fi
      # shellcheck disable=SC2046
      check "split: the collector's policy covers every API server endpoint after the upgrade" split_covered "$split_work/policy-before" $(split_endpoints)
      before=$(split_snapshots)
      sk -n shop create configmap after-upgrade --from-literal=a=b >/dev/null
      check "split: after the upgrade the collector still reads the cluster and a snapshot arrives" split_until 600 split_more "$before"
      check "split: still one enrollment" test "$(split_state .enrolls)" = 1
      check "split: the signing keys still verify the collector's token (no 401 in the gatekeeper's log since the upgrade)" \
        sh -c "! kubectl --context '$context' --request-timeout=60s -n $split_ns logs $(split_gk_pod) --since=20m | grep -q \"isn't the collector's\""
    else
      check "split: the control plane upgraded" false
    fi
  fi

  check "split: the install and its claim removed, so no disk outlives the cluster" split_remove
  say "split: $checks_ok passed, $fails failed, $(( ($(date +%s) - started) / 60 )) minutes"
  rm -rf "$split_work"
  [ "$fails" = 0 ]
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
