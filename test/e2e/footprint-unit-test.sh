#!/usr/bin/env bash
# tests footprint.sh without a cluster: kubectl is a stand-in on PATH that answers from fixed lists, and the registry reads are off
# it checks what the inventory counts and leaves out, RBAC through every binding, wildcards and writes, native sidecars, the usage samples,
# the Jobs and pods the watches see, the budget's breach, 80% warning, cloud blocks and allowances, the diff with the last run,
# a missing metrics API, a cloud resource, open egress, an OOMKilled container, the sampler's stops, and that a Secret is only ever counted
#
#   footprint-unit-test.sh   prints ok or FAILED for each case, and exits 1 when any failed
# shellcheck disable=SC2016 # the jq programs keep their own $ variables in single quotes
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
tmp=$(mktemp -d)
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  touch "$tmp"/runs/*/footprint/stop 2>/dev/null || true
  rm -rf "$tmp"
  exit "$rc"
}
trap cleanup EXIT

fails=0
ok() { say "ok: $1"; }
bad() { say "FAILED: $1"; fails=$((fails + 1)); }
# expect takes a description and a command that must succeed
expect() {
  local what=$1
  shift
  if "$@" >/dev/null 2>&1; then ok "$what"; else bad "$what"; fi
}

fake=$tmp/fake
mkdir -p "$fake/bin" "$tmp/runs"
export FP_CAD_RETRY_PAUSE=0 FAKE_DIR=$fake FOOTPRINT_NO_REGISTRY=1 FOOTPRINT_INTERVAL=1 FOOTPRINT_CADVISOR_INTERVAL=1 E2E_KEEP_DIR=$tmp/runs E2E_RETRY_FIRST_PAUSE=0 FP_UID_PAUSE=0
# no session here installs SetDrift unless a case says so, see e2e_installs_setdrift
unset E2E_STEPS E2E_AGENT E2E_FOOTPRINT
export PATH=$fake/bin:$PATH
# no __pycache__ beside footprint.py from the imports below
export PYTHONDONTWRITEBYTECODE=1

# the stand-in kubectl: it drops --context and --request-timeout, then answers from $FAKE_DIR, an empty list for anything it doesn't know
cat >"$fake/bin/kubectl" <<'SH'
#!/usr/bin/env bash
args=()
while (($#)); do
  case $1 in
    --context) shift ;;
    --request-timeout=*) ;;
    *) args+=("$1") ;;
  esac
  shift
done
set -- "${args[@]}"
echo "$*" >>"$FAKE_DIR/calls"
# with a hang file, as on a cluster whose /readyz answers and nothing else does, every other call waits that many seconds and fails
# each such call keeps its own pid and its sleep's in hang.pids, so the test can tell that none outlived the run
if [[ -f $FAKE_DIR/hang && $* != *"/readyz"* ]]; then
  sleep "$(cat "$FAKE_DIR/hang")" &
  echo "$$ $!" >>"$FAKE_DIR/hang.pids"
  wait $!
  echo "Unable to connect to the server: dial tcp 10.0.0.1:443: i/o timeout" >&2
  exit 1
fi
# with a fail-<word> file, a call naming that word fails as an API error would; with unserved-<kind>, a list of that kind isn't served
for a in "$@"; do
  [[ ! -f $FAKE_DIR/fail-$a ]] || { echo "Error from server (InternalError): an error on the server (\"\") has prevented the request from succeeding" >&2; exit 1; }
  [[ ! -f $FAKE_DIR/unserved-$a ]] || { echo "error: the server doesn't have a resource type \"$a\"" >&2; exit 1; }
done
ns=""
if [[ $1 == -n ]]; then ns=$2; shift 2; fi
# with an uninstalled file, as after helm uninstall, the release namespace has no pods
pods=$FAKE_DIR/ns-pods.json
[[ ! -f $FAKE_DIR/uninstalled ]] || pods=/dev/null
# with a wiped file, as after an uninstall and its cleanup, only kube-system is left, and the whole cluster's lists answer from left-<kind> files
if [[ -f $FAKE_DIR/wiped ]]; then
  case "$*" in
    "get namespaces -o json") [[ ! -f $FAKE_DIR/ns-empty ]] || { echo '{"items": []}'; exit 0; }; echo '{"items": [{"kind": "Namespace", "metadata": {"name": "kube-system"}}, {"kind": "Namespace", "metadata": {"name": "shop"}}'"$([[ ! -f $FAKE_DIR/ns-left ]] || echo ', {"kind": "Namespace", "metadata": {"name": "setdrift"}}')"']}'; exit 0 ;;
    "get "*" -A -o json" | "get "*" -o json") f=$FAKE_DIR/left-$2.json; [[ -f $f ]] && cat "$f" || echo '{"items":[]}'; exit 0 ;;
  esac
fi
# kubectl proxy is the stand-in below, on the socket asked for
if [[ $1 == proxy ]]; then
  for a in "$@"; do [[ $a != --unix-socket=* ]] || sock=${a#--unix-socket=}; done
  exec python3 -I -B "$FAKE_DIR/bin/fakeproxy.py" "$sock"
fi
case "$*" in
  "get --raw /apis/metrics.k8s.io/v1beta1") [[ -f $FAKE_DIR/metrics ]] && echo '{}' || { echo 'Error from server (NotFound)' >&2; exit 1; } ;;
  "get --raw /readyz") [[ ! -f $FAKE_DIR/down ]] || { echo 'connection refused' >&2; exit 1; } ;;
  # the usage lines: each running container's CPU seconds grow with the clock, at the rates in cadvisor-usage.txt, <container> <millicores> <working set MiB> <max_usage MiB>,
  # unless cadvisor-nousage is there; with cadvisor-nocpu, no CPU lines, as a kubelet that gave memory only; a cadvisor-fail file fails the read
  "get --raw /api/v1/nodes/node-1/proxy/metrics/cadvisor")
    [[ ! -f $FAKE_DIR/cadvisor-fail ]] || exit 1
    # with cadvisor-flaky, every other read fails, as a 503 or a 429 kubectl gave up on, so each read works on its retry
    if [[ -f $FAKE_DIR/cadvisor-flaky ]]; then
      n=$(cat "$FAKE_DIR/flaky-n" 2>/dev/null || echo 0)
      echo $((n + 1)) >"$FAKE_DIR/flaky-n"
      ((n % 2)) || { echo 'Error from server (TooManyRequests): the server has received too many requests' >&2; exit 1; }
    fi
    cat "$FAKE_DIR/cadvisor.txt"
    [[ -f $FAKE_DIR/cadvisor-nousage || ! -f $FAKE_DIR/cadvisor-usage.txt ]] ||
      awk -v now="$(date +%s)" -v nocpu="$([[ -f $FAKE_DIR/cadvisor-nocpu ]] && echo 1)" '{l = "container=\"" $1 "\",id=\"/kubepods/" $1 "\",namespace=\"setdrift\",pod=\"acme-7d9\""
        if (!nocpu) printf "container_cpu_usage_seconds_total{%s,cpu=\"total\"} %.3f %d000\n", l, now * $2 / 1000, now
        printf "container_memory_working_set_bytes{%s} %d %d000\n", l, $3 * 1048576, now
        printf "container_memory_max_usage_bytes{%s} %d %d000\n", l, $4 * 1048576, now}' "$FAKE_DIR/cadvisor-usage.txt" ;;
  # with api-res-partial, a group that isn't a cloud operator's can't be read, as with a metrics-server not up; with api-res-fail, none can
  "api-resources --namespaced -o name")
    [[ ! -f $FAKE_DIR/api-res-fail ]] || { echo 'Unable to connect to the server: EOF' >&2; exit 1; }
    printf 'pods\nconfigmaps\n'
    [[ ! -f $FAKE_DIR/api-res-partial ]] || { echo 'error: unable to retrieve the complete list of server APIs: metrics.k8s.io/v1beta1: the server is currently unable to handle the request' >&2; exit 1; } ;;
  "get namespace kube-system -o jsonpath={.metadata.uid}") cat "$FAKE_DIR/uid" ;;
  "get namespace "*) [[ $3 == setdrift ]] || { echo "Error from server (NotFound): namespaces \"$3\" not found" >&2; exit 1; } ;;
  # with node-gone, the node is gone, as after a scale-down
  "get node node-1 -o jsonpath={.metadata.deletionTimestamp}") [[ ! -f $FAKE_DIR/node-gone ]] || { echo 'Error from server (NotFound): nodes "node-1" not found' >&2; exit 1; } ;;
  # with top-hang, the metrics API takes 4 seconds, as a metrics-server restarting
  "top pod -n setdrift --containers --no-headers") [[ ! -f $FAKE_DIR/top-hang ]] || sleep 4; [[ -f $FAKE_DIR/metrics ]] && cat "$FAKE_DIR/top.txt" || exit 1 ;;
  # a watch prints each object it starts with and the ones only a watch sees, like a hook Job deleted once it succeeded, then ends
  "get jobs --watch -o json")
    [[ $ns == setdrift ]] || exit 0
    jq '.items[]' "$FAKE_DIR/ns-jobs.json"
    [[ ! -f $FAKE_DIR/watch-jobs.json ]] || jq '.items[]' "$FAKE_DIR/watch-jobs.json" ;;
  "get pods --watch -o json")
    [[ ! -f $FAKE_DIR/watch-fail ]] || { echo 'Error from server (Forbidden): pods is forbidden' >&2; exit 1; }
    # with watch-garbage, the watch prints what isn't JSON, as a proxy's error page would be
    [[ ! -f $FAKE_DIR/watch-garbage ]] || { echo '<html>502 Bad Gateway</html>'; exit 0; }
    [[ $ns == setdrift && -f $FAKE_DIR/watch-pods.json ]] || exit 0
    jq '.items[]' "$FAKE_DIR/watch-pods.json" ;;
  "get pods -o json") [[ -s $pods ]] && cat "$pods" || echo '{"items":[]}' ;;
  "get "*" -o json" | "get "*" -A -o json")
    kind=$2
    f=$FAKE_DIR/${ns:+ns-}$kind.json
    [[ -f $f ]] && cat "$f" || echo '{"items":[]}' ;;
  *) echo "fake kubectl: unexpected $*" >&2; exit 1 ;;
esac
SH
chmod +x "$fake/bin/kubectl"

# the stand-in kubectl proxy: an API server on a socket that answers only Table lists with includeObject=None, rows null when empty as the API
# server writes them, 406 to anything else,
# and the discovery of a few kinds; it logs each request to $FAKE_DIR/proxy-calls with its Accept header
cat >"$fake/bin/fakeproxy.py" <<'PY'
import http.server, json, os, socketserver, sys, urllib.parse
D = os.environ["FAKE_DIR"]
CORE = [("pods", "Pod", True), ("configmaps", "ConfigMap", True), ("secrets", "Secret", True), ("serviceaccounts", "ServiceAccount", True), ("events", "Event", True),
        ("nodes", "Node", False)]
# each group's kinds, with one only a CRD serves, which no list of kinds names
GROUPS = {"apps/v1": [("deployments", "Deployment", True)], "batch/v1": [("jobs", "Job", True)],
          "rbac.authorization.k8s.io/v1": [("clusterroles", "ClusterRole", False)], "acme.io/v1": [("widgets", "Widget", False)]}
# a view nothing can create, which answers no Table, like metrics.k8s.io's PodMetrics
METRICS = [("pods", "PodMetrics")]
def lines(name):
    try:
        return [l.split() for l in open(os.path.join(D, name)) if l.strip()]
    except OSError:
        return []
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def send(self, code, body):
        b = json.dumps(body).encode()
        self.send_response(code); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
    def address_string(self): return "local"
    def do_GET(self):
        u = urllib.parse.urlparse(self.path); q = urllib.parse.parse_qs(u.query); accept = self.headers.get("Accept", "")
        with open(os.path.join(D, "proxy-calls"), "a") as f: f.write("%s accept=%s\n" % (self.path, accept))
        if os.path.exists(os.path.join(D, "hang")): import time; time.sleep(float(open(os.path.join(D, "hang")).read()))
        # with proxy-slow, every answer takes that many seconds; with apis-fail, the list of groups fails; with group-fail-<group>, that group's kinds
        if os.path.exists(os.path.join(D, "proxy-slow")): import time; time.sleep(float(open(os.path.join(D, "proxy-slow")).read()))
        if u.path == "/apis" and os.path.exists(os.path.join(D, "apis-fail")):
            return self.send(500, {"kind": "Status", "code": 500})
        if u.path.startswith("/apis/") and os.path.exists(os.path.join(D, "group-fail-" + u.path.split("/")[2])):
            return self.send(500, {"kind": "Status", "code": 500})
        if u.path == "/api/v1":
            return self.send(200, {"resources": [{"name": r, "kind": k, "namespaced": n, "verbs": ["create", "list"]} for r, k, n in CORE] + [{"name": "pods/log", "kind": "Pod", "namespaced": True, "verbs": ["get"]}]})
        if u.path == "/apis":
            return self.send(200, {"groups": [{"preferredVersion": {"groupVersion": g}} for g in GROUPS] + [{"preferredVersion": {"groupVersion": "metrics.k8s.io/v1beta1"}}]})
        if u.path.strip("/")[5:] in GROUPS:
            return self.send(200, {"resources": [{"name": r, "kind": k, "namespaced": n, "verbs": ["create", "list"]} for r, k, n in GROUPS[u.path.strip("/")[5:]]]})
        if u.path == "/apis/metrics.k8s.io/v1beta1":
            return self.send(200, {"resources": [{"name": r, "kind": k, "namespaced": True, "verbs": ["get", "list"]} for r, k in METRICS]})
        if u.path.startswith("/apis/metrics.k8s.io/"):
            return self.send(406, {"kind": "Status", "code": 406})
        parts = u.path.strip("/").split("/")
        # a list of the whole cluster as metadata alone, from left-<resource>.json, cut to metadata as the API server does
        if "as=PartialObjectMetadataList" in accept and "namespaces" not in parts[:-1]:
            res = parts[-1]
            if res == "secrets" or os.path.exists(os.path.join(D, "nsobj-fail-" + res)):
                return self.send(500, {"kind": "Status", "code": 500})
            try:
                objs = json.load(open(os.path.join(D, "left-%s.json" % res)))["items"]
            except OSError:
                objs = []
            return self.send(200, {"kind": "PartialObjectMetadataList", "apiVersion": "meta.k8s.io/v1", "items": [{"metadata": o.get("metadata") or {}} for o in objs]})
        if "as=Table" not in accept or q.get("includeObject") != ["None"]:
            return self.send(406, {"kind": "Status", "code": 406})
        # /api/v1/namespaces/<ns>/<res> or /apis/apps/v1/namespaces/<ns>/<res>
        ns, res = parts[-2], parts[-1]
        if os.path.exists(os.path.join(D, "nsobj-fail-" + res)):
            return self.send(500, {"kind": "Status", "code": 500})
        wiped = os.path.exists(os.path.join(D, "wiped"))
        if res == "secrets":
            sel = q.get("labelSelector", [""])[0]
            if wiped:
                f = "left-secrets.txt" if not sel else ("left-secrets-labeled.txt" if "part-of" in sel else "")
                rows = [r[1:] for r in lines(f) if r[0] == ns] if f else []
            else:
                rows = [] if sel or ns != "setdrift" else lines("secrets.txt")
            cols = ["Name", "Type", "Data", "Age"]
            cells = [[r[0], r[1], 1, r[2] if len(r) > 2 else "5m"] for r in rows]
        else:
            cols = ["Name", "Age"]
            cells = [[r[0], "5m"] for r in lines("nsobj-%s-%s" % (ns, res))]
        return self.send(200, {"kind": "Table", "apiVersion": "meta.k8s.io/v1", "columnDefinitions": [{"name": c} for c in cols] if cells else None, "rows": [{"cells": c} for c in cells] or None})
class S(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True
try: os.unlink(sys.argv[1])
except OSError: pass
S(sys.argv[1], H).serve_forever()
PY

now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
later=$(python3 -I -B -c 'import time; print(time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 3)))')
cat >"$fake/namespaces.json" <<'JSON'
{"items": [{"metadata": {"name": "setdrift"}}, {"metadata": {"name": "shop"}}, {"metadata": {"name": "kube-system"}}]}
JSON
# one running pod: a regular init container, a native sidecar started before it, two main containers, quantities written with exponents
cat >"$fake/ns-pods.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme-7d9", "labels": {"app.kubernetes.io/name": "setdrift-agent"}},
  "spec": {"nodeName": "node-1", "overhead": {"cpu": "10m", "memory": "16Mi"},
    "initContainers": [
      {"name": "proxy", "restartPolicy": "Always", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "5e-3", "memory": "8Mi"}, "limits": {"memory": "16Mi"}}},
      {"name": "init", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "0.2e3m", "memory": "32Mi"}}}],
    "containers": [
      {"name": "agent", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "50m", "memory": "128Mi"}, "limits": {"memory": "512Mi"}}},
      {"name": "gatekeeper", "image": "ghcr.io/setdrift/gatekeeper:v0.2.0", "resources": {"requests": {"cpu": "20m", "memory": "64Mi"}, "limits": {"cpu": "1", "memory": "0.5Gi"}}}]},
  "status": {"phase": "Running", "containerStatuses": [{"name": "agent", "restartCount": 1, "imageID": "ghcr.io/setdrift/agent@sha256:aa",
    "lastState": {"terminated": {"reason": "Error", "exitCode": 2}}}]}},
 {"metadata": {"namespace": "setdrift", "name": "acme-rbac-sync-1-x2"}, "spec": {"containers": [
   {"name": "sync", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "500m", "memory": "1Gi"}}}]},
  "status": {"phase": "Succeeded"}}]}
JSON
cat >"$fake/ns-deployments.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"template": {"spec": {"containers": [
  {"name": "agent", "args": ["--destination=ingest", "--ingest-url=https://ingest.shop.example:8443", "--ingest-ca-file=/etc/ca.crt", "--settle=60s",
    "--gate-service", "acme-gatekeeper", "--listen", "0.0.0.0:8443", "--telemetry-endpoint=collector.shop.example:4317"]}]}}}}]}
JSON
cat >"$fake/ns-cronjobs.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme-rbac-sync"}, "spec": {"schedule": "*/10 * * * *"}}]}
JSON
cat >"$fake/ns-jobs.json" <<JSON
{"items": [
  {"metadata": {"namespace": "setdrift", "name": "acme-rbac-sync-1", "uid": "j1", "ownerReferences": [{"kind": "CronJob", "name": "acme-rbac-sync"}]},
   "status": {"startTime": "$now", "completionTime": "$now", "succeeded": 1}},
  {"metadata": {"namespace": "setdrift", "name": "acme-rbac-sync-2", "uid": "j2", "ownerReferences": [{"kind": "CronJob", "name": "acme-rbac-sync"}]},
   "status": {"startTime": "$now", "succeeded": 0}},
  {"metadata": {"namespace": "setdrift", "name": "acme-rbac-install", "uid": "j3"}, "status": {"startTime": "$now", "completionTime": "$now", "succeeded": 1}},
  {"metadata": {"namespace": "setdrift", "name": "acme-old", "uid": "j0"}, "status": {"startTime": "2020-01-01T00:00:00Z", "completionTime": "2020-01-01T00:01:00Z"}}]}
JSON
# a hook Job that only the watch sees, since Helm deleted it once it succeeded, and its pod's end
cat >"$fake/watch-jobs.json" <<JSON
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme-hook", "uid": "j4"}, "status": {"startTime": "$now", "completionTime": "$later", "succeeded": 1}}]}
JSON
cat >"$fake/watch-pods.json" <<JSON
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme-hook-q8", "uid": "p4", "ownerReferences": [{"kind": "Job", "name": "acme-hook"}]},
  "status": {"phase": "Succeeded", "containerStatuses": [{"name": "hook", "restartCount": 0,
    "state": {"terminated": {"reason": "Completed", "exitCode": 0, "startedAt": "$now", "finishedAt": "$later"}}}]}}]}
JSON
cat >"$fake/ns-serviceaccounts.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}}, {"metadata": {"namespace": "setdrift", "name": "default"}}]}
JSON
cat >"$fake/clusterroles.json" <<'JSON'
{"items": [
  {"metadata": {"name": "acme", "labels": {"app.kubernetes.io/name": "setdrift-agent"}},
   "rules": [{"apiGroups": [""], "resources": ["pods", "services"], "verbs": ["get", "list", "watch"]},
             {"apiGroups": ["apps"], "resources": ["deployments"], "verbs": ["list"]},
             {"apiGroups": [""], "resources": ["pods"], "verbs": ["get"]},
             {"apiGroups": ["argoproj.io"], "resources": ["*"], "verbs": ["list"]},
             {"nonResourceURLs": ["/version"], "verbs": ["get"]}]},
  {"metadata": {"name": "shop-admin"}, "rules": [{"apiGroups": ["*"], "resources": ["*"], "verbs": ["*"]}]},
  {"metadata": {"name": "cluster-admin"}, "rules": [{"apiGroups": ["*"], "resources": ["*"], "verbs": ["*"]}, {"nonResourceURLs": ["*"], "verbs": ["*"]}]}]}
JSON
cat >"$fake/clusterrolebindings.json" <<'JSON'
{"items": [
  {"metadata": {"name": "acme"}, "roleRef": {"kind": "ClusterRole", "name": "acme"}, "subjects": [{"kind": "ServiceAccount", "namespace": "setdrift", "name": "acme"}]},
  {"metadata": {"name": "shop-admin"}, "roleRef": {"kind": "ClusterRole", "name": "shop-admin"}, "subjects": [{"kind": "User", "name": "shop"}]}]}
JSON
cp "$fake/clusterrolebindings.json" "$fake/clusterrolebindings.ok"
cp "$fake/clusterroles.json" "$fake/clusterroles.ok"
cat >"$fake/roles.json" <<'JSON'
{"items": [
  {"metadata": {"namespace": "shop", "name": "setdrift-reads", "labels": {"app.kubernetes.io/name": "setdrift-agent"}}, "rules": [{"apiGroups": [""], "resources": ["configmaps"], "verbs": ["get"]}]},
  {"metadata": {"namespace": "shop", "name": "web"}, "rules": [{"apiGroups": [""], "resources": ["secrets"], "verbs": ["get"]}]}]}
JSON
cat >"$fake/rolebindings.json" <<'JSON'
{"items": [{"metadata": {"namespace": "shop", "name": "acme-reads"}, "roleRef": {"kind": "Role", "name": "setdrift-reads"},
  "subjects": [{"kind": "ServiceAccount", "namespace": "setdrift", "name": "acme"}]}]}
JSON
cat >"$fake/ns-networkpolicies.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"podSelector": {}, "policyTypes": ["Egress"],
  "egress": [{"to": [{"ipBlock": {"cidr": "10.0.0.1/32"}}], "ports": [{"port": 443}]}]}}]}
JSON
cp "$fake/ns-networkpolicies.json" "$fake/ns-networkpolicies.ok"
cat >"$fake/ns-persistentvolumeclaims.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "acme-buffer"}, "spec": {"resources": {"requests": {"storage": "314Mi"}}}}]}
JSON
cat >"$fake/ns-configmaps.json" <<'JSON'
{"items": [{"metadata": {"namespace": "setdrift", "name": "kube-root-ca.crt"}, "data": {"ca.crt": "x"}},
  {"metadata": {"namespace": "setdrift", "name": "acme-keys"}, "data": {"keys.json": "{}"}}]}
JSON
cat >"$fake/priorityclasses.json" <<'JSON'
{"items": [{"metadata": {"name": "acme", "annotations": {"meta.helm.sh/release-namespace": "setdrift"}}}, {"metadata": {"name": "system-node-critical"}}]}
JSON
# the table kubectl prints for Secrets, NAME TYPE DATA AGE, with a column past those that must never be kept
printf 'setdrift-agent-enrollment Opaque not-kept-marker\nsh.helm.release.v1.acme.v1 helm.sh/release.v1\n' >"$fake/secrets.txt"
printf 'acme-7d9   agent   12m   40Mi\nacme-7d9   gatekeeper   3m   20Mi\n' >"$fake/top.txt"
cp "$fake/top.txt" "$fake/top.ok"
# the kubelet's cAdvisor counters: the gatekeeper throttled in 25 of 400 periods, the agent never, and a line of another namespace left out
cat >"$fake/cadvisor.txt" <<'TXT'
container_cpu_cfs_periods_total{container="gatekeeper",namespace="setdrift",pod="acme-7d9"} 400 1700000000000
container_cpu_cfs_throttled_periods_total{container="gatekeeper",namespace="setdrift",pod="acme-7d9"} 100 1700000000000
container_cpu_cfs_periods_total{container="agent",namespace="setdrift",pod="acme-7d9"} 400
container_cpu_cfs_throttled_periods_total{container="agent",namespace="setdrift",pod="acme-7d9"} 0
container_cpu_cfs_throttled_periods_total{container="web",namespace="shop",pod="web-1"} 400
container_memory_usage_bytes{container="agent",namespace="setdrift",pod="acme-7d9"} 1
TXT
cat >"$fake/nodes.json" <<'JSON'
{"items": [{"metadata": {"name": "node-1", "labels": {"kubernetes.io/arch": "amd64"}}}]}
JSON
# the long-running containers' use as cAdvisor gives it: <container> <millicores> <working set MiB> <max_usage MiB, page cache included>
printf 'agent 12 40 50\ngatekeeper 3 20 25\nproxy 1 5 6\n' >"$fake/cadvisor-usage.txt"
echo 11111111-aaaa-bbbb-cccc-000000000001 >"$fake/uid"
touch "$fake/metrics"

fp() { "$here/footprint.sh" "$@"; }
# no_proc takes strings and succeeds when no running process has every one of them in its command line; the strings reach awk through
# the environment, never its arguments, since GNU pgrep -f, unlike BSD's, matches the sh -c or pgrep that names the pattern
no_proc() {
  local found
  found=$(ps -eo args= | P1=$1 P2=${2:-} awk 'index($0, ENVIRON["P1"]) && index($0, ENVIRON["P2"]) {n++} END {print n + 0}')
  test "$found" = 0
}
# no_group takes a sampler's pid, which leads its own process group, and succeeds when nothing in that group still runs
no_group() { ! pgrep -g "$1" >/dev/null; }
budget=$tmp/budget.yaml
# bud takes budget lines and writes them, with each core item the budget must set and they don't, at 100000
bud() {
  printf '%b' "$1" >"$budget"
  python3 -I -B -c "import re, sys; sys.path.insert(0, '$here'); import footprint as f; t = open('$budget').read()
have = set(re.findall(r'(?m)^([a-z0-9_.]+):', t))
open('$budget', 'a').write(''.join('%s: 100000\\n' % k for k in f.CORE_KEYS if k not in have))"
}
# stamp takes a number of seconds and prints a run folder's time, so each run folder is named as e2e_keep_dir names one
stamp() { printf '20261229T1200%02dZ' "$1"; }
# run_once takes a run folder name and a budget, begins, marks, waits for samples and ends, and gives back end's status
# a third argument names a command run between begin and the mark, as an install would change the cluster there
# the run's leftovers check is the record of a clean one, as the leftovers tests below make, unless NO_LEFTOVERS is set
run_once() {
  local keep=$tmp/runs/$1
  FOOTPRINT_BUDGET=$2
  export FOOTPRINT_BUDGET
  fp begin --context kind-shop --namespaces setdrift,setdrift-agent --keep "$keep" --cloud kind --cluster sd-footprint-1229120000 2>/dev/null
  [[ -z ${3:-} ]] || "$3"
  fp mark after-install --keep "$keep" 2>/dev/null
  [[ -n ${NO_LEFTOVERS:-} ]] || echo '{"label": "leftovers-1", "at": 1, "scope": "setdrift", "stage": "cluster", "objects": []}' >>"$keep/footprint/leftovers.jsonl"
  sleep 3
  # on a loaded machine the watches can lag; up to 10 seconds more until the pod watch has written what it sees, when it can
  if [[ -f $fake/watch-pods.json && ! -f $fake/watch-fail && ! -f $fake/watch-garbage ]]; then
    for _ in $(seq 40); do ! grep -q acme-hook-q8 "$keep/footprint/pods.jsonl" 2>/dev/null || break; sleep 0.25; done
  fi
  fp end --keep "$keep" 2>"$tmp/end.err"
}
t() { jq -e "$1" "$tmp/runs/$run/footprint.json"; }
py() { python3 -I -B -c "import sys; sys.path.insert(0, '$here'); import footprint as f; $1"; }

say "quantities, exponents and suffixes"
expect "1e3, 1E3, 1e-3 and 0.2e3m read as numbers" py 'assert f.quantity("1e3") == 1000 and f.quantity("1E3") == 1000 and abs(f.quantity("1e-3") - 0.001) < 1e-12 and abs(f.cpu_m("0.2e3m") - 200) < 1e-9'
expect "an exponent with a binary suffix and a leading dot" py 'assert f.quantity("1e1Ki") == 10240 and f.quantity(".5Gi") == 2 ** 29 and f.quantity("+2Mi") == 2 ** 21'
expect "none set reads as 0" py 'assert f.quantity(None) == 0 and f.quantity("") == 0'
expect "a bare e, an e without a number, a suffix alone and an unknown unit never read as 0" py '
for v in ("1e", "e3", "Mi", "1.2.3", "15x", "40Qi"):
    try:
        f.quantity(v)
    except f.BadQuantity:
        continue
    raise AssertionError(v)'

say "totals across containers whose cAdvisor readings refresh out of phase"
# phase writes cadvisor-samples.txt for steady containers, each <name> <millicores> <working set MiB> <refresh seconds> <offset seconds>,
# read every 5 seconds for a minute and a half, each reading as of the container's last refresh, like the kubelet's cache; skip names <container>@<time> reads left out
cat >"$tmp/phase.py" <<'PY'
import os, sys
sys.path.insert(0, sys.argv[1])
import footprint as f
d, spec, skip = sys.argv[2], [c.split(":") for c in sys.argv[3].split()], set(sys.argv[4].split()) if len(sys.argv) > 4 else set()
os.makedirs(d, exist_ok=True)
with open(os.path.join(d, "cadvisor-samples.txt"), "w") as out:
    for t in range(1000, 1095, 5):
        for name, m, ws, every, off in spec:
            m, ws, every, off = float(m), float(ws), int(every), int(off)
            if t < 1000 + off or "%s@%d" % (name, t) in skip:
                continue
            ts = 1000 + off + (t - 1000 - off) // every * every
            out.write("%d %d container_cpu_usage_seconds_total setdrift acme-7d9 %s /kubepods/%s %.3f\n" % (t, ts * 1000, name, name, ts * m / 1000))
            out.write("%d %d container_memory_working_set_bytes setdrift acme-7d9 %s /kubepods/%s %d\n" % (t, ts * 1000, name, name, ws * 1048576))
p = f.peaks_of(d, [], [], "kind")
print("%s %s %s" % (p["total_cpu_m"]["max"], p["total_cpu_m"]["p50"], p["total_memory_mib"]["max"]))
PY
phase() { python3 -I -B "$tmp/phase.py" "$here" "$tmp/phase-$1" "$2" "${3:-}"; }
expect "two steady 100m containers refreshing 5 seconds apart total 200m, not the 100m of the windows ending at one read" test "$(phase two 'a:100:40:10:0 b:100:60:10:5')" = '200.0 200.0 100.0'
expect "three at 100m, 50m and 25m, refreshing every 10, 12 and 15 seconds at offsets, total 175m" test "$(phase three 'a:100:40:10:0 b:50:30:12:3 c:25:20:15:7')" = '175.0 175.0 90.0'
expect "a read that left one container out still counts it, at its last reading" test "$(phase gap 'a:100:40:10:0 b:100:60:10:5' 'b@1050 b@1055')" = '200.0 200.0 100.0'
expect "the metrics API's total holds a namespace whose sample failed at one time" py 'import tempfile, os; d = tempfile.mkdtemp(); p = os.path.join(d, "s.txt"); open(p, "w").write("1 setdrift a c 10m 40Mi\n1 setdrift-agent b c 20m 60Mi\n2 setdrift a c 10m 40Mi\n3 setdrift a c 10m 40Mi\n3 setdrift-agent b c 20m 60Mi\n"); bt, _, _ = f.samples(p); assert bt == {1: [30.0, 100.0], 2: [30.0, 100.0], 3: [30.0, 100.0]}, bt'

say "a total is given only at times every running container was measured, never a 0 for what wasn't"
# cad writes cadvisor-samples.txt from lines <time> <cadvisor time or -> <cpu|ws> <container> <value>, then prints the totals and their whole reads
cat >"$tmp/cad.py" <<'PY'
import json, os, sys
sys.path.insert(0, sys.argv[1])
import footprint as f
d = sys.argv[2]
os.makedirs(d, exist_ok=True)
with open(os.path.join(d, "cadvisor-samples.txt"), "w") as out:
    for line in sys.argv[3].split(";"):
        t, ts, m, c, v = line.split()
        metric = "container_cpu_usage_seconds_total" if m == "cpu" else "container_memory_working_set_bytes"
        v = float(v) if m == "cpu" else float(v) * 1048576
        out.write("%s %s %s setdrift acme-7d9 %s /kubepods/%s %s\n" % (t, ts, metric, c.split("@")[0], c, v))
p = f.peaks_of(d, [], [], "kind")
# whole numbers printed whole, so the comparison doesn't hang on how jq prints 100.0
whole = lambda v: {k: whole(x) for k, x in v.items()} if isinstance(v, dict) else (int(v) if isinstance(v, float) and v == int(v) else v)
print(json.dumps({"cpu": whole(p["total_cpu_m"]), "mem": whole(p["total_memory_mib"]), "cpu_reads": p["total_cpu_reads"], "mem_reads": p["total_memory_reads"]}, sort_keys=True))
PY
cad() { python3 -I -B "$tmp/cad.py" "$here" "$tmp/cad-$1" "$2"; }
# a steady 100m container: CPU seconds at 0.1 a second, and 40 MiB
steady() { local c=$1 from=$2 to=$3 out="" t; for ((t = from; t <= to; t += 5)); do out+="$t ${t}000 cpu $c $(awk -v t="$t" 'BEGIN{printf "%.3f", t / 10}');$t - ws $c 40;"; done; printf '%s' "${out%;}"; }
expect "memory readings with no CPU window give no CPU total, never a 0 that passes a budget" \
  test "$(cad memonly '1000 - ws a 40;1005 - ws a 40;1010 - ws a 40;1000 - ws b 60;1010 - ws b 60' | jq -c '[.cpu, .mem.max, .mem.p50, .cpu_reads]')" = '[null,100,100,0]'
expect "a single read gives memory at that read and no CPU" test "$(cad single '1000 1000000 cpu a 5;1000 - ws a 40' | jq -c '[.cpu, .mem.max, .cpu_reads, .mem_reads]')" = '[null,40,0,1]'
stale() { local c=$1 from=$2 to=$3 ts=$4 v=$5 out="" t; for ((t = from; t <= to; t += 5)); do out+="$t ${ts}000 cpu $c $v;$t - ws $c 40;"; done; printf '%s' "${out%;}"; }
expect "trailing reads after a container's last CPU rate are left out, so p50 isn't pulled down to the others alone" \
  test "$(cad trail "$(steady a 1000 1050);$(steady b 1000 1020);$(stale b 1025 1050 1020 102.000)" | jq -c '[.cpu.p50, .cpu.max, .cpu_reads, .mem.max]')" = '[200,200,4,80]'
expect "a CPU counter that went back, as after a restart, leaves out the gap, the rest still whole" \
  test "$(cad reset "$(steady a 1000 1025);1000 1000000 cpu b 100;1005 1005000 cpu b 100.5;1010 1010000 cpu b 101;1015 1015000 cpu b 0.1;1020 1020000 cpu b 0.6;1025 1025000 cpu b 1.1;1000 - ws b 40;1005 - ws b 40;1010 - ws b 40;1015 - ws b 40;1020 - ws b 40;1025 - ws b 40" | jq -c '[.cpu.p50, .cpu.max, .cpu_reads]')" = '[200,200,4]'
expect "a restarted container's new instance counts once it has a rate, its first read left out" \
  test "$(cad restart "$(steady a 1000 1040);$(steady b@1 1000 1015);$(steady b@2 1025 1040)" | jq -c '[.cpu.p50, .cpu.max, .cpu_reads]')" = '[200,200,7]'
expect "a time no container ran at gives no total" py 'assert f.held_totals([((1, 2), {1: 5.0, 2: 5.0}, None)], [1, 2, 3]) == {1: 5.0, 2: 5.0}'
expect "and a time one running container has no reading for is left out, not added without it" py 'assert f.held_totals([((1, 3), {1: 5.0, 3: 5.0}, None), ((1, 3), None, [(1, 2, 7.0)])], [1, 2, 3]) == {2: 12.0}'
rc=0
touch "$fake/cadvisor-nocpu"
bud 'pods: 3\nusage_cpu_peak_m: 1000\n'
run=kind-nocpu-$(stamp 17)
run_once "$run" "$budget" || rc=$?
rm -f "$fake/cadvisor-nocpu"
expect "a run whose cAdvisor gave memory and no CPU fails its CPU budget as measuring nothing, never passes at 0" \
  sh -c "test $rc = 1 && grep -q 'OVER BUDGET: usage_cpu_peak_m has a budget but nothing measured it; usage was read from cadvisor' '$tmp/end.err' && jq -e '(.totals | has(\"usage_cpu_peak_m\") | not) and .totals.usage_memory_peak_mib == 65' '$tmp/runs/$run/footprint.json'"

say "a read that failed or went missing is unmeasured, never a 0 or a container that stopped"
# unm runs one case of unmeasured.py and succeeds when its assertions hold; each case writes cadvisor-samples.txt, cadvisor-failed.txt and pod records
cat >"$tmp/unmeasured.py" <<'PY'
import os, sys, tempfile
sys.path.insert(0, sys.argv[1])
import footprint as f
def cpu(t, c, v, ts=None, pod="acme-7d9"): return "%d %d container_cpu_usage_seconds_total setdrift %s %s /k/%s@%s %s" % (t, (ts or t) * 1000, pod, c, c, pod, v)
def ws(t, c, mib, pod="acme-7d9"): return "%d - container_memory_working_set_bytes setdrift %s %s /k/%s@%s %d" % (t, pod, c, c, pod, mib * 1048576)
def run(lines, failed=(), records=(), invs=(), pods=(), gone=(), retries=()):
    d = tempfile.mkdtemp()
    open(os.path.join(d, "cadvisor-samples.txt"), "w").write("".join(l + "\n" for l in lines))
    for name, rows in (("cadvisor-failed.txt", failed), ("cadvisor-pods.txt", pods), ("cadvisor-gone.txt", gone), ("cadvisor-retries.txt", retries)):
        if rows:
            open(os.path.join(d, name), "w").write("".join(l + "\n" for l in rows))
    p = f.peaks_of(d, list(invs), list(records), "kind")
    return p, f.peaks_unread(p, list(invs))
inv = [{"pods": [{"namespace": "setdrift", "phase": "Running", "containers": [{"name": "a"}, {"name": "b"}], "initContainers": []}]}]
case = sys.argv[2]
if case == "tail":
    # the review's repro: a on node A, b on node B, whose cAdvisor fails from the 3rd read to the end while b keeps running
    L = []
    for t in range(1000, 1305, 5):
        L += [cpu(t, "a", t / 10.0), ws(t, "a", 40)]
        if t <= 1005:
            L += [cpu(t, "b", t / 10.0), ws(t, "b", 100)]
    p, u = run(L, ["%d node-b" % t for t in range(1010, 1305, 5)], invs=inv)
    assert p["reads"] == 61 and p["total_memory_reads"] == 2 and p["total_memory_mib"]["p50"] == 140, p
    assert p["total_cpu_reads"] == 1 and p["total_cpu_m"]["max"] == 200, p
    # b's span runs on through its node's failed reads: 1 of 60 reads measured, 295 s in a row, and 59 of 61 reads failed
    assert len(u) == 3 and any("59 of 61 cAdvisor reads failed" in x and "node node-b couldn't be read at 1010 to 1300 (59 reads)" in x for x in u), u
    assert any(x.startswith("the usage of setdrift/b, measured at 1 of 60 reads") for x in u) and any("unmeasured for 295 s in a row" in x for x in u), u
elif case == "mid":
    # one failed read mid-run: no total then, though both containers' last readings would hold it
    L = []
    for t in range(1000, 1035, 5):
        if t != 1015:
            L += [cpu(t, "a", t / 10.0), ws(t, "a", 40), cpu(t, "b", t / 10.0), ws(t, "b", 60)]
    p, u = run(L, ["1015 node-b"])
    assert p["reads"] == 7 and p["total_memory_reads"] == 6 and p["total_cpu_reads"] == 5, p
    # one of 7 reads is past the 2% a run allows
    assert p["left_out"]["memory"] == {} and any("1 of 7 cAdvisor reads failed" in x and "node-b couldn't be read at 1015" in x for x in u), (p, u)
elif case == "podlist":
    # a namespace's pod list that failed, so its nodes went unread, at 1010 and 1015
    L = []
    for t in range(1000, 1030, 5):
        L += [cpu(t, "a", t / 10.0), ws(t, "a", 40)]
        if t not in (1010, 1015):
            L += [cpu(t, "b", t / 10.0), ws(t, "b", 60)]
    p, u = run(L, ["1010 pods of setdrift", "1015 pods of setdrift"])
    assert p["total_memory_reads"] == 4 and p["total_memory_mib"]["p50"] == 100, p
    assert any("2 of 6 cAdvisor reads failed" in x and "the pods of setdrift couldn't be listed for their nodes' cAdvisor at 1010 to 1015 (2 reads)" in x for x in u), u
elif case == "ended":
    # a container gone from a node read that succeeded, as an evicted pod's, has ended: the 5 later totals are given without it, nothing unread
    L = []
    for t in range(1000, 1055, 5):
        L += [cpu(t, "a", t / 10.0), ws(t, "a", 40)]
        if t <= 1025:
            L += [cpu(t, "b", t / 10.0), ws(t, "b", 60)]
    p, u = run(L)
    assert p["total_memory_reads"] == 11 and p["total_memory_mib"]["max"] == 100 and u == set(), (p, u)
elif case == "replaced":
    # b's pod replaced mid-run: the new pod's first read has no CPU rate yet, left out of the CPU total and named, never counted as 0
    L = []
    for t in range(1000, 1045, 5):
        L += [cpu(t, "a", t / 10.0), ws(t, "a", 40)]
        if t <= 1015:
            L += [cpu(t, "b", t / 10.0), ws(t, "b", 60)]
        if t >= 1025:
            L += [cpu(t, "b", t / 10.0, pod="acme-8f2"), ws(t, "b", 60, pod="acme-8f2")]
    p, u = run(L)
    assert p["left_out"]["cpu"]["setdrift/acme-8f2/b"] == {"reads": 1, "at": "1025"}, p["left_out"]
    assert p["left_out"]["cpu"]["setdrift/acme-7d9/a"] == {"reads": 1, "at": "1000"} and p["total_cpu_m"]["max"] == 200 and u == set(), (p, u)
elif case == "short":
    # a Job container read three times with one cAdvisor refresh: its CPU from its start, which the pod watch gave, 5 CPU seconds in 4
    L = []
    for t in range(1000, 1055, 5):
        L += [cpu(t, "a", t / 10.0), ws(t, "a", 40)]
        if 1020 <= t <= 1030:
            L += [cpu(t, "j", 5.0, ts=1020), ws(t, "j", 500)]
    rec = [{"name": "setdrift/acme-7d9", "containers": [{"name": "j", "runStarted": 1015}]}]
    p, u = run(L, records=rec)
    assert p["total_cpu_m"]["max"] == 1350 and p["containers"]["setdrift/j"]["cpu_m"]["max"] == 1250 and u == set(), (p, u)
    assert p["left_out"]["cpu"]["setdrift/acme-7d9/j"] == {"reads": 2, "at": "1025 to 1030 (2 reads)"}, p["left_out"]
elif case == "nostart":
    # the same Job with no start from any record has no CPU measure from any source, which fails
    L = []
    for t in range(1000, 1055, 5):
        L += [cpu(t, "a", t / 10.0), ws(t, "a", 40)]
        if 1020 <= t <= 1030:
            L += [cpu(t, "j", 5.0, ts=1020), ws(t, "j", 500)]
    p, u = run(L)
    assert u == {"the CPU of setdrift/acme-7d9/j, read with no rate between two readings and no start of that instance to rate its first from"}, u
elif case == "nomem":
    # CPU readings with no working set have no memory measure, which fails
    p, u = run([cpu(1000, "a", 100), cpu(1005, "a", 100.5), ws(1000, "b", 40), ws(1005, "b", 40), cpu(1000, "b", 1), cpu(1005, "b", 1.5)])
    assert u == {"the memory of setdrift/acme-7d9/a, read with no working set"} and p["total_memory_reads"] == 0, (p, u)
elif case == "startwindow":
    c = {1020.0: (1020, 5.0)}
    assert f.start_window(c, {1015}) == (1016, 1020, 1250.0)
    assert f.start_window(c, {1010, 1015, 1030}) == (1016, 1020, 1250.0), "the latest start before the reading"
    assert f.start_window(c, {1019}) is None and f.start_window(c, {1030}) is None and f.start_window(c, None) is None
    # the review's probe: a restart whose start the watch missed takes no start of the instance before, whose last reading was at 1285
    assert f.start_window({1300.0: (1300, 2.0)}, {1000}, after=1285) is None
    assert f.start_window({1300.0: (1300, 2.0)}, {1000, 1290}, after=1285) == (1291, 1300, 2.0 / 9 * 1000)
    # a Job that ran 1000 to 1004, stamped at 1012 after it exited: its time ends at its finish, 2 CPU seconds in 3, never 182m
    assert f.start_window({1012.0: (1015, 2.0)}, {(1000, 1004)}) == (1001, 1015, 2.0 / 3 * 1000)
    assert f.start_window({1012.0: (1015, 2.0)}, {(1000, None), (1000, 1004)})[2] > 500, "the record with the finish wins at one start"
elif case == "units":
    # a metrics API sample whose unit isn't a quantity: unmeasured at its time, and named
    d = tempfile.mkdtemp(); s = os.path.join(d, "s.txt")
    open(s, "w").write("1 setdrift a c 10m 40Mi\n2 setdrift a c 15x 40Mi\n3 setdrift a c 10m 40Qi\n4 setdrift a c 10m 40Mi\n")
    bt, series, unread = f.samples(s)
    assert bt == {1: [10.0, 40.0], 4: [10.0, 40.0]} and len(unread) == 2 and "15x" in unread[0] and "40Qi" in unread[1], (bt, unread)
elif case == "topfailed":
    # a metrics API sample that failed at a time gives no total then
    d = tempfile.mkdtemp(); s = os.path.join(d, "s.txt")
    open(s, "w").write("1 setdrift a c 10m 40Mi\n3 setdrift a c 10m 40Mi\n")
    bt, _, unread = f.samples(s, ["2"])
    assert bt == {1: [10.0, 40.0], 3: [10.0, 40.0]} and unread == [], bt
elif case == "held":
    m = {}
    assert f.held_totals([((1, 3), {1: 5.0, 3: 5.0}, None)], [1, 2, 3], {2}, m) == {1: 5.0, 3: 5.0} and m == {}
    m = {}
    assert f.held_totals([((1, 3), {1: 5.0, 3: 5.0}, None), ((1, 3), None, [(1, 2, 7.0)])], [1, 2, 3], (), m) == {2: 12.0} and m == {1: [1], 3: [1]}, m
elif case.startswith("cloud-"):
    # routine cloud events over a long run: a on node-a and b on node-b, read every 5 s, the pod list kept at each read
    ev = case[len("cloud-"):]
    N = 400 if ev in ("run60", "run55") else 200
    times = [1000 + 5 * i for i in range(N)]
    invb = [{"pods": [{"namespace": "setdrift", "phase": "Running", "containers": [{"name": "a"}, {"name": "b"}], "initContainers": []}]}]
    L, F, P, G, R, rec = [], [], [], [], [], []
    down = set()
    if ev in ("blip", "blipend"):
        down = {1100}
    elif ev == "pct95":
        down = set(times[5::18][:11])
    elif ev == "run60":
        down = set(times[100:113])
    elif ev == "run55":
        down = set(times[100:112])
    elif ev == "pct2":
        down = set(times[5::25][:7])
    for t in times:
        # gone, a scale-down or a spot VM taken at once: b's VM goes at 1500, the API keeps its Node 20 s more and then says NotFound,
        # and PodGC takes the pod at 1565; gonelive: the pod is never taken in the run, so nothing shows it ended;
        # preempt, a spot VM's graceful shutdown: the kubelet ends the pod, Failed, at 1500, and the node goes after with nothing of SetDrift's on it
        b_on = not (ev in ("gone", "gonelive", "preempt") and t >= 1500) and not (ev == "evicted" and t > 1300)
        b_listed = b_on or (ev == "gone" and t <= 1560) or ev == "gonelive"
        a_on = not (ev == "blipend" and t >= 1100)
        P.append("%d setdrift%s%s" % (t, " acme-a=node-a" if a_on else "", " acme-b=node-b" if b_listed else ""))
        if ev == "pct2" and t in down:
            F.append("%d node-a" % t)
        elif a_on:
            L += [cpu(t, "a", t / 10.0, pod="acme-a"), ws(t, "a", 40, pod="acme-a")]
        if ev in ("blip", "blipend", "pct95", "run60", "run55", "pct2") and t in down:
            F.append("%d node-b" % t)
            continue
        if b_on:
            L += [cpu(t, "b", t / 20.0, pod="acme-b"), ws(t, "b", 60, pod="acme-b")]
        elif b_listed and ev in ("gone", "gonelive"):
            (F if t < 1525 else G).append("%d node-b" % t)
    if ev == "retried":
        R = ["1100 node node-b", "1105 pods of setdrift"]
    if ev in ("evicted", "preempt"):
        rec = [{"name": "setdrift/acme-b", "phase": "Failed", "containers": [{"name": "b", "reason": "Evicted" if ev == "evicted" else "Terminated"}]}]
    p, u = run(L, F, records=rec, invs=invb, pods=P, gone=G, retries=R)
    cov = p["coverage"]
    if ev == "blip":
        # one node read failed after its retries: named, no total then, and not counted against a, whose node answered
        assert u == set() and p["failed_reads"] == {"the cAdvisor of node node-b couldn't be read": {"reads": 1, "at": "1100"}}, (p["failed_reads"], u)
        assert cov["setdrift/a"]["measured"] == cov["setdrift/a"]["reads"] and cov["setdrift/b"]["unmeasured"] == "1100" and p["calls"] == 600, (cov, p["calls"])
    elif ev == "blipend":
        # a's pod ended at 1095, on a node that answered: node-b's failed read at 1100 isn't a's, so a's span doesn't run on through it
        assert u == set() and cov["setdrift/a"]["unmeasured"] == "" and cov["setdrift/b"]["unmeasured"] == "1100", cov
    elif ev == "retried":
        assert u == set() and p["retries"] == 2 and p["read_failures"] == 0, p
    elif ev == "pct95":
        assert len(u) == 1 and list(u)[0].startswith("the usage of setdrift/b, measured at 188 of 199 reads, 94.5%"), (u, cov)
    elif ev == "run60":
        assert len(u) == 1 and "the usage of setdrift/b, unmeasured for 65 s in a row from 1500 to 1560" in list(u)[0], u
    elif ev == "run55":
        assert u == set() and cov["setdrift/b"]["longest_unmeasured_s"] == 60, cov
    elif ev == "pct2":
        assert len(u) == 1 and list(u)[0].startswith("14 of 600 cAdvisor reads failed after their retries, 2.33%"), u
    elif ev == "gone":
        assert u == set() and p["failed_reads"] == {}, (u, p["failed_reads"])
        assert p["gone_nodes"] == [{"node": "node-b", "at": "1500 to 1560 (13 reads)", "pods": ["setdrift/acme-b"]}], p["gone_nodes"]
    elif ev == "gonelive":
        assert any("node node-b couldn't be read" in x for x in u) and p["gone_nodes"] == [], u
    elif ev in ("evicted", "preempt"):
        assert u == set() and p["gone_nodes"] == [] and p["read_failures"] == 0 and cov["setdrift/b"]["measured"] >= cov["setdrift/b"]["reads"] - 1, (u, cov)
    else:
        raise SystemExit("no cloud case " + ev)
elif case == "cronburst":
    # a CronJob burst: 30 Job pods, each read once, its start and finish tied by containerID, measured from its start and labeled an average
    L, rec, P = [], [], []
    for t in range(1000, 1100, 5):
        L += [cpu(t, "a", t / 10.0), ws(t, "a", 40)]
        P.append(("%d setdrift acme-7d9=node-a %s" % (t, " ".join("j-%d=node-a" % i for i in range(30)) if t == 1050 else "")).rstrip())
    for i in range(30):
        h = "%064x" % (0xc0ffee00 + i)
        cg = "/k/cri-containerd-%s.scope" % h
        L += ["1050 1048000 container_cpu_usage_seconds_total setdrift j-%d job %s 1.5" % (i, cg),
              "1050 - container_memory_working_set_bytes setdrift j-%d job %s %d" % (i, cg, 30 * 1048576)]
        rec.append({"name": "setdrift/j-%d" % i, "job": "acme-sync", "phase": "Succeeded",
                    "containers": [{"name": "job", "id": "containerd://" + h, "started": 1040, "finished": 1046}]})
    p, u = run(L, records=rec, invs=inv[:0], pods=P)
    assert u == set() and p["containers"]["setdrift/job"]["cpu_from_start"] == 30 and p["containers"]["setdrift/job"]["cpu_m"]["max"] == 300.0, (u, p["containers"].get("setdrift/job"))
elif case == "untied":
    # the watch saw this container's instances by id, and not the one cAdvisor read: no start of theirs is used, so it's unmeasured
    h, other = "%064x" % 1, "%064x" % 2
    L = [cpu(t, "a", t / 10.0) for t in range(1000, 1030, 5)] + [ws(t, "a", 40) for t in range(1000, 1030, 5)]
    L += ["1020 1020000 container_cpu_usage_seconds_total setdrift acme-7d9 j /k/%s 2.0" % h, "1020 - container_memory_working_set_bytes setdrift acme-7d9 j /k/%s 1048576" % h]
    p, u = run(L, records=[{"name": "setdrift/acme-7d9", "containers": [{"name": "j", "id": "containerd://" + other, "started": 1000, "finished": 1004}]}])
    assert u == {"the CPU of setdrift/acme-7d9/j, read with no rate between two readings and no start of that instance to rate its first from"}, u
elif case == "restartmissed":
    # a restart the watch missed: the second instance's one reading at 1300 takes no start of the first, read until 1285, so it's unmeasured
    L = [cpu(t, "a", t / 10.0) for t in range(1000, 1290, 5)] + [ws(t, "a", 40) for t in range(1000, 1290, 5)]
    L += ["1300 1300000 container_cpu_usage_seconds_total setdrift acme-7d9 a /k/a2@acme-7d9 2.0", ws(1300, "a", 40).replace("/k/a@", "/k/a2@")]
    p, u = run(L, records=[{"name": "setdrift/acme-7d9", "containers": [{"name": "a", "runStarted": 1000}]}])
    assert "the CPU of setdrift/acme-7d9/a, read with no rate between two readings and no start of that instance to rate its first from" in u, u
elif case == "stall":
    # the runner stalled 100 s between two reads: 19 reads missed, 95 s in a row, which fails; a 20 s stall is only named
    inva = [{"pods": [{"namespace": "setdrift", "phase": "Running", "containers": [{"name": "a"}], "initContainers": []}]}]
    for gap, fails in ((100, True), (20, False)):
        ts = [1000 + 5 * i for i in range(100)]
        ts = ts + [ts[-1] + gap + 5 * i for i in range(100)]
        L = []
        for t in ts:
            L += [cpu(t, "a", t / 10.0), ws(t, "a", 40)]
        p, u = run(L, invs=inva)
        assert p["stalls"] == ["1495 to %d (%d s)" % (1495 + gap, gap)], p["stalls"]
        assert bool(u) == fails and (not fails or any("unmeasured for 95 s in a row from 1495 to 1595" in x for x in u)), (gap, u, p["coverage"])
elif case == "cutline":
    # a cut line in cadvisor-failed.txt, a time alone: a failed read whose target wasn't kept, named so
    L = []
    for t in range(1000, 2000, 5):
        L += [cpu(t, "a", t / 10.0), ws(t, "a", 40)]
    p, u = run(L, ["1100"])
    assert list(p["failed_reads"]) == ["a read whose target the sampler didn't record, a cut line in cadvisor-failed.txt"] and u == set(), (p["failed_reads"], u)
elif case == "jobwindow":
    # a Job container the watch saw run from 1100 to 1130 over node reads that worked, and cAdvisor never had: not "ended between reads"
    L, P = [], []
    for t in range(1000, 1200, 5):
        L += [cpu(t, "a", t / 10.0), ws(t, "a", 40)]
        P.append("%d setdrift acme-7d9=node-a%s" % (t, " j-1=node-a" if 1100 <= t <= 1130 else ""))
    rec = [{"name": "setdrift/j-1", "job": "acme-sync", "phase": "Succeeded", "containers": [{"name": "sync", "started": 1100, "finished": 1130}],
            "limits": [{"name": "sync"}]}]
    p, u = run(L, records=rec, pods=P)
    assert p["unsampled"] == ["setdrift/sync (job)"] and "over 6 reads of its node that didn't have it and 0 that failed" in p["unsampled_why"]["setdrift/sync (job)"], p["unsampled_why"]
else:
    raise SystemExit("no case " + case)
PY
# the cases read every 5 s, as the sampler does by default
unm() { FOOTPRINT_CADVISOR_INTERVAL=5 python3 -I -B "$tmp/unmeasured.py" "$here" "$1"; }
expect "the review's repro: a node failing from the 3rd read to the end gives no total then, and fails" unm tail
expect "a node read that failed mid-run gives no total then, though last readings would hold it" unm mid
expect "a namespace's pod list that failed gives no total then, and fails" unm podlist
expect "a container gone from a read that succeeded, as an evicted pod's, has ended, nothing unread" unm ended
expect "a replaced pod's first read, before its CPU has a rate, is left out and named" unm replaced
expect "a Job with one cAdvisor refresh is measured from its start, its stale reads named" unm short
expect "and with no start from any record it has no CPU measure, which fails" unm nostart
expect "CPU readings with no working set have no memory measure, which fails" unm nomem
expect "the window from a start: the latest start before the reading, a second added, none under a second" unm startwindow
expect "a metrics API sample with a unit that isn't a quantity is unmeasured and named, never 0" unm units
expect "a metrics API sample that failed gives no total then" unm topfailed
expect "a time a read failed is never given, and missing names who was unmeasured, not a failed time" unm held
say "the coverage bound: routine cloud events warn and name their gaps, and only reads past the bound fail"
expect "one node read that failed after its retries is named, not failed, and counts only against the pods on that node" unm cloud-blip
expect "and a pod that ended on a node that answered isn't held unmeasured through another node's failed read" unm cloud-blipend
expect "reads that worked on a retry are measured, the retries counted" unm cloud-retried
expect "a long-running container measured at under 95% of its reads fails, with 1.8% of reads failed" unm cloud-pct95
expect "and one unmeasured for 65 s in a row fails, at 96.7% measured" unm cloud-run60
expect "and 60 s in a row is within the bound" unm cloud-run55
expect "past 2% of all reads failed after retries fails, each container at 96.5%" unm cloud-pct2
expect "a node scale-down or spot VM taken at once, with PodGC's delay: the node gone and its pods ended, so it warns, never fails" unm cloud-gone
expect "but a gone node whose pods never showed ended stays a failed read" unm cloud-gonelive
expect "a spot VM's graceful shutdown, its pod Failed and off the pod list, fails nothing" unm cloud-preempt
expect "an evicted pod ends its series, nothing failed" unm cloud-evicted
expect "a CronJob burst of 30 Job pods read once each, tied to their starts and finishes by containerID, labeled averages" unm cronburst
expect "an instance the watch didn't see by id takes no start of the others, so it's unmeasured" unm untied
expect "a restart the watch missed takes no start of the instance before, so it's unmeasured" unm restartmissed
expect "a 100 s stall between reads fails, a 20 s one is named" unm stall
expect "a cut line in cadvisor-failed.txt is a failed read named as one" unm cutline
expect "a Job the watch saw running over reads that worked isn't said to have ended between reads" unm jobwindow

say "a run within budget"
bud '# limits\npods: 3\nrequests_cpu_m: 1000   # millicores\nrbac_rules: 100\ncloud_resources: 0\nservice_accounts: 10\n'
run=kind-unit-$(stamp 1)
r1=$run
rc=0
run_once "$run" "$budget" || rc=$?
expect "end passes within budget" test "$rc" = 0
expect "one running pod, three long-running containers counting the native sidecar, and an init container" t '.totals.pods == 1 and .totals.containers == 3 and .totals.sidecars == 1 and .totals.init_containers == 1'
expect "the finished Job's pod is counted apart, not in requests" t '.totals.finished_pods == 1 and (.workloads.finished_pods[0].name == "acme-rbac-sync-1-x2")'
expect "requests: the init container plus the sidecar before it, against the main containers plus the sidecar, plus the overhead" t '.totals.requests_cpu_m == 215 and .totals.requests_memory_mib == 216'
expect "limits take the same rule, the sidecar's limit included" t '.totals.limits_cpu_m == 1010 and .totals.limits_memory_mib == 1056'
expect "restarts are counted with why the container last stopped" t '.totals.restarts == 1 and .workloads.pods[0].containers[0].reasons == ["Error"] and .totals.oom_killed == 0'
expect "each container's request and limit is its own total" t '.totals["container.agent.requests_memory_mib"] == 128 and .totals["container.gatekeeper.limits_cpu_m"] == 1000 and .totals["container.proxy.limits_memory_mib"] == 16'
expect "only SetDrift's ClusterRole, and the Role bound to its ServiceAccount" t '.totals.cluster_roles == 1 and .totals.roles == 1 and ([.rbac.clusterRoles[].name] == ["acme"])'
expect "the other namespace's own Role is left out" t '[.rbac.roles[].name] == ["shop/setdrift-reads"]'
expect "each resource once, whatever its verbs; a CRD group apart" t '.totals.rbac_rules == 6 and .totals.rbac_resources == 5 and .totals.rbac_custom_groups == 1'
expect "a named group's * read only is a read wildcard, not a wildcard, and nothing writes" t '.totals.rbac_wildcards == 0 and .totals.rbac_read_wildcards == 1 and .totals.rbac_write_verbs == 0'
expect "the custom group is argoproj.io, and * isn't one" t '.rbac.custom_groups == ["argoproj.io"]'
expect "bindings: SetDrift's ClusterRoleBinding and RoleBinding" t '.totals.bindings == 2'
expect "jobs: the CronJob's two runs, the install Job and the hook Job only the watch saw, not the old one" t '.totals.job_runs == 4 and .totals.install_job_runs == 2 and .totals.cronjobs == 1'
expect "the hook Job's pod: its end state and how long it ran" t '.workloads.job_pods == [{"name": "setdrift/acme-hook-q8", "job": "acme-hook", "phase": "Succeeded", "containers": [{"name": "hook", "reason": "Completed", "exitCode": 0}], "seconds": 3}] and .totals.job_seconds_max == 3 and .totals.job_pod_failures == 0'
expect "CronJob runs an hour count over at least an hour" t '.totals.cronjob_runs_per_hour == 2'
expect "the CronJob kept 2 Jobs, within the 5 its default history limits keep" t '.totals.jobs_retained_max == 2 and (.cronjob_history.over_limits | length) == 0 and .cronjob_history.most.keeps == 5'
expect "its clean leftovers check counts 0 left" t '.leftovers.checked and .totals.leftovers == 0'
expect "nothing was unreadable" t '.unreadable == []'
expect "usage comes from cAdvisor, the working sets' total 65 MiB and the CPU rates' 16m" t '.usage.measured and .usage.source == "cadvisor" and .usage.samples >= 2 and .totals.usage_memory_peak_mib == 65 and .totals.usage_cpu_peak_m == 16'
expect "each container's working set peak, p95 and median" t '.totals["container.agent.usage_memory_peak_mib"] == 40 and .totals["container.agent.usage_memory_p50_mib"] == 40 and .totals["container.gatekeeper.usage_cpu_p95_m"] == 3 and .totals["container.agent.usage_cpu_p99_m"] == 12'
expect "peaks per container: p50 to max, the working set's peak, max_usage only shown, the limit and its percent" t '.peaks.measured and .peaks.cloud == "kind" and .peaks.containers["setdrift/gatekeeper"] == {"kind": "long-running", "pods": 1, "samples": .peaks.containers["setdrift/gatekeeper"].samples, "cpu_m": {"p50": 3, "p90": 3, "p95": 3, "p99": 3, "max": 3}, "memory_mib": {"p50": 20, "p90": 20, "p95": 20, "p99": 20, "max": 20}, "memory_peak_mib": 20, "memory_peak_source": "container_memory_working_set_bytes", "memory_max_usage_mib": 25, "limits": {"cpu_m": 1000, "memory_mib": 512}, "cpu_pct_of_limit": 0, "memory_pct_of_limit": 4}'
expect "the sidecar's peak against its own limit, and a container with no CPU limit has no percent" t '.peaks.containers["setdrift/proxy"].memory_pct_of_limit == 31 and .peaks.containers["setdrift/agent"].cpu_pct_of_limit == null'
expect "the init container and the finished Job pod's, which ran with no reading, are named, not failed" t '.peaks.unsampled == ["setdrift/init (init)", "setdrift/sync (finished)"] and .unreadable == []'
expect "and the report has the peaks table" sh -c "grep -q '^| setdrift/gatekeeper | long-running | 3 / 3 / 3 / 3 / 3 | 1000 | 0% | 20 / 20 / 20 / 20 / 20 | 20 | 512 | 4% |' '$tmp/runs/$run/report.md' && grep -q 'setdrift/init (init) ran with no cAdvisor reading' '$tmp/end.err'"
expect "the final cAdvisor read came after the sampler stopped" sh -c "test \"\$(tail -1 '$tmp/runs/$run/footprint/cadvisor-samples.txt' | cut -d' ' -f1)\" -ge \"\$(stat -c %Y '$tmp/runs/$run/footprint/stop' 2>/dev/null || stat -f %m '$tmp/runs/$run/footprint/stop')\""
expect "CPU throttling from cAdvisor, the most of any container, only SetDrift's namespaces" t '.totals.cpu_throttled_pct_max == 25 and (.throttling | keys) == ["setdrift/acme-7d9/agent", "setdrift/acme-7d9/gatekeeper"]'
expect "Secrets are counted, never read, Helm's history apart" t '.totals.secrets == 1 and .totals.helm_release_secrets == 1 and (.objects.secrets | keys) == ["count", "names", "types"]'
expect "kubectl was never asked for a Secret" sh -c "! grep -i secret '$fake/calls'"
expect "every Secret list asked for a Table with no object" sh -c "grep -q /secrets '$fake/proxy-calls' && ! grep /secrets '$fake/proxy-calls' | grep -v 'includeObject=None.*accept=application/json;as=Table;v=v1;g=meta.k8s.io\$'"
expect "nothing past a Secret's namespace, name and type reached a file" sh -c "! grep -rq not-kept-marker '$tmp/runs/$run'"
expect "the namespace's default ServiceAccount isn't counted" t '.totals.service_accounts == 1 and .objects.serviceAccounts == ["setdrift/acme"]'
expect "kube-root-ca.crt isn't counted as SetDrift's ConfigMap" t '.totals.configmaps == 1'
expect "the PriorityClass of the release is counted, not the cluster's" t '.totals.priority_classes == 1'
expect "the claim's storage is counted" t '.totals.pvcs == 1 and .totals.pvc_storage_mib == 314'
expect "egress: the allowed flags, = or a value after, not the CA file or the listen address" t '.egress.config == ["destination=ingest", "gate-service=acme-gatekeeper", "ingest-url=https://ingest.shop.example:8443"] and .totals.egress_endpoints == 3'
expect "a flag that looks like an address and isn't known is recorded" t '.egress.unknown_flags == ["telemetry-endpoint=collector.shop.example:4317"] and .totals.egress_unknown_flags == 1'
expect "and the report warns of it" grep -q 'WARNING: flags that look like an address.*telemetry-endpoint' "$tmp/end.err"
expect "a NetworkPolicy to one address isn't open" t '.totals.egress_open_peers == 0'
expect "registry reads off, each image says why, and the images' total isn't measured" t '.totals.images == 2 and (.images_skipped | length) == 2 and (.totals | has("images_total_mib") | not) and .registry_off'
expect "and the report names it" grep -q 'nothing measured this run: .*images_total_mib (registry reads off)' "$tmp/end.err"
expect "containers with no CPU limit are counted, the agent and the sidecar" t '.totals.containers_without_cpu_limit == 2 and .totals.containers_without_memory_limit == 0'
expect "the agent's image is read by the digest the node pulled" t '.images["ghcr.io/setdrift/agent:v0.6.1"].ref == "ghcr.io/setdrift/agent@sha256:aa"'
expect "no cloud resources" t '.totals.cloud_resources == 0'
expect "run.json and footprint.json name the kind of run, the cluster and its UID" t '.run_kind == "kind-unit" and .cluster == "sd-footprint-1229120000" and .cluster_uid == "11111111-aaaa-bbbb-cccc-000000000001"'
expect "report.md has the table" grep -q '^| Pods | 1 | 3 | - |' "$tmp/runs/$run/report.md"
expect "no earlier run to diff with" jq -e '.previous == null' "$tmp/runs/$run/footprint-diff.json"
expect "the raw lists are gone" sh -c "! ls -d '$tmp'/runs/$run/footprint/raw-* 2>/dev/null"
expect "the sampler stopped" sh -c "! kill -0 \$(cat '$tmp/runs/$run/footprint/sampler.pid') 2>/dev/null"
expect "and its watches with it" no_proc "footprint.sh sample --keep $tmp/runs/$run"
expect "and no kubectl watch is left" no_proc "$fake/bin/kubectl" "--watch"
expect "and nothing else of the sampler's process group, grandchildren too" no_group "$(cat "$tmp/runs/$run/footprint/sampler.pid")"

say "a URL with credentials in it is written without them"
cp "$fake/ns-deployments.json" "$fake/ns-deployments.ok"
# the userinfo is put together here, so the secret scan finds no credential URL written out
at=@
jq --arg a "https://acme:not-kept-pa55${at}ingest.shop.example:8443/v1?token=not-kept-tok&shop=1#not-kept-frag" \
  --arg b "--trace-url=http://ops:not-kept-pw${at}trace.shop.example:4318/x?key=not-kept-key" \
  '.items[0].spec.template.spec.containers[0].args += ["--ingest-url", $a, $b]' "$fake/ns-deployments.ok" >"$fake/ns-deployments.json"
run=kind-cred-$(stamp 65)
run_once "$run" "$budget" || true
cp "$fake/ns-deployments.ok" "$fake/ns-deployments.json"
expect "a known flag's userinfo and query values are hidden" t '.egress.config | index("ingest-url=https://<hidden>@ingest.shop.example:8443/v1?token=<hidden>&shop=<hidden>#<hidden>")'
expect "and an unknown flag's, which still reads as an address" t '.egress.unknown_flags | index("trace-url=http://<hidden>@trace.shop.example:4318/x?key=<hidden>")'
expect "nothing of either credential reached any file of the run, or the report" sh -c "! grep -rq not-kept- '$tmp/runs/$run' && ! grep -q not-kept- '$tmp/end.err'"
expect "the scrub: userinfo with no scheme, a query with no value, and a plain name kept as it is" py 'assert f.scrub_value("u:p@host:443") == "<hidden>@host:443" and f.scrub_value("https://h/p?a") == "https://h/p?a=<hidden>" and f.scrub_value("ingest") == "ingest"'

say "a breach, a warning at 80%, cloud blocks and the budget file's errors"
bud 'pods: 0\nrequests_cpu_m: 100\nrbac_rules: 7\ncontainers: 3\n'
rc=0
FOOTPRINT_BUDGET=$budget fp check --keep "$tmp/runs/$r1" 2>"$tmp/check.err" || rc=$?
expect "check fails on a breach" test "$rc" = 1
expect "it lists each item over" sh -c "grep -q 'OVER BUDGET: pods is 1' '$tmp/check.err' && grep -q 'OVER BUDGET: requests_cpu_m is 215' '$tmp/check.err'"
expect "an item at 80% or more warns" grep -q 'WARNING: rbac_rules is 6, 86% of its budget of 7' "$tmp/check.err"
expect "an item at its budget warns, not fails" grep -q 'WARNING: containers is 3, 100%' "$tmp/check.err"
bud 'pods: 0\nkind:\n  pods: 3\neks:\n  pods: 0\n'
rc=0
FOOTPRINT_BUDGET=$budget fp check --keep "$tmp/runs/$r1" 2>"$tmp/check.err" || rc=$?
expect "a cloud's block replaces the number above on that cloud" test "$rc" = 0
cp -R "$tmp/runs/$r1" "$tmp/runs/eks-unit-$(stamp 9)"
jq '.cloud = "eks"' "$tmp/runs/$r1/footprint.json" >"$tmp/runs/eks-unit-$(stamp 9)/footprint.json"
bud 'usage_memory_peak_mib: 10\ncontainer.agent.usage_memory_peak_mib: 10\n'
rc=0
FOOTPRINT_BUDGET=$budget fp check --keep "$tmp/runs/eks-unit-$(stamp 9)" 2>"$tmp/check.err" || rc=$?
expect "usage over budget off kind only warns, until a cloud run calibrates it" sh -c "test $rc = 0 && grep -q 'WARNING: usage_memory_peak_mib is 65, over its budget of 10, not yet calibrated on eks' '$tmp/check.err' && ! grep -q 'OVER BUDGET' '$tmp/check.err'"
bud 'eks:\n  usage_memory_peak_mib: 10\n'
rc=0
FOOTPRINT_BUDGET=$budget fp check --keep "$tmp/runs/eks-unit-$(stamp 9)" 2>"$tmp/check.err" || rc=$?
expect "and fails once the cloud's block sets it" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: usage_memory_peak_mib is 65' '$tmp/check.err'"
bud 'pods: 3\nnot_measured_here: 1\n'
rc=0
FOOTPRINT_BUDGET=$budget fp check --keep "$tmp/runs/$r1" 2>"$tmp/check.err" || rc=$?
expect "an item footprint.py doesn't measure fails the check" sh -c "test $rc = 1 && grep -q \"not_measured_here isn't an item\" '$tmp/check.err' && ! grep -q 'OVER BUDGET' '$tmp/check.err'"
# check_with takes a jq edit of footprint.json and budget lines, checks the first run against them, and gives back the status, its report in check.err
check_with() {
  local rc=0 keep=${3:-$tmp/runs/$r1}
  bud "$2"
  cp "$keep/footprint.json" "$tmp/fp.keep"
  jq "$1" "$tmp/fp.keep" >"$keep/footprint.json"
  FOOTPRINT_BUDGET=$budget fp check --keep "$keep" 2>"$tmp/check.err" || rc=$?
  mv "$tmp/fp.keep" "$keep/footprint.json"
  return "$rc"
}
rc=0
check_with 'del(.totals.usage_cpu_p95_m) | .usage.measured = false' 'pods: 3\nusage_cpu_p95_m: 1\n' || rc=$?
expect "a usage item may have nothing measured on a run that read no usage, and is named" sh -c "test $rc = 0 && grep -q 'nothing measured this run: .*usage_cpu_p95_m' '$tmp/check.err'"
rc=0
check_with 'del(.totals.usage_cpu_p95_m)' 'pods: 3\nusage_cpu_p95_m: 1\n' || rc=$?
expect "but fails on a run that read usage, which measured less" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: usage_cpu_p95_m has a budget but nothing measured it; usage was read' '$tmp/check.err'"
rc=0
check_with 'del(.totals.usage_cpu_p95_m) | .cloud = "eks"' 'pods: 3\nusage_cpu_p95_m: 1\n' || rc=$?
expect "and warns there off kind, where usage isn't calibrated" sh -c "test $rc = 0 && grep -q 'WARNING: usage_cpu_p95_m has a budget but nothing measured it; usage was read.*not yet calibrated on eks' '$tmp/check.err'"
rc=0
check_with 'del(.totals.pods)' 'pods: 3\n' || rc=$?
expect "any other item with a budget and nothing measured fails" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: pods has a budget but nothing measured it' '$tmp/check.err'"
rc=0
check_with '.' 'container.web.usage_memory_peak_mib: 100\n' || rc=$?
expect "a container line naming a container that never ran fails" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: container.web.usage_memory_peak_mib names a container that never ran' '$tmp/check.err'"
rc=0
check_with 'del(.totals["container.agent.usage_memory_peak_mib"])' 'container.agent.usage_memory_peak_mib: 100\n' || rc=$?
expect "a container line for a container that ran, with nothing measured, fails" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: container.agent.usage_memory_peak_mib has a budget and its container ran, but nothing measured it' '$tmp/check.err'"
rc=0
check_with 'del(.totals["container.agent.requests_cpu_m"])' 'container.agent.requests_cpu_m: 100\n' || rc=$?
expect "and so does a request line" test "$rc" = 1
rc=0
check_with 'del(.totals.usage_memory_peak_mib)' 'pods: 3\n' || rc=$?
expect "a core usage item with nothing measured fails on kind" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: usage_memory_peak_mib has a budget but nothing measured it' '$tmp/check.err'"
rc=0
check_with 'del(.totals.usage_memory_peak_mib) | .cloud = "eks"' 'pods: 3\n' || rc=$?
expect "and only warns off kind, where usage isn't calibrated" sh -c "test $rc = 0 && grep -q 'WARNING: usage_memory_peak_mib has a budget but nothing measured it.*not yet calibrated on eks' '$tmp/check.err'"
rc=0
check_with '.registry_off = false' 'pods: 3\n' || rc=$?
expect "the images' total with an image whose size wasn't read fails, unless the registry reads are off by hand" sh -c "test $rc = 1 && grep -q \"OVER BUDGET: images_total_mib has a budget but nothing measured it; the size of .* couldn't be read\" '$tmp/check.err'"
rc=0
check_with '.totals.pods = 0' 'pods: 3\n' || rc=$?
expect "a run with no SetDrift pod in any inventory fails, it measured nothing of SetDrift" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: no SetDrift pod was running in any inventory' '$tmp/check.err'"
rc=0
check_with '.unreadable = ["after-install inventory: roles"]' 'pods: 3\n' || rc=$?
expect "anything unreadable fails the check, by name" sh -c "test $rc = 1 && grep -q \"OVER BUDGET: couldn't read, so these weren't measured: after-install inventory: roles\" '$tmp/check.err'"
rc=0
check_with '.' 'containers_without_cpu_limit: 0\n' || rc=$?
expect "a container with no CPU limit fails a budget of 0, as the repository's sets" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: containers_without_cpu_limit is 2, over its budget of 0' '$tmp/check.err' && grep -qx 'containers_without_cpu_limit: 0' '$here/footprint-budget.yaml'"
rc=0
check_with 'del(.totals["container.agent.usage_memory_peak_mib"]) | .cloud = "eks" | .usage.measured = false' 'container.agent.usage_memory_peak_mib: 100\n' || rc=$?
expect "off kind, where usage isn't calibrated, an unmeasured usage line on a run that read no usage is only named" sh -c "test $rc = 0 && grep -q 'nothing measured this run: .*container.agent.usage_memory_peak_mib' '$tmp/check.err'"
rc=0
check_with 'del(.totals["container.agent.usage_memory_peak_mib"]) | .cloud = "eks"' 'container.agent.usage_memory_peak_mib: 100\n' || rc=$?
expect "and on a run that read usage it warns, as its breach would" sh -c "test $rc = 0 && grep -q 'WARNING: container.agent.usage_memory_peak_mib has a budget but nothing measured it; usage was read.*not yet calibrated on eks' '$tmp/check.err'"
rc=0
check_with '.peaks.left_out = {"cpu": {"setdrift/acme-7d9/agent": {"reads": 2, "at": "1000, 1050"}}, "memory": {"setdrift/acme-7d9/proxy": {"reads": 1, "at": "1005"}}} | .peaks.reads = 11' 'pods: 3\n' || rc=$?
expect "each time a total left out is a warning, by container and time, never silent" sh -c "test $rc = 0 && grep -q 'WARNING: the CPU total leaves out 2 of 11 reads, where setdrift/acme-7d9/agent had no CPU measure, at 1000, 1050' '$tmp/check.err' && grep -q 'WARNING: the memory total leaves out 1 of 11 reads, where setdrift/acme-7d9/proxy had no memory measure, at 1005' '$tmp/check.err'"
# the pod watch's filter from footprint.sh, run on one running pod
sed -n "/^fp_pod_filter='/,/limits: /p" "$here/footprint.sh" | sed "1s/^fp_pod_filter='//;\$s/'\$//" >"$tmp/pod-filter.jq"
expect "the pod watch keeps when each running container started, for the CPU of one with a single refresh" sh -c "echo '{\"metadata\": {\"uid\": \"u\", \"namespace\": \"setdrift\", \"name\": \"acme-7d9\"}, \"status\": {\"containerStatuses\": [{\"name\": \"agent\", \"state\": {\"running\": {\"startedAt\": \"2026-12-29T12:00:00Z\"}}}]}}' |
  jq -e -f '$tmp/pod-filter.jq' | jq -e '.containers[0].runStarted == 1798545600'"
expect "a metrics API sample that failed is kept with its time, and with cAdvisor read it isn't unreadable" \
  sh -c "grep -Eq '^[0-9]+ setdrift-agent\$' '$tmp/runs/$r1/footprint/samples-failed.txt' && jq -e '.usage.source == \"cadvisor\" and .unreadable == []' '$tmp/runs/$r1/footprint.json'"
# reagg copies a run outside the runs folder, so no later run diffs with it, changes its footprint folder with a command,
# then aggregates and checks the copy, giving back check's status
reagg() {
  local dst=$tmp/reagg/$2 rc=0
  rm -rf "$dst" "$tmp/hist-empty"
  mkdir -p "$tmp/hist-empty" "$tmp/reagg"
  cp -R "$tmp/runs/$1" "$dst"
  "$3" "$dst/footprint"
  python3 -I -B "$here/footprint.py" aggregate "$dst/footprint" "$dst/footprint.json" 2>"$tmp/check.err" || return 9
  python3 -I -B "$here/footprint.py" check "$dst/footprint.json" "$budget" "$tmp/hist-empty" "$dst/report.md" "$dst/diff.json" >>"$tmp/check.err" 2>&1 || rc=$?
  return "$rc"
}
# tail_fail keeps the agent's cAdvisor readings for the first two reads only, and writes the later reads as node-1's that failed, as the review's repro
tail_fail() {
  python3 -I -B - "$1" <<'PY'
import os, sys
d = sys.argv[1]
p = os.path.join(d, "cadvisor-samples.txt")
lines = open(p).read().splitlines()
times = sorted({int(l.split()[0]) for l in lines})
keep = set(times[:2])
open(p, "w").write("".join(l + "\n" for l in lines if l.split()[5] != "agent" or int(l.split()[0]) in keep))
open(os.path.join(d, "cadvisor-failed.txt"), "a").write("".join("%d node-1\n" % t for t in times[2:]))
PY
}
bud 'pods: 3\n'
rc=0
reagg "$r1" kind-tail-"$(stamp 20)" tail_fail || rc=$?
expect "a run whose node read fails from the 3rd read to the end, its container still running, fails and names the node" \
  sh -c "test $rc = 3 && grep -q \"OVER BUDGET: couldn't read, so these weren't measured: .*the cAdvisor of node node-1 couldn't be read at\" '$tmp/check.err'"
expect "and its totals leave out every failed read, never counting the agent as 0" \
  jq -e '.peaks.total_memory_reads <= 2 and .peaks.read_failures == (.peaks.reads - 2)' "$tmp/reagg/kind-tail-$(stamp 20)/footprint.json"
no_change() { :; }
rc=0
reagg "$r1" kind-same-"$(stamp 21)" no_change || rc=$?
expect "the same run aggregated again with nothing changed passes" test "$rc" = 0
# metrics_only leaves the run with no cAdvisor reading, so the metrics API is the usage source, and one of its samples failed
metrics_only() { : >"$1/cadvisor-samples.txt"; rm -f "$1/cadvisor-failed.txt"; printf '1000 setdrift acme-7d9 agent 10m 40Mi\n1010 setdrift acme-7d9 agent 10m 40Mi\n' >"$1/samples.txt"; echo '1005 setdrift' >"$1/samples-failed.txt"; }
rc=0
reagg "$r1" kind-top-"$(stamp 22)" metrics_only || rc=$?
expect "with the metrics API the usage source, a sample that failed fails the run and names its time" \
  sh -c "test $rc = 3 && jq -e '.usage.source == \"metrics-api\" and (.unreadable | index(\"the metrics API'\''s sample, which failed at 1005, so no usage total is given then\") != null)' '$tmp/reagg/kind-top-$(stamp 22)/footprint.json'"
bud 'pods: 3\npods: 4\n'
expect "an item set twice fails the check" sh -c "FOOTPRINT_BUDGET='$budget' '$here/footprint.sh' check --keep '$tmp/runs/$r1' 2>&1 | grep -q 'pods is set twice'"
bud 'eks:\n  pods: 3\n  pods: 4\n'
expect "so does one set twice in a cloud's block" sh -c "FOOTPRINT_BUDGET='$budget' '$here/footprint.sh' check --keep '$tmp/runs/$r1' 2>&1 | grep -q 'pods is set twice in the eks: block'"
bud 'eks:\n  pods: 3\neks:\n  pods: 4\n'
expect "and a second block for one cloud" sh -c "FOOTPRINT_BUDGET='$budget' '$here/footprint.sh' check --keep '$tmp/runs/$r1' 2>&1 | grep -q 'a second eks: block'"
bud 'allow cronjobs: a\nallow cronjobs: b\n'
expect "and a second allow line for one item" sh -c "FOOTPRINT_BUDGET='$budget' '$here/footprint.sh' check --keep '$tmp/runs/$r1' 2>&1 | grep -q 'a second allow cronjobs: line'"
bud 'pods: 3\n'
grep -v '^leftovers:' "$budget" >"$budget.x" && mv "$budget.x" "$budget"
rc=0
FOOTPRINT_BUDGET=$budget fp check --keep "$tmp/runs/$r1" 2>"$tmp/check.err" || rc=$?
expect "a budget without a core item fails the check" sh -c "test $rc = 1 && grep -q 'sets no leftovers' '$tmp/check.err'"
printf 'pods: one\n' >"$budget"
expect "a budget line that isn't a number fails the check" sh -c "! FOOTPRINT_BUDGET='$budget' '$here/footprint.sh' check --keep '$tmp/runs/$r1'"
bud 'pods: 3\nmars:\n  pods: 1\n'
expect "a block for a cloud that isn't one fails the check" sh -c "! FOOTPRINT_BUDGET='$budget' '$here/footprint.sh' check --keep '$tmp/runs/$r1'"
expect "the budget in the repository reads" python3 -I -B -c "import sys; sys.path.insert(0, '$here'); import footprint as f; f.budget_of('$here/footprint-budget.yaml')"

say "a check that crashes, or a footprint that can't be put together, fails with the reason"
cp "$tmp/runs/$r1/footprint.json" "$tmp/fp.keep"
echo '{"totals": ' >"$tmp/runs/$r1/footprint.json"
rc=0
FOOTPRINT_BUDGET=$budget fp check --keep "$tmp/runs/$r1" 2>"$tmp/check.err" || rc=$?
mv "$tmp/fp.keep" "$tmp/runs/$r1/footprint.json"
expect "a check on a corrupt footprint.json fails, and isn't called OVER BUDGET" sh -c "test $rc = 1 && grep -q 'FAILED: the budget check stopped with an error' '$tmp/check.err' && ! grep -q 'OVER BUDGET' '$tmp/check.err'"
printf 'pods: [\n' >"$tmp/budget-corrupt.yaml"
rc=0
FOOTPRINT_BUDGET=$tmp/budget-corrupt.yaml fp check --keep "$tmp/runs/$r1" 2>"$tmp/check.err" || rc=$?
expect "a check on a corrupt budget file fails" test "$rc" != 0
# broken_end takes a run folder name and a command that breaks one of the begin's files, begins, breaks it, ends with the API down so only
# what begin wrote is read, and gives back end's status
broken_end() {
  local keep=$tmp/runs/$1
  fp begin --context kind-shop --namespaces setdrift --keep "$keep" --cloud kind 2>/dev/null
  "$2" "$keep/footprint"
  touch "$fake/down"
  local rc=0
  FOOTPRINT_BUDGET=$budget fp end --keep "$keep" 2>"$tmp/end.err" || rc=$?
  rm -f "$fake/down"
  return "$rc"
}
no_inventory() { rm -f "$1"/inventory-*.json; }
corrupt_inventory() { echo '{"label": "begin", "pods": ' >"$1/inventory-begin.json"; }
empty_inventory() { : >"$1/inventory-begin.json"; }
corrupt_run_json() { echo '{"cloud": ' >"$1/run.json"; }
corrupt_samples() { printf 'not a sample at all\n\x00\xff\n' >>"$1/samples.txt"; }
corrupt_jobs() { echo '{"uid": ' >>"$1/jobs.jsonl"; }
corrupt_pods() { echo '{"uid": ' >>"$1/pods.jsonl"; }
corrupt_leftovers() { echo '{"label": ' >>"$1/leftovers.jsonl"; }
corrupt_run_env() { echo 'fp_context=$(' >"$1/run.env"; }
no_run_env() { rm -f "$1/run.env"; }
n=70
for broken in no_inventory corrupt_inventory empty_inventory corrupt_run_json corrupt_samples corrupt_jobs corrupt_pods corrupt_leftovers corrupt_run_env no_run_env; do
  n=$((n + 1))
  rc=0
  broken_end "kind-broken-$(stamp "$n")" "$broken" || rc=$?
  expect "an end on $broken fails with the reason, not OVER BUDGET ($rc)" sh -c "test $rc != 0 && grep -q 'FAILED' '$tmp/end.err' && ! grep -q 'OVER BUDGET' '$tmp/end.err'"
  expect "and stops the sampler with all of its process group" no_group "$(cat "$tmp/runs/kind-broken-$(stamp "$n")/footprint/sampler.pid")"
done
cut_short() { printf '{"uid": "x' >>"$1/pods.jsonl"; printf '1 setdrift acme-7d9 agent 1' >>"$1/samples.txt"; }
cut_last_line() {
  local keep
  keep=$tmp/runs/kind-cut-$(stamp 90)
  fp begin --context kind-shop --namespaces setdrift --keep "$keep" --cloud kind 2>/dev/null
  fp_stop_now "$keep/footprint"
  cut_short "$keep/footprint"
  python3 -I -B "$here/footprint.py" aggregate "$keep/footprint" "$keep/footprint.json"
}
# fp_stop_now takes a footprint folder and stops its sampler, so nothing writes after the cut line
fp_stop_now() {
  touch "$1/stop"
  for _ in $(seq 40); do kill -0 "$(cat "$1/sampler.pid")" 2>/dev/null || return 0; sleep 0.25; done
}
expect "only a last line cut short, with no newline, is skipped, as a stopped watch or sampler leaves it" cut_last_line

say "a measurement that breaks during the run fails the end"
bud 'pods: 3\n'
run=kind-endinv-$(stamp 91)
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud kind 2>/dev/null
echo '{"label": "leftovers-1", "at": 1, "scope": "setdrift", "stage": "cluster", "objects": []}' >>"$tmp/runs/$run/footprint/leftovers.jsonl"
cp "$fake/ns-configmaps.json" "$fake/ns-configmaps.ok"
echo '{"items": [' >"$fake/ns-configmaps.json"
rc=0
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || rc=$?
mv "$fake/ns-configmaps.ok" "$fake/ns-configmaps.json"
expect "an end inventory that stops with an error fails the check, and says so" sh -c "test $rc = 1 && grep -q 'the end inventory, which stopped with an error' '$tmp/end.err'"
run=kind-dead-$(stamp 92)
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud kind 2>/dev/null
kill "$(cat "$tmp/runs/$run/footprint/sampler.pid")"
sleep 1
echo '{"label": "leftovers-1", "at": 1, "scope": "setdrift", "stage": "cluster", "objects": []}' >>"$tmp/runs/$run/footprint/leftovers.jsonl"
rc=0
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || rc=$?
expect "a sampler that died mid-run, with no reason left, fails the check" sh -c "test $rc = 1 && grep -q \"the sampler, which wasn't running at the end\" '$tmp/end.err'"
run=kind-garbage-$(stamp 93)
touch "$fake/watch-garbage"
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud kind 2>/dev/null
for _ in $(seq 40); do [[ ! -s $tmp/runs/$run/footprint/watch-errors.txt ]] || break; sleep 0.25; done
rm -f "$fake/watch-garbage"
echo '{"label": "leftovers-1", "at": 1, "scope": "setdrift", "stage": "cluster", "objects": []}' >>"$tmp/runs/$run/footprint/leftovers.jsonl"
rc=0
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || rc=$?
expect "a watch whose records jq can't read fails the check, and names it" sh -c "test $rc = 1 && grep -q \"the pods watch's records in setdrift, which jq couldn't read\" '$tmp/end.err'"

say "a second run of the same kind diffs with the latest before it, one of another kind doesn't"
bud 'pods: 3\n'
run=kind-other-$(stamp 2)
run_once "$run" "$budget" || true
expect "a run of another kind has no earlier run to diff with" jq -e '.previous == null' "$tmp/runs/$run/footprint-diff.json"
sleep 1
jq '.items[0].spec.containers += [{"name": "sync", "image": "ghcr.io/setdrift/agent:v0.6.1", "resources": {"requests": {"cpu": "10m"}, "limits": {"memory": "64Mi"}}}]' "$fake/ns-pods.json" >"$fake/p" && mv "$fake/p" "$fake/ns-pods.json"
echo 'sync 2 10 12' >>"$fake/cadvisor-usage.txt"
run=kind-unit-$(stamp 3)
r3=$run
rc=0
run_once "$run" "$budget" || rc=$?
expect "the second run passes" test "$rc" = 0
expect "footprint-diff.json names the first run of its kind, not the other kind's" jq -e --arg r "$r1/footprint.json" '.previous | endswith($r)' "$tmp/runs/$run/footprint-diff.json"
expect "it shows the containers grew from 3 to 4" jq -e '.changes.containers == [3, 4]' "$tmp/runs/$run/footprint-diff.json"
expect "report.md says what grew" grep -q 'Grew since the last kind-unit run: .*containers 3 to 4' "$tmp/runs/$run/report.md"
sleep 1
run=kind-unit-$(stamp 6)
run_once "$run" "$budget" || true
expect "a third run diffs with the second, the latest before it" jq -e --arg r "$r3/footprint.json" '.previous | endswith($r)' "$tmp/runs/$run/footprint-diff.json"

say "an uninstall before the end"
run=kind-unit-$(stamp 7)
FOOTPRINT_BUDGET=$budget
export FOOTPRINT_BUDGET
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud kind --cluster sd-footprint-1229120000 2>/dev/null
fp mark after-install --keep "$tmp/runs/$run" 2>/dev/null
touch "$fake/uninstalled"
fp mark after-uninstall --keep "$tmp/runs/$run" 2>/dev/null
fp end --keep "$tmp/runs/$run" 2>/dev/null || true
rm -f "$fake/uninstalled"
expect "the totals are the most any inventory showed, not the last one's" t '.totals.pods == 1 and .totals.containers == 4 and (.measured_at | IN("end", "after-uninstall") | not)'
expect "and the run says what it left" t '.left_after_run.label == "end" and .left_after_run.pods == 0'

say "RBAC through a binding to a cluster role, and writes"
jq '.items += [{"metadata": {"name": "acme-admin"}, "roleRef": {"kind": "ClusterRole", "name": "cluster-admin"}, "subjects": [{"kind": "ServiceAccount", "namespace": "setdrift", "name": "acme"}]},
  {"metadata": {"name": "everyone-in-setdrift", "namespace": "shop"}, "roleRef": {"kind": "Role", "name": "web"}, "subjects": [{"kind": "Group", "name": "system:serviceaccounts:setdrift"}]}]' \
  "$fake/clusterrolebindings.ok" >"$fake/clusterrolebindings.json"
run=kind-rbac-$(stamp 10)
rc=0
run_once "$run" "$budget" || rc=$?
expect "a binding of SetDrift's ServiceAccount to cluster-admin counts cluster-admin's rules" t '([.rbac.clusterRoles[].name] | sort) == ["acme", "cluster-admin"] and .totals.rbac_rules == 9'
expect "its * group, resource, verb and nonResourceURL are wildcards, and its * verbs writes" t '.totals.rbac_wildcards == 2 and .totals.rbac_write_verbs == 2'
expect "and fails the run" sh -c "test $rc = 1 && grep -q \"OVER BUDGET: SetDrift's RBAC can write\" '$tmp/end.err'"
expect "a Group of every ServiceAccount in a release namespace is a SetDrift subject" t '.totals.bindings == 4'
cp "$fake/clusterrolebindings.ok" "$fake/clusterrolebindings.json"
jq '.items += [{"metadata": {"name": "acme-roles", "labels": {"app.kubernetes.io/name": "setdrift-agent"},
    "annotations": {"meta.helm.sh/release-name": "acme", "meta.helm.sh/release-namespace": "setdrift"}},
  "rules": [{"apiGroups": ["rbac.authorization.k8s.io"], "resources": ["clusterroles"], "resourceNames": ["acme-crds"], "verbs": ["get", "create", "update"]}]},
  {"metadata": {"name": "acme-crds", "labels": {"app.kubernetes.io/name": "setdrift-agent"}}, "rules": [{"apiGroups": ["argoproj.io"], "resources": ["*"], "verbs": ["get", "list", "watch"]}]}]' \
  "$fake/clusterroles.ok" >"$fake/clusterroles.json"
bud 'cluster_roles: 1\nrbac_rules: 7\nrbac_write_verbs: 0\nallow cluster_roles: *-roles *-crds\nallow rbac_rules: *-roles *-crds\n'
run=kind-rbac-$(stamp 11)
rc=0
run_once "$run" "$budget" || rc=$?
expect "the role syncer's create and update of its own -crds ClusterRole are allowed writes" t '.totals.rbac_write_verbs == 0 and (.rbac.allowed_writes | length) == 2'
expect "its ClusterRoles and their rules, allowed by name, don't count against the budget" sh -c "test $rc = 0 && grep -q 'Allowed by name in the budget, not counted: cluster_roles acme-crds, cluster_roles acme-roles' '$tmp/end.err'"
jq '(.items[] | select(.metadata.name == "acme-roles") | .rules[0].verbs) += ["patch"]' "$fake/clusterroles.json" >"$fake/c" && mv "$fake/c" "$fake/clusterroles.json"
run=kind-rbac-$(stamp 12)
rc=0
run_once "$run" "$budget" || rc=$?
expect "a write past create and update fails, even from the role syncer" sh -c "test $rc = 1 && grep -q 'acme-roles: patch rbac.authorization.k8s.io/clusterroles names acme-crds' '$tmp/end.err'"
cp "$fake/clusterroles.ok" "$fake/clusterroles.json"

say "open egress, an OOMKilled container and a container sized under its use"
bud 'pods: 3\n'
jq '.items[0].spec.egress += [{"to": [{"ipBlock": {"cidr": "0.0.0.0/0", "except": ["10.0.0.0/8"]}}], "ports": [{"port": 443}]}, {"ports": [{"port": 53, "protocol": "UDP"}]}]' \
  "$fake/ns-networkpolicies.ok" >"$fake/ns-networkpolicies.json"
run=kind-net-$(stamp 13)
rc=0
run_once "$run" "$budget" || rc=$?
expect "an egress rule to 0.0.0.0/0 and one with no peers are open, and fail the run" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: a NetworkPolicy lets SetDrift reach anywhere' '$tmp/end.err'"
expect "both are counted" t '.totals.egress_open_peers == 2'
cp "$fake/ns-networkpolicies.ok" "$fake/ns-networkpolicies.json"
jq '.items[0].status.containerStatuses[0].lastState.terminated.reason = "OOMKilled"' "$fake/ns-pods.json" >"$fake/p.oom"
cp "$fake/ns-pods.json" "$fake/pods.keep" && mv "$fake/p.oom" "$fake/ns-pods.json"
run=kind-oom-$(stamp 14)
rc=0
run_once "$run" "$budget" || rc=$?
cp "$fake/pods.keep" "$fake/ns-pods.json"
expect "an OOMKilled container fails the run with no budget line for it" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: a SetDrift container was OOMKilled: setdrift/acme-7d9 agent' '$tmp/end.err'"
jq '.items[0].status.containerStatuses[0].lastState.terminated.reason = "OOMKilled"' "$fake/watch-pods.json" >"$fake/wp" && cp "$fake/watch-pods.json" "$fake/wp.keep" && mv "$fake/wp" "$fake/watch-pods.json"
run=kind-oom-$(stamp 15)
rc=0
run_once "$run" "$budget" || rc=$?
mv "$fake/wp.keep" "$fake/watch-pods.json"
expect "so does one only the pod watch saw" sh -c "test $rc = 1 && grep -q 'OOMKilled: setdrift/acme-hook-q8 hook' '$tmp/end.err'"
cp "$fake/cadvisor-usage.txt" "$fake/cadvisor-usage.ok"
printf 'agent 12 440 450\ngatekeeper 3 70 70\nproxy 1 5 6\nsync 2 10 12\n' >"$fake/cadvisor-usage.txt"
run=kind-size-$(stamp 16)
rc=0
run_once "$run" "$budget" || rc=$?
expect "a working set over 80% of the limit and a request under the median use warn, until load tests size them" sh -c "test $rc = 0 && grep -q \"WARNING: sizing: setdrift/agent's memory peak of 440 is 86% of its limit of 512, over 80%\" '$tmp/end.err' && grep -q \"WARNING: sizing: gatekeeper's memory request of 64 is under its median use of 70\" '$tmp/end.err'"
expect "and the report names the working set metric" grep -q 'container_memory_working_set_bytes' "$tmp/runs/$run/report.md"
# page cache: max_usage at 94% of the limit, the working set at 78%, which the kernel weighs for an OOMKill
printf 'agent 12 400 480\ngatekeeper 3 70 70\nproxy 1 5 6\nsync 2 10 12\n' >"$fake/cadvisor-usage.txt"
run=kind-cache-$(stamp 16)
rc=0
run_once "$run" "$budget" || rc=$?
cp "$fake/cadvisor-usage.ok" "$fake/cadvisor-usage.txt"
expect "max_usage over 80% from page cache, with the working set under it, doesn't warn" sh -c "test $rc = 0 && ! grep -q \"setdrift/agent's memory peak\" '$tmp/end.err'"
expect "its peak is the working set's 400, max_usage's 480 only shown" t '.peaks.containers["setdrift/agent"].memory_peak_mib == 400 and .peaks.containers["setdrift/agent"].memory_max_usage_mib == 480 and .peaks.containers["setdrift/agent"].memory_pct_of_limit == 78'

say "a CronJob that keeps more than its history limits"
jq '.items[0].spec += {"successfulJobsHistoryLimit": 0, "failedJobsHistoryLimit": 0}' "$fake/ns-cronjobs.json" >"$fake/cj" && cp "$fake/ns-cronjobs.json" "$fake/cj.keep" && mv "$fake/cj" "$fake/ns-cronjobs.json"
run=kind-cron-$(stamp 17)
rc=0
run_once "$run" "$budget" || rc=$?
mv "$fake/cj.keep" "$fake/ns-cronjobs.json"
expect "fails the run, naming it" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: CronJob setdrift/acme-rbac-sync kept 2 Jobs and 0 pods at .*, past the 1 its history limits keep' '$tmp/end.err'"

say "leftovers after an uninstall"
run=kind-left-$(stamp 18)
leftrun=$run
# left_base writes what every cluster has after an uninstall: its node and the system bindings Kubernetes makes, the cluster's own
left_base() {
  cat >"$fake/left-nodes.json" <<'JSON'
{"items": [{"metadata": {"name": "setdrift-e2e-1229-control-plane", "uid": "node-1"}}]}
JSON
  cat >"$fake/left-rolebindings.json" <<'JSON'
{"items": [{"kind": "RoleBinding", "metadata": {"namespace": "kube-system", "name": "system:controller:bootstrap-signer", "uid": "rb-1"},
  "roleRef": {"kind": "Role", "name": "system:controller:bootstrap-signer"}, "subjects": [{"kind": "ServiceAccount", "namespace": "kube-system", "name": "bootstrap-signer"}]}]}
JSON
  cat >"$fake/left-clusterrolebindings.json" <<'JSON'
{"items": [{"kind": "ClusterRoleBinding", "metadata": {"name": "system:basic-user", "uid": "crb-1"}, "roleRef": {"kind": "ClusterRole", "name": "system:basic-user"},
  "subjects": [{"kind": "Group", "name": "system:authenticated"}]}]}
JSON
}
left_base
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud kind --cluster sd-footprint-1229120000 2>/dev/null
fp mark after-install --keep "$tmp/runs/$run" 2>/dev/null
touch "$fake/wiped"
fp leftovers --keep "$tmp/runs/$run" 2>"$tmp/left.err"
expect "a clean uninstall leaves nothing" grep -q "nothing of SetDrift's left after uninstalling setdrift" "$tmp/left.err"
cat >"$fake/left-clusterrolebindings.json" <<'JSON'
{"items": [{"kind": "ClusterRoleBinding", "metadata": {"name": "acme"}, "roleRef": {"kind": "ClusterRole", "name": "acme"}, "subjects": [{"kind": "ServiceAccount", "namespace": "setdrift", "name": "acme"}]},
  {"kind": "ClusterRoleBinding", "metadata": {"name": "system:basic-user", "uid": "crb-1"}, "roleRef": {"kind": "ClusterRole", "name": "system:basic-user"}, "subjects": [{"kind": "Group", "name": "system:authenticated"}]},
  {"kind": "ClusterRoleBinding", "metadata": {"name": "shop-admin"}, "roleRef": {"kind": "ClusterRole", "name": "shop-admin"}, "subjects": [{"kind": "User", "name": "shop"}]}]}
JSON
cat >"$fake/left-jobs.json" <<'JSON'
{"items": [{"kind": "Job", "metadata": {"namespace": "shop", "name": "acme-roles-29001", "labels": {"app.kubernetes.io/name": "setdrift-agent"}}},
  {"kind": "Job", "metadata": {"namespace": "shop", "name": "web-migrate"}}]}
JSON
cat >"$fake/left-widgets.json" <<'JSON'
{"items": [{"metadata": {"name": "setdrift-widget", "uid": "w-1", "annotations": {"meta.helm.sh/release-name": "acme", "acme.io/note": "kept out"}}}]}
JSON
cat >"$fake/left-persistentvolumes.json" <<'JSON'
{"items": [{"kind": "PersistentVolume", "metadata": {"name": "pvc-1"}, "spec": {"claimRef": {"namespace": "setdrift", "name": "acme-buffer"}, "csi": {"driver": "ebs.csi.aws.com"}}}]}
JSON
printf 'shop setdrift-agent-enrollment Opaque
shop web-tls kubernetes.io/tls
shop acme-token Opaque
' >"$fake/left-secrets.txt"
printf 'shop acme-token Opaque
' >"$fake/left-secrets-labeled.txt"
fp leftovers --keep "$tmp/runs/$run" 2>"$tmp/left.err"
rm -f "$fake"/left-*
left_base
touch "$fake/ns-left" "$fake/nsobj-fail-widgets"
fp leftovers --keep "$tmp/runs/$run" 2>"$tmp/left.err"
rm -f "$fake/wiped" "$fake/ns-left" "$fake/nsobj-fail-widgets"
expect "a namespace still there after its delete is a leftover" grep -q 'left after uninstalling setdrift: Namespace setdrift' "$tmp/left.err"
rc=0
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || rc=$?
expect "a binding, a labeled Job, a claimed volume and Secrets by name or label are leftovers, the cluster's own aren't" t '.leftovers.checks[1].objects == ["ClusterRoleBinding acme", "Job shop/acme-roles-29001", "PersistentVolume pvc-1", "Secret shop/acme-token", "Secret shop/setdrift-agent-enrollment", "Widget setdrift-widget"]'
expect "and every check's objects count" t '[.leftovers.checks[].objects | length] == [0, 6, 2] and .totals.leftovers == 8'
expect "a kind whose list can't be read is a leftover, unknown" t '.leftovers.checks[2].objects == ["Namespace setdrift", "unreadable Widget"]'
expect "a node the cluster had before the install isn't one, though it's named setdrift" t '[.leftovers.checks[].objects[]] | map(select(startswith("Node"))) == []'
expect "a leftover fails the run" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: left on the cluster after uninstalling setdrift' '$tmp/end.err'"
expect "the leftovers check read Secrets only as Tables with no object" sh -c "! grep -i secret '$fake/calls' && ! grep /secrets '$fake/proxy-calls' | grep -v 'includeObject=None.*as=Table'"

say "bindings through groups every ServiceAccount is in, or a ServiceAccount named as a User"
jq '.items += [{"metadata": {"name": "system:discovery", "uid": "b-disc"}, "roleRef": {"kind": "ClusterRole", "name": "system:discovery"},
  "subjects": [{"kind": "Group", "name": "system:authenticated"}]}]' "$fake/clusterrolebindings.ok" >"$fake/clusterrolebindings.json"
jq '.items += [{"metadata": {"name": "system:discovery"}, "rules": [{"nonResourceURLs": ["/api/*"], "verbs": ["get"]}]},
  {"metadata": {"name": "shop-reader"}, "rules": [{"apiGroups": [""], "resources": ["nodes"], "verbs": ["list"]}]},
  {"metadata": {"name": "web-reader"}, "aggregationRule": {"clusterRoleSelectors": [{"matchLabels": {"acme.io/aggregate": "true"}}]},
   "rules": [{"apiGroups": [""], "resources": ["pods"], "verbs": ["get"]}]}]' "$fake/clusterroles.ok" >"$fake/clusterroles.json"
run=kind-broad-$(stamp 40)
rc=0
run_once "$run" "$budget" || rc=$?
expect "a group binding the cluster had before the install is its own, left out and named" sh -c "test $rc = 0 && jq -e '.rbac.baseline == [\"system:discovery\"] and .totals.rbac_wildcards == 0 and .totals.bindings == 2' '$tmp/runs/$run/footprint.json'"
late_bindings() {
  jq '.items += [{"metadata": {"name": "late-sa", "uid": "b-late"}, "roleRef": {"kind": "ClusterRole", "name": "shop-admin"}, "subjects": [{"kind": "Group", "name": "system:serviceaccounts"}]},
    {"metadata": {"name": "as-user", "uid": "b-user"}, "roleRef": {"kind": "ClusterRole", "name": "web-reader"}, "subjects": [{"kind": "User", "name": "system:serviceaccount:setdrift:acme"}]},
    {"metadata": {"name": "dangling", "uid": "b-dang"}, "roleRef": {"kind": "ClusterRole", "name": "not-there"}, "subjects": [{"kind": "Group", "name": "system:authenticated"}]},
    {"metadata": {"name": "setdrift-shop", "uid": "b-shop"}, "roleRef": {"kind": "ClusterRole", "name": "shop-reader"}, "subjects": [{"kind": "User", "name": "shop"}]}]' \
    "$fake/clusterrolebindings.json" >"$fake/crb" && mv "$fake/crb" "$fake/clusterrolebindings.json"
}
run=kind-broad-$(stamp 41)
rc=0
run_once "$run" "$budget" late_bindings || rc=$?
cp "$fake/clusterrolebindings.ok" "$fake/clusterrolebindings.json"
cp "$fake/clusterroles.ok" "$fake/clusterroles.json"
expect "one made after begin to system:serviceaccounts counts its role, a wildcard that fails the run" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: SetDrift.s RBAC holds a wildcard: shop-admin' '$tmp/end.err'"
expect "a SetDrift ServiceAccount named as a User counts its role" t '[.rbac.clusterRoles[].name] | index("web-reader") != null'
expect "an aggregated ClusterRole bound to SetDrift fails the run" sh -c "grep -q 'OVER BUDGET: SetDrift is bound to an aggregated ClusterRole.*web-reader' '$tmp/end.err'"
expect "a binding to a role that isn't there fails the run" sh -c "grep -q \"OVER BUDGET: a SetDrift binding names a role that can't be read: dangling -> ClusterRole/not-there\" '$tmp/end.err'"
expect "the bindings picked, the shop's own one left out" t '([.rbac.clusterRoleBindings[].name] | sort) == ["acme", "as-user", "dangling", "late-sa", "setdrift-shop"]'
expect "a SetDrift binding whatever its subjects counts its role" t '[.rbac.clusterRoles[].name] | index("shop-reader") != null'

say "egress of each running pod"
egress_run() {
  local rc=0
  printf '%s\n' "$1" >"$fake/ns-networkpolicies.json"
  run=kind-egress-$(stamp "$2")
  run_once "$run" "$budget" || rc=$?
  cp "$fake/ns-networkpolicies.ok" "$fake/ns-networkpolicies.json"
  return "$rc"
}
rc=0
egress_run '{"items": []}' 42 || rc=$?
expect "a pod no NetworkPolicy selects is open and fails the run" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: a SetDrift pod.s egress isn.t limited: setdrift/acme-7d9: no NetworkPolicy limits its egress' '$tmp/end.err'"
expect "only the running pod counts, not the finished one" t '.totals.egress_open_pods == 1'
rc=0
egress_run '{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"podSelector": {}, "policyTypes": ["Ingress"], "egress": []}}]}' 43 || rc=$?
expect "a policy without Egress in its policyTypes doesn't limit it" sh -c "test $rc = 1 && grep -q 'no NetworkPolicy limits its egress' '$tmp/end.err'"
rc=0
egress_run '{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"podSelector": {"matchLabels": {"app": "other"}}, "policyTypes": ["Egress"], "egress": []}}]}' 44 || rc=$?
expect "nor one whose selector doesn't match it" sh -c "test $rc = 1 && grep -q 'no NetworkPolicy limits its egress' '$tmp/end.err'"
# the upper half of IPv4, made here so the secret scan finds no public address written out
upper_half=$(printf '%d.0.0.0/1' 128)
rc=0
egress_run '{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"podSelector": {"matchExpressions": [{"key": "app.kubernetes.io/name", "operator": "In", "values": ["setdrift-agent"]}]}, "policyTypes": ["Egress"],
  "egress": [{"to": [{"ipBlock": {"cidr": "0.0.0.0/1"}}]}, {"to": [{"ipBlock": {"cidr": "'"$upper_half"'", "except": ["10.0.0.0/8"]}}]}]}}]}' 45 || rc=$?
expect "blocks that together cover IPv4, its two /1 halves, are open" sh -c "test $rc = 1 && grep -q 'together cover every address' '$tmp/end.err'"
rc=0
egress_run '{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"podSelector": {}, "policyTypes": ["Egress"], "egress": [{"to": [{"ipBlock": {"cidr": "::/0"}}]}]}},
  {"metadata": {"namespace": "setdrift", "name": "b"}, "spec": {"podSelector": {}, "policyTypes": ["Egress"], "egress": [{"to": [{"ipBlock": {"cidr": "not-a-cidr"}}]}]}}]}' 46 || rc=$?
expect "::/0 and a CIDR that can't be read are open" sh -c "test $rc = 1 && jq -e '.totals.egress_open_peers == 2' '$tmp/runs/$run/footprint.json'"
expect "the ipBlock helper: two halves of IPv6, a /0 with a /32, and one address apart" py 'assert f.cidr_open(["::/1", "8000::/1"]) and f.cidr_open(["10.0.0.1/32", "0.0.0.0/0"]) and not f.cidr_open(["0.0.0.0/1", "10.0.0.1/32", "::/1"]) and f.cidr_open(["10.0.0.0/33"])'
expect "the selector helper: NotIn, Exists, DoesNotExist, and an unknown operator selects nothing" py 'L = {"a": "1"}; assert f.selects({"matchExpressions": [{"key": "a", "operator": "NotIn", "values": ["2"]}, {"key": "a", "operator": "Exists"}, {"key": "b", "operator": "DoesNotExist"}]}, L) and not f.selects({"matchExpressions": [{"key": "a", "operator": "Gt", "values": ["0"]}]}, L) and not f.selects(None, L)'

say "OOMKills by when they ended"
jq --arg old 2020-01-01T00:00:00Z '.items[0].status.containerStatuses[0].lastState.terminated += {"reason": "OOMKilled", "finishedAt": $old}' "$fake/pods.keep" >"$fake/ns-pods.json"
run=kind-oom-$(stamp 47)
rc=0
run_once "$run" "$budget" || rc=$?
cp "$fake/pods.keep" "$fake/ns-pods.json"
expect "an OOMKill that ended before the run began, like a fixture agent's, doesn't count" sh -c "test $rc = 0 && jq -e '.totals.oom_killed == 0' '$tmp/runs/$run/footprint.json'"
cp "$fake/watch-pods.json" "$fake/wp.keep"
# an OOMKill that ends as the run goes, after its begin
oom_now() {
  jq --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '.items = [(.items[0] | .status.containerStatuses[0].lastState = {"terminated": {"reason": "OOMKilled", "finishedAt": $at}}), .items[0]]' \
    "$fake/wp.keep" >"$fake/watch-pods.json"
}
run=kind-oom-$(stamp 48)
rc=0
run_once "$run" "$budget" oom_now || rc=$?
mv "$fake/wp.keep" "$fake/watch-pods.json"
expect "an OOMKill in an earlier watch record of a pod counts, though its last record shows none" sh -c "test $rc = 1 && grep -q 'OOMKilled: setdrift/acme-hook-q8 hook' '$tmp/end.err'"

say "restarts and failed Job pods from before the run"
# a pod with a uid that had restarted 3 times before begin and once more after it
jq '.items[0].metadata.uid = "p-old" | .items[0].status.containerStatuses[0].restartCount = 3' "$fake/pods.keep" >"$fake/ns-pods.json"
restart_once() { jq '.items[0].status.containerStatuses[0].restartCount = 4' "$fake/ns-pods.json" >"$fake/np" && mv "$fake/np" "$fake/ns-pods.json"; }
run=kind-restart-$(stamp 54)
rc=0
run_once "$run" "$budget" restart_once || rc=$?
cp "$fake/pods.keep" "$fake/ns-pods.json"
expect "only the restart during the run counts, not the 3 the pod showed at begin" t '.totals.restarts == 1'
# a pod new after begin: every restart it shows is the run's
new_pod() { jq '.items[0].metadata.uid = "p-new" | .items[0].status.containerStatuses[0].restartCount = 2' "$fake/pods.keep" >"$fake/ns-pods.json"; }
echo '{"items": []}' >"$fake/ns-pods.json"
run=kind-restart-$(stamp 55)
rc=0
run_once "$run" "$budget" new_pod || rc=$?
cp "$fake/pods.keep" "$fake/ns-pods.json"
expect "a pod made during the run counts all its restarts" t '.totals.restarts == 2'
# a failed Job pod whose container ended before the run, like a fixture CronJob's from an earlier day, and one that fails now
cp "$fake/watch-pods.json" "$fake/wp.keep"
jq '.items[0].status.phase = "Failed" | .items[0].status.containerStatuses[0].state.terminated += {"reason": "Error", "exitCode": 1, "startedAt": "2020-01-01T00:00:00Z", "finishedAt": "2020-01-01T00:00:05Z"}' \
  "$fake/wp.keep" >"$fake/watch-pods.json"
run=kind-jobfail-$(stamp 56)
rc=0
run_once "$run" "$budget" || rc=$?
expect "a Job pod that failed before the run began doesn't count" t '.totals.job_pod_failures == 0 and .workloads.job_pods == []'
jq --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '.items[0].status.phase = "Failed" | .items[0].status.containerStatuses[0].state.terminated += {"reason": "Error", "exitCode": 1, "startedAt": $at, "finishedAt": $at}' \
  "$fake/wp.keep" >"$fake/watch-pods.json"
run=kind-jobfail-$(stamp 57)
rc=0
run_once "$run" "$budget" || rc=$?
mv "$fake/wp.keep" "$fake/watch-pods.json"
expect "one that fails during the run does" t '.totals.job_pod_failures == 1'

say "a CronJob over its history limits in a later inventory only"
cp "$fake/ns-cronjobs.json" "$fake/cj.keep"
cp "$fake/ns-jobs.json" "$fake/jobs.keep"
echo '{"items": []}' >"$fake/ns-jobs.json"
more_jobs() {
  cp "$fake/jobs.keep" "$fake/ns-jobs.json"
  jq '.items[0].spec += {"successfulJobsHistoryLimit": 0, "failedJobsHistoryLimit": 0}' "$fake/cj.keep" >"$fake/ns-cronjobs.json"
}
run=kind-cron-$(stamp 49)
rc=0
run_once "$run" "$budget" more_jobs || rc=$?
cp "$fake/cj.keep" "$fake/ns-cronjobs.json"
cp "$fake/jobs.keep" "$fake/ns-jobs.json"
expect "fails the run, naming the inventory" sh -c "test $rc = 1 && grep -q 'CronJob setdrift/acme-rbac-sync kept 2 Jobs and 0 pods at after-install' '$tmp/end.err'"

say "the role syncer's write only from its own release"
jq '.items += [{"metadata": {"name": "acme-roles", "labels": {"app.kubernetes.io/name": "setdrift-agent"}},
  "rules": [{"apiGroups": ["rbac.authorization.k8s.io"], "resources": ["clusterroles"], "resourceNames": ["acme-crds"], "verbs": ["create"]}]}]' \
  "$fake/clusterroles.ok" >"$fake/clusterroles.json"
run=kind-rbac-$(stamp 50)
rc=0
run_once "$run" "$budget" || rc=$?
cp "$fake/clusterroles.ok" "$fake/clusterroles.json"
expect "a -roles ClusterRole no Helm release in a release namespace made can't write" sh -c "test $rc = 1 && grep -q 'acme-roles: create rbac.authorization.k8s.io/clusterroles names acme-crds' '$tmp/end.err'"

say "a cluster stage read that fails, comes back empty or runs past its deadline"
# each read of the cluster stage that fails, or comes back empty where no cluster's is, is marked unreadable, a leftover
# left_check takes what to set up, runs the cluster stage and prints its record's objects
left_check() {
  local keep
  keep=$tmp/runs/kind-leftfail-$(stamp 19)
  rm -rf "$keep"
  mkdir -p "$keep/footprint"
  cp "$tmp/runs/$leftrun/footprint/run.env" "$tmp/runs/$leftrun/footprint/baseline-uids.txt" "$keep/footprint/"
  touch "$fake/wiped"
  "$@"
  fp leftovers --keep "$keep" 2>/dev/null || true
  rm -f "$fake/wiped" "$fake/apis-fail" "$fake/group-fail-apps" "$fake/fail-namespaces" "$fake/fail-clusterrolebindings" "$fake/ns-empty" "$fake/proxy-slow"
  tail -1 "$keep/footprint/leftovers.jsonl" | jq -c '.objects'
}
left_has() { left_check "${@:2}" | jq -e --arg want "$1" 'index($want) != null'; }
expect "a list of groups that can't be read marks discovery unreadable" left_has "unreadable discovery" touch "$fake/apis-fail"
expect "a group whose kinds can't be read is marked by name" left_has "unreadable the kinds of apps/v1" touch "$fake/group-fail-apps"
out=$(left_check touch "$fake/fail-namespaces")
expect "a namespace list that can't be read is unreadable, and the Secrets it would name too" jq -en --argjson o "$out" '($o | index("unreadable namespaces")) and ($o | index("unreadable Secret, no namespace list"))'
expect "a binding list that can't be read is unreadable" left_has "unreadable clusterrolebindings" touch "$fake/fail-clusterrolebindings"
expect "a namespace list that comes back empty is unreadable, no cluster has none" left_has "unreadable all-namespaces, an empty list, which no cluster has" touch "$fake/ns-empty"
t0=$(date +%s)
out=$(FOOTPRINT_READ_SECONDS=3 left_check sh -c "echo 2 >'$fake/proxy-slow'")
took=$(($(date +%s) - t0))
expect "the cluster stage stops reading at FOOTPRINT_READ_SECONDS ($took s), marking what it didn't read" sh -c "test $took -le 12 && jq -en --argjson o '$out' '\$o | map(select(startswith(\"unreadable\"))) | length > 0'"

say "a Secret list that can't be read as a Table"
touch "$fake/nsobj-fail-secrets"
run=kind-sec-$(stamp 51)
rc=0
run_once "$run" "$budget" || rc=$?
rm -f "$fake/nsobj-fail-secrets"
expect "fails the run, the Secrets weren't counted" sh -c "test $rc = 1 && grep -q \"OVER BUDGET: the Secrets of setdrift couldn't be listed\" '$tmp/end.err'"

say "an inventory read that fails or comes back empty, a watch that fails, and a run with no leftovers check"
bud 'pods: 3\n'
# inv_run takes a fake file to make between begin and the mark, a run name and what the check must name; the run must fail naming it
fake_file=""
make_fake_file() { touch "$fake/$fake_file"; }
inv_fails() {
  local rc=0
  fake_file=$1
  run=kind-inv-$2
  run_once "$run" "$budget" make_fake_file || rc=$?
  rm -f "$fake/$fake_file"
  test "$rc" = 1 && grep -qF "$3" "$tmp/end.err"
}
expect "a cluster list that fails is unreadable and fails the run" inv_fails fail-clusterroles "$(stamp 55)" "after-install inventory: clusterroles"
expect "and so does one kind in a release namespace" inv_fails fail-configmaps "$(stamp 56)" "after-install inventory: configmaps in setdrift"
expect "and a node's cAdvisor counters" inv_fails cadvisor-fail "$(stamp 57)" "after-install inventory: the cAdvisor counters of node node-1"
expect "and the sampler's cAdvisor read of that node, with its times" inv_fails cadvisor-fail "$(stamp 66)" "the cAdvisor of node node-1 couldn't be read at"
expect "and a namespace's pod list the sampler couldn't read, kept with its time" inv_fails fail-pods "$(stamp 67)" "the pods of setdrift couldn't be listed for their nodes' cAdvisor at"
rm -f "$fake/flaky-n"
run=kind-flaky-$(stamp 68)
rc=0
fake_file=cadvisor-flaky
run_once "$run" "$budget" make_fake_file || rc=$?
rm -f "$fake/$fake_file" "$fake/flaky-n"
expect "a node read that fails on its first try and works on its retry is measured, with the retry kept and counted" \
  sh -c "test $rc = 0 && test -s '$tmp/runs/$run/footprint/cadvisor-retries.txt' && test ! -s '$tmp/runs/$run/footprint/cadvisor-failed.txt' && grep -q 'retry 1 of 2' '$tmp/runs/$run/footprint/sampler.log' && jq -e '.peaks.retries > 0 and .peaks.read_failures == 0' '$tmp/runs/$run/footprint.json'"
run=kind-gone-$(stamp 69)
rc=0
gone_node() { touch "$fake/cadvisor-fail" "$fake/node-gone"; }
run_once "$run" "$budget" gone_node || rc=$?
rm -f "$fake/cadvisor-fail" "$fake/node-gone"
expect "a node the API says is gone is kept as gone, the final read too, and with its pod still listed it fails as unread" \
  sh -c "test $rc = 1 && grep -q ' node-1\$' '$tmp/runs/$run/footprint/cadvisor-gone.txt' && ! grep -q ' node-1\$' '$tmp/runs/$run/footprint/cadvisor-failed.txt' && ! grep -q 'final cAdvisor read' '$tmp/runs/$run/footprint/failed.txt' && grep -q 'node node-1 couldn.t be read' '$tmp/end.err'"
run=kind-tophang-$(stamp 70)
rc=0
top_hang() { touch "$fake/top-hang" "$fake/metrics"; }
run_once "$run" "$budget" top_hang || rc=$?
rm -f "$fake/top-hang" "$fake/metrics"
expect "a metrics API that takes 4 s never stretches the time between cAdvisor reads, its loop runs apart" \
  sh -c "cut -d' ' -f1 '$tmp/runs/$run/footprint/cadvisor-samples.txt' | sort -un | awk 'NR > 1 && \$1 - p > 3 {bad = 1} {p = \$1} END {exit bad}' && jq -e '.peaks.stalls == []' '$tmp/runs/$run/footprint.json'"
# the sampler's pod list filter from footprint.sh, run on a Running, a Succeeded, a Failed and a Pending pod
sed -n "s/^fp_cad_pod_filter='\(.*\)'\$/\1/p" "$here/footprint.sh" >"$tmp/cadpods.jq"
printf '%s\n' '{"items": [{"metadata": {"name": "a"}, "spec": {"nodeName": "n1"}, "status": {"phase": "Running"}},
  {"metadata": {"name": "j"}, "spec": {"nodeName": "n2"}, "status": {"phase": "Succeeded"}}, {"metadata": {"name": "f"}, "spec": {"nodeName": "n3"}, "status": {"phase": "Failed"}},
  {"metadata": {"name": "p"}, "spec": {}, "status": {"phase": "Pending"}}]}' >"$tmp/cadpods.json"
expect "the sampler's pod list reads only the nodes of pods that haven't finished" \
  sh -c "test -s '$tmp/cadpods.jq' && test \"\$(jq -r -f '$tmp/cadpods.jq' '$tmp/cadpods.json' | tr '\\n' ' ')\" = 'a=n1 '"
expect "and the list of kinds the cloud operators' are found in" inv_fails api-res-fail "$(stamp 58)" "after-install inventory: the cloud operators' kinds"
expect "and a watch that fails" inv_fails watch-fail "$(stamp 59)" "the pods watch in setdrift failed: Error from server (Forbidden)"
mv "$fake/nodes.json" "$fake/nodes.keep"
echo '{"items": []}' >"$fake/nodes.json"
expect "an empty list where no cluster has one, its nodes, is unreadable" inv_fails none "$(stamp 60)" "after-install inventory: nodes, an empty list, which no cluster has"
mv "$fake/nodes.keep" "$fake/nodes.json"
run=kind-inv-$(stamp 61)
rc=0
fake_file=unserved-validatingadmissionpolicies
run_once "$run" "$budget" make_fake_file || rc=$?
rm -f "$fake/$fake_file"
expect "a kind the cluster doesn't serve is an empty list, not unreadable" sh -c "test $rc = 0 && jq -e '.unreadable == [] and .totals.admission_policies == 0' '$tmp/runs/$run/footprint.json'"
run=kind-inv-$(stamp 62)
rc=0
fake_file=api-res-partial
run_once "$run" "$budget" make_fake_file || rc=$?
rm -f "$fake/$fake_file"
expect "a list of kinds cut short only by a group that isn't a cloud operator's still passes" test "$rc" = 0
run=kind-inv-$(stamp 63)
rc=0
NO_LEFTOVERS=1 run_once "$run" "$budget" || rc=$?
expect "a run with no leftovers check fails, nothing measured them" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: leftovers has a budget but nothing measured it; no leftovers check ran' '$tmp/end.err'"
expect "and its total isn't 0, it's not there" t '(.totals | has("leftovers") | not) and (.leftovers.checked | not)'

say "leftovers in the namespace after helm uninstall"
run=kind-nsleft-$(stamp 52)
nsrun=$run
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud kind --cluster sd-footprint-1229120000 2>/dev/null
cp "$fake/secrets.txt" "$fake/secrets.keep"
printf 'setdrift-agent-enrollment Opaque\n' >"$fake/secrets.txt"
echo default >"$fake/nsobj-setdrift-serviceaccounts"
echo kube-root-ca.crt >"$fake/nsobj-setdrift-configmaps"
echo acme.1823 >"$fake/nsobj-setdrift-events"
FOOTPRINT_LEFTOVER_SECONDS=0 fp leftovers --stage namespace --keep "$tmp/runs/$run" --namespaces setdrift 2>"$tmp/left.err"
expect "the test's own objects and Events aren't leftovers" grep -q "nothing left in setdrift after the uninstall" "$tmp/left.err"
cp "$fake/secrets.keep" "$fake/secrets.txt"
printf 'kube-root-ca.crt\nacme-state\n' >"$fake/nsobj-setdrift-configmaps"
echo acme >"$fake/nsobj-setdrift-deployments"
touch "$fake/nsobj-fail-pods"
FOOTPRINT_LEFTOVER_SECONDS=0 fp leftovers --stage namespace --keep "$tmp/runs/$run" --namespaces setdrift 2>"$tmp/left.err"
rm -f "$fake"/nsobj-*
rc=0
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || rc=$?
expect "anything else is, by kind, a Helm release Secret too, and a list that can't be read" t '.leftovers.checks[1].objects == ["ConfigMap setdrift/acme-state", "Deployment setdrift/acme", "Secret setdrift/sh.helm.release.v1.acme.v1", "unreadable Pod setdrift"]'
expect "and fails the run" sh -c "test $rc = 1 && grep -q 'OVER BUDGET: left in setdrift after its uninstall' '$tmp/end.err'"
expect "every call was discovery, a Table with no object, or metadata alone, never of Secrets" sh -c "! grep -Ev -e '^(/api/v1|/apis|/apis/[^/ ]+/[^/ ]+) accept=application/json\$' -e 'includeObject=None accept=application/json;as=Table' '$fake/proxy-calls' | grep -Ev '^/[^ ]*[^s][^ ]* accept=application/json;as=PartialObjectMetadataList' | grep -q . && ! grep -q '/secrets[ ?].*PartialObjectMetadataList' '$fake/proxy-calls'"
expect "and a kind nothing can create, like PodMetrics, wasn't listed" sh -c "! grep -q '^/apis/metrics.k8s.io/v1beta1/namespaces' '$fake/proxy-calls'"

say "a namespace stage read that fails, finds no default ServiceAccount or runs past its deadline"
# ns_check takes what to set up, runs the namespace stage on a namespace holding only the test's own objects and prints its record's objects
ns_check() {
  local keep
  keep=$tmp/runs/kind-nsfail-$(stamp 54)
  rm -rf "$keep"
  mkdir -p "$keep/footprint"
  cp "$tmp/runs/$nsrun/footprint/run.env" "$keep/footprint/"
  cp "$fake/secrets.txt" "$fake/secrets.keep"
  printf 'setdrift-agent-enrollment Opaque\n' >"$fake/secrets.txt"
  echo default >"$fake/nsobj-setdrift-serviceaccounts"
  "$@"
  FOOTPRINT_LEFTOVER_SECONDS=0 fp leftovers --stage namespace --keep "$keep" --namespaces setdrift 2>/dev/null || true
  mv "$fake/secrets.keep" "$fake/secrets.txt"
  rm -f "$fake"/nsobj-* "$fake/apis-fail" "$fake/group-fail-apps" "$fake/proxy-slow"
  tail -1 "$keep/footprint/leftovers.jsonl" | jq -c '.objects'
}
ns_has() { ns_check "${@:2}" | jq -e --arg want "$1" 'index($want) != null'; }
out=$(ns_check true)
expect "a namespace with only its default ServiceAccount leaves nothing" test "$out" = "[]"
expect "a list of groups that can't be read marks discovery unreadable" ns_has "unreadable discovery setdrift" touch "$fake/apis-fail"
expect "a group whose kinds can't be read is marked by name" ns_has "unreadable kinds-of-apps/v1 setdrift" touch "$fake/group-fail-apps"
expect "a namespace listed with no default ServiceAccount wasn't read" ns_has "unreadable setdrift, no default ServiceAccount listed, so nothing in it was read" rm -f "$fake/nsobj-setdrift-serviceaccounts"
t0=$(date +%s)
out=$(FOOTPRINT_READ_SECONDS=3 ns_check sh -c "echo 2 >'$fake/proxy-slow'")
took=$(($(date +%s) - t0))
expect "the namespace stage stops reading at FOOTPRINT_READ_SECONDS ($took s), marking what it didn't read" sh -c "test $took -le 12 && jq -en --argjson o '$out' '\$o | map(select(startswith(\"unreadable\"))) | length > 0'"

say "stopping a process tree, one child ignoring TERM"
# the functions under test, taken from footprint.sh, and a parent whose child ignores TERM
sed -n '/^fp_tree()/,/^}/p; /^fp_any_alive()/,/^}/p; /^fp_kill_tree()/,/^}/p; /^fp_timeout()/,/^}/p' "$here/footprint.sh" >"$tmp/kill-fns.sh"
cat >"$tmp/kill-test.sh" <<'SH'
source "$1"
bash -c 'bash -c "trap \"\" TERM; while :; do sleep 1; done" & echo $! >"$1"; wait' _ "$2" &
parent=$!
sleep 1
child=$(cat "$2")
t0=$(date +%s)
FP_KILL_GRACE=2 fp_kill_tree "$parent"
wait "$parent" 2>/dev/null
sleep 0.5
! kill -0 "$child" 2>/dev/null && ! kill -0 "$parent" 2>/dev/null && (($(date +%s) - t0 <= 5))
SH
cat >"$tmp/timeout-test.sh" <<'SH'
source "$1"
t0=$(date +%s)
! fp_timeout 1 sleep 30 && (($(date +%s) - t0 <= 6))
SH
expect "fp_kill_tree stops a parent and a child that ignores TERM, KILL after its grace" bash "$tmp/kill-test.sh" "$tmp/kill-fns.sh" "$tmp/child.pid"
expect "fp_timeout stops a call past its seconds" bash "$tmp/timeout-test.sh" "$tmp/kill-fns.sh"
# an end inventory stopped on its deadline while its proxy starts, one that never makes its socket, leaves no socket folder in /tmp
sed -n '/^fp_left()/,/^}/p; /^fp_proxy_up()/,/^}/p; /^fp_proxy_down()/,/^}/p; /^fp_proxy_dirs_gone()/,/^}/p; /^fp_end_inventory()/,/^}/p' "$here/footprint.sh" >"$tmp/proxy-fns.sh"
cat >"$tmp/proxydir-test.sh" <<'SH'
set -euo pipefail
source "$1"
source "$2"
say() { :; }
# a kubectl that never makes its socket, as a program, since the proxy runs the program, not a function
mkdir -p "$3.bin"
printf '#!/bin/sh\nexec sleep 60\n' >"$3.bin/kubectl"
chmod +x "$3.bin/kubectl"
PATH=$3.bin:$PATH
kubectl() { sleep 60; }
fp_collect() { fp_proxy_up; }
fp_dir=$3 fp_context=kind-shop fp_proxy_pid="" fp_sock=""
mkdir -p "$fp_dir"
fp_end_inventory $(($(date +%s) + 2))
test -s "$fp_dir/proxy-dirs.txt"
while read -r d; do test ! -e "$d"; done <"$fp_dir/proxy-dirs.txt"
SH
expect "an end inventory stopped on its deadline as its proxy starts leaves no socket folder" bash "$tmp/proxydir-test.sh" "$tmp/kill-fns.sh" "$tmp/proxy-fns.sh" "$tmp/proxydir"
# rm is a stand-in that only records, so nothing is removed while the lines a folder list could hold are tried
cat >"$tmp/proxyglob-test.sh" <<'SH'
set -euo pipefail
source "$1"
rm() { echo "$*" >>"$fp_dir/rm.log"; }
fp_dir=$2
mkdir -p "$fp_dir"
: >"$fp_dir/rm.log"
printf '%s\n' /tmp/fp-proxy.x/../.. /tmp/fp-proxy.Ab12/../../etc /tmp/fp-proxy. /tmp/fp-proxy.Ab12/x /private/tmp/fp-proxy.Ab12 /tmp/fp-proxy.Ab12 >"$fp_dir/proxy-dirs.txt"
fp_proxy_dirs_gone
test "$(cat "$fp_dir/rm.log")" = "-rf /tmp/fp-proxy.Ab12"
SH
expect "a proxy folder line removes only a folder mktemp named, never one with .. or a / after it" bash "$tmp/proxyglob-test.sh" "$tmp/proxy-fns.sh" "$tmp/proxyglob"
run=kind-gone-$(stamp 53)
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud kind 2>/dev/null
sampler=$(cat "$tmp/runs/$run/footprint/sampler.pid")
expect "the sampler leads a process group of its own, so end can stop all of it" test "$(ps -o pgid= -p "$sampler" | tr -d ' ')" = "$sampler"
# the folder goes only once the sampler has sampled, so it's in its loop, not still starting, where a missing folder ends it anyway
for _ in $(seq 40); do [[ ! -s $tmp/runs/$run/footprint/samples.txt ]] || break; sleep 0.25; done
rm -rf "$tmp/runs/$run"
sleep 4
expect "a sampler whose footprint folder is gone stops" sh -c "! kill -0 $sampler 2>/dev/null"
expect "with its watches" no_proc "footprint.sh sample --keep $tmp/runs/$run"
expect "and nothing else of its process group" no_group "$sampler"

say "no metrics API, and a LoadBalancer"
rm -f "$fake/metrics"
printf '{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"type": "LoadBalancer"}}]}\n' >"$fake/ns-services.json"
run=kind-unit-$(stamp 4)
rc=0
run_once "$run" "$budget" || rc=$?
expect "a cloud resource fails the run even with no budget line for it" test "$rc" = 1
expect "it names the LoadBalancer" grep -q 'SetDrift made cloud resources: Service setdrift/acme (LoadBalancer)' "$tmp/end.err"
expect "with no metrics API, usage still comes from cAdvisor" t '.usage.measured and .usage.source == "cadvisor" and .peaks.measured'
touch "$fake/cadvisor-nousage"
printf '{"items": [{"metadata": {"namespace": "setdrift", "name": "acme"}, "spec": {"type": "LoadBalancer"}}]}\n' >"$fake/ns-services.json"
run=kind-unit-$(stamp 8)
rc=0
run_once "$run" "$budget" || rc=$?
expect "with neither, usage isn't measured, with the reason" t '(.usage.measured | not) and (.usage.note | test("no metrics API")) and (.totals | has("usage_cpu_peak_m") | not)'
expect "and the peaks unread fail the run, with the reason" sh -c "test $rc = 1 && grep -q \"every SetDrift container's cAdvisor peaks, no reading of any\" '$tmp/end.err'"
rm -f "$fake/cadvisor-nousage"
rm -f "$fake/ns-services.json"

say "an API that's down at the end"
run=gke-$(stamp 5)
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud gke 2>/dev/null
touch "$fake/down"
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || true
rm -f "$fake/down"
expect "end still writes footprint.json from the earlier inventories" t '.inventories == ["begin"] and .totals.pods == 1'
expect "and says why" grep -q "the API doesn't answer" "$tmp/end.err"

say "an API that answers /readyz and fails everything else, slowly"
# proxy_dirs_gone takes the list of proxy socket folders a run made and succeeds when it names some and none is left
proxy_dirs_gone() {
  local d
  [[ -s $1 ]] || return 1
  while read -r d; do [[ ! -e $d ]] || return 1; done <"$1"
}
for wait in 1 37; do
  run=aks-$(stamp $((20 + wait % 10)))
  fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud aks 2>/dev/null
  sampler=$(cat "$tmp/runs/$run/footprint/sampler.pid")
  echo "$wait" >"$fake/hang"
  sleep 2
  calls_before=$(wc -l <"$fake/calls")
  t0=$(date +%s)
  FOOTPRINT_END_SECONDS=8 FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || true
  took=$(($(date +%s) - t0))
  rm -f "$fake/hang"
  expect "with calls failing after ${wait}s, end returns within its 8 second deadline and a little ($took s)" test "$took" -le 20
  expect "and measures from the earlier inventories" t '.inventories == ["begin"] and .totals.pods == 1'
  expect "end tried each call once, no retries" test "$(tail -n +$((calls_before + 1)) "$fake/calls" | grep -c '^get clusterroles -o json')" -le 1
  expect "and leaves no raw folder or half an inventory" sh -c "! ls '$tmp/runs/$run/footprint/' | grep -Eq '^raw-|\.part$|inventory-end'"
  expect "and no proxy socket folder is left in /tmp" proxy_dirs_gone "$tmp/runs/$run/footprint/proxy-dirs.txt"
  expect "a sampler stuck in a call is stopped" sh -c "! kill -0 $sampler 2>/dev/null"
  sleep 1
  expect "and no call it started is left running" sh -c "test -s '$fake/hang.pids' && ! ps -o pid= -p \"\$(tr ' ' '\\n' <'$fake/hang.pids' | paste -sd, -)\" >/dev/null"
  # what's left, if anything, named for the log
  ps -o pid=,ppid=,pgid=,args= -p "$(tr ' ' '\n' <"$fake/hang.pids" | paste -sd, -)" 2>/dev/null | sed 's/^/    left running: /' >&2 || true
  rm -f "$fake/hang.pids"
done

say "a sampler whose cluster stops answering"
run=aks-$(stamp 30)
FOOTPRINT_UNREACHABLE_SECONDS=2 fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud aks 2>/dev/null
sampler=$(cat "$tmp/runs/$run/footprint/sampler.pid")
touch "$fake/down"
sleep 6
expect "it stops itself, and says why" sh -c "! kill -0 $sampler 2>/dev/null && grep -q \"hasn't answered\" '$tmp/runs/$run/footprint/sampler.log'"
rm -f "$fake/down"
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>/dev/null || true
expect "and the footprint names the measurement it stopped as unreadable" t '.unreadable | map(select(startswith("the sampler, stopped at"))) | length == 1'

say "a reduce that fails"
cp "$fake/namespaces.json" "$fake/namespaces.ok"
echo '{"items": [' >"$fake/namespaces.json"
rc=0
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-broken 2>/dev/null || rc=$?
mv "$fake/namespaces.ok" "$fake/namespaces.json"
expect "begin fails" test "$rc" != 0
broken=$(sed -n 1p "$tmp/runs/footprint-current-setdrift-e2e-broken" 2>/dev/null || true)
expect "and remembers only its own folder, which records the failure" sh -c "test -n '$broken' && grep -q 'the begin inventory or the cluster.s baseline, which stopped with an error' '$broken/footprint/failed.txt'"
rm -f "$tmp/runs/footprint-current-setdrift-e2e-broken"
expect "and leaves no raw folder" sh -c "! ls -d '$tmp'/runs/eks-footprint-*/footprint/raw-* 2>/dev/null"
rm -rf "$tmp"/runs/eks-footprint-*
run=kind-markfail-$(stamp 64)
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud kind 2>/dev/null
cp "$fake/namespaces.json" "$fake/namespaces.ok"
echo '{"items": [' >"$fake/namespaces.json"
fp mark after-install --keep "$tmp/runs/$run" 2>/dev/null || true
mv "$fake/namespaces.ok" "$fake/namespaces.json"
echo '{"label": "leftovers-1", "at": 1, "scope": "setdrift", "stage": "cluster", "objects": []}' >>"$tmp/runs/$run/footprint/leftovers.jsonl"
rc=0
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || rc=$?
expect "a mark that stops with an error fails the check, its inventory measured nothing" sh -c "test $rc = 1 && grep -q \"couldn't read, so these weren't measured: .*the after-install inventory, which stopped with an error\" '$tmp/end.err'"

say "auto folders by cluster, and an end with no begin"
expect "an end with no begin passes and says so" sh -c "'$here/footprint.sh' end --keep '$tmp/runs/none' 2>&1 | grep -q 'no footprint begun'"
expect "an end by a cluster with no begin passes and says so" sh -c "'$here/footprint.sh' end --cluster setdrift-e2e-none 2>&1 | grep -q 'no footprint begun'"
expect "and so does one with --cloud, in a session that installs no SetDrift" sh -c "'$here/footprint.sh' end --cluster setdrift-e2e-none --cloud eks 2>&1 | grep -q 'no footprint begun'"
expect "but an end with no begin fails in a session that installs SetDrift, the split steps" \
  sh -c "! E2E_STEPS=/x/split-steps.sh '$here/footprint.sh' end --keep '$tmp/runs/none' --cloud aks 2>'$tmp/nb.err' && grep -q 'installs SetDrift, but no footprint was begun' '$tmp/nb.err'"
expect "or E2E_FOOTPRINT=1, by its cluster as make e2e-down asks" sh -c "! E2E_FOOTPRINT=1 '$here/footprint.sh' end --cluster setdrift-e2e-none --cloud eks 2>/dev/null"
# installs takes a cloud and env assignments, and prints what footprint.sh installs answers there
installs() { local c=$1; shift; env "$@" "$here/footprint.sh" installs --cloud "$c"; }
expect "installs: no for a session with no install" test "$(installs eks)" = no
expect "yes for the split steps on any cloud" sh -c "test \"\$(E2E_STEPS=/x/split-steps.sh '$here/footprint.sh' installs --cloud eks)\" = yes"
expect "no for other steps" test "$(installs aks E2E_STEPS=/x/translate.sh)" = no
expect "yes for the agent step on GKE" test "$(installs gke E2E_AGENT=1)" = yes
expect "no for E2E_AGENT on AKS, which never runs the agent step" test "$(installs aks E2E_AGENT=1)" = no
expect "yes for E2E_FOOTPRINT=1, an install by hand" test "$(installs eks E2E_FOOTPRINT=1)" = yes

say "the EKS make targets measure only a session that installs SetDrift"
bud 'pods: 3\n'
# the recipes make prints, run with a stand-in cluster.sh that records each call and names a context, and this footprint.sh
cat >"$fake/cluster.sh" <<'SH'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_DIR/cluster-calls"
[[ $1 != context ]] || echo setdrift-e2e-mk-admin
SH
chmod +x "$fake/cluster.sh"
# make_target takes a target and env assignments and runs its recipe, giving back its status
make_target() {
  local target=$1
  shift
  make -s -n -C "$here/../.." "$target" | sed -e "s#test/e2e/cluster.sh#$fake/cluster.sh#g" -e "s#test/e2e/footprint.sh#$here/footprint.sh#g" >"$tmp/recipe.sh"
  env "$@" sh "$tmp/recipe.sh"
}
: >"$fake/cluster-calls"
rc=0
make_target e2e-ready 2>"$tmp/mk.err" || rc=$?
expect "make e2e-ready begins no footprint for a session that installs no SetDrift" sh -c "test $rc = 0 && test ! -f '$tmp/runs/footprint-current-setdrift-e2e-mk' && grep -q 'installs no SetDrift' '$tmp/mk.err'"
rc=0
make_target e2e-down 2>"$tmp/mk.err" || rc=$?
expect "and make e2e-down passes it, and tears the cluster down" sh -c "test $rc = 0 && grep -qx down '$fake/cluster-calls'"
: >"$fake/cluster-calls"
rc=0
make_target e2e-down E2E_FOOTPRINT=1 2>"$tmp/mk.err" || rc=$?
expect "make e2e-down fails a session that installs SetDrift with no footprint begun, and still tears down" sh -c "test $rc = 1 && grep -qx down '$fake/cluster-calls' && grep -q 'no footprint was begun' '$tmp/mk.err'"
: >"$fake/cluster-calls"
rc=0
make_target e2e-ready E2E_FOOTPRINT=1 2>/dev/null || rc=$?
mk=$(sed -n 1p "$tmp/runs/footprint-current-setdrift-e2e-mk" 2>/dev/null || true)
expect "make e2e-ready begins one for a session that installs SetDrift, with status 0 ($rc)" test "$rc" = 0 -a -n "$mk" -a -d "$mk/footprint"
echo '{"label": "leftovers-1", "at": 1, "scope": "setdrift", "stage": "cluster", "objects": []}' >>"$mk/footprint/leftovers.jsonl"
rc=0
FOOTPRINT_BUDGET=$budget make_target e2e-down E2E_FOOTPRINT=1 2>"$tmp/mk.err" || rc=$?
expect "and make e2e-down ends it within budget with status 0 ($rc), writes footprint.json and tears down" \
  sh -c "test $rc = 0 && test -s '$mk/footprint.json' && grep -qx down '$fake/cluster-calls' && grep -q 'footprint: within budget' '$tmp/mk.err'"
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-137 2>/dev/null
auto=$(sed -n 1p "$tmp/runs/footprint-current-setdrift-e2e-137")
expect "begin --keep auto makes an eks-footprint folder, remembered by the cluster's name" test -d "$auto/footprint"
expect "a second begin on the same cluster goes on with the first" sh -c "'$here/footprint.sh' begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-137 2>&1 | grep -q 'already measuring setdrift-e2e-137'"
expect "and keeps its folder" test "$(sed -n 1p "$tmp/runs/footprint-current-setdrift-e2e-137")" = "$auto"
: >"$fake/uid"
calls_before=$(wc -l <"$fake/calls")
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-137 2>"$tmp/begin.err" || true
expect "a UID that can't be read keeps the measurement going on" sh -c "grep -q \"can't read setdrift-e2e-137's UID, going on\" '$tmp/begin.err' && test \"\$(sed -n 1p '$tmp/runs/footprint-current-setdrift-e2e-137')\" = '$auto'"
expect "after three tries" test "$(tail -n +$((calls_before + 1)) "$fake/calls" | grep -c '^get namespace kube-system')" = 3
expect "and the sampler still runs" sh -c "kill -0 \$(cat '$auto/footprint/sampler.pid')"
echo 11111111-aaaa-bbbb-cccc-000000000002 >"$fake/uid"
sleep 1
# the output goes to a file first, a grep -q on a pipe would stop footprint.sh at its next line
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-137 2>"$tmp/begin.err" || true
expect "a begin on a new cluster of the same name doesn't join the old one" grep -q 'measured another cluster' "$tmp/begin.err"
auto2=$(sed -n 1p "$tmp/runs/footprint-current-setdrift-e2e-137")
expect "it starts a folder of its own" test "$auto2" != "$auto"
expect "with the new cluster's UID" jq -e '.cluster_uid == "11111111-aaaa-bbbb-cccc-000000000002"' "$auto2/footprint/run.json"
expect "and the old sampler stops" sh -c "sleep 3; ! kill -0 \$(cat '$auto/footprint/sampler.pid') 2>/dev/null"
# the old folder pointing at the new folder's live sampler: a sampler of another run folder isn't this one's
cp "$auto2/footprint/sampler.pid" "$auto/footprint/sampler.pid"
expect "a live sampler of another run folder doesn't read as this folder's" bash -c "! (source '$here/e2e-lib.sh'; eval \"\$(sed -n '/^fp_sampler_alive()/,/^}/p' '$here/footprint.sh')\"; fp_sampler_alive '$auto/footprint')"
expect "while the new folder's own does" bash -c "source '$here/e2e-lib.sh'; eval \"\$(sed -n '/^fp_sampler_alive()/,/^}/p' '$here/footprint.sh')\"; fp_sampler_alive '$auto2/footprint'"
echo '{"label": "leftovers-1", "at": 1, "scope": "setdrift", "stage": "cluster", "objects": []}' >>"$auto2/footprint/leftovers.jsonl"
rc=0
FOOTPRINT_BUDGET=$budget fp end --cluster setdrift-e2e-137 2>"$tmp/end.err" || rc=$?
[[ $rc == 0 ]] || grep -E 'FAILED|OVER BUDGET' "$tmp/end.err" | sed 's/^/    end: /' >&2
expect "end --cluster finds it, passes ($rc) and writes footprint.json" test "$rc" = 0 -a -s "$auto2/footprint.json"
expect "and forgets it" test ! -f "$tmp/runs/footprint-current-setdrift-e2e-137"
printf '0\n' >"$auto/footprint/sampler.pid"
printf '%s\n%s\n' "$auto" "$(sed -n 's/^fp_session=//p' "$auto/footprint/run.env")" >"$tmp/runs/footprint-current-setdrift-e2e-137"
echo 11111111-aaaa-bbbb-cccc-000000000001 >"$fake/uid"
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-137 2>"$tmp/begin.err" || true
expect "a sampler pid of 0 never reads as alive, so begin starts again" sh -c "! grep -q 'already measuring' '$tmp/begin.err' && grep -q 'measuring SetDrift' '$tmp/begin.err'"
FOOTPRINT_BUDGET=$budget fp end --cluster setdrift-e2e-137 2>/dev/null || true

say "a pointer is its session's, and an end refuses one that isn't"
ptr=$tmp/runs/footprint-current-setdrift-e2e-138
# begin_auto begins a --keep auto footprint of setdrift-e2e-138 and prints its folder
begin_auto() { fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-138 2>/dev/null; sed -n 1p "$ptr"; }
a1=$(begin_auto)
expect "the pointer names the folder and the session in its run.env" test "$(sed -n 2p "$ptr")" = "$(sed -n 's/^fp_session=//p' "$a1/footprint/run.env")"
expect "and the session id is a real one" grep -Eq '^fp_session=[0-9]{8}T[0-9]{6}Z-[0-9]+-[0-9]+$' "$a1/footprint/run.env"
# end_138 ends by the cluster as make e2e-down does, in a session that installs SetDrift, giving back its status
end_138() { local rc=0; E2E_FOOTPRINT=1 FOOTPRINT_BUDGET=$budget fp end --cluster setdrift-e2e-138 --cloud eks 2>"$tmp/end.err" || rc=$?; return "$rc"; }
# each way a pointer is refused, on a folder of its own with its sampler running: the end fails with the reason, measures nothing,
# and still stops that sampler with all of its process group, so a refused pointer never leaves one polling for hours
cross_session() { printf '%s\n%s\n' "$1" other-session >"$ptr"; }
no_session() { echo "$1" >"$ptr"; }
other_uid() { echo 11111111-aaaa-bbbb-cccc-000000000009 >"$fake/uid"; }
no_uid() { : >"$fake/uid"; }
bad_env() { echo 'fp_context=$(' >"$1/footprint/run.env"; }
for refusal in "cross_session|is session other-session's, but .* holds session" "no_session|names no session" \
  "other_uid|measured another cluster named setdrift-e2e-138" "no_uid|UID can't be read" "bad_env|holds session none's"; do
  how=${refusal%%|*}
  a1=$(begin_auto)
  s1=$(cat "$a1/footprint/sampler.pid")
  expect "$how: the sampler runs before the end" kill -0 "$s1"
  "$how" "$a1"
  if [[ $how == no_session ]]; then
    rc=0
    FOOTPRINT_BUDGET=$budget fp check --cluster setdrift-e2e-138 2>"$tmp/end.err" || rc=$?
    expect "$how: check refuses it too" sh -c "test $rc = 1 && grep -q 'names no session' '$tmp/end.err'"
  fi
  rc=0; end_138 || rc=$?
  echo 11111111-aaaa-bbbb-cccc-000000000001 >"$fake/uid"
  expect "$how: the end fails with the reason and measures nothing" sh -c "test $rc = 1 && grep -q \"${refusal#*|}\" '$tmp/end.err' && test ! -e '$a1/footprint.json'"
  expect "$how: and stops that sampler with all of its process group" sh -c "! kill -0 $s1 2>/dev/null && ! pgrep -g $s1 >/dev/null"
done
a1=$(begin_auto)
echo 11111111-aaaa-bbbb-cccc-000000000001 >"$fake/uid"
rc=0
FOOTPRINT_BUDGET=$budget fp end --cluster setdrift-e2e-138 --cloud eks 2>"$tmp/end.err" || rc=$?
expect "a session that installs no SetDrift doesn't check another session's pointer, and says so" sh -c "test $rc = 0 && grep -q \"installs no SetDrift, so it doesn't check $a1\" '$tmp/end.err' && test ! -e '$a1/footprint.json'"
expect "it stops that sampler and forgets the pointer, as the cluster goes down" sh -c "test ! -f '$ptr' && ! kill -0 \$(cat '$a1/footprint/sampler.pid') 2>/dev/null"
expect "and writes nothing in that folder but the stop file" test ! -e "$a1/footprint/failed.txt"
# a begin that fails after its folder is made, its first inventory crashing, with an earlier session's pointer left behind
a2=$(begin_auto)
touch "$a2/footprint/stop"
sleep 2
cp "$fake/namespaces.json" "$fake/namespaces.ok"
echo '{"items": [' >"$fake/namespaces.json"
rc=0
fp begin --context kind-shop --namespaces setdrift --keep auto --cloud eks --cluster setdrift-e2e-138 2>"$tmp/begin.err" || rc=$?
mv "$fake/namespaces.ok" "$fake/namespaces.json"
a3=$(sed -n 1p "$ptr" 2>/dev/null || true)
expect "a begin that fails forgets the earlier session's pointer" sh -c "test $rc != 0 && grep -q 'forgetting $a2' '$tmp/begin.err' && test -n '$a3' && test '$a3' != '$a2'"
rc=0; end_138 || rc=$?
expect "and its end fails on its own folder, never passing on the earlier session's data" sh -c "test $rc = 1 && grep -q 'no run.json or begin inventory' '$tmp/end.err' && ! grep -q 'within budget' '$tmp/end.err' && test ! -e '$a2/footprint.json'"
rm -f "$ptr"

say "run.env is read as text, never run"
# fp_load and fp_env_ok from footprint.sh, run on files written here
# envload prints the settings fp_load read, or refused; it fails when the functions can't be found, so no case passes on a missing fp_load
envload() {
  bash -c 'eval "$(awk "/^fp_env_ok\\(\\) /,/^}/" "$1")"; eval "$(awk "/^fp_load\\(\\) /,/^}/" "$1")"
    declare -F fp_load fp_env_ok >/dev/null || exit 9
    fp_dir=$2; if fp_load; then echo "$fp_context|$fp_namespaces|$fp_session"; else echo refused; fi' _ "$here/footprint.sh" "$1"
}
mkdir -p "$tmp/env"
printf 'fp_context=kind-shop\nfp_namespaces=setdrift,setdrift-agent\nfp_cloud=kind\nfp_cluster=arn:aws:eks:us-east-1:111111111111:cluster/setdrift-e2e-1\nfp_session=20261230T120000Z-1-2\n' >"$tmp/env/run.env"
expect "begin's settings read back as they were, a comma, colons and a slash in them" test "$(envload "$tmp/env")" = 'kind-shop|setdrift,setdrift-agent|20261230T120000Z-1-2'
printf 'fp_context=kind-shop\nPATH=/nowhere\n' >"$tmp/env/run.env"
expect "a line naming another variable refuses the whole file, nothing set from it" test "$(envload "$tmp/env")" = refused
printf 'fp_context=$(touch %s)\n' "$tmp/env/ran" >"$tmp/env/run.env"
env_out=$(envload "$tmp/env")
expect "a value with a command in it reads as no settings, and never runs" sh -c "test '$env_out' = refused && test ! -e '$tmp/env/ran'"
printf 'fp_context=kind-shop\nfp_namespaces=setdrift\\,setdrift-agent\n' >"$tmp/env/run.env"
expect "and so does a value bash 3.2's printf %q escaped, which an earlier begin wrote" test "$(envload "$tmp/env")" = refused
rc=0
fp begin --context 'kind shop' --namespaces setdrift --keep "$tmp/runs/kind-env-$(stamp 94)" --cloud kind 2>"$tmp/env.err" || rc=$?
expect "begin refuses a context run.env can't hold as it is, before it reads the cluster" sh -c "test $rc = 2 && grep -q \"has a character\" '$tmp/env.err' && test ! -e '$tmp/runs/kind-env-$(stamp 94)'"

say "a sampler whose run ended without stopping it"
bud 'pods: 3\n'
sleep 600 &
owner=$!
run=kind-owner-$(stamp 92)
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/$run" --cloud kind --owner "$owner" 2>/dev/null
sup=$(cat "$tmp/runs/$run/footprint/sampler.pid")
expect "the supervisor wrote its own pid, the one begin started" sh -c "kill -0 $sup && ps -ww -p $sup -o command= | grep -q 'supervise --pidfile $tmp/runs/$run/footprint/sampler.pid --owner $owner'"
expect "and samples while the run's pid lives" sh -c "sleep 3; kill -0 $sup"
kill "$owner"
wait "$owner" 2>/dev/null || true
for _ in $(seq 60); do no_group "$sup" && break; sleep 0.25; done
expect "the sampler stops with all of its group once the run's pid ends" no_group "$sup"
expect "and says why, so an end fails on a run that measured less" grep -q "the run that began it, pid $owner, had ended" "$tmp/runs/$run/footprint/sampler-stopped.txt"
rc=0
FOOTPRINT_BUDGET=$budget fp end --keep "$tmp/runs/$run" 2>"$tmp/end.err" || rc=$?
expect "which this one does" sh -c "test $rc = 1 && grep -q 'had ended without stopping it' '$tmp/end.err'"
rc=0
fp begin --context kind-shop --namespaces setdrift --keep "$tmp/runs/kind-owner-$(stamp 93)" --cloud kind --owner 1 2>/dev/null || rc=$?
expect "an owner pid of 1 or less is refused" test "$rc" = 2

say "one failed ps doesn't read as the run's pid gone"
# fake ps runs: each call takes the next answer, fail (no run), timeout, empty, or the real start time, so one bad call is asked again
cat >"$tmp/ps.py" <<'PY'
import os, subprocess, sys
sys.path.insert(0, sys.argv[1])
import footprint as f
answers, real = sys.argv[2].split(","), subprocess.run
calls = []
def fake(cmd, **kw):
    a = answers[len(calls)] if len(calls) < len(answers) else "real"
    calls.append(a)
    if a == "fail":
        raise OSError("fork failed")
    if a == "timeout":
        raise subprocess.TimeoutExpired(cmd, 10)
    if a == "empty":
        return subprocess.CompletedProcess(cmd, 1, "", "")
    return real(cmd, **kw)
subprocess.run = fake
me = os.getpid()
start = real(["ps", "-o", "lstart=", "-p", str(me)], capture_output=True, text=True).stdout.strip()
got = f.started_at(me, pause=0)
print("%s %d" % ("start" if got == start else "none" if got is None else "other", len(calls)))
PY
psx() { python3 -I -B "$tmp/ps.py" "$here" "$1"; }
expect "a ps that failed once is asked again, and the start time read" test "$(psx fail)" = 'start 2'
expect "so is one that timed out, and one that answered nothing" sh -c "test \"\$(python3 -I -B '$tmp/ps.py' '$here' timeout)\" = 'start 2' && test \"\$(python3 -I -B '$tmp/ps.py' '$here' empty)\" = 'start 2'"
expect "a ps that answers on the first call is asked once" test "$(psx real)" = 'start 1'
expect "two failed calls give no start time, so the owner reads as gone, failing closed" test "$(psx fail,empty)" = 'none 2'
expect "owner_alive holds a live owner through one failed ps" py 'import os, subprocess, time
real = subprocess.run; me = os.getpid(); start = real(["ps", "-o", "lstart=", "-p", str(me)], capture_output=True, text=True).stdout.strip(); n = []
def fake(cmd, **kw):
    n.append(1)
    if len(n) == 1:
        raise OSError("fork failed")
    return real(cmd, **kw)
subprocess.run = fake; time.sleep = lambda s: None
assert f.owner_alive(me, start) and len(n) == 2, n'
expect "and calls an owner gone when the kernel has no such pid, with no ps at all" py 'import subprocess
subprocess.run = lambda *a, **k: (_ for _ in ()).throw(AssertionError("ps called"))
assert f.owner_alive(2 ** 22 + 12345, "x") is False'

say "the supervisor writes its pid before the sampler starts"
python3 -I -B "$here/footprint.py" supervise --pidfile "$tmp/sup.pid" sleep 30 &
sp=$!
for _ in $(seq 40); do [[ ! -s $tmp/sup.pid ]] || break; sleep 0.1; done
expect "its pid file holds its own pid, written by it, so no begin stopped after starting it can leave it unnamed" test "$(cat "$tmp/sup.pid" 2>/dev/null)" = "$sp"
kill -TERM "$sp"
wait "$sp" 2>/dev/null || true
for _ in $(seq 40); do no_group "$sp" && break; sleep 0.25; done
expect "and a TERM to it stops its group" no_group "$sp"

say "a trace where a failed run's artifacts go is refused"
rc=0
FOOTPRINT_TRACE=$tmp/runs/trace.log fp secrets --context kind-shop --namespaces setdrift >/dev/null 2>"$tmp/trace.err" || rc=$?
expect "inside the e2e cache, before anything is read" sh -c "test $rc = 2 && grep -q \"which a failed run's artifacts upload\" '$tmp/trace.err' && test ! -e '$tmp/runs/trace.log'"
mkdir -p "$tmp/keep-trace/footprint"
rc=0
FOOTPRINT_TRACE=$tmp/keep-trace/footprint/trace.log fp mark x --keep "$tmp/keep-trace" >/dev/null 2>"$tmp/trace.err" || rc=$?
expect "inside the run folder too" sh -c "test $rc = 2 && grep -q 'inside .*/keep-trace, which a failed run' '$tmp/trace.err' && test ! -e '$tmp/keep-trace/footprint/trace.log'"
mkdir -p "$tmp/own-trace"
FOOTPRINT_TRACE=$tmp/own-trace/trace.log fp secrets --context kind-shop --namespaces setdrift >/dev/null 2>"$tmp/trace.err" || true
expect "outside them it's made readable by this user alone" sh -c "! grep -q 'artifacts upload' '$tmp/trace.err' && test \"\$(stat -c %a '$tmp/own-trace/trace.log' 2>/dev/null || stat -f %Lp '$tmp/own-trace/trace.log')\" = 600"
expect "the header says a trace must never be uploaded" grep -q 'so it must never be uploaded' "$here/footprint.sh"
ln -s "$tmp/runs/linked.log" "$tmp/own-trace/link.log"
rc=0
FOOTPRINT_TRACE=$tmp/own-trace/link.log fp secrets --context kind-shop --namespaces setdrift >/dev/null 2>"$tmp/trace.err" || rc=$?
expect "a symlink to a file in the cache is refused, the link itself, not only its folder" sh -c "test $rc = 2 && grep -q 'is a symlink' '$tmp/trace.err' && test ! -e '$tmp/runs/linked.log'"
ln -s "$tmp/nowhere.log" "$tmp/own-trace/dangling.log"
rc=0
FOOTPRINT_TRACE=$tmp/own-trace/dangling.log fp secrets --context kind-shop --namespaces setdrift >/dev/null 2>"$tmp/trace.err" || rc=$?
expect "so is one that points nowhere yet" sh -c "test $rc = 2 && grep -q 'is a symlink' '$tmp/trace.err' && test ! -e '$tmp/nowhere.log'"
: >"$tmp/runs/hard.log"
ln "$tmp/runs/hard.log" "$tmp/own-trace/hard.log"
rc=0
FOOTPRINT_TRACE=$tmp/own-trace/hard.log fp secrets --context kind-shop --namespaces setdrift >/dev/null 2>"$tmp/trace.err" || rc=$?
expect "and a file with another hard link, which writes to the same file in the cache" sh -c "test $rc = 2 && grep -q 'another hard link' '$tmp/trace.err' && test ! -s '$tmp/runs/hard.log'"
rc=0
FOOTPRINT_TRACE=$tmp/runs fp secrets --context kind-shop --namespaces setdrift >/dev/null 2>"$tmp/trace.err" || rc=$?
expect "and the cache folder itself" sh -c "test $rc = 2 && grep -q 'is a folder' '$tmp/trace.err'"
# the cache typed in another case: on a disk that ignores case, as macOS's does, the same folder, refused; on one that doesn't, no such folder
up=$(printf '%s' "$tmp/runs" | sed 's|/runs$|/RUNS|')
: >"$tmp/case-probe"
case_check() {
  local rc=0
  E2E_KEEP_DIR=$2 FOOTPRINT_TRACE=$1 fp secrets --context kind-shop --namespaces setdrift >/dev/null 2>"$tmp/trace.err" || rc=$?
  if [[ -e $tmp/CASE-PROBE ]]; then
    expect "a trace at $1 with the cache typed $2 is refused, the case ignored" sh -c "test $rc = 2 && grep -q \"which a failed run's artifacts upload\" '$tmp/trace.err' && test ! -e '$tmp/runs/trace.log'"
  else
    expect "a trace at $1 with the cache typed $2 isn't written, on a disk that keeps case" sh -c "test $rc = 2 && test ! -e '$tmp/runs/trace.log'"
  fi
}
case_check "$up/trace.log" "$tmp/runs"
case_check "$tmp/runs/trace.log" "$up"
mkdir -p "$tmp/ptr-keep/footprint"
printf '%s\n%s\n' "$tmp/ptr-keep" "s-1" >"$tmp/runs/footprint-current-kind-trace"
rc=0
FOOTPRINT_TRACE=$tmp/ptr-keep/footprint/trace.log fp mark x --cluster kind-trace >/dev/null 2>"$tmp/trace.err" || rc=$?
rm -f "$tmp/runs/footprint-current-kind-trace"
expect "and inside a run folder found by the cluster's pointer, not given by --keep" sh -c "test $rc = 2 && grep -q 'inside .*/ptr-keep, which a failed run' '$tmp/trace.err' && test ! -e '$tmp/ptr-keep/footprint/trace.log'"

((fails == 0)) || { say "$fails failed"; exit 1; }
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
