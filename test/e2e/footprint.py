# measures what SetDrift puts on a cluster, called by footprint.sh, never on its own
# footprint.sh does every kubectl call and hands this script the files they wrote, so this script reads only files and, for image sizes, registries
#
#   footprint.py reduce <raw dir> <label> <namespaces> <out>          one inventory of the objects, from the raw kubectl output
#   footprint.py aggregate <footprint dir> <out>                      footprint.json from the inventories, the usage samples and the Job records
#   footprint.py check <footprint.json> <budget> <previous or -> <report>   the budget, the diff with the last run and the report table
#
# it never reads a Secret's values: footprint.sh lists Secrets as a table, which carries names and types only
# FOOTPRINT_NO_REGISTRY=1 skips the registry reads, for the tests
# it runs on the python3 macOS ships, with the standard library only

import json
import os
import re
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

SETDRIFT_NAMES = ("setdrift-agent", "setdrift-gatekeeper")
# the flags of the agent and gatekeeper that name where data goes, exactly these
EGRESS_FLAGS = ("destination", "ingest-url", "s3-bucket", "s3-region", "s3-endpoint", "gate-address", "metrics-address")


def load(path, default=None):
    """takes a path and gives back its JSON, or default when the file is missing or empty"""
    try:
        with open(path) as f:
            text = f.read()
    except OSError:
        return default
    if not text.strip():
        return default
    return json.loads(text)


def items(raw, name):
    """takes the raw dir and a file name and gives back the items of the kubectl list in it"""
    d = load(os.path.join(raw, name + ".json"), {"items": []})
    return d.get("items", []) if isinstance(d, dict) else []


# a Kubernetes quantity: a number, an optional decimal exponent, then an optional binary or decimal suffix
QUANTITY = re.compile(r"^([+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+))(?:[eE]([+-]?[0-9]+))?(Ki|Mi|Gi|Ti|Pi|Ei|n|u|m|k|M|G|T|P|E)?$")
SUFFIX = {None: 1, "n": 1e-9, "u": 1e-6, "m": 1e-3, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
          "Ki": 2 ** 10, "Mi": 2 ** 20, "Gi": 2 ** 30, "Ti": 2 ** 40, "Pi": 2 ** 50, "Ei": 2 ** 60}


def quantity(v):
    """takes a Kubernetes quantity and gives back its value in base units, cores or bytes, or 0 for one it can't read"""
    if v is None or v == "":
        return 0.0
    m = QUANTITY.match(str(v).strip())
    if not m:
        return 0.0
    return float(m.group(1)) * (10 ** int(m.group(2)) if m.group(2) else 1) * SUFFIX[m.group(3)]


def cpu_m(v):
    """takes a Kubernetes CPU quantity and gives back millicores"""
    return quantity(v) * 1000


def mem_mib(v):
    """takes a Kubernetes memory quantity and gives back MiB"""
    return quantity(v) / 2 ** 20


def meta(o):
    return o.get("metadata", {})


def is_setdrift(o, namespaces, sa_names):
    """tells if a cluster-scoped object or one outside the release namespaces is SetDrift's:
    a SetDrift name label, a Helm release in a release namespace, a name starting setdrift, or a binding to a SetDrift ServiceAccount"""
    m = meta(o)
    labels = m.get("labels") or {}
    ann = m.get("annotations") or {}
    if labels.get("app.kubernetes.io/name", "") in SETDRIFT_NAMES or labels.get("app.kubernetes.io/part-of", "") == "setdrift":
        return True
    if ann.get("meta.helm.sh/release-namespace", "") in namespaces:
        return True
    if m.get("name", "").startswith("setdrift"):
        return True
    for s in o.get("subjects") or []:
        if s.get("kind") == "ServiceAccount" and (s.get("namespace", ""), s.get("name", "")) in sa_names:
            return True
    return False


def rules_of(o):
    """takes a Role or ClusterRole and gives back its rule count and the resources it names, group/resource [verbs]"""
    out = []
    for r in o.get("rules") or []:
        verbs = ",".join(sorted(r.get("verbs") or []))
        for g in r.get("apiGroups") or [""]:
            for res in r.get("resources") or []:
                out.append("%s/%s [%s]" % (g or "core", res, verbs))
        for u in r.get("nonResourceURLs") or []:
            out.append("url %s [%s]" % (u, verbs))
    return len(o.get("rules") or []), out


def container(c, status):
    req = (c.get("resources") or {}).get("requests") or {}
    lim = (c.get("resources") or {}).get("limits") or {}
    return {
        "name": c.get("name"),
        "image": c.get("image"),
        "imageID": status.get("imageID", ""),
        "requests": {"cpu_m": cpu_m(req.get("cpu")), "memory_mib": mem_mib(req.get("memory"))},
        "limits": {"cpu_m": cpu_m(lim.get("cpu")), "memory_mib": mem_mib(lim.get("memory"))},
        "restarts": status.get("restartCount", 0),
    }


def reduce(raw, label, namespaces_arg, out):
    """takes the raw kubectl output of one moment and writes its inventory"""
    namespaces = [n for n in namespaces_arg.split(",") if n]
    present = [meta(n)["name"] for n in items(raw, "namespaces") if meta(n).get("name") in namespaces]
    inv = {"label": label, "at": int(time.time()), "namespaces": namespaces, "namespaces_present": present}

    pods = []
    for p in items(raw, "ns-pods"):
        statuses = {s.get("name"): s for s in (p.get("status") or {}).get("containerStatuses") or []}
        istatuses = {s.get("name"): s for s in (p.get("status") or {}).get("initContainerStatuses") or []}
        spec = p.get("spec") or {}
        pods.append({
            "namespace": meta(p).get("namespace"), "name": meta(p).get("name"), "phase": (p.get("status") or {}).get("phase"),
            "node": spec.get("nodeName", ""), "owner": [r.get("kind") for r in meta(p).get("ownerReferences") or []],
            "containers": [container(c, statuses.get(c.get("name"), {})) for c in spec.get("containers") or []],
            "initContainers": [container(c, istatuses.get(c.get("name"), {})) for c in spec.get("initContainers") or []],
            "overhead": {"cpu_m": cpu_m((spec.get("overhead") or {}).get("cpu")), "memory_mib": mem_mib((spec.get("overhead") or {}).get("memory"))},
        })
    inv["pods"] = pods

    def names(kind):
        return ["%s/%s" % (meta(o).get("namespace", ""), meta(o).get("name")) for o in items(raw, kind)]

    inv["workloads"] = {k: names("ns-" + k) for k in ("deployments", "statefulsets", "daemonsets")}
    inv["jobs"] = [job(j) for j in items(raw, "ns-jobs")]
    inv["cronjobs"] = [{"name": "%s/%s" % (meta(c).get("namespace"), meta(c).get("name")), "schedule": (c.get("spec") or {}).get("schedule", ""),
                        "suspend": bool((c.get("spec") or {}).get("suspend"))} for c in items(raw, "ns-cronjobs")]

    sas = items(raw, "ns-serviceaccounts")
    sa_names = {(meta(s).get("namespace", ""), meta(s).get("name", "")) for s in sas}
    inv["serviceAccounts"] = ["%s/%s" % k for k in sorted(sa_names)]

    rbac = {"clusterRoles": [], "roles": [], "clusterRoleBindings": [], "roleBindings": []}
    for kind, key in (("clusterroles", "clusterRoles"), ("roles", "roles")):
        for o in items(raw, kind):
            if meta(o).get("namespace") in namespaces or is_setdrift(o, namespaces, sa_names):
                n, res = rules_of(o)
                rbac[key].append({"name": "%s%s" % (meta(o).get("namespace", "") + "/" if meta(o).get("namespace") else "", meta(o).get("name")),
                                  "rules": n, "resources": res,
                                  "aggregated": bool(o.get("aggregationRule"))})
    for kind, key in (("clusterrolebindings", "clusterRoleBindings"), ("rolebindings", "roleBindings")):
        for o in items(raw, kind):
            if meta(o).get("namespace") in namespaces or is_setdrift(o, namespaces, sa_names):
                rbac[key].append({"name": "%s%s" % (meta(o).get("namespace", "") + "/" if meta(o).get("namespace") else "", meta(o).get("name")),
                                  "role": "%s/%s" % ((o.get("roleRef") or {}).get("kind"), (o.get("roleRef") or {}).get("name"))})
    inv["rbac"] = rbac

    def cluster(kind):
        return [meta(o).get("name") for o in items(raw, kind) if is_setdrift(o, namespaces, sa_names)]

    inv["crds"] = cluster("crds")
    inv["webhooks"] = {"validating": cluster("validatingwebhookconfigurations"), "mutating": cluster("mutatingwebhookconfigurations")}
    inv["admissionPolicies"] = cluster("validatingadmissionpolicies")
    inv["admissionPolicyBindings"] = cluster("validatingadmissionpolicybindings")
    inv["priorityClasses"] = cluster("priorityclasses")

    netpols = []
    for o in items(raw, "ns-networkpolicies"):
        egress = []
        for rule in (o.get("spec") or {}).get("egress") or []:
            to = []
            for peer in rule.get("to") or []:
                if "ipBlock" in peer:
                    to.append(peer["ipBlock"].get("cidr"))
                elif peer:
                    to.append("pods " + json.dumps(peer, sort_keys=True))
            ports = ["%s/%s" % (p.get("protocol", "TCP"), p.get("port", "any")) for p in rule.get("ports") or []]
            egress.append({"to": to or ["anywhere"], "ports": ports or ["any"]})
        netpols.append({"name": "%s/%s" % (meta(o).get("namespace"), meta(o).get("name")),
                        "types": (o.get("spec") or {}).get("policyTypes") or [], "egress": egress})
    inv["networkPolicies"] = netpols

    pvs = {}
    for pv in items(raw, "pvs"):
        ref = (pv.get("spec") or {}).get("claimRef") or {}
        spec = pv.get("spec") or {}
        driver = (spec.get("csi") or {}).get("driver") or next((k for k in ("hostPath", "local", "awsElasticBlockStore", "azureDisk", "gcePersistentDisk") if k in spec), "")
        pvs[(ref.get("namespace"), ref.get("name"))] = {"name": meta(pv).get("name"), "driver": driver}
    inv["pvcs"] = [{"name": "%s/%s" % (meta(c).get("namespace"), meta(c).get("name")),
                    "size_mib": mem_mib(((c.get("spec") or {}).get("resources") or {}).get("requests", {}).get("storage")),
                    "storageClass": (c.get("spec") or {}).get("storageClassName", ""),
                    "volume": pvs.get((meta(c).get("namespace"), meta(c).get("name")), {})} for c in items(raw, "ns-persistentvolumeclaims")]

    # Secrets come from kubectl's table, NAMESPACE NAME TYPE DATA AGE, never as objects, so no value is ever read here
    secrets = []
    try:
        with open(os.path.join(raw, "secrets.txt")) as f:
            for line in f:
                cols = line.split()
                if len(cols) >= 3:
                    secrets.append({"name": "%s/%s" % (cols[0], cols[1]), "type": cols[2]})
    except OSError:
        pass
    inv["secrets"] = {"count": len(secrets), "names": [s["name"] for s in secrets], "typeOf": [s["type"] for s in secrets],
                      "types": sorted({s["type"] for s in secrets})}

    inv["configMaps"] = [{"name": "%s/%s" % (meta(c).get("namespace"), meta(c).get("name")),
                          "bytes": sum(len(v) for v in (c.get("data") or {}).values()) + sum(len(v) for v in (c.get("binaryData") or {}).values())}
                         for c in items(raw, "ns-configmaps") if meta(c).get("name") != "kube-root-ca.crt"]
    inv["services"] = [{"name": "%s/%s" % (meta(s).get("namespace"), meta(s).get("name")), "type": (s.get("spec") or {}).get("type", "ClusterIP")}
                       for s in items(raw, "ns-services")]
    inv["ingresses"] = names("ns-ingresses")
    inv["leases"] = names("ns-leases")

    # where SetDrift sends data, from the address flags its containers run with
    egress = set()
    for kind in ("ns-deployments", "ns-statefulsets", "ns-daemonsets", "ns-cronjobs"):
        for o in items(raw, kind):
            tmpl = ((o.get("spec") or {}).get("template") or {}).get("spec") or ((((o.get("spec") or {}).get("jobTemplate") or {}).get("spec") or {}).get("template") or {}).get("spec") or {}
            for c in tmpl.get("containers") or []:
                for a in (c.get("args") or []) + (c.get("command") or []):
                    m = re.match(r"--([a-z0-9-]+)=(.+)", a)
                    if m and m.group(1) in EGRESS_FLAGS:
                        egress.add("%s=%s" % (m.group(1), m.group(2)))
    inv["egressConfig"] = sorted(egress)

    # what the cloud would bill for: a load balancer, an ingress, or a cloud operator's resource; a claim's disk is listed apart
    cloud = ["Service %s (LoadBalancer)" % s["name"] for s in inv["services"] if s["type"] == "LoadBalancer"]
    cloud += ["Ingress " + i for i in inv["ingresses"]]
    cloud += ["%s %s/%s" % (o.get("kind"), meta(o).get("namespace"), meta(o).get("name")) for o in items(raw, "ns-cloudoperators")]
    inv["cloudResources"] = cloud
    inv["cloudDisks"] = [c["name"] for c in inv["pvcs"] if c["volume"].get("driver") and c["volume"].get("driver") not in ("hostPath", "local", "rancher.io/local-path")]

    nodes = items(raw, "nodes")
    inv["nodeArch"] = sorted({(meta(n).get("labels") or {}).get("kubernetes.io/arch", "amd64") for n in nodes}) or ["amd64"]
    inv["metricsAPI"] = os.path.exists(os.path.join(raw, "metrics-api"))
    # written beside and moved into place, so a stopped reduce never leaves half an inventory
    with open(out + ".part", "w") as f:
        json.dump(inv, f, indent=1, sort_keys=True)
    os.replace(out + ".part", out)


BUILTIN_GROUPS = ("core", "apps", "autoscaling", "batch", "policy", "extensions")


def builtin_group(g):
    """tells if an API group is one Kubernetes itself serves, not a CRD's"""
    return g in BUILTIN_GROUPS or g.endswith(".k8s.io")


def ts(v):
    if not v:
        return None
    return datetime.strptime(v, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp()


def job(j):
    st = j.get("status") or {}
    return {"uid": meta(j).get("uid"), "name": "%s/%s" % (meta(j).get("namespace"), meta(j).get("name")),
            "cronjob": next((r.get("name") for r in meta(j).get("ownerReferences") or [] if r.get("kind") == "CronJob"), ""),
            "start": ts(st.get("startTime")), "end": ts(st.get("completionTime")),
            "succeeded": st.get("succeeded", 0), "failed": st.get("failed", 0)}


# registry reads: the manifest only, never a layer, so nothing is pulled
ACCEPT = ", ".join([
    "application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json"])


def split_ref(ref):
    """takes an image reference and gives back the registry host, the repository and the tag or digest"""
    ref = ref.strip()
    if "@" in ref:
        name, version = ref.split("@", 1)
    else:
        name, version = ref, "latest"
        last = name.rsplit("/", 1)[-1]
        if ":" in last:
            name, version = name.rsplit(":", 1)
    parts = name.split("/", 1)
    if len(parts) == 1 or not ("." in parts[0] or ":" in parts[0] or parts[0] == "localhost"):
        host, repo = "registry-1.docker.io", name
        if "/" not in repo:
            repo = "library/" + repo
    else:
        host, repo = parts
        if host == "docker.io":
            host = "registry-1.docker.io"
            if "/" not in repo:
                repo = "library/" + repo
    return host, repo, version


def fetch(url, token=None):
    req = urllib.request.Request(url, headers={"Accept": ACCEPT, "User-Agent": "setdrift-e2e-footprint"})
    if token:
        req.add_header("Authorization", "Bearer " + token)
    with urllib.request.urlopen(req, timeout=20) as r:
        return json.loads(r.read().decode())


def anonymous_token(challenge):
    """takes a WWW-Authenticate Bearer challenge and gives back an anonymous pull token, or None"""
    fields = dict(re.findall(r'(\w+)="([^"]*)"', challenge))
    if "realm" not in fields:
        return None
    q = "&".join("%s=%s" % (k, urllib.request.quote(fields[k], safe=":/,")) for k in ("service", "scope") if k in fields)
    req = urllib.request.Request(fields["realm"] + ("?" + q if q else ""), headers={"User-Agent": "setdrift-e2e-footprint"})
    with urllib.request.urlopen(req, timeout=20) as r:
        d = json.loads(r.read().decode())
    return d.get("token") or d.get("access_token")


def manifest(host, repo, version, token):
    url = "https://%s/v2/%s/manifests/%s" % (host, repo, version)
    try:
        return fetch(url, token), token
    except urllib.error.HTTPError as e:
        if e.code == 401 and not token:
            token = anonymous_token(e.headers.get("WWW-Authenticate", ""))
            if token:
                return fetch(url, token), token
        raise


def image_size(ref, arch):
    """takes an image reference and the node architecture and gives back its compressed size in bytes, or the reason it can't be read"""
    host, repo, version = split_ref(ref)
    try:
        m, token = manifest(host, repo, version, None)
        if "manifests" in m:
            pick = [x for x in m["manifests"] if (x.get("platform") or {}).get("architecture") == arch and (x.get("platform") or {}).get("os", "linux") == "linux"]
            if not pick:
                return {"readable": False, "reason": "no %s image in its index" % arch}
            m, _ = manifest(host, repo, pick[0]["digest"], token)
        size = sum(l.get("size", 0) for l in m.get("layers") or []) + (m.get("config") or {}).get("size", 0)
        return {"readable": True, "bytes": size, "layers": len(m.get("layers") or [])}
    except urllib.error.HTTPError as e:
        return {"readable": False, "reason": "registry answered %d, private or not in a registry" % e.code}
    except Exception as e:  # a registry that isn't there, like an image loaded straight into kind
        return {"readable": False, "reason": "registry unreachable: %s" % type(e).__name__}


def images_of(inv):
    """takes an inventory and gives back each image SetDrift's pods run, with the reference to read its size by"""
    out = {}
    for p in inv.get("pods", []):
        for c in p["containers"] + p["initContainers"]:
            image = c["image"]
            ref = image
            iid = c.get("imageID") or ""
            # the digest the node pulled, when it names a registry; an image loaded into kind has a bare sha256 id
            if "@sha256:" in iid and "/" in iid.split("@")[0]:
                ref = iid
            elif "@sha256:" in image:
                ref = image
            out.setdefault(image, ref)
    return out


def samples(path):
    """takes the sampler's file of kubectl top lines and gives back each sample's total CPU and memory and each container's peak"""
    by_time = {}
    peaks = {}
    try:
        with open(path) as f:
            for line in f:
                cols = line.split()
                # time, namespace, pod, container, cpu, memory
                if len(cols) != 6:
                    continue
                t, ns, pod, cont, cpu, mem = cols
                c, m = cpu_m(cpu), mem_mib(mem)
                tot = by_time.setdefault(t, [0.0, 0.0])
                tot[0] += c
                tot[1] += m
                key = "%s/%s" % (ns, cont)
                pk = peaks.setdefault(key, [0.0, 0.0])
                pk[0] = max(pk[0], c)
                pk[1] = max(pk[1], m)
    except OSError:
        pass
    return by_time, peaks


def aggregate(fp, out):
    """takes the footprint folder and writes footprint.json"""
    run = load(os.path.join(fp, "run.json"), {})
    invs = []
    for name in sorted(os.listdir(fp)):
        if name.startswith("inventory-") and name.endswith(".json"):
            invs.append(load(os.path.join(fp, name)))
    invs.sort(key=lambda i: i["at"])
    if not invs:
        raise SystemExit("footprint: no inventory in %s" % fp)

    def weight(i):
        return (len(i["pods"]), sum(len(p["containers"]) for p in i["pods"]), len(i["rbac"]["clusterRoles"]) + len(i["rbac"]["roles"]))

    # the inventory with the most installed is what SetDrift puts on the cluster; the last says what the run left
    peak = max(invs, key=weight)
    last = invs[-1]
    started, ended = run.get("started", invs[0]["at"]), max(int(time.time()), invs[-1]["at"])
    hours = max((ended - started) / 3600.0, 1 / 60.0)

    # every Job the sampler or an inventory saw, by uid, since a finished Job can be gone by the end
    jobs = {}
    try:
        with open(os.path.join(fp, "jobs.jsonl")) as f:
            for line in f:
                if line.strip():
                    j = json.loads(line)
                    jobs[j["uid"]] = j
    except OSError:
        pass
    for inv in invs:
        for j in inv["jobs"]:
            jobs[j["uid"]] = j
    runs = [j for j in jobs.values() if j.get("start") and j["start"] >= started - 60]
    durations = [j["end"] - j["start"] for j in runs if j.get("end")]
    cron_runs = [j for j in runs if j.get("cronjob")]

    by_time, peaks = samples(os.path.join(fp, "samples.txt"))
    usage = {"measured": bool(by_time), "samples": len(by_time)}
    if by_time:
        cpus = [v[0] for v in by_time.values()]
        mems = [v[1] for v in by_time.values()]
        usage.update({"cpu_peak_m": round(max(cpus), 1), "cpu_avg_m": round(sum(cpus) / len(cpus), 1),
                      "memory_peak_mib": round(max(mems), 1), "memory_avg_mib": round(sum(mems) / len(mems), 1),
                      "containers": {k: {"cpu_peak_m": v[0], "memory_peak_mib": round(v[1], 1)} for k, v in sorted(peaks.items())}})
    elif not any(i.get("metricsAPI") for i in invs):
        usage["note"] = "the cluster has no metrics API (metrics-server), so usage wasn't measured"
    elif not peak["pods"]:
        usage["note"] = "no SetDrift pods ran, so there was nothing to sample"
    else:
        usage["note"] = "the metrics API answered no samples for SetDrift's pods"

    arch = peak["nodeArch"][0]
    imgs = {}
    for image, ref in sorted(images_of(peak).items()):
        if os.environ.get("FOOTPRINT_NO_REGISTRY"):
            imgs[image] = {"readable": False, "reason": "registry reads off (FOOTPRINT_NO_REGISTRY)"}
        else:
            imgs[image] = image_size(ref, arch)
        imgs[image]["ref"] = ref
    readable = [v["bytes"] for v in imgs.values() if v.get("readable")]

    # a pod counts while it holds the scheduler's room, Pending or Running; a finished Job's pod is counted apart
    pods = [p for p in peak["pods"] if p.get("phase") in ("Pending", "Running")]
    finished = [p for p in peak["pods"] if p.get("phase") not in ("Pending", "Running")]
    conts = [c for p in pods for c in p["containers"]]
    inits = [c for p in pods for c in p["initContainers"]]
    rbac = peak["rbac"]
    detail = sorted({r for k in ("clusterRoles", "roles") for o in rbac[k] for r in o["resources"]})
    # each group/resource once, whatever verbs the rules give it; a nonResourceURL is its own entry, a * anywhere is counted on its own
    names = {r.rsplit(" [", 1)[0] for r in detail}
    wildcards = sorted(n for n in names if not n.startswith("url ") and "*" in n.split("/", 1)[0])
    groups = {n.split("/", 1)[0] for n in names if not n.startswith("url ")} - {"*"}
    # the agent reads every custom resource group the cluster has, so those grow with the cluster's CRDs, not with SetDrift; they're counted apart, by group
    custom = sorted(g for g in groups if not builtin_group(g))
    builtin = sorted(n for n in names if n.startswith("url ") or (n.split("/", 1)[0] not in custom and n not in wildcards))
    secrets = peak["secrets"]
    helm_secrets = [n for n, t in zip(secrets["names"], secrets.get("typeOf", [])) if t == "helm.sh/release.v1"]

    def pod_total(kind, unit):
        # an init container runs before the others, so a pod takes the larger of its biggest init container and the sum of the rest, plus its overhead, as the scheduler does
        return sum(max(sum(c[kind][unit] for c in p["containers"]), max([c[kind][unit] for c in p["initContainers"]] or [0])) +
                   (p.get("overhead") or {}).get(unit, 0) for p in pods)

    totals = {
        "pods": len(pods),
        "finished_pods": len(finished),
        "containers": len(conts),
        "init_containers": len(inits),
        "workloads": sum(len(v) for v in peak["workloads"].values()),
        "cronjobs": len(peak["cronjobs"]),
        "job_runs": len(runs),
        # Jobs no CronJob made, like a Helm hook at install, upgrade or uninstall
        "install_job_runs": len(runs) - len(cron_runs),
        # over at least an hour, so a CronJob's first run in a short test doesn't read as a high rate
        "cronjob_runs_per_hour": round(len(cron_runs) / max(hours, 1.0), 2),
        "job_seconds_max": round(max(durations), 1) if durations else 0,
        "requests_cpu_m": round(pod_total("requests", "cpu_m"), 1),
        "requests_memory_mib": round(pod_total("requests", "memory_mib"), 1),
        "limits_cpu_m": round(pod_total("limits", "cpu_m"), 1),
        "limits_memory_mib": round(pod_total("limits", "memory_mib"), 1),
        "containers_without_memory_limit": len([c for c in conts if not c["limits"]["memory_mib"]]),
        "restarts": sum(c["restarts"] for c in conts + inits),
        "images": len(imgs),
        "images_total_mib": round(sum(readable) / 1048576, 1),
        "cluster_roles": len(rbac["clusterRoles"]),
        "roles": len(rbac["roles"]),
        "bindings": len(rbac["clusterRoleBindings"]) + len(rbac["roleBindings"]),
        "rbac_rules": sum(o["rules"] for k in ("clusterRoles", "roles") for o in rbac[k]),
        "rbac_resources": len(builtin),
        "rbac_custom_groups": len(custom),
        "rbac_wildcards": len(wildcards),
        "service_accounts": len(peak["serviceAccounts"]),
        "crds": len(peak["crds"]),
        "webhooks": len(peak["webhooks"]["validating"]) + len(peak["webhooks"]["mutating"]),
        "admission_policies": len(peak["admissionPolicies"]),
        "admission_policy_bindings": len(peak["admissionPolicyBindings"]),
        "network_policies": len(peak["networkPolicies"]),
        "pvcs": len(peak["pvcs"]),
        "pvc_storage_mib": round(sum(c["size_mib"] for c in peak["pvcs"]), 1),
        # Helm keeps one Secret per release revision, so its history is counted apart from the Secrets SetDrift itself needs
        "secrets": secrets["count"] - len(helm_secrets),
        "helm_release_secrets": len(helm_secrets),
        "configmaps": len(peak["configMaps"]),
        "services": len(peak["services"]),
        "priority_classes": len(peak["priorityClasses"]),
        "egress_endpoints": len(peak["egressConfig"]),
        "cloud_resources": len(peak["cloudResources"]),
        "cloud_disks": len(peak["cloudDisks"]),
    }
    if usage["measured"]:
        totals.update({"usage_cpu_peak_m": usage["cpu_peak_m"], "usage_cpu_avg_m": usage["cpu_avg_m"],
                       "usage_memory_peak_mib": usage["memory_peak_mib"], "usage_memory_avg_mib": usage["memory_avg_mib"]})

    doc = {
        "version": 1,
        "cloud": run.get("cloud", ""),
        "run_kind": run.get("run_kind", ""),
        "cluster": run.get("cluster", ""),
        "cluster_uid": run.get("cluster_uid", ""),
        "context": run.get("context", ""),
        "commit": run.get("commit", ""),
        "started": started,
        "ended": ended,
        "hours": round(hours, 3),
        "namespaces": peak["namespaces"],
        "measured_at": peak["label"],
        "inventories": [i["label"] for i in invs],
        "totals": totals,
        "workloads": {"pods": pods, "finished_pods": finished, "controllers": peak["workloads"], "cronjobs": peak["cronjobs"],
                      "jobs": sorted(runs, key=lambda j: j["start"])},
        "usage": usage,
        "images": imgs,
        "images_skipped": sorted(k for k, v in imgs.items() if not v.get("readable")),
        "rbac": dict(rbac, resources=builtin, custom_groups=custom, wildcards=wildcards, rules_detail=detail),
        "objects": {k: (dict((kk, vv) for kk, vv in peak[k].items() if kk != "typeOf") if k == "secrets" else peak[k]) for k in ("serviceAccounts", "crds", "webhooks", "admissionPolicies", "admissionPolicyBindings",
                                          "networkPolicies", "pvcs", "secrets", "configMaps", "services", "priorityClasses", "leases")},
        "kube_api": {"measured": False,
                     "reason": "the agent and gatekeeper don't count their own API requests in metrics or logs; see the backlog item for a counting transport"},
        "egress": {"config": peak["egressConfig"], "networkPolicy": [r for n in peak["networkPolicies"] for r in n["egress"]]},
        "cloud_resources": {"resources": peak["cloudResources"], "disks": peak["cloudDisks"]},
        "left_after_run": {"label": last["label"], "pods": len([p for p in last["pods"] if p.get("phase") in ("Pending", "Running")]),
                           "objects": len(last["pods"]) + len(last["serviceAccounts"]) + len(last["rbac"]["clusterRoles"]) + len(last["rbac"]["roles"]) +
                           len(last["rbac"]["clusterRoleBindings"]) + len(last["rbac"]["roleBindings"]) + len(last["configMaps"]) + last["secrets"]["count"] +
                           len(last["networkPolicies"]) + len(last["pvcs"]) + len(last["crds"]) + len(last["priorityClasses"]),
                           "namespaces": last["namespaces_present"]},
    }
    with open(out, "w") as f:
        json.dump(doc, f, indent=1, sort_keys=True)


def budget_of(path):
    """takes the budget file and gives back its limits, one number per item, read without a YAML library"""
    limits = {}
    with open(path) as f:
        for n, line in enumerate(f, 1):
            line = line.split("#", 1)[0].strip()
            if not line:
                continue
            m = re.match(r"^([a-z_]+):\s*([0-9]+(?:\.[0-9]+)?)$", line)
            if not m:
                raise SystemExit("footprint: %s line %d isn't 'item: number': %s" % (path, n, line))
            limits[m.group(1)] = float(m.group(2))
    return limits


def family(cluster):
    """takes a cluster name and gives it back without the run id a run puts on the end, like setdrift-e2e-aks-20261229120000abcd"""
    return re.sub(r"-[0-9][0-9a-f]{9,}$", "", cluster or "")


def previous_of(doc, here, root):
    """takes this footprint and the folder every run keeps its own in, and gives back the path of the last one kept
    for the same cloud, kind of run and cluster, never a run of another kind"""
    if not root or root == "-" or not os.path.isdir(root):
        return None
    best = None
    for run in os.listdir(root):
        path = os.path.join(root, run, "footprint.json")
        if not os.path.isfile(path) or os.path.realpath(path) == os.path.realpath(here):
            continue
        try:
            d = load(path)
        except ValueError:
            continue
        if (d.get("cloud"), d.get("run_kind"), family(d.get("cluster", ""))) != (doc.get("cloud"), doc.get("run_kind"), family(doc.get("cluster", ""))):
            continue
        if d.get("ended", 0) > doc.get("ended", 0):
            continue
        if best is None or d["ended"] > best[0]:
            best = (d["ended"], path)
    return best[1] if best else None


# the items the report's short table shows, with their labels
TABLE = [
    ("pods", "Pods"), ("containers", "Containers"), ("init_containers", "Init containers"), ("cronjobs", "CronJobs"),
    ("cronjob_runs_per_hour", "CronJob runs an hour"), ("install_job_runs", "Other Job runs"), ("finished_pods", "Finished pods"), ("requests_cpu_m", "CPU requested (m)"), ("requests_memory_mib", "Memory requested (MiB)"),
    ("limits_memory_mib", "Memory limit (MiB)"), ("usage_cpu_peak_m", "CPU used, peak (m)"), ("usage_cpu_avg_m", "CPU used, average (m)"),
    ("usage_memory_peak_mib", "Memory used, peak (MiB)"), ("usage_memory_avg_mib", "Memory used, average (MiB)"), ("images_total_mib", "Images, compressed (MiB)"),
    ("cluster_roles", "ClusterRoles"), ("bindings", "Bindings"), ("rbac_rules", "RBAC rules"), ("rbac_resources", "Built-in resources named in RBAC"),
    ("rbac_custom_groups", "Custom resource groups named in RBAC"),
    ("service_accounts", "ServiceAccounts"), ("network_policies", "NetworkPolicies"), ("pvc_storage_mib", "Volume storage (MiB)"),
    ("secrets", "Secrets"), ("helm_release_secrets", "Helm release Secrets"), ("configmaps", "ConfigMaps"), ("crds", "CRDs"), ("webhooks", "Webhooks"), ("admission_policies", "Admission policies"),
    ("cloud_resources", "Cloud resources"), ("cloud_disks", "Cloud disks for claims"),
]


def fmt(v):
    if v is None:
        return "-"
    return ("%d" % v) if float(v) == int(v) else ("%.1f" % v)


def check(fp_path, budget_path, root, report, diff_out):
    """takes footprint.json and the budget, prints and writes the report table, writes the diff with the last run, and exits 1 on a breach"""
    doc = load(fp_path)
    totals = doc["totals"]
    limits = budget_of(budget_path)
    over, near, unmeasured = [], [], []
    for item, limit in sorted(limits.items()):
        if item not in totals:
            unmeasured.append(item)
            continue
        v = totals[item]
        if v > limit:
            over.append("%s is %s, over its budget of %s" % (item, fmt(v), fmt(limit)))
        elif limit > 0 and v >= 0.8 * limit:
            near.append("%s is %s, %d%% of its budget of %s" % (item, fmt(v), round(100 * v / limit), fmt(limit)))
    if totals.get("cloud_resources", 0) > 0:
        msg = "SetDrift made cloud resources: " + ", ".join(doc["cloud_resources"]["resources"])
        if not any(o.startswith("cloud_resources ") for o in over):
            over.append(msg)

    prev_path = previous_of(doc, fp_path, root)
    prev = load(prev_path)["totals"] if prev_path else {}
    changes = {k: [prev.get(k), v] for k, v in sorted(totals.items()) if prev_path and prev.get(k) != v}
    with open(diff_out, "w") as f:
        json.dump({"previous": prev_path, "changes": changes}, f, indent=1, sort_keys=True)

    lines = ["## SetDrift footprint on %s" % (doc.get("cloud") or "the cluster"), "",
             "Measured at %s over %.1f hours in %s." % (doc["measured_at"], doc["hours"], ", ".join(doc["namespaces"]) or "no namespace"), ""]
    lines += ["| Item | This run | Budget | Last run |", "|---|---|---|---|"]
    for key, label in TABLE:
        if key in totals or key in limits:
            lines.append("| %s | %s | %s | %s |" % (label, fmt(totals.get(key)), fmt(limits.get(key)), fmt(prev.get(key)) if prev_path else "-"))
    lines.append("")
    for o in over:
        lines.append("- OVER BUDGET: " + o)
    for n in near:
        lines.append("- WARNING: " + n)
    if prev_path:
        grew = ["%s %s to %s" % (k, fmt(a), fmt(b)) for k, (a, b) in changes.items() if a is not None and b is not None and b > a]
        lines.append("- Grew since the last %s run: %s" % (doc.get("run_kind") or doc.get("cloud"), ", ".join(grew) if grew else "none of it"))
    else:
        lines.append("- No earlier %s footprint to compare with" % (doc.get("run_kind") or doc.get("cloud") or "kept"))
    if not doc["usage"]["measured"]:
        lines.append("- Usage not measured: " + doc["usage"].get("note", ""))
    for image in doc["images_skipped"]:
        lines.append("- Image size not read for %s: %s" % (image, doc["images"][image].get("reason")))
    if doc["left_after_run"]["objects"]:
        lines.append("- Left on the cluster at the end (%s): %d objects" % (doc["left_after_run"]["label"], doc["left_after_run"]["objects"]))
    lines.append("- Kube API requests not measured: " + doc["kube_api"]["reason"])
    if unmeasured:
        lines.append("- Budget items with nothing measured this run: " + ", ".join(unmeasured))
    text = "\n".join(lines) + "\n"
    with open(report, "a") as f:
        f.write("\n" + text)
    sys.stderr.write(text)
    return 1 if over else 0


def main(argv):
    cmd = argv[1] if len(argv) > 1 else ""
    if cmd == "reduce" and len(argv) == 6:
        reduce(*argv[2:])
        return 0
    if cmd == "aggregate" and len(argv) == 4:
        aggregate(*argv[2:])
        return 0
    if cmd == "check" and len(argv) == 7:
        return check(*argv[2:])
    sys.stderr.write("usage: footprint.py reduce <raw> <label> <namespaces> <out> | aggregate <dir> <out> | check <footprint.json> <budget> <history> <report> <diff>\n")
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
