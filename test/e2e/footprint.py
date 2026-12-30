# measures what SetDrift puts on a cluster, called by footprint.sh, never on its own
# footprint.sh does every kubectl call and hands this script the files they wrote, so this script reads only files and, for image sizes, registries
#
#   footprint.py reduce <raw dir> <label> <namespaces> <out>          one inventory of the objects, from the raw kubectl output
#   footprint.py aggregate <footprint dir> <out>                      footprint.json from the inventories, the usage samples and the Job and pod records
#   footprint.py check <footprint.json> <budget> <history> <report> <diff>   the budget, the diff with the last run and the report table
#   footprint.py leftovers <raw dir> <label> <uninstalled namespaces> <run namespaces> <leftovers.jsonl>   what of SetDrift's an uninstall left
#
# check exits 0 within budget, 3 on a breach (an item over its budget, an OOMKilled container, a cloud resource, a leftover) and 4 on a budget file it can't use;
# any other status is a crash, which footprint.sh reports as a warning, never as a breach
# it never reads a Secret's values: footprint.sh lists Secrets as kubectl's table, which carries names and types only
# FOOTPRINT_NO_REGISTRY=1 skips the registry reads, for the tests; FOOTPRINT_DEADLINE, a Unix time, is when the registry reads stop
# it runs on the python3 macOS ships, with the standard library only

import fnmatch
import ipaddress
import bisect
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

# the coverage bound on the sampler's cAdvisor reads, the same on every cloud; footprint.sh tries a failed read twice more, a second apart, first
# one failed read, or a node an autoscaler took away, is routine on a cloud, so it's a warning that names the gap, and the run fails only when
# so much went unmeasured that a peak could hide in it; an OOMKill fails on its own whatever the coverage, so a gap can't hide the hard memory signal
# a right-sizing call, set before any cloud run tested it, kept in the revisit-efficiencies backlog item
# a long-running container fails under this percent of the reads in its span measured, CPU and memory both
COVERAGE_MIN_PCT = 95.0
# or past this many seconds of unmeasured reads in a row, 12 reads at 5 seconds, since a peak can hide in a long gap
UNMEASURED_RUN_MAX_SECONDS = 60
# the run fails past this percent of all reads, pod lists and node reads, failed after their retries
FAILED_READS_MAX_PCT = 2.0
# reads further apart than this many intervals, a stalled runner or a slow tick, leave the time between them unmeasured
STALL_INTERVALS = 3
# a container's reads this close to its first and last cAdvisor refresh have no CPU rate by method, as cAdvisor refreshes every 10 to 15 seconds,
# so they're named but not counted against it; a failed read is counted wherever it falls
EDGE_SECONDS = 20

# the app.kubernetes.io/name of each SetDrift component; setdrift-cloud-reader is the cloud reader's, counted from the day it ships
SETDRIFT_NAMES = ("setdrift-agent", "setdrift-gatekeeper", "setdrift-cloud-reader")
# the flags of SetDrift's containers that name where data goes, exactly these
EGRESS_FLAGS = ("destination", "ingest-url", "s3-bucket", "s3-region", "s3-endpoint", "gate-address", "gate-canary-address", "gate-service",
                "metrics-address",
                # a placeholder for the cloud reader's endpoint flag, so its cloud API address is counted the day it ships; rename it to the real flag then
                "cloud-endpoint")
# flags that name an address SetDrift listens on, not one it sends to
LISTEN_FLAGS = ("listen", "canary-listen")
# a flag value that looks like somewhere to send data: a URL, or a host and port
URLISH = re.compile(r"^(?:[a-z][a-z0-9+.-]*://\S+|[A-Za-z0-9][A-Za-z0-9.-]*:[0-9]{1,5})$")
READ_VERBS = ("get", "list", "watch")
# a URL's parts, its scheme, authority, path, query and fragment; a value with no scheme is read as an authority and what follows it
URL_PARTS = re.compile(r"^(?:([a-z][a-z0-9+.-]*:)//)?([^/?#]*)([^?#]*)(?:\?([^#]*))?(?:#(.*))?$", re.I)


def scrub_value(v):
    """takes a flag's value and gives back what the footprint may write of it: no userinfo, as in scheme://user:pass@host, and no query
    or fragment value, each shown as <hidden>, since any of them can carry a credential; a value that can't be read as a URL is hidden whole"""
    m = URL_PARTS.match(v)
    if not m:
        return "<hidden>"
    scheme, auth, path, query, frag = m.groups()
    if "@" in auth:
        auth = "<hidden>@" + auth.rsplit("@", 1)[1]
    out = ("%s//" % scheme if scheme else "") + auth + path
    if query is not None:
        out += "?" + "&".join((q.split("=", 1)[0] + "=<hidden>") if q else "" for q in query.split("&"))
    if frag is not None:
        out += "#<hidden>"
    return out
# the one write SetDrift may hold, the role syncer's of #524: the <release>-roles ClusterRole of a Helm release in a release namespace
# may create and update only that release's <release>-crds ClusterRole
SYNCER_WRITES = ("create", "update")
CLOUDS = ("kind", "eks", "aks", "gke")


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


def text_lines(path):
    """takes a text file and gives back its lines that aren't empty, none for a file that isn't there"""
    try:
        with open(path) as f:
            return [line.rstrip("\n") for line in f if line.strip()]
    except OSError:
        return []


def lines_of(path):
    """takes a JSON lines file and gives back its records, none for a file that isn't there; only the last line may be cut short,
    with no newline after it, as a watch stopped mid-write leaves it, and is skipped; any other line that isn't JSON stops the run, it measured less"""
    out = []
    try:
        with open(path) as f:
            lines = f.readlines()
    except OSError:
        return out
    for n, line in enumerate(lines, 1):
        if not line.strip():
            continue
        try:
            out.append(json.loads(line))
        except ValueError:
            if n == len(lines) and not line.endswith("\n"):
                continue
            raise SystemExit("footprint: line %d of %s isn't JSON: %s" % (n, path, line.strip()[:80]))
    return out


def items(raw, name):
    """takes the raw dir and a file name and gives back the items of the kubectl list in it"""
    d = load(os.path.join(raw, name + ".json"), {"items": []})
    return d.get("items", []) if isinstance(d, dict) else []


# a Kubernetes quantity: a number, an optional decimal exponent, then an optional binary or decimal suffix
QUANTITY = re.compile(r"^([+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+))(?:[eE]([+-]?[0-9]+))?(Ki|Mi|Gi|Ti|Pi|Ei|n|u|m|k|M|G|T|P|E)?$")
SUFFIX = {None: 1, "n": 1e-9, "u": 1e-6, "m": 1e-3, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
          "Ki": 2 ** 10, "Mi": 2 ** 20, "Gi": 2 ** 30, "Ti": 2 ** 40, "Pi": 2 ** 50, "Ei": 2 ** 60}


class BadQuantity(ValueError):
    """a value that isn't a Kubernetes quantity, as an unknown unit like 15x, which never reads as 0"""


def quantity(v):
    """takes a Kubernetes quantity and gives back its value in base units, cores or bytes, 0 for none set, and raises BadQuantity for one
    it can't read, so a unit it doesn't know is unmeasured, never 0"""
    if v is None or v == "":
        return 0.0
    m = QUANTITY.match(str(v).strip())
    if not m:
        raise BadQuantity("%r isn't a Kubernetes quantity" % (v,))
    return float(m.group(1)) * (10 ** int(m.group(2)) if m.group(2) else 1) * SUFFIX[m.group(3)]


def cpu_m(v):
    """takes a Kubernetes CPU quantity and gives back millicores"""
    return quantity(v) * 1000


def mem_mib(v):
    """takes a Kubernetes memory quantity and gives back MiB"""
    return quantity(v) / 2 ** 20


def meta(o):
    return o.get("metadata", {})


def qname(o):
    """takes an object and gives back namespace/name, or the name alone for a cluster-scoped one"""
    ns = meta(o).get("namespace")
    return ("%s/%s" % (ns, meta(o).get("name"))) if ns else meta(o).get("name")


# the groups every ServiceAccount is in, SetDrift's too: a binding to one grants SetDrift its role
BROAD_GROUPS = ("system:serviceaccounts", "system:authenticated")
# a ServiceAccount named as a User, system:serviceaccount:<namespace>:<name>
SA_USER = re.compile(r"^system:serviceaccount:([^:]+):([^:]+)$")


def setdrift_subject(o, namespaces, sa_names, broad=True):
    """tells if a binding grants to a SetDrift ServiceAccount: one of a release namespace or named, by kind or as a User,
    every ServiceAccount of a release namespace, and with broad, a group every ServiceAccount is in"""
    own_ns = meta(o).get("namespace") or ""
    for s in o.get("subjects") or []:
        kind, name = s.get("kind"), s.get("name", "")
        if kind == "ServiceAccount":
            # a RoleBinding's ServiceAccount with no namespace is the binding's own
            ns = s.get("namespace") or own_ns
            if ns in namespaces or (ns, name) in sa_names:
                return True
        elif kind == "Group":
            if name in ["system:serviceaccounts:" + n for n in namespaces] or (broad and name in BROAD_GROUPS):
                return True
        elif kind == "User":
            m = SA_USER.match(name)
            if m and (m.group(1) in namespaces or (m.group(1), m.group(2)) in sa_names):
                return True
    return False


def is_setdrift(o, namespaces, sa_names, broad=True):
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
    return setdrift_subject(o, namespaces, sa_names, broad)


def broad_only(o, namespaces, sa_names):
    """tells if a binding is SetDrift's only through a group every ServiceAccount is in, like the cluster's own system:discovery"""
    return (meta(o).get("namespace") not in namespaces and is_setdrift(o, namespaces, sa_names)
            and not is_setdrift(o, namespaces, sa_names, broad=False))


def rules_of(o):
    """takes a Role or ClusterRole and gives back its rule count and one entry per group and resource, or nonResourceURL, of each rule"""
    out = []
    for r in o.get("rules") or []:
        verbs = sorted(r.get("verbs") or [])
        names = sorted(r.get("resourceNames") or [])
        for g in r.get("apiGroups") or [""]:
            for res in r.get("resources") or []:
                out.append({"group": g or "core", "resource": res, "verbs": verbs, "names": names})
        for u in r.get("nonResourceURLs") or []:
            out.append({"url": u, "verbs": verbs})
    return len(o.get("rules") or []), out


def entry_name(e):
    """takes a rule entry and gives back group/resource, or url <path>"""
    return ("url " + e["url"]) if "url" in e else "%s/%s" % (e["group"], e["resource"])


def entry_text(e):
    return "%s [%s]%s" % (entry_name(e), ",".join(e["verbs"]), (" names " + ",".join(e["names"])) if e.get("names") else "")


def container(c, status, sidecar=False):
    req = (c.get("resources") or {}).get("requests") or {}
    lim = (c.get("resources") or {}).get("limits") or {}
    term = (status.get("state") or {}).get("terminated") or {}
    last = (status.get("lastState") or {}).get("terminated") or {}
    return {
        "name": c.get("name"),
        "image": c.get("image"),
        "imageID": status.get("imageID", ""),
        "sidecar": sidecar,
        "requests": {"cpu_m": cpu_m(req.get("cpu")), "memory_mib": mem_mib(req.get("memory"))},
        "limits": {"cpu_m": cpu_m(lim.get("cpu")), "memory_mib": mem_mib(lim.get("memory"))},
        "restarts": status.get("restartCount", 0),
        # why it last stopped, now or before its last restart, like OOMKilled or Error
        "reasons": sorted({x.get("reason") for x in (term, last) if x.get("reason")}),
        # when each OOMKill it shows ended, a Unix time, or None when the API gave no time
        "oom_at": [ts(x.get("finishedAt")) for x in (term, last) if x.get("reason") == "OOMKilled"],
    }


def args_egress(c):
    """takes a container and gives back the egress flags it runs with and any other flag whose value looks like an address it sends to"""
    known, unknown = set(), set()
    args = [str(a) for a in (c.get("command") or []) + (c.get("args") or [])]
    for i, a in enumerate(args):
        m = re.match(r"^--([a-z0-9-]+)(?:=(.*))?$", a)
        if not m:
            continue
        flag, value = m.group(1), m.group(2)
        if value is None:
            # --flag value: the next argument, unless it's another flag
            value = args[i + 1] if i + 1 < len(args) and not args[i + 1].startswith("-") else None
        if value is None or value == "":
            continue
        # every value written out is scrubbed first, see scrub_value; an unknown flag is matched on its value without userinfo,
        # so scheme://user:pass@host still reads as an address
        if flag in EGRESS_FLAGS:
            known.add("%s=%s" % (flag, scrub_value(value)))
        elif flag not in LISTEN_FLAGS and (URLISH.match(value) or URLISH.match(scrub_value(value).replace("<hidden>@", ""))):
            unknown.add("%s=%s" % (flag, scrub_value(value)))
    return known, unknown


def cidr_open(cidrs):
    """takes NetworkPolicy ipBlock CIDRs and tells if they reach anywhere: one that can't be read, a /0,
    or blocks that together cover all of IPv4 or all of IPv6, like the two /1 halves of IPv4"""
    nets = {4: [], 6: []}
    for c in cidrs:
        try:
            n = ipaddress.ip_network(str(c).strip(), strict=False)
        except ValueError:
            return True
        if n.prefixlen == 0:
            return True
        nets[n.version].append(n)
    for v, full in ((4, ipaddress.ip_network("0.0.0.0/0")), (6, ipaddress.ip_network("::/0"))):
        if nets[v] and list(ipaddress.collapse_addresses(nets[v])) == [full]:
            return True
    return False


def selects(sel, labels):
    """takes a label selector and a pod's labels and tells if it selects the pod; a missing selector or an operator it doesn't know selects nothing,
    so the pod reads as unlimited"""
    if not isinstance(sel, dict):
        return False
    for k, v in (sel.get("matchLabels") or {}).items():
        if labels.get(k) != v:
            return False
    for e in sel.get("matchExpressions") or []:
        k, op, vals = e.get("key"), e.get("operator"), e.get("values") or []
        if op == "In":
            ok = k in labels and labels[k] in vals
        elif op == "NotIn":
            ok = not (k in labels and labels[k] in vals)
        elif op == "Exists":
            ok = k in labels
        elif op == "DoesNotExist":
            ok = k not in labels
        else:
            return False
        if not ok:
            return False
    return True


def cadvisor(path):
    """takes the kubelet's cAdvisor lines footprint.sh kept and gives back each container's CFS periods and throttled periods"""
    out = {}
    try:
        with open(path) as f:
            for line in f:
                m = re.match(r"^container_cpu_cfs_(throttled_)?periods_total\{([^}]*)\}\s+([0-9.eE+]+)", line)
                if not m:
                    continue
                labels = dict(re.findall(r'(\w+)="([^"]*)"', m.group(2)))
                if not labels.get("container"):
                    continue
                key = "%s/%s/%s" % (labels.get("namespace"), labels.get("pod"), labels.get("container"))
                d = out.setdefault(key, {"periods": 0.0, "throttled": 0.0})
                d["throttled" if m.group(1) else "periods"] = float(m.group(3))
    except OSError:
        pass
    return out


# the lists every inventory reads, by the file footprint.sh writes each to; one missing wasn't read
INVENTORY_LISTS = ("namespaces", "clusterroles", "clusterrolebindings", "crds", "validatingwebhookconfigurations", "mutatingwebhookconfigurations",
                   "validatingadmissionpolicies", "validatingadmissionpolicybindings", "priorityclasses", "pvs", "nodes", "roles", "rolebindings")
# the lists no cluster has empty, whatever is installed: its namespaces, the system roles and bindings Kubernetes makes, and a node
NEVER_EMPTY = ("namespaces", "clusterroles", "clusterrolebindings", "nodes", "roles", "rolebindings")


def unreadable_of(raw, lists=INVENTORY_LISTS, never_empty=NEVER_EMPTY):
    """takes a raw folder and gives back what in it couldn't be read: each read footprint.sh marked in unreadable.txt,
    each list it should have written and didn't, and each list empty that no cluster has empty, so an answer with nothing in it reads as unread"""
    out = set()
    try:
        with open(os.path.join(raw, "unreadable.txt")) as f:
            out |= {line.strip() for line in f if line.strip()}
    except OSError:
        out.add("everything, no record of the reads")
    for name in lists:
        d = load(os.path.join(raw, name + ".json"), None)
        if not isinstance(d, dict) or not isinstance(d.get("items"), list):
            out.add("%s, no list read" % name)
        elif name in never_empty and not d["items"]:
            out.add("%s, an empty list, which no cluster has" % name)
    return sorted(out)


def reduce(raw, label, namespaces_arg, out):
    """takes the raw kubectl output of one moment and writes its inventory"""
    namespaces = [n for n in namespaces_arg.split(",") if n]
    present = [meta(n)["name"] for n in items(raw, "namespaces") if meta(n).get("name") in namespaces]
    inv = {"label": label, "at": int(time.time()), "namespaces": namespaces, "namespaces_present": present}

    pods = []
    for p in items(raw, "ns-pods"):
        st = p.get("status") or {}
        statuses = {s.get("name"): s for s in st.get("containerStatuses") or []}
        istatuses = {s.get("name"): s for s in st.get("initContainerStatuses") or []}
        spec = p.get("spec") or {}
        pods.append({
            "namespace": meta(p).get("namespace"), "name": meta(p).get("name"), "uid": meta(p).get("uid", ""), "phase": st.get("phase"),
            "node": spec.get("nodeName", ""), "labels": meta(p).get("labels") or {}, "owner": [r.get("kind") for r in meta(p).get("ownerReferences") or []],
            "job": next((r.get("name") for r in meta(p).get("ownerReferences") or [] if r.get("kind") == "Job"), ""),
            "containers": [container(c, statuses.get(c.get("name"), {})) for c in spec.get("containers") or []],
            # an init container with restartPolicy Always is a native sidecar, which runs beside the others for the pod's life
            "initContainers": [container(c, istatuses.get(c.get("name"), {}), c.get("restartPolicy") == "Always") for c in spec.get("initContainers") or []],
            "overhead": {"cpu_m": cpu_m((spec.get("overhead") or {}).get("cpu")), "memory_mib": mem_mib((spec.get("overhead") or {}).get("memory"))},
        })
    inv["pods"] = pods

    def names(kind):
        return [qname(o) for o in items(raw, kind)]

    inv["workloads"] = {k: names("ns-" + k) for k in ("deployments", "statefulsets", "daemonsets")}
    inv["jobs"] = [job(j) for j in items(raw, "ns-jobs")]
    # with each CronJob's history limits, Kubernetes' defaults when unset, and one run active
    inv["cronjobs"] = [{"name": qname(c), "schedule": (c.get("spec") or {}).get("schedule", ""),
                        "suspend": bool((c.get("spec") or {}).get("suspend")),
                        "keeps": (c.get("spec") or {}).get("successfulJobsHistoryLimit", 3) + (c.get("spec") or {}).get("failedJobsHistoryLimit", 1) + 1}
                       for c in items(raw, "ns-cronjobs")]

    sas = items(raw, "ns-serviceaccounts")
    # every ServiceAccount, the default ones included, can be a binding's subject; only the ones SetDrift made are counted
    sa_names = {(meta(s).get("namespace", ""), meta(s).get("name", "")) for s in sas}
    inv["serviceAccounts"] = ["%s/%s" % k for k in sorted(sa_names) if k[1] != "default"]

    all_cluster_roles = {meta(o).get("name"): o for o in items(raw, "clusterroles")}
    all_roles = {(meta(o).get("namespace"), meta(o).get("name")): o for o in items(raw, "roles")}
    picked = {}

    def pick(o, bound_by=None):
        key = qname(o)
        if key in picked:
            if bound_by:
                picked[key]["boundBy"] = sorted(set(picked[key]["boundBy"]) | {bound_by})
            return
        n, entries = rules_of(o)
        ann = meta(o).get("annotations") or {}
        picked[key] = {"name": key, "kind": "Role" if meta(o).get("namespace") else "ClusterRole", "rules": n, "entries": entries,
                       # an aggregated ClusterRole's rules grow with any ClusterRole its selector matches, so SetDrift's grant has no bound
                       "aggregated": bool(o.get("aggregationRule")),
                       # the Helm release that made it, when that release is in a release namespace
                       "helmRelease": ann.get("meta.helm.sh/release-name", "") if ann.get("meta.helm.sh/release-namespace") in namespaces else "",
                       "boundBy": [bound_by] if bound_by else []}

    for o in list(all_cluster_roles.values()) + list(all_roles.values()):
        if meta(o).get("namespace") in namespaces or is_setdrift(o, namespaces, sa_names):
            pick(o)
    # the bindings SetDrift reaches only through a group every ServiceAccount is in, like the cluster's own system:discovery, that were there
    # at the first inventory, before SetDrift was installed: the cluster's, not SetDrift's; with no first inventory to tell, every one counts
    base_path = os.path.join(os.path.dirname(out) or ".", "rbac-baseline.json")
    all_bindings = [(kind, key, o) for kind, key in (("clusterrolebindings", "clusterRoleBindings"), ("rolebindings", "roleBindings"))
                    for o in items(raw, kind)]
    if label == "begin":
        baseline = sorted(meta(o).get("uid") for _, _, o in all_bindings if meta(o).get("uid") and broad_only(o, namespaces, sa_names))
        with open(base_path + ".part", "w") as f:
            json.dump(baseline, f)
        os.replace(base_path + ".part", base_path)
    baseline = set(load(base_path, None) or [])
    bindings = {"clusterRoleBindings": [], "roleBindings": [], "baseline": [], "unresolved": []}
    for kind, key, o in all_bindings:
        if not (meta(o).get("namespace") in namespaces or is_setdrift(o, namespaces, sa_names)):
            continue
        if meta(o).get("uid") in baseline and broad_only(o, namespaces, sa_names):
            bindings["baseline"].append(qname(o))
            continue
        ref = o.get("roleRef") or {}
        bindings[key].append({"name": qname(o), "role": "%s/%s" % (ref.get("kind"), ref.get("name"))})
        # every binding picked grants whatever role it names, a cluster's own like cluster-admin too, so that role's rules count, whatever its subjects
        if ref.get("kind") == "ClusterRole":
            target = all_cluster_roles.get(ref.get("name"))
        elif ref.get("kind") == "Role":
            target = all_roles.get((meta(o).get("namespace"), ref.get("name")))
        else:
            target = None
        if target is None:
            # a role that isn't there, or a kind that isn't one, can't be read, so it can't be shown to grant nothing
            bindings["unresolved"].append("%s -> %s/%s" % (qname(o), ref.get("kind"), ref.get("name")))
        else:
            pick(target, qname(o))
    rbac = {"clusterRoles": [r for r in picked.values() if r["kind"] == "ClusterRole"],
            "roles": [r for r in picked.values() if r["kind"] == "Role"]}
    rbac.update(bindings)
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
            to, cidrs, open_ = [], [], False
            for peer in rule.get("to") or []:
                if "ipBlock" in peer:
                    block = peer.get("ipBlock") or {}
                    cidr = str(block.get("cidr") or "")
                    to.append(cidr + (" except " + ",".join(block.get("except") or []) if block.get("except") else ""))
                    # an except is left out: blocks are judged by what they name, so an except never makes a block less open
                    cidrs.append(cidr)
                    open_ = open_ or cidr_open([cidr])
                elif peer:
                    to.append("pods " + json.dumps(peer, sort_keys=True))
                else:
                    to.append("anywhere")
                    open_ = True
            if not rule.get("to"):
                # an egress rule with no peers allows every address
                to, open_ = ["anywhere"], True
            ports = ["%s/%s" % (p.get("protocol", "TCP"), p.get("port", "any")) for p in rule.get("ports") or []]
            egress.append({"to": to, "cidrs": cidrs, "ports": ports or ["any"], "open": open_})
        spec = o.get("spec") or {}
        netpols.append({"name": qname(o), "namespace": meta(o).get("namespace"), "types": spec.get("policyTypes") or [],
                        "podSelector": spec.get("podSelector"), "egress": egress})
    inv["networkPolicies"] = netpols
    # each running SetDrift pod is open unless a NetworkPolicy of its namespace selects it with Egress in its policyTypes,
    # none of their rules is open, and their address blocks together leave some of IPv4 and of IPv6 out
    open_pods = []
    for p in pods:
        if p["phase"] not in ("Pending", "Running"):
            continue
        mine = [n for n in netpols if n["namespace"] == p["namespace"] and "Egress" in n["types"] and selects(n["podSelector"], p["labels"])]
        name = "%s/%s" % (p["namespace"], p["name"])
        if not mine:
            open_pods.append(name + ": no NetworkPolicy limits its egress")
        elif any(r["open"] for n in mine for r in n["egress"]):
            open_pods.append(name + ": " + ", ".join(n["name"] for n in mine if any(r["open"] for r in n["egress"])) + " lets it reach anywhere")
        elif cidr_open([c for n in mine for r in n["egress"] for c in r["cidrs"]]):
            open_pods.append(name + ": the address blocks of " + ", ".join(n["name"] for n in mine) + " together cover every address")
    inv["egressOpenPods"] = open_pods

    pvs = {}
    for pv in items(raw, "pvs"):
        ref = (pv.get("spec") or {}).get("claimRef") or {}
        spec = pv.get("spec") or {}
        driver = (spec.get("csi") or {}).get("driver") or next((k for k in ("hostPath", "local", "awsElasticBlockStore", "azureDisk", "gcePersistentDisk") if k in spec), "")
        pvs[(ref.get("namespace"), ref.get("name"))] = {"name": meta(pv).get("name"), "driver": driver}
    inv["pvcs"] = [{"name": qname(c),
                    "size_mib": mem_mib(((c.get("spec") or {}).get("resources") or {}).get("requests", {}).get("storage")),
                    "storageClass": (c.get("spec") or {}).get("storageClassName", ""),
                    "volume": pvs.get((meta(c).get("namespace"), meta(c).get("name")), {})} for c in items(raw, "ns-persistentvolumeclaims")]

    # Secrets come from kubectl's table, already cut to NAMESPACE NAME TYPE by footprint.sh, never as objects, so no value or annotation is read here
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
    # a release namespace whose Secrets couldn't be listed as a Table: unknown, which fails the check
    try:
        with open(os.path.join(raw, "secrets-unreadable.txt")) as f:
            inv["secretsUnreadable"] = sorted({line.strip() for line in f if line.strip()})
    except OSError:
        inv["secretsUnreadable"] = []

    inv["configMaps"] = [{"name": qname(c),
                          "bytes": sum(len(v) for v in (c.get("data") or {}).values()) + sum(len(v) for v in (c.get("binaryData") or {}).values())}
                         for c in items(raw, "ns-configmaps") if meta(c).get("name") != "kube-root-ca.crt"]
    inv["services"] = [{"name": qname(s), "type": (s.get("spec") or {}).get("type", "ClusterIP")} for s in items(raw, "ns-services")]
    inv["ingresses"] = names("ns-ingresses")
    inv["leases"] = names("ns-leases")

    # where SetDrift sends data, from the address flags its containers run with
    egress, unknown = set(), set()
    for kind in ("ns-deployments", "ns-statefulsets", "ns-daemonsets", "ns-cronjobs", "ns-jobs"):
        for o in items(raw, kind):
            spec = o.get("spec") or {}
            tmpl = (spec.get("template") or {}).get("spec") or (((spec.get("jobTemplate") or {}).get("spec") or {}).get("template") or {}).get("spec") or {}
            for c in (tmpl.get("containers") or []) + (tmpl.get("initContainers") or []):
                k, u = args_egress(c)
                egress |= k
                unknown |= u
    inv["egressConfig"] = sorted(egress)
    inv["egressUnknown"] = sorted(unknown)

    # what the cloud would bill for: a load balancer, an ingress, or a cloud operator's resource; a claim's disk is listed apart
    cloud = ["Service %s (LoadBalancer)" % s["name"] for s in inv["services"] if s["type"] == "LoadBalancer"]
    cloud += ["Ingress " + i for i in inv["ingresses"]]
    cloud += ["%s %s" % (o.get("kind"), qname(o)) for o in items(raw, "ns-cloudoperators")]
    inv["cloudResources"] = cloud
    inv["cloudDisks"] = [c["name"] for c in inv["pvcs"] if c["volume"].get("driver") and c["volume"].get("driver") not in ("hostPath", "local", "rancher.io/local-path")]

    inv["throttling"] = cadvisor(os.path.join(raw, "cadvisor.txt"))
    nodes = items(raw, "nodes")
    inv["nodeArch"] = sorted({(meta(n).get("labels") or {}).get("kubernetes.io/arch", "amd64") for n in nodes}) or ["amd64"]
    inv["metricsAPI"] = os.path.exists(os.path.join(raw, "metrics-api"))
    inv["unreadable"] = unreadable_of(raw)
    # written beside and moved into place, so a stopped reduce never leaves half an inventory
    with open(out + ".part", "w") as f:
        json.dump(inv, f, indent=1, sort_keys=True)
    os.replace(out + ".part", out)


BUILTIN_GROUPS = ("core", "apps", "autoscaling", "batch", "policy", "extensions")


def builtin_group(g):
    """tells if an API group is one Kubernetes itself serves, not a CRD's"""
    return g in BUILTIN_GROUPS or g.endswith(".k8s.io")


def ts(v):
    """takes an RFC 3339 time as the API writes it and gives back a Unix time, or None for none or one it can't read"""
    if not v:
        return None
    try:
        return datetime.strptime(v, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp()
    except (TypeError, ValueError):
        return None


def job(j):
    st = j.get("status") or {}
    return {"uid": meta(j).get("uid"), "name": qname(j),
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


class Deadline(Exception):
    pass


def time_left():
    """gives back the seconds a registry call may take: at most 20, and none past FOOTPRINT_DEADLINE"""
    d = os.environ.get("FOOTPRINT_DEADLINE")
    if not d:
        return 20
    left = float(d) - time.time()
    if left < 1:
        raise Deadline()
    return min(20, left)


def fetch(url, token=None):
    req = urllib.request.Request(url, headers={"Accept": ACCEPT, "User-Agent": "setdrift-e2e-footprint"})
    if token:
        req.add_header("Authorization", "Bearer " + token)
    with urllib.request.urlopen(req, timeout=time_left()) as r:
        return json.loads(r.read().decode())


def anonymous_token(challenge):
    """takes a WWW-Authenticate Bearer challenge and gives back an anonymous pull token, or None"""
    fields = dict(re.findall(r'(\w+)="([^"]*)"', challenge))
    if "realm" not in fields:
        return None
    q = "&".join("%s=%s" % (k, urllib.request.quote(fields[k], safe=":/,")) for k in ("service", "scope") if k in fields)
    req = urllib.request.Request(fields["realm"] + ("?" + q if q else ""), headers={"User-Agent": "setdrift-e2e-footprint"})
    with urllib.request.urlopen(req, timeout=time_left()) as r:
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
    except Deadline:
        return {"readable": False, "reason": "skipped, the end's deadline had passed"}
    except urllib.error.HTTPError as e:
        return {"readable": False, "reason": "registry answered %d, private or not in a registry" % e.code}
    except Exception as e:  # a registry that isn't there, like an image loaded straight into kind
        return {"readable": False, "reason": "registry unreachable: %s" % type(e).__name__}


def images_of(invs):
    """takes the inventories and gives back each image SetDrift's pods ran in any of them, with the reference to read its size by"""
    out = {}
    for inv in invs:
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
                if out.get(image, image) == image:
                    out[image] = ref
    return out


def pct(values, p):
    """takes numbers and a percentile and gives back the nearest-rank percentile, or 0 for none"""
    if not values:
        return 0.0
    v = sorted(values)
    k = max(0, min(len(v) - 1, int(-(-p * len(v) // 100)) - 1))
    return v[k]


# a usage sample line: the time, namespace, pod and container, then kubectl top's CPU, like 15m, and memory, like 60Mi
SAMPLE = re.compile(r"^\d+ \S+ \S+ \S+ \d+(\.\d+)?[a-zA-Z]* \d+(\.\d+)?[a-zA-Z]*\s*$")


def samples(path, failed=()):
    """takes the sampler's file of kubectl top lines and the times a namespace's sample failed, and gives back each sample's total CPU and
    memory, each container series' values, and what wasn't measured; the total at a time holds each series at its last sample from its
    first to its last, see held_totals, and isn't given at a time a sample failed or one sample's unit isn't a quantity, as 15x, which is
    unmeasured, never 0; only the last line may be cut short, with no newline after it, as a sampler stopped mid-write leaves it, and is
    skipped; any other line that isn't a sample stops the run, it measured less"""
    at = {}
    series = {}
    bad, unread = set(int(t) for t in failed), []
    try:
        with open(path) as f:
            lines = f.readlines()
    except OSError:
        lines = []
    for n, line in enumerate(lines, 1):
        if not line.strip():
            continue
        if not SAMPLE.match(line):
            if n == len(lines) and not line.endswith("\n"):
                continue
            raise SystemExit("footprint: line %d of %s isn't a usage sample: %s" % (n, path, line.strip()[:80]))
        # time, namespace, pod, container, cpu, memory
        t, ns, pod, cont, cpu, mem = line.split()
        try:
            c, m = cpu_m(cpu), mem_mib(mem)
        except BadQuantity:
            bad.add(int(t))
            unread.append("the metrics API's sample of %s/%s/%s at %s, CPU %s and memory %s, a unit that isn't a quantity" % (ns, pod, cont, t, cpu, mem))
            continue
        at.setdefault((ns, pod, cont), {})[int(t)] = (c, m)
        s = series.setdefault((ns, pod, cont), ([], []))
        s[0].append(c)
        s[1].append(m)
    times = sorted({t for d in at.values() for t in d} | bad)
    cpus = held_totals([((min(d), max(d)), {t: v[0] for t, v in d.items()}, None) for d in at.values()], times, bad)
    mems = held_totals([((min(d), max(d)), {t: v[1] for t, v in d.items()}, None) for d in at.values()], times, bad)
    by_time = {t: [cpus[t], mems[t]] for t in times if t in cpus and t in mems}
    return by_time, series, unread


def held_totals(series, times, unwhole=(), missing=None, cover=None):
    """takes each series as ((first, last), levels, windows), first and last the sample times it was read at in any metric, levels
    {time: value} or windows [(start, end, rate)], the sample times and the times a read failed, and gives back the total at each sample
    time where it's whole: a series runs from its first read to its last, and is measured at a time by its level as of its last reading at
    or before it, between its first and last reading, or by the rate of a window that covers it, start < time <= end; a time some running
    series isn't measured at, as its first read, before any rate, a read after its last rate, or a counter that went back, isn't given,
    nor a time none ran at, so an unmeasured series never counts as 0; readings of one series at staggered times, as cAdvisor refreshes
    each container's every 10 to 15 seconds, still add every series that was running then
    a time a read failed, a node or a namespace's pods, is never given: a series missing after it may still have been running, so its
    absence only shows it ended at a time every read succeeded
    missing, a dict, gets each time left out with the index of each series unmeasured there, none for a time a read failed;
    cover, a list, gets each series' set of times it's measured at by its own readings, failed reads aside"""
    tot = {t: 0.0 for t in times}
    ran, gaps, unwhole = set(), {}, set(unwhole)
    for i, ((first, last), levels, windows) in enumerate(series):
        span = times[bisect.bisect_left(times, first):bisect.bisect_right(times, last)]
        ran.update(span)
        covered = set()
        if levels:
            pts = sorted(levels.items())
            ks = [k for k, _ in pts]
            for t in times[bisect.bisect_left(times, ks[0]):bisect.bisect_right(times, ks[-1])]:
                tot[t] += pts[bisect.bisect_right(ks, t) - 1][1]
                covered.add(t)
        for start, end, r in windows or []:
            for t in times[bisect.bisect_right(times, start):bisect.bisect_right(times, end)]:
                if t not in covered:
                    tot[t] += r
                    covered.add(t)
        for t in span:
            if t not in covered:
                gaps.setdefault(t, []).append(i)
        if cover is not None:
            cover.append(covered)
    if missing is not None:
        missing.update({t: v for t, v in gaps.items() if t not in unwhole})
    return {t: v for t, v in tot.items() if t in ran and t not in gaps and t not in unwhole}


# a cAdvisor sample line footprint.sh wrote: the time, cAdvisor's own time in ms or -, the metric, namespace, pod, container, cgroup id and value
CAD_SAMPLE = re.compile(r"^\d+ (\d+|-) container_(cpu_usage_seconds_total|memory_working_set_bytes|memory_max_usage_bytes) \S+ \S+ \S+ \S+ "
                        r"[0-9.]+([eE][+-]?[0-9]+)?\s*$")
# the percentiles each container's CPU and memory are given at, with the max
PERCENTILES = (50, 90, 95, 99)


def cadvisor_samples(path):
    """takes cadvisor-samples.txt and gives back each container instance's readings by (namespace, pod, container, cgroup id):
    its memory working set at each sample time, container_memory_max_usage_bytes, which counts page cache and is kept only to show,
    and its CPU seconds at each of cAdvisor's own times;
    only the last line may be cut short, with no newline after it, and is skipped; any other line that isn't a reading stops the run"""
    series = {}
    try:
        with open(path) as f:
            lines = f.readlines()
    except OSError:
        lines = []
    for n, line in enumerate(lines, 1):
        if not line.strip():
            continue
        if not CAD_SAMPLE.match(line):
            if n == len(lines) and not line.endswith("\n"):
                continue
            raise SystemExit("footprint: line %d of %s isn't a cAdvisor reading: %s" % (n, path, line.strip()[:80]))
        t, ts, metric, ns, pod, cont, cid, v = line.split()
        d = series.setdefault((ns, pod, cont, cid), {"ws": {}, "max": 0.0, "cpu": {}, "seen": (int(t), int(t))})
        d["seen"] = (min(d["seen"][0], int(t)), max(d["seen"][1], int(t)))
        v = float(v)
        if metric == "container_memory_working_set_bytes":
            d["ws"][int(t)] = v
        elif metric == "container_memory_max_usage_bytes":
            d["max"] = max(d["max"], v)
        else:
            # cAdvisor's own time when it gives one, so two reads of one cached reading give no rate
            d["cpu"].setdefault(int(ts) / 1000.0 if ts != "-" else float(t), (int(t), v))
    return series


def cpu_windows(cpu):
    """takes one container instance's CPU seconds by cAdvisor time and gives back each window between readings as (start, end, millicores),
    start and end the sample times; a counter that went back, as after a restart, gives no window"""
    pts = sorted(cpu.items())
    out = []
    for (a, (ta, va)), (b, (tb, vb)) in zip(pts, pts[1:]):
        if b > a and vb >= va:
            out.append((ta, tb, (vb - va) / (b - a) * 1000.0))
    return out


def start_window(cpu, starts, after=None):
    """takes one container instance's CPU seconds by cAdvisor time and the starts of that container from the pod watch, each a time or
    (start, finished) from one record, and gives back the window from its start to its first reading as (start, end, millicores), or None;
    the counter starts at 0 with the container, so the first reading over the time it ran is its average rate since it started, for a container
    with one cAdvisor refresh, as a short Job's, which has no rate between two readings; that's a lifetime average, labeled so, not a peak
    only a start of this instance counts: the caller ties it by containerID, and when it can't, after is the last reading of the same container's
    instance before this one, and a start at or before it belongs to that instance; the latest start left is taken, and none left gives None,
    unmeasured, never a start of another instance, which would make the rate low
    the time it ran ends at its finish, when that record has one, since a stamp after it exited adds time it didn't run
    the API gives times to the second, cut, so a second is added to the start and the finish is taken as given, which makes the time no longer
    than it was and the rate never low; less than a second leaves none"""
    if not cpu or not starts:
        return None
    a, (ta, va) = min(cpu.items())
    cands = []
    for st in starts:
        st, fin = st if isinstance(st, tuple) else (st, None)
        # the start of the instance after `after` can be up to a second past its cut time, so st + 1 > after keeps it
        if st <= a and (after is None or st + 1 > after):
            cands.append((st, fin is not None, fin))
    if not cands:
        return None
    st, _, fin = max(cands)
    start = st + 1
    end = min(a, fin) if fin is not None else a
    if end - start < 1:
        return None
    return (start, ta, va / (end - start) * 1000.0)


def failed_reads(lines):
    """takes cadvisor-failed.txt's lines, <time> <node> for a node's read and <time> pods of <namespace> for a namespace's pod list,
    and gives back {time: {("node", name) or ("pods", namespace) or ("unknown", "")}}; a line with a time and nothing else, as a sampler
    stopped mid-write leaves it, is a read at that time whose target wasn't kept, unmeasured for every container; any other line stops the run"""
    out = {}
    for line in lines:
        f = line.split()
        if not f or not f[0].isdigit():
            raise SystemExit("footprint: a line of cadvisor-failed.txt doesn't start with the time of a failed read: %s" % line.strip()[:80])
        if len(f) == 1:
            what = ("unknown", "")
        elif f[1] == "pods" and len(f) == 4 and f[2] == "of":
            what = ("pods", f[3])
        elif len(f) == 2:
            what = ("node", f[1])
        else:
            raise SystemExit("footprint: a line of cadvisor-failed.txt isn't <time> <node> or <time> pods of <namespace>: %s" % line.strip()[:80])
        out.setdefault(int(f[0]), set()).add(what)
    return out


def failed_text(what):
    """takes a failed read's ("node", name), ("pods", namespace) or ("unknown", "") and gives back what it was, in words"""
    kind, name = what
    if kind == "pods":
        return "the pods of %s couldn't be listed for their nodes' cAdvisor" % name
    if kind == "node":
        return "the cAdvisor of node %s couldn't be read" % name
    return "a read whose target the sampler didn't record, a cut line in cadvisor-failed.txt"


def pod_lists(lines):
    """takes cadvisor-pods.txt's lines, <time> <namespace> <pod>=<node>..., one per pod list that succeeded, and gives back
    {time: {namespace: {pod: node}}}; any line that isn't one stops the run, it can't tie a failed read to its pods"""
    out = {}
    for line in lines:
        f = line.split()
        if len(f) < 2 or not f[0].isdigit() or not all("=" in x for x in f[2:]):
            raise SystemExit("footprint: a line of cadvisor-pods.txt isn't <time> <namespace> <pod>=<node>...: %s" % line.strip()[:80])
        out.setdefault(int(f[0]), {})[f[1]] = dict(x.split("=", 1) for x in f[2:])
    return out


def time_lines(lines, name):
    """takes lines of <time> <what> and gives back (time, what) for each; any other line stops the run"""
    out = []
    for line in lines:
        f = line.split(None, 1)
        if len(f) < 2 or not f[0].isdigit():
            raise SystemExit("footprint: a line of %s isn't <time> <what>: %s" % (name, line.strip()[:80]))
        out.append((int(f[0]), f[1].strip()))
    return out


def gone_nodes(gone, listed, failed, pod_records):
    """takes the reads of nodes the API said were gone, [(time, node)], the pod lists, the failed reads and the pod watch's records, and gives
    back the gone nodes whose pods ended, [(node, times, pods)], after taking those reads, and the failed reads of that node just before them,
    out of failed: the pods on such a node ended once a later pod list didn't have them or the watch saw them Succeeded or Failed, so their
    containers ended at their last reading and nothing of them was missed; a gone node whose pods didn't show ended stays a failed read"""
    terminal = {p.get("name") for p in pod_records if p.get("phase") in ("Succeeded", "Failed")}
    ltimes = sorted(listed)
    out = []
    for t, node in sorted(gone):
        pods = {(ns, pod) for ns, m in listed.get(t, {}).items() for pod, n in m.items() if n == node}
        def ended(ns, pod):
            if "%s/%s" % (ns, pod) in terminal:
                return True
            return any(ns in listed[u] and pod not in listed[u][ns] for u in ltimes[bisect.bisect_right(ltimes, t):])
        if pods and all(ended(ns, pod) for ns, pod in pods):
            # the failed reads of that node right before it, back to its last read that worked, were the same node going away
            # each earlier tick, newest first, while that node's read failed there; a tick that read it, or didn't list it, stops it
            took = [t]
            for u in sorted((x for x in set(failed) | set(listed) if x < t), reverse=True):
                if ("node", node) not in failed.get(u, ()):
                    break
                failed[u].discard(("node", node))
                if not failed[u]:
                    del failed[u]
                took.append(u)
            out.append((node, took, sorted("%s/%s" % p for p in pods)))
        else:
            failed.setdefault(t, set()).add(("node", node))
    # one entry for each node and its pods, with every time it was gone or went
    merged = {}
    for node, took, pods in out:
        merged.setdefault((node, tuple(pods)), set()).update(took)
    return [(node, sorted(ts), list(pods)) for (node, pods), ts in sorted(merged.items())]


def spans(ts, times):
    """takes some of the sample times and all of them, and gives back the first as runs of reads in a row, like 1010 to 1300 (59 reads)"""
    idx = {t: i for i, t in enumerate(times)}
    out, run = [], []
    for t in sorted(ts):
        if run and idx.get(t, -2) != idx.get(run[-1], -9) + 1:
            out.append(run)
            run = []
        run.append(t)
    if run:
        out.append(run)
    return ", ".join("%d" % r[0] if len(r) == 1 else "%d to %d (%d reads)" % (r[0], r[-1], len(r)) for r in out)


def coverage(keys, seen, read_at, cover_cpu, cover_mem, times, failed, listed, interval):
    """takes the container instances, (namespace, pod, container, cgroup id), with the times each was first and last read, the times a read
    had it, and the times its CPU and its memory were measured, all the sample times, the failed reads, {time: {what}}, the pod lists, {time: {namespace: {pod: node}}},
    and the planned interval, and gives back, by instance, its span's reads, how many were measured, the unmeasured ones by time, its longest
    run of unmeasured reads in seconds and where, and the stalls, (time, next time), where reads were more than STALL_INTERVALS apart
    a failed read counts against the instances of the pods it was for: a node's against the pods the pod list had on it then, a namespace's pod
    list against every pod of it, and with no pod lists, as in a folder from before them, every failed read against every instance;
    an instance's span runs from its first read to its last, and on through the failed reads of its pods right after, since a container
    whose node couldn't be read may still have run, and back through those right before; reads within EDGE_SECONDS of its first and last CPU
    measure have no rate by method and aren't counted, unless they failed; a stall counts the reads it missed as unmeasured"""
    ix = {t: i for i, t in enumerate(times)}
    stalls = [(a, b) for a, b in zip(times, times[1:]) if b - a > STALL_INTERVALS * interval]
    stall_at = dict(stalls)

    def failed_for(k, t):
        ns, pod = k[0], k[1]
        what = failed.get(t)
        if not what:
            return False
        if not listed or ("unknown", "") in what or ("pods", ns) in what:
            return True
        node = listed.get(t, {}).get(ns, {}).get(pod)
        return node is not None and ("node", node) in what

    slots = {}
    for k in keys:
        slots.setdefault(k[:3], []).append(k)
    out = {}
    for k in keys:
        first, last = seen[k]
        others = [o for o in slots[k[:3]] if o != k]
        span = set(times[bisect.bisect_left(times, first):bisect.bisect_right(times, last)])
        # on past its last read while its pods' reads failed, and back before its first, but not into another instance of the same container
        later = min([seen[o][0] for o in others if seen[o][0] > last] or [float("inf")])
        for t in times[bisect.bisect_right(times, last):]:
            if t >= later or not failed_for(k, t) or t in read_at[k]:
                break
            span.add(t)
        earlier = max([seen[o][1] for o in others if seen[o][1] < first] or [float("-inf")])
        for t in reversed(times[:bisect.bisect_left(times, first)]):
            if t <= earlier or not failed_for(k, t):
                break
            span.add(t)
        cpu = sorted(cover_cpu[k])
        c0, c1 = (cpu[0], cpu[-1]) if cpu else (None, None)
        reads = measured = run = longest = 0
        run_from = longest_at = last_bad = None
        unmeasured = set()
        prev = None
        for t in sorted(span):
            # the reads a stall before this one missed, unmeasured and in the run
            if prev is not None and stall_at.get(prev) == t:
                missed = max(1, int(round((t - prev) / float(interval))) - 1)
                reads += missed
                run += missed
                run_from = prev if run_from is None else run_from
                last_bad = t
            prev = t
            # a read that had it measured it, whatever else failed then
            bad = failed_for(k, t) and t not in read_at[k]
            ok = not bad and t in cover_cpu[k] and t in cover_mem[k]
            edge = not bad and not ok and (c0 is None or (t < c0 and t - first <= EDGE_SECONDS) or (t > c1 and t - c1 <= EDGE_SECONDS))
            if edge:
                continue
            reads += 1
            if ok:
                measured += 1
                if run * interval > longest:
                    longest, longest_at = run * interval, (run_from, last_bad)
                run, run_from = 0, None
            else:
                unmeasured.add(t)
                run += 1
                run_from = t if run_from is None else run_from
                last_bad = t
        if run * interval > longest:
            longest, longest_at = run * interval, (run_from, last_bad)
        out[k] = {"reads": reads, "measured": measured, "unmeasured": unmeasured, "longest_s": longest, "longest_at": longest_at}
    return out, stalls


def stats(values):
    """takes numbers and gives back their p50, p90, p95, p99 and max, rounded, or None for none"""
    if not values:
        return None
    d = {"p%d" % p: round(pct(values, p), 1) for p in PERCENTILES}
    d["max"] = round(max(values), 1)
    return d


def peaks_of(fp, invs, pod_records, cloud):
    """takes the footprint folder, the inventories and the pod watch's records, and gives back the peaks section: each SetDrift container's CPU and
    memory working set (container_memory_working_set_bytes) from the kubelet's cAdvisor over the run, by namespace and container name, at p50, p90,
    p95, p99 and max, the working set's peak, its limit and the peak's percent of it, and the containers that ran with no reading;
    container_memory_max_usage_bytes counts page cache the kernel takes back before an OOMKill, so it's shown but never checked"""
    series = cadvisor_samples(os.path.join(fp, "cadvisor-samples.txt"))
    # each time a node's cAdvisor or a namespace's pod list couldn't be read, after its retries, is a read too, one that measured nothing;
    # a node the API said was gone, whose pods ended, measured nothing that ran, see gone_nodes
    failed = failed_reads(text_lines(os.path.join(fp, "cadvisor-failed.txt")))
    listed = pod_lists(text_lines(os.path.join(fp, "cadvisor-pods.txt")))
    gone = time_lines(text_lines(os.path.join(fp, "cadvisor-gone.txt")), "cadvisor-gone.txt")
    retries = time_lines(text_lines(os.path.join(fp, "cadvisor-retries.txt")), "cadvisor-retries.txt")
    gone_ended = gone_nodes(gone, listed, failed, pod_records)
    failed_at = set(failed)
    times = sorted({t for d in series.values() for t in d["ws"]} | {tt for d in series.values() for (tt, _) in d["cpu"].values()} |
                   {t for d in series.values() for t in d["seen"]} | failed_at | set(listed) | {t for t, _ in gone})
    # each container instance's start and finish from the pod watch: tied to its cgroup by containerID when a record has one, and else by
    # namespace, pod and container, for the CPU of one with a single refresh
    tied, starts = {}, {}
    for p in pod_records:
        ns, _, pod = (p.get("name") or "").partition("/")
        for c in p.get("containers") or []:
            slot = (ns, pod, c.get("name"))
            for cid, st, fin in ((c.get("id"), c.get("started"), c.get("finished")), (c.get("id"), c.get("runStarted"), None),
                                 (c.get("lastId"), c.get("lastStarted"), c.get("lastFinished"))):
                if not isinstance(st, (int, float)):
                    continue
                fin = fin if isinstance(fin, (int, float)) else None
                # a runtime's id is 64 hex digits, and a cgroup path holds it whole; a short one could match by chance, so it ties nothing
                hexid = (cid or "").split("://")[-1]
                if len(hexid) >= 12:
                    tied.setdefault(slot, {}).setdefault(hexid, set()).add((st, fin))
                starts.setdefault(slot, set()).add((st, fin))
    # each container instance's CPU windows, the window from its start when it has no rate between two readings, which is its lifetime average
    windows, from_start = {}, set()
    for k, d in series.items():
        w = cpu_windows(d["cpu"])
        if not w:
            ids = tied.get(k[:3]) or {}
            mine = [v for h, v in ids.items() if h in k[3]]
            if mine:
                sw = start_window(d["cpu"], mine[0])
            elif ids:
                # the watch saw this container's instances by id and not this one, so no start of theirs is this one's
                sw = None
            else:
                prev = [series[o]["seen"][1] for o in series if o[:3] == k[:3] and o != k and series[o]["seen"][1] < d["seen"][0]]
                sw = start_window(d["cpu"], starts.get(k[:3]), max(prev) if prev else None)
            w = [sw] if sw else []
            if sw:
                from_start.add(k)
        windows[k] = w
    # each container's limit, the most any pod of it set, from the inventories and the watch, which sees a Job pod no inventory did;
    # and what each was: a long-running container, an init container or a Job pod's
    limits, kinds = {}, {}
    for inv in invs:
        for p in inv["pods"]:
            for c in p["containers"] + p["initContainers"]:
                k = (p["namespace"], c["name"])
                lim = limits.setdefault(k, {"cpu_m": 0.0, "memory_mib": 0.0})
                lim["cpu_m"] = max(lim["cpu_m"], (c.get("limits") or {}).get("cpu_m") or 0.0)
                lim["memory_mib"] = max(lim["memory_mib"], (c.get("limits") or {}).get("memory_mib") or 0.0)
                # long-running: a container or native sidecar of a pod an inventory saw Running that no Job owns, which a read every few seconds can't miss
                if p.get("job"):
                    kind = "job"
                elif c in p["initContainers"] and not c.get("sidecar"):
                    kind = "init"
                elif p.get("phase") == "Running":
                    kind = "long-running"
                else:
                    kind = "finished"
                if kind == "long-running" or k not in kinds:
                    kinds[k] = kind
    for p in pod_records:
        ns = (p.get("name") or "").split("/")[0]
        for c in p.get("limits") or []:
            k = (ns, c.get("name"))
            lim = limits.setdefault(k, {"cpu_m": 0.0, "memory_mib": 0.0})
            lim["cpu_m"] = max(lim["cpu_m"], cpu_m(c.get("cpu")))
            lim["memory_mib"] = max(lim["memory_mib"], mem_mib(c.get("memory")))
            kinds.setdefault(k, "job" if p.get("job") else "seen by the watch")
    by = {}
    for (ns, pod, cont, cid), d in series.items():
        g = by.setdefault((ns, cont), {"pods": set(), "ws": [], "max_usage": 0.0, "cpu": [], "from_start": 0})
        g["pods"].add(pod)
        g["ws"] += [v / 1048576.0 for v in d["ws"].values()]
        g["max_usage"] = max(g["max_usage"], d["max"] / 1048576.0)
        g["cpu"] += [r for _, _, r in windows[(ns, pod, cont, cid)]]
        g["from_start"] += (ns, pod, cont, cid) in from_start
    conts = {}
    for (ns, cont), g in sorted(by.items()):
        lim = limits.get((ns, cont), {"cpu_m": 0.0, "memory_mib": 0.0})
        mem = stats(g["ws"])
        cpu = stats(g["cpu"])
        # the working set's most at any read, what the kernel weighs for an OOMKill and the limit holds; max_usage counts page cache, so isn't the peak
        peak_mem = mem["max"] if mem else 0.0
        e = {"kind": kinds.get((ns, cont), "unknown"), "pods": len(g["pods"]), "samples": len(g["ws"]), "cpu_m": cpu, "memory_mib": mem,
             "memory_peak_mib": round(peak_mem, 1), "memory_peak_source": "container_memory_working_set_bytes",
             "memory_max_usage_mib": round(g["max_usage"], 1) if g["max_usage"] > 0 else None,
             "limits": {"cpu_m": lim["cpu_m"], "memory_mib": lim["memory_mib"]},
             "cpu_pct_of_limit": round(100 * cpu["max"] / lim["cpu_m"]) if cpu and lim["cpu_m"] else None,
             "memory_pct_of_limit": round(100 * peak_mem / lim["memory_mib"]) if peak_mem and lim["memory_mib"] else None}
        if g["from_start"]:
            # a container with one cAdvisor refresh has only its average since it started, not a rate between two readings
            e["cpu_from_start"] = g["from_start"]
        conts["%s/%s" % (ns, cont)] = e
    # the total at each sample time: every container's working set as of its last reading, and every CPU window that covers the time,
    # since cAdvisor refreshes each container's readings on its own 10 to 15 second clock, so few windows end at any one read;
    # only at times every running container was measured, see held_totals, so CPU with no window, or memory with no reading, gives no total
    # a time a read failed is never given, and each time left out is kept with the containers unmeasured there, which the check warns of
    keys = list(series)
    mem_gaps, cpu_gaps, mem_cov, cpu_cov = {}, {}, [], []
    mem_at = held_totals([(series[k]["seen"], {t: v / 1048576.0 for t, v in series[k]["ws"].items()}, None) for k in keys], times, failed_at, mem_gaps, mem_cov)
    cpu_at = held_totals([(series[k]["seen"], None, windows[k]) for k in keys], times, failed_at, cpu_gaps, cpu_cov)
    left_out = {}
    for unit, gaps in (("cpu", cpu_gaps), ("memory", mem_gaps)):
        by_series = {}
        for t, idx in gaps.items():
            for i in idx:
                by_series.setdefault("/".join(keys[i][:3]), set()).add(t)
        left_out[unit] = {k: {"reads": len(v), "at": spans(v, times)} for k, v in sorted(by_series.items())}
    # the coverage of each container: the reads in its span, how many measured it, and its longest unmeasured run, see coverage
    interval = int(os.environ.get("FOOTPRINT_CADVISOR_INTERVAL", "5"))
    cov, stalls = coverage(keys, {k: series[k]["seen"] for k in keys}, {k: set(series[k]["ws"]) | {tt for tt, _ in series[k]["cpu"].values()} for k in keys},
                           dict(zip(keys, cpu_cov)), dict(zip(keys, mem_cov)), times, failed, listed, interval)
    covered = {}
    for k in keys:
        c = cov[k]
        g = covered.setdefault("%s/%s" % (k[0], k[2]), {"kind": kinds.get((k[0], k[2]), "unknown"), "reads": 0, "measured": 0, "unmeasured": set(),
                                                         "longest_unmeasured_s": 0, "longest_at": None})
        g["reads"] += c["reads"]
        g["measured"] += c["measured"]
        g["unmeasured"] |= c["unmeasured"]
        if c["longest_s"] > g["longest_unmeasured_s"]:
            g["longest_unmeasured_s"], g["longest_at"] = c["longest_s"], c["longest_at"]
    for g in covered.values():
        g["measured_pct"] = round(100.0 * g["measured"] / g["reads"], 1) if g["reads"] else 100.0
        g["unmeasured"] = spans(g["unmeasured"], times)
        g["longest_at"] = "%s to %s" % g["longest_at"] if g["longest_at"] else ""
    # every pod list and node read the sampler made, and those that failed after their retries; with no pod lists kept, each time is one read
    if listed:
        calls = sum(len(m) + len({n for pods in m.values() for n in pods.values()}) for m in listed.values())
        calls += sum(1 for w in failed.values() for x in w if x[0] == "pods")
    else:
        calls = len(times)
    failed_calls = sum(len(w) for w in failed.values())
    failed_by = {}
    for t, w in failed.items():
        for x in w:
            failed_by.setdefault(failed_text(x), set()).add(t)
    # every container any inventory or the watch saw, with no reading: a long-running one wasn't measured, a short one may have ended between reads,
    # or, when the watch saw it running over reads of its node that worked, cAdvisor didn't have it yet
    ran = {}
    for p in pod_records:
        ns, _, pod = (p.get("name") or "").partition("/")
        for c in p.get("containers") or []:
            r = ran.setdefault((ns, c.get("name")), {}).setdefault(pod, ([], []))
            r[0].extend(v for v in (c.get("started"), c.get("runStarted"), c.get("lastStarted")) if isinstance(v, (int, float)))
            r[1].extend(v for v in (c.get("finished"), c.get("lastFinished")) if isinstance(v, (int, float)))
    unsampled, unsampled_why = [], {}
    for (ns, c) in sorted(kinds):
        if "%s/%s" % (ns, c) in conts:
            continue
        name = "%s/%s (%s)" % (ns, c, kinds.get((ns, c), "unknown"))
        unsampled.append(name)
        ok = bad = 0
        span_txt = []
        for pod, (st, fin) in sorted((ran.get((ns, c)) or {}).items()):
            if not st:
                continue
            lo, hi = min(st), (max(fin) if fin else None)
            hi_t = hi if hi is not None else (times[-1] if times else lo)
            span_txt.append("%s from %d to %s" % (pod, lo, hi if hi is not None else "the end"))
            for t in times[bisect.bisect_right(times, lo):bisect.bisect_right(times, hi_t)]:
                if failed.get(t) and (not listed or ("unknown", "") in failed[t] or ("pods", ns) in failed[t] or
                                      ("node", listed.get(t, {}).get(ns, {}).get(pod)) in failed[t]):
                    bad += 1
                elif not listed or pod in listed.get(t, {}).get(ns, {}):
                    ok += 1
        if ok or bad:
            unsampled_why[name] = "the pod watch saw it run (%s) over %d reads of its node that didn't have it and %d that failed" % ("; ".join(span_txt), ok, bad)
    # a container instance read with no CPU measure from any source, or no memory reading, wasn't measured, which fails the check
    no_cpu = sorted({"/".join(k[:3]) for k in keys if not windows[k]})
    no_mem = sorted({"/".join(k[:3]) for k in keys if not series[k]["ws"]})
    return {"measured": bool(conts), "source": "kubelet cAdvisor, read through the API server's node proxy", "cloud": cloud,
            "interval_seconds": interval, "reads": len(times), "calls": calls, "read_failures": failed_calls,
            "read_failures_pct": round(100.0 * failed_calls / calls, 2) if calls else 0.0, "retries": len(retries),
            "failed_reads": {k: {"reads": len(v), "at": spans(v, times)} for k, v in sorted(failed_by.items())},
            "gone_nodes": [{"node": n, "at": spans(ts, times), "pods": pods} for n, ts, pods in gone_ended],
            "stalls": ["%d to %d (%d s)" % (a, b, b - a) for a, b in stalls],
            "coverage": covered, "left_out": left_out, "cpu_unmeasured": no_cpu, "memory_unmeasured": no_mem,
            "cpu_note": "CPU is the rate between two cAdvisor readings, the kubelet refreshes them every 10 to 15 seconds",
            "memory_note": "memory is the working set, container_memory_working_set_bytes, which leaves out page cache the kernel can take back",
            "containers": conts, "unsampled": unsampled, "unsampled_why": unsampled_why,
            "total_memory_mib": stats(list(mem_at.values())), "total_cpu_m": stats(list(cpu_at.values())),
            "total_memory_reads": len(mem_at), "total_cpu_reads": len(cpu_at)}


def peaks_unread(peaks, invs):
    """takes the peaks section and the inventories and gives back what of the peaks wasn't measured, which fails the check:
    no cAdvisor reading while SetDrift pods ran, a long-running container with none, or reads past the coverage bound, see COVERAGE_MIN_PCT;
    a read that failed under the bound, an init or Job container that ended between reads, and a gone node are named in the report"""
    out = set()
    pct = peaks.get("read_failures_pct") or 0.0
    if pct > FAILED_READS_MAX_PCT:
        out.add("%d of %d cAdvisor reads failed after their retries, %s%%, over the %s%% the coverage bound allows: %s" % (
            peaks["read_failures"], peaks.get("calls", 0), pct, FAILED_READS_MAX_PCT,
            "; ".join("%s at %s" % (w, f["at"]) for w, f in sorted((peaks.get("failed_reads") or {}).items()))))
    if not peaks["measured"]:
        if any(running(i) for i in invs):
            out.add("every SetDrift container's cAdvisor peaks, no reading of any (%d reads failed)" % peaks["read_failures"])
        return out
    for c, g in sorted((peaks.get("coverage") or {}).items()):
        if g["kind"] != "long-running":
            continue
        if g["measured_pct"] < COVERAGE_MIN_PCT:
            out.add("the usage of %s, measured at %d of %d reads, %s%%, under the %s%% the coverage bound needs; unmeasured at %s" % (
                c, g["measured"], g["reads"], g["measured_pct"], COVERAGE_MIN_PCT, g["unmeasured"]))
        if g["longest_unmeasured_s"] > UNMEASURED_RUN_MAX_SECONDS:
            out.add("the usage of %s, unmeasured for %d s in a row from %s, past the %d s the coverage bound allows" % (
                c, g["longest_unmeasured_s"], g["longest_at"], UNMEASURED_RUN_MAX_SECONDS))
    out |= {"the cAdvisor peaks of %s, which ran with no reading" % u for u in peaks["unsampled"] if u.endswith("(long-running)")}
    out |= {"the CPU of %s, read with no rate between two readings and no start of that instance to rate its first from" % c for c in peaks.get("cpu_unmeasured") or []}
    out |= {"the memory of %s, read with no working set" % c for c in peaks.get("memory_unmeasured") or []}
    return out


def running(inv):
    """takes an inventory and gives back its pods that hold the scheduler's room, Pending or Running"""
    return [p for p in inv["pods"] if p.get("phase") in ("Pending", "Running")]


def pod_need(p, kind, unit):
    """takes a pod and gives back what the scheduler reserves for it, as Kubernetes does with native sidecars:
    the larger of the sidecars plus the main containers, and each regular init container plus the sidecars started before it, then the overhead"""
    sidecars = 0.0
    init_peak = 0.0
    for c in p["initContainers"]:
        if c.get("sidecar"):
            sidecars += c[kind][unit]
        else:
            init_peak = max(init_peak, sidecars + c[kind][unit])
    main = sum(c[kind][unit] for c in p["containers"]) + sidecars
    return max(main, init_peak) + (p.get("overhead") or {}).get(unit, 0)


def long_running(p):
    """takes a pod and gives back its containers that run for its life: the main ones and the native sidecars"""
    return p["containers"] + [c for c in p["initContainers"] if c.get("sidecar")]


def rbac_counts(rbac):
    """takes an inventory's RBAC and gives back its counts and the details behind them"""
    roles = rbac["clusterRoles"] + rbac["roles"]
    entries = [(r, e) for r in roles for e in r["entries"]]
    names = {entry_name(e) for _, e in entries}
    wild, read_wild, writes, allowed = set(), set(), set(), set()
    for r, e in entries:
        text = "%s: %s" % (r["name"], entry_text(e))
        reads_only = all(v in READ_VERBS for v in e["verbs"])
        if "url" in e:
            if "*" in e["url"] or "*" in e["verbs"]:
                wild.add(text)
        elif e["group"] == "*" or "*" in e["verbs"] or ("*" in e["resource"] and (e["group"] == "core" or not reads_only or e["resource"] != "*")):
            # a * group also matches the core group, a * resource there or a */ subresource reaches pods/exec and nodes/proxy, a * verb is every write
            wild.add(text)
        elif e["resource"] == "*":
            # every resource of one named group, read only: how the agent reads a group, counted on its own
            read_wild.add(text)
        for v in e["verbs"]:
            if v in READ_VERBS:
                continue
            w = "%s: %s %s%s" % (r["name"], v, entry_name(e), (" names " + ",".join(e.get("names") or [])) if e.get("names") else "")
            # only the <release>-roles ClusterRole a Helm release in a release namespace made, writing only that release's <release>-crds
            rel = r.get("helmRelease") or ""
            if (rel and r["kind"] == "ClusterRole" and r["name"] == rel + "-roles" and e.get("group") == "rbac.authorization.k8s.io"
                    and e.get("resource") == "clusterroles" and e.get("names") == [rel + "-crds"] and v in SYNCER_WRITES):
                allowed.add(w)
            else:
                writes.add(w)
    groups = {n.split("/", 1)[0] for n in names if not n.startswith("url ")} - {"*"}
    # the agent reads every custom resource group the cluster has, so those grow with the cluster's CRDs, not with SetDrift; they're counted apart, by group
    custom = sorted(g for g in groups if not builtin_group(g))
    # a * group's entry is a wildcard, counted there and not here
    builtin = sorted(n for n in names if n.startswith("url ") or n.split("/", 1)[0] not in custom + ["*"])
    return {"rules": sum(r["rules"] for r in roles), "resources": builtin, "custom": custom, "wildcards": sorted(wild),
            "read_wildcards": sorted(read_wild), "writes": sorted(writes), "allowed_writes": sorted(allowed),
            "detail": sorted({"%s: %s" % (r["name"], entry_text(e)) for r, e in entries})}


def roles_of(inv):
    return inv["rbac"]["clusterRoles"] + inv["rbac"]["roles"]


def inv_totals(inv):
    """takes one inventory and gives back the totals it alone shows"""
    pods = running(inv)
    conts = [c for p in pods for c in long_running(p)]
    inits = [c for p in pods for c in p["initContainers"] if not c.get("sidecar")]
    rc = rbac_counts(inv["rbac"])
    secrets = inv["secrets"]
    helm = [n for n, t in zip(secrets["names"], secrets.get("typeOf", [])) if t == "helm.sh/release.v1"]
    t = {
        "pods": len(pods),
        "finished_pods": len(inv["pods"]) - len(pods),
        "containers": len(conts),
        "init_containers": len(inits),
        "sidecars": len([c for p in pods for c in p["initContainers"] if c.get("sidecar")]),
        "workloads": sum(len(v) for v in inv["workloads"].values()),
        "cronjobs": len(inv["cronjobs"]),
        "requests_cpu_m": round(sum(pod_need(p, "requests", "cpu_m") for p in pods), 1),
        "requests_memory_mib": round(sum(pod_need(p, "requests", "memory_mib") for p in pods), 1),
        "limits_cpu_m": round(sum(pod_need(p, "limits", "cpu_m") for p in pods), 1),
        "limits_memory_mib": round(sum(pod_need(p, "limits", "memory_mib") for p in pods), 1),
        "containers_without_memory_limit": len([c for c in conts if not c["limits"]["memory_mib"]]),
        "containers_without_cpu_limit": len([c for c in conts if not c["limits"]["cpu_m"]]),
        "restarts": sum(c["restarts"] for p in inv["pods"] for c in p["containers"] + p["initContainers"]),
        "cluster_roles": len(inv["rbac"]["clusterRoles"]),
        "roles": len(inv["rbac"]["roles"]),
        "bindings": len(inv["rbac"]["clusterRoleBindings"]) + len(inv["rbac"]["roleBindings"]),
        "rbac_rules": rc["rules"],
        "rbac_resources": len(rc["resources"]),
        "rbac_custom_groups": len(rc["custom"]),
        "rbac_wildcards": len(rc["wildcards"]),
        "rbac_read_wildcards": len(rc["read_wildcards"]),
        "rbac_write_verbs": len(rc["writes"]),
        "rbac_aggregated": len([r for r in roles_of(inv) if r.get("aggregated")]),
        "rbac_unresolved": len(inv["rbac"].get("unresolved", [])),
        "service_accounts": len(inv["serviceAccounts"]),
        "crds": len(inv["crds"]),
        "webhooks": len(inv["webhooks"]["validating"]) + len(inv["webhooks"]["mutating"]),
        "admission_policies": len(inv["admissionPolicies"]),
        "admission_policy_bindings": len(inv["admissionPolicyBindings"]),
        "network_policies": len(inv["networkPolicies"]),
        "egress_open_peers": len([r for n in inv["networkPolicies"] for r in n["egress"] if r.get("open")]),
        # a pod with no inventory of its egress can't be shown limited, so an inventory without it counts every running pod
        "egress_open_pods": len(inv["egressOpenPods"]) if "egressOpenPods" in inv else len(pods),
        "pvcs": len(inv["pvcs"]),
        "pvc_storage_mib": round(sum(c["size_mib"] for c in inv["pvcs"]), 1),
        # Helm keeps one Secret per release revision, so its history is counted apart from the Secrets SetDrift itself needs
        "secrets": secrets["count"] - len(helm),
        "helm_release_secrets": len(helm),
        "secrets_unreadable": len(inv.get("secretsUnreadable", [])),
        "configmaps": len(inv["configMaps"]),
        "services": len(inv["services"]),
        "priority_classes": len(inv["priorityClasses"]),
        "egress_endpoints": len(inv["egressConfig"]),
        "egress_unknown_flags": len(inv.get("egressUnknown", [])),
        "cloud_resources": len(inv["cloudResources"]),
        "cloud_disks": len(inv["cloudDisks"]),
    }
    t["jobs_retained_max"] = max([max(r["jobs"], r["pods"]) for r in retained(inv)] or [0])
    th = [100.0 * v["throttled"] / v["periods"] for v in (inv.get("throttling") or {}).values() if v["periods"]]
    if inv.get("throttling"):
        t["cpu_throttled_pct_max"] = round(max(th or [0.0]), 1)
    for p in pods:
        for c in long_running(p):
            for kind in ("requests", "limits"):
                for unit in ("cpu_m", "memory_mib"):
                    k = "container.%s.%s_%s" % (c["name"], kind, unit)
                    t[k] = round(max(t.get(k, 0.0), c[kind][unit]), 1)
    return t


def retained(inv):
    """takes one inventory and gives back, for each SetDrift CronJob, the Jobs it made still there, their pods, and how many its history limits keep"""
    out = []
    for c in inv["cronjobs"]:
        ns, name = c["name"].split("/", 1)
        jobs = {j["name"].split("/", 1)[1] for j in inv["jobs"] if j.get("cronjob") == name and j["name"].startswith(ns + "/")}
        pods = [p for p in inv["pods"] if p.get("namespace") == ns and p.get("job") in jobs]
        out.append({"cronjob": c["name"], "jobs": len(jobs), "pods": len(pods), "keeps": c.get("keeps", 5), "inventory": inv["label"]})
    return out


def inv_names(inv):
    """takes one inventory and gives back the names behind the counts a budget can allow by name, and each role's rule count"""
    return {"names": {"cluster_roles": [r["name"] for r in inv["rbac"]["clusterRoles"]], "roles": [r["name"] for r in inv["rbac"]["roles"]],
                      "bindings": [b["name"] for b in inv["rbac"]["clusterRoleBindings"] + inv["rbac"]["roleBindings"]],
                      "admission_policies": inv["admissionPolicies"], "admission_policy_bindings": inv["admissionPolicyBindings"],
                      "cronjobs": [c["name"] for c in inv["cronjobs"]], "service_accounts": inv["serviceAccounts"],
                      "network_policies": [n["name"] for n in inv["networkPolicies"]]},
            "role_rules": {r["name"]: r["rules"] for r in inv["rbac"]["clusterRoles"] + inv["rbac"]["roles"]}}


def aggregate(fp, out):
    """takes the footprint folder and writes footprint.json"""
    run = load(os.path.join(fp, "run.json"))
    if not isinstance(run, dict):
        raise SystemExit("footprint: %s has no run.json that can be read" % fp)
    invs = []
    for name in sorted(os.listdir(fp)):
        if name.startswith("inventory-") and name.endswith(".json"):
            invs.append(load(os.path.join(fp, name)))
    invs.sort(key=lambda i: i["at"])
    if not invs:
        raise SystemExit("footprint: no inventory in %s" % fp)

    def weight(i):
        pods = running(i)
        return (len(pods), sum(len(long_running(p)) for p in pods), len(i["rbac"]["clusterRoles"]) + len(i["rbac"]["roles"]))

    # the inventory with the most running is shown in detail; each total is the most any inventory showed, the last says what the run left
    peak = max(invs, key=weight)
    last = invs[-1]
    per = [inv_totals(i) for i in invs]
    totals = {}
    for t in per:
        for k, v in t.items():
            totals[k] = max(totals.get(k, v), v)
    started, ended = run.get("started", invs[0]["at"]), max(int(time.time()), invs[-1]["at"])
    hours = max((ended - started) / 3600.0, 1 / 60.0)

    # every Job the watch or an inventory saw, by uid, since a finished Job can be gone by the end
    jobs = {}
    for j in lines_of(os.path.join(fp, "jobs.jsonl")):
        if j.get("uid"):
            jobs[j["uid"]] = dict(jobs.get(j["uid"], {}), **{k: v for k, v in j.items() if v not in (None, "")})
    for inv in invs:
        for j in inv["jobs"]:
            if j.get("uid"):
                jobs[j["uid"]] = dict(jobs.get(j["uid"], {}), **{k: v for k, v in j.items() if v not in (None, "")})
    runs = [j for j in jobs.values() if j.get("start") and j["start"] >= started - 60]
    durations = [j["end"] - j["start"] for j in runs if j.get("end")]
    cron_runs = [j for j in runs if j.get("cronjob")]

    # each pod's last state the watch saw, for a Job pod's end; the OOMKills come from every record, below
    pod_records = lines_of(os.path.join(fp, "pods.jsonl"))
    pod_states = {}
    for p in pod_records:
        if p.get("uid"):
            pod_states[p["uid"]] = p
    # a Job pod whose containers all ended before the run began, like a fixture CronJob's from an earlier day, isn't the run's;
    # one with any container not shown to have ended before then counts
    def before_run(conts):
        ends = [c.get("finished") for c in conts]
        return bool(ends) and all(e is not None and e < started - 60 for e in ends)

    job_pods = []
    for p in pod_states.values():
        if not p.get("job") or before_run(p.get("containers") or []):
            continue
        conts = p.get("containers") or []
        secs = [c["finished"] - c["started"] for c in conts if c.get("finished") and c.get("started")]
        job_pods.append({"name": p.get("name"), "job": p.get("job"), "phase": p.get("phase"),
                         "containers": [{k: c.get(k) for k in ("name", "reason", "exitCode")} for c in conts],
                         "seconds": round(max(secs), 1) if secs else None})
    job_pods.sort(key=lambda p: p["name"] or "")
    # every OOMKill an inventory or any watch record shows, unless it ended before the run began, like a fixture agent's from an earlier day;
    # one with no end time can't be shown to be older, so it counts
    def in_run(at):
        return at is None or at >= started - 60

    ooms = set()
    for inv in invs:
        for p in inv["pods"]:
            for c in p["containers"] + p["initContainers"]:
                at = c.get("oom_at")
                if at is None:
                    # an inventory from before the times were kept: its reasons alone
                    at = [None] if "OOMKilled" in c.get("reasons", []) else []
                if any(in_run(a) for a in at):
                    ooms.add("%s/%s %s" % (p["namespace"], p["name"], c["name"]))
    for p in pod_records:
        for c in p.get("containers") or []:
            for reason, at in ((c.get("reason"), c.get("finished")), (c.get("lastReason"), c.get("lastFinished"))):
                if reason == "OOMKilled" and in_run(at):
                    ooms.add("%s %s" % (p.get("name"), c.get("name")))
    # the name of every container any inventory or watch record saw, which a budget's container.<name> line must name
    ran = sorted({c["name"] for i in invs for p in i["pods"] for c in p["containers"] + p["initContainers"] if c.get("name")} |
                 {c.get("name") for p in pod_records for c in p.get("containers") or [] if c.get("name")})

    peaks = peaks_of(fp, invs, pod_records, run.get("cloud", ""))
    # each time a namespace's metrics API sample failed, <time> <namespace>, which gives no metrics API total then
    top_failed = [line.split()[0] for line in text_lines(os.path.join(fp, "samples-failed.txt")) if line.split()[0].isdigit()]
    by_time, series, top_unread = samples(os.path.join(fp, "samples.txt"), top_failed)
    usage = {"measured": bool(by_time) or peaks["measured"], "samples": len(by_time)}
    # a sample whose unit isn't a quantity is a broken read, which fails the check; a sample that failed counts only when the metrics API
    # is the usage source, since with cAdvisor read it isn't used, and a kind cluster with no metrics-server fails every one
    unread = set(top_unread)
    if top_failed and not peaks["measured"]:
        unread.add("the metrics API's sample, which failed at %s, so no usage total is given then" % spans({int(t) for t in top_failed}, sorted({int(t) for t in top_failed} | set(by_time))))
    if peaks["measured"]:
        # usage from cAdvisor: each container's p50 to max across the run, and the totals at each sample time
        usage.update({"source": "cadvisor", "samples": peaks["reads"]})
        tm, tc = peaks["total_memory_mib"] or {}, peaks["total_cpu_m"] or {}
        for k, v in (("cpu_peak_m", tc.get("max")), ("cpu_p95_m", tc.get("p95")), ("memory_peak_mib", tm.get("max")), ("memory_p95_mib", tm.get("p95"))):
            if v is not None:
                usage[k] = v
                totals["usage_" + k] = v
        per_cont = {}
        for key, e in peaks["containers"].items():
            d = per_cont.setdefault(key.split("/", 1)[1], {})
            for unit, st, suffix in (("cpu", e["cpu_m"], "m"), ("memory", e["memory_mib"], "mib")):
                for stat in ("p50", "p90", "p95", "p99"):
                    if st:
                        k = "usage_%s_%s_%s" % (unit, stat, suffix)
                        d[k] = max(d.get(k, 0.0), st[stat])
                top = (st or {}).get("max") if unit == "cpu" else e["memory_peak_mib"]
                if top is not None:
                    k = "usage_%s_peak_%s" % (unit, suffix)
                    d[k] = max(d.get(k, 0.0), top)
        usage["containers"] = per_cont
        for cont, d in per_cont.items():
            for k, v in d.items():
                totals["container.%s.%s" % (cont, k)] = round(v, 1)
    elif by_time:
        usage.update({"source": "metrics-api", "note": "no cAdvisor reading, so usage is the metrics API's windowed average, which misses spikes"})
        cpus = [v[0] for v in by_time.values()]
        mems = [v[1] for v in by_time.values()]
        per_cont = {}
        for (ns, pod, cont), (cs, ms) in series.items():
            d = per_cont.setdefault(cont, {})
            for unit, vals in (("cpu", cs), ("memory", ms)):
                suffix = "m" if unit == "cpu" else "mib"
                for stat, v in (("peak", max(vals)), ("p95", pct(vals, 95)), ("p50", pct(vals, 50))):
                    k = "usage_%s_%s_%s" % (unit, stat, suffix)
                    d[k] = round(max(d.get(k, 0.0), v), 1)
        usage.update({"cpu_peak_m": round(max(cpus), 1), "cpu_p95_m": round(pct(cpus, 95), 1), "cpu_avg_m": round(sum(cpus) / len(cpus), 1),
                      "memory_peak_mib": round(max(mems), 1), "memory_p95_mib": round(pct(mems, 95), 1), "memory_avg_mib": round(sum(mems) / len(mems), 1),
                      "containers": per_cont})
        totals.update({"usage_cpu_peak_m": usage["cpu_peak_m"], "usage_cpu_p95_m": usage["cpu_p95_m"], "usage_cpu_avg_m": usage["cpu_avg_m"],
                       "usage_memory_peak_mib": usage["memory_peak_mib"], "usage_memory_p95_mib": usage["memory_p95_mib"],
                       "usage_memory_avg_mib": usage["memory_avg_mib"]})
        for cont, d in per_cont.items():
            for k, v in d.items():
                totals["container.%s.%s" % (cont, k)] = v
    elif not any(i.get("metricsAPI") for i in invs):
        usage["note"] = "no cAdvisor reading, and the cluster has no metrics API (metrics-server), so usage wasn't measured"
    elif not running(peak):
        usage["note"] = "no SetDrift pods ran, so there was nothing to sample"
    else:
        usage["note"] = "the metrics API answered no samples for SetDrift's pods"

    arch = peak["nodeArch"][0]
    imgs = {}
    for image, ref in sorted(images_of(invs).items()):
        if os.environ.get("FOOTPRINT_NO_REGISTRY"):
            imgs[image] = {"readable": False, "reason": "registry reads off (FOOTPRINT_NO_REGISTRY)"}
        else:
            imgs[image] = image_size(ref, arch)
        imgs[image]["ref"] = ref
    readable = [v["bytes"] for v in imgs.values() if v.get("readable")]
    registry_off = bool(os.environ.get("FOOTPRINT_NO_REGISTRY"))

    totals.update({
        "job_runs": len(runs),
        # Jobs no CronJob made, like a Helm hook at install, upgrade or uninstall
        "install_job_runs": len(runs) - len(cron_runs),
        # over at least an hour, so a CronJob's first run in a short test doesn't read as a high rate
        "cronjob_runs_per_hour": round(len(cron_runs) / max(hours, 1.0), 2),
        "job_seconds_max": round(max(durations), 1) if durations else 0,
        "job_pod_failures": len([p for p in job_pods if p["phase"] == "Failed" or any((c.get("exitCode") or 0) != 0 for c in p["containers"])]),
        "oom_killed": len(ooms),
        "images": len(imgs),
    })
    # the images' total only when every image's size was read, so an image that couldn't be read leaves it unmeasured, never small
    if imgs and len(readable) == len(imgs):
        totals["images_total_mib"] = round(sum(readable) / 1048576, 1)
    # restarts during the run: each container's count less what it showed in the first inventory that has its pod,
    # when that inventory is the run's first and so came before it; a pod with no uid can't be shown to be older, so all its restarts count
    first, most = {}, {}
    for n, inv in enumerate(invs):
        for p in inv["pods"]:
            for c in p["containers"] + p["initContainers"]:
                key = (p.get("uid") or "%s/%s" % (p["namespace"], p["name"]), c["name"])
                first.setdefault(key, c["restarts"] if n == 0 and p.get("uid") else 0)
                most[key] = max(most.get(key, 0), c["restarts"])
    totals["restarts"] = sum(max(most[k] - first[k], 0) for k in most)
    over_kept = [r for i in invs for r in retained(i) if max(r["jobs"], r["pods"]) > r["keeps"]]
    left = lines_of(os.path.join(fp, "leftovers.jsonl"))
    # only once a leftovers check ran, so a run with none has nothing measured, never 0 left
    if left:
        totals["leftovers"] = sum(len(r.get("objects") or []) for r in left)
    rc = rbac_counts(peak["rbac"])
    # a wildcard or write any inventory showed, not only the peak's, so each one that counts is named
    every = [rbac_counts(i["rbac"]) for i in invs]
    for k in ("wildcards", "writes", "allowed_writes"):
        rc[k] = sorted({x for c in every for x in c[k]})
    unknown = sorted({u for i in invs for u in i.get("egressUnknown", [])})
    secrets = peak["secrets"]

    doc = {
        "version": 2,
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
        "by_inventory": [dict(inv_names(i), label=i["label"]) for i in invs],
        "workloads": {"pods": running(peak), "finished_pods": [p for p in peak["pods"] if p not in running(peak)], "controllers": peak["workloads"],
                      "cronjobs": peak["cronjobs"], "jobs": sorted(runs, key=lambda j: j["start"]), "job_pods": job_pods},
        "oom_killed": sorted(ooms),
        "containers_ran": ran,
        "secrets_unreadable": sorted({n for i in invs for n in i.get("secretsUnreadable", [])}),
        # every read that failed or came back empty where no cluster's is, by inventory, every watch that failed and a sampler that stopped early:
        # what they'd have measured wasn't, so each fails the check
        "unreadable": sorted({"%s inventory: %s" % (i["label"], u) for i in invs for u in i.get("unreadable", [])} |
                             {line.strip() for name in ("watch-errors.txt", "sampler-stopped.txt", "failed.txt") for line in text_lines(os.path.join(fp, name))} |
                             peaks_unread(peaks, invs) | unread),
        "registry_off": registry_off,
        "cronjob_history": {"over_limits": over_kept, "most": max([r for i in invs for r in retained(i)], key=lambda r: max(r["jobs"], r["pods"]), default=None)},
        # each leftovers check: when it ran, which namespaces had just been uninstalled, what it found, and the cloud resources the run's sweeps own
        "leftovers": {"checked": bool(left), "checks": left,
                      "cloud_noted": {"resources": sorted({r for i in invs for r in i["cloudResources"]}), "disks": sorted({d for i in invs for d in i["cloudDisks"]})}},
        "usage": usage,
        "peaks": peaks,
        "throttling": peak.get("throttling") or {},
        "images": imgs,
        "images_skipped": sorted(k for k, v in imgs.items() if not v.get("readable")),
        "rbac": dict(peak["rbac"], resources=rc["resources"], custom_groups=rc["custom"], wildcards=rc["wildcards"],
                     read_wildcards=rc["read_wildcards"], write_verbs=rc["writes"], allowed_writes=rc["allowed_writes"], rules_detail=rc["detail"],
                     aggregated=sorted({r["name"] for i in invs for r in roles_of(i) if r.get("aggregated")}),
                     unresolved=sorted({u for i in invs for u in i["rbac"].get("unresolved", [])}),
                     baseline=sorted({b for i in invs for b in i["rbac"].get("baseline", [])})),
        "objects": {k: ({"count": secrets["count"], "names": secrets["names"], "types": secrets["types"]} if k == "secrets" else peak[k])
                    for k in ("serviceAccounts", "crds", "webhooks", "admissionPolicies", "admissionPolicyBindings",
                              "networkPolicies", "pvcs", "secrets", "configMaps", "services", "priorityClasses", "leases")},
        "kube_api": {"measured": False,
                     "reason": "the agent and gatekeeper don't count their own API requests in metrics or logs; see the backlog item for a counting transport"},
        "egress": {"config": sorted({e for i in invs for e in i["egressConfig"]}), "unknown_flags": unknown,
                   "open_pods": sorted({o for i in invs for o in i.get("egressOpenPods", [])}),
                   "networkPolicy": [r for n in peak["networkPolicies"] for r in n["egress"]]},
        "cloud_resources": {"resources": sorted({r for i in invs for r in i["cloudResources"]}), "disks": sorted({d for i in invs for d in i["cloudDisks"]})},
        "left_after_run": {"label": last["label"], "pods": len(running(last)),
                           "objects": len(last["pods"]) + len(last["serviceAccounts"]) + len(last["rbac"]["clusterRoles"]) + len(last["rbac"]["roles"]) +
                           len(last["rbac"]["clusterRoleBindings"]) + len(last["rbac"]["roleBindings"]) + len(last["configMaps"]) + last["secrets"]["count"] +
                           len(last["networkPolicies"]) + len(last["pvcs"]) + len(last["crds"]) + len(last["priorityClasses"]),
                           "namespaces": last["namespaces_present"]},
    }
    with open(out, "w") as f:
        json.dump(doc, f, indent=1, sort_keys=True)


# every item a budget may name; container.<name>.<item> lines are checked by CONTAINER_ITEM
TOTAL_KEYS = (
    "pods", "finished_pods", "containers", "init_containers", "sidecars", "workloads", "cronjobs", "job_runs", "install_job_runs",
    "cronjob_runs_per_hour", "job_seconds_max", "job_pod_failures", "oom_killed", "requests_cpu_m", "requests_memory_mib", "limits_cpu_m",
    "limits_memory_mib", "containers_without_memory_limit", "containers_without_cpu_limit", "restarts", "images", "images_total_mib",
    "cluster_roles", "roles", "bindings",
    "rbac_rules", "rbac_resources", "rbac_custom_groups", "rbac_wildcards", "rbac_read_wildcards", "rbac_write_verbs", "rbac_aggregated",
    "rbac_unresolved", "service_accounts", "crds", "webhooks", "admission_policies", "admission_policy_bindings", "network_policies",
    "egress_open_peers", "egress_open_pods", "pvcs", "pvc_storage_mib",
    "secrets", "helm_release_secrets", "secrets_unreadable", "configmaps", "services", "priority_classes", "egress_endpoints", "egress_unknown_flags",
    "cloud_resources", "cloud_disks", "cpu_throttled_pct_max", "jobs_retained_max", "leftovers",
    "usage_cpu_peak_m", "usage_cpu_p95_m", "usage_cpu_avg_m", "usage_memory_peak_mib", "usage_memory_p95_mib", "usage_memory_avg_mib",
)
CONTAINER_ITEM = re.compile(r"^container\.[a-z0-9]([a-z0-9-]*[a-z0-9])?\.((requests|limits)_(cpu_m|memory_mib)|usage_(cpu_(peak|p99|p95|p90|p50)_m|memory_(peak|p99|p95|p90|p50)_mib))$")
# the items every budget must set, its base section, so a budget can't pass a run by leaving one out
CORE_KEYS = ("pods", "containers", "requests_cpu_m", "requests_memory_mib", "limits_memory_mib", "containers_without_memory_limit",
             "containers_without_cpu_limit", "images_total_mib",
             "cluster_roles", "roles", "bindings", "rbac_rules", "rbac_wildcards", "rbac_write_verbs", "service_accounts", "network_policies",
             "egress_open_peers", "pvcs", "secrets", "configmaps", "services", "crds", "webhooks", "admission_policies", "cloud_resources",
             "oom_killed", "leftovers", "usage_memory_peak_mib")
# the counts a budget can allow objects in by name, with allow <item>: <glob> ...
ALLOWABLE = ("cluster_roles", "roles", "bindings", "admission_policies", "admission_policy_bindings", "cronjobs", "service_accounts",
             "network_policies", "install_job_runs", "rbac_rules")


class BudgetError(Exception):
    pass


def known_item(k):
    return k in TOTAL_KEYS or bool(CONTAINER_ITEM.match(k))


def budget_of(path):
    """takes the budget file and gives back its limits, each cloud's own limits and the names it allows, read without a YAML library:
    item: number lines, allow <item>: <glob> <glob> lines, and kind:, eks:, aks: or gke: opening an indented block of that cloud's item: number lines"""
    limits, clouds, allow = {}, {c: {} for c in CLOUDS}, {}
    section = None
    seen_sections = set()
    with open(path) as f:
        for n, raw in enumerate(f, 1):
            line = raw.split("#", 1)[0].rstrip()
            if not line.strip():
                continue
            indented = line[0] in " \t"
            line = line.strip()
            m = re.match(r"^([a-z]+):$", line)
            if m and not indented:
                if m.group(1) not in CLOUDS:
                    raise BudgetError("%s line %d: %s isn't a cloud, only %s" % (path, n, m.group(1), ", ".join(CLOUDS)))
                if m.group(1) in seen_sections:
                    raise BudgetError("%s line %d: a second %s: block" % (path, n, m.group(1)))
                seen_sections.add(m.group(1))
                section = m.group(1)
                continue
            if not indented:
                section = None
            m = re.match(r"^allow ([a-z_]+):\s*(\S.*)$", line)
            if m and section is None:
                if m.group(1) not in ALLOWABLE:
                    raise BudgetError("%s line %d: %s can't be allowed by name, only %s" % (path, n, m.group(1), ", ".join(ALLOWABLE)))
                if m.group(1) in allow:
                    raise BudgetError("%s line %d: a second allow %s: line" % (path, n, m.group(1)))
                allow[m.group(1)] = m.group(2).split()
                continue
            m = re.match(r"^([a-z0-9_.-]+):\s*([0-9]+(?:\.[0-9]+)?)$", line)
            if not m:
                raise BudgetError("%s line %d isn't 'item: number': %s" % (path, n, line))
            if not known_item(m.group(1)):
                raise BudgetError("%s line %d: %s isn't an item footprint.py measures" % (path, n, m.group(1)))
            into = clouds[section] if section else limits
            if m.group(1) in into:
                raise BudgetError("%s line %d: %s is set twice%s" % (path, n, m.group(1), " in the %s: block" % section if section else ""))
            into[m.group(1)] = float(m.group(2))
    missing = [k for k in CORE_KEYS if k not in limits]
    if missing:
        raise BudgetError("%s sets no %s; every budget sets each of %s" % (path, ", ".join(missing), ", ".join(CORE_KEYS)))
    return limits, clouds, allow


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


def allowed_totals(doc, allow):
    """takes footprint.json and the names the budget allows, and gives back the totals with allowed objects left out, and what was left out"""
    totals = dict(doc["totals"])
    if not allow:
        return totals, []

    def ok(item, name):
        base = name.rsplit("/", 1)[-1]
        return any(fnmatch.fnmatchcase(base, g) or fnmatchcase_full(name, g) for g in allow.get(item, []))

    left_out = set()
    for item in ALLOWABLE:
        if item not in allow:
            continue
        if item == "install_job_runs":
            hits = [j["name"] for j in doc["workloads"]["jobs"] if not j.get("cronjob") and ok(item, j["name"])]
            totals[item] = totals.get(item, 0) - len(hits)
            left_out |= {"%s %s" % (item, h) for h in hits}
            continue
        best = 0
        for inv in doc.get("by_inventory", []):
            if item == "rbac_rules":
                hits = [r for r in inv["role_rules"] if ok("rbac_rules", r)]
                v = sum(inv["role_rules"].values()) - sum(inv["role_rules"][r] for r in hits)
            else:
                names = inv["names"].get(item, [])
                hits = [x for x in names if ok(item, x)]
                v = len(names) - len(hits)
            left_out |= {"%s %s" % (item, h) for h in hits}
            best = max(best, v)
        totals[item] = best
    return totals, sorted(left_out)


def fnmatchcase_full(name, glob):
    return "/" in glob and fnmatch.fnmatchcase(name, glob)


# the items the report's short table shows, with their labels
TABLE = [
    ("pods", "Pods"), ("containers", "Containers"), ("init_containers", "Init containers"), ("sidecars", "Native sidecars"), ("cronjobs", "CronJobs"),
    ("cronjob_runs_per_hour", "CronJob runs an hour"), ("install_job_runs", "Other Job runs"), ("job_seconds_max", "Longest Job (s)"),
    ("finished_pods", "Finished pods"), ("restarts", "Restarts"), ("oom_killed", "OOMKilled containers"),
    ("requests_cpu_m", "CPU requested (m)"), ("requests_memory_mib", "Memory requested (MiB)"), ("limits_memory_mib", "Memory limit (MiB)"),
    ("containers_without_memory_limit", "Containers with no memory limit"), ("containers_without_cpu_limit", "Containers with no CPU limit"),
    ("usage_cpu_peak_m", "CPU used, peak (m)"), ("usage_cpu_p95_m", "CPU used, p95 (m)"), ("usage_cpu_avg_m", "CPU used, average (m)"),
    ("usage_memory_peak_mib", "Memory used, peak (MiB)"), ("usage_memory_p95_mib", "Memory used, p95 (MiB)"), ("usage_memory_avg_mib", "Memory used, average (MiB)"),
    ("cpu_throttled_pct_max", "CPU throttled, most of any container (%)"), ("images_total_mib", "Images, compressed (MiB)"),
    ("cluster_roles", "ClusterRoles"), ("bindings", "Bindings"), ("rbac_rules", "RBAC rules"), ("rbac_resources", "Built-in resources named in RBAC"),
    ("rbac_custom_groups", "Custom resource groups named in RBAC"), ("rbac_wildcards", "RBAC wildcards"), ("rbac_write_verbs", "RBAC write verbs"),
    ("service_accounts", "ServiceAccounts"), ("network_policies", "NetworkPolicies"), ("egress_open_peers", "Egress open to anywhere"),
    ("egress_open_pods", "Pods with egress not limited"), ("egress_endpoints", "Egress endpoints"), ("pvc_storage_mib", "Volume storage (MiB)"),
    ("secrets", "Secrets"), ("helm_release_secrets", "Helm release Secrets"), ("configmaps", "ConfigMaps"), ("crds", "CRDs"), ("webhooks", "Webhooks"),
    ("admission_policies", "Admission policies"), ("cloud_resources", "Cloud resources"), ("cloud_disks", "Cloud disks for claims"),
    ("jobs_retained_max", "Most Jobs or pods a CronJob kept"), ("leftovers", "Left after uninstall"),
]


def fmt(v):
    if v is None:
        return "-"
    return ("%d" % v) if float(v) == int(v) else ("%.1f" % v)


def may_be_missing(item, doc):
    """tells if a budget item outside CORE_KEYS can have nothing measured in a run: usage only when the run read no usage at all, as on a
    cluster with no metrics API and no cAdvisor reading, which fails the run when SetDrift ran, see peaks_unread; a run that read usage and
    has no total for an item, as CPU with no rate between two readings, measured less and fails, so an unmeasured item never passes;
    and throttling, which only a container with a CPU limit has; a core item with nothing measured always fails, or warns as a usage item does off kind"""
    if usage_item(item):
        return not (doc.get("usage") or {}).get("measured")
    return item.startswith("container.") or item == "cpu_throttled_pct_max"


def why_unmeasured(item, doc):
    """takes a budget item with nothing measured and the footprint, and gives back why, for the report"""
    if item == "leftovers":
        return "; no leftovers check ran, footprint.sh leftovers runs after an uninstall"
    if item == "images_total_mib":
        return "; the size of %s couldn't be read" % (", ".join(doc.get("images_skipped") or []) or "any image, none ran")
    if usage_item(item):
        u = doc.get("usage") or {}
        if u.get("measured"):
            return "; usage was read from %s, but no reading gave this item, as CPU with no rate between two readings of a container" % u.get("source", "the cluster")
        return "; " + (u.get("note") or "no sample of it")
    return ""


def usage_item(item):
    return item.startswith("usage_") or ".usage_" in item


def check(fp_path, budget_path, root, report, diff_out):
    """takes footprint.json and the budget, prints and writes the report table, writes the diff with the last run, and exits 3 on a breach"""
    doc = load(fp_path)
    try:
        base, clouds, allow = budget_of(budget_path)
    except (BudgetError, OSError) as e:
        sys.stderr.write("footprint: the budget can't be used: %s\n" % e)
        return 4
    cloud = doc.get("cloud") or ""
    own = clouds.get(cloud, {})
    limits = dict(base, **own)
    totals, left_out = allowed_totals(doc, allow)
    over, near, unmeasured, missing = [], [], [], []
    ran = set(doc.get("containers_ran") or [])
    for item, limit in sorted(limits.items()):
        cont = item.split(".")[1] if item.startswith("container.") else None
        if cont is not None and cont not in ran:
            over.append("%s names a container that never ran; the containers that ran are %s" % (item, ", ".join(sorted(ran)) or "none"))
            continue
        if item not in totals:
            soft = usage_item(item) and cloud != "kind" and item not in own
            if cont is not None and not soft:
                over.append("%s has a budget and its container ran, but nothing measured it" % item)
            elif soft and (item in CORE_KEYS or not may_be_missing(item, doc)):
                # a core usage item off kind, or one a run that read usage has no total for, where usage isn't calibrated: a warning, as its breach would be
                near.append("%s has a budget but nothing measured it%s, not yet calibrated on %s so only a warning" % (item, why_unmeasured(item, doc), cloud or "this cloud"))
            elif item == "images_total_mib" and doc.get("registry_off"):
                # the registry reads turned off by hand, FOOTPRINT_NO_REGISTRY, as the unit test does: named, never set by a run
                unmeasured.append(item + " (registry reads off)")
            elif item in CORE_KEYS or not may_be_missing(item, doc):
                missing.append(item)
            else:
                unmeasured.append(item)
            continue
        v = totals[item]
        # usage is a breach only where it was calibrated: on kind, or on a cloud whose own block sets it
        soft = usage_item(item) and cloud != "kind" and item not in own
        if v > limit:
            msg = "%s is %s, over its budget of %s" % (item, fmt(v), fmt(limit))
            if soft:
                near.append(msg + ", not yet calibrated on %s so only a warning" % (cloud or "this cloud"))
            else:
                over.append(msg)
        # a container's request or limit is a setting, which sits at its budget by design, so only what's measured warns near its budget
        elif limit > 0 and v >= 0.8 * limit and not re.match(r"^container\.[^.]+\.(requests|limits)_", item):
            near.append("%s is %s, %d%% of its budget of %s" % (item, fmt(v), round(100 * v / limit), fmt(limit)))
    for item in missing:
        over.append("%s has a budget but nothing measured it%s" % (item, why_unmeasured(item, doc)))
    # a run where no SetDrift pod ran in any inventory measured nothing of SetDrift, whatever its zeros say
    if not totals.get("pods"):
        over.append("no SetDrift pod was running in any inventory (%s), so nothing of SetDrift was measured" % ", ".join(doc.get("inventories") or []))
    # a read that failed, a watch that failed or a sampler that stopped early: what it would have measured wasn't
    if doc.get("unreadable"):
        over.append("couldn't read, so these weren't measured: " + "; ".join(doc["unreadable"]))
    peaks = doc.get("peaks") or {}
    # every gap in the cAdvisor reads under the coverage bound, named with its times: failed reads, gone nodes, stalls and each container's unmeasured reads
    for w, f in sorted((peaks.get("failed_reads") or {}).items()):
        near.append("%s at %s after %d retries in all, so no usage total is given then" % (w, f["at"], peaks.get("retries", 0)))
    for g in peaks.get("gone_nodes") or []:
        near.append("node %s was gone at %s, and its pods %s ended, so their containers ended at their last reading" % (g["node"], g["at"], ", ".join(g["pods"])))
    for st in peaks.get("stalls") or []:
        near.append("the cAdvisor reads were more than %d times the %ss interval apart from %s, so the time between was unmeasured" % (
            STALL_INTERVALS, peaks.get("interval_seconds"), st))
    for c, g in sorted((peaks.get("coverage") or {}).items()):
        if g["measured"] < g["reads"]:
            near.append("%s (%s) was measured at %d of %d reads, %s%%, unmeasured at %s, at most %d s in a row" % (
                c, g["kind"], g["measured"], g["reads"], g["measured_pct"], g["unmeasured"] or "reads a stall missed", g["longest_unmeasured_s"]))
    # each time a total left out, as a container's first read before its CPU has a rate, or its reads after its last refresh, named by container
    for unit, label in (("cpu", "CPU"), ("memory", "memory")):
        for c, e in sorted(((peaks.get("left_out") or {}).get(unit) or {}).items()):
            near.append("the %s total leaves out %d of %d reads, where %s had no %s measure, at %s" % (label, e["reads"], peaks.get("reads", 0), c, label, e["at"]))
    # sizing: each container's peak at or below 80% of its limit, from cAdvisor's peaks, and its request at or above its median use
    sizing = []
    for key, e in sorted((peaks.get("containers") or {}).items()):
        for unit, pc, peak, lim in (("CPU", e.get("cpu_pct_of_limit"), (e.get("cpu_m") or {}).get("max"), e["limits"]["cpu_m"]),
                                    ("memory", e.get("memory_pct_of_limit"), e.get("memory_peak_mib"), e["limits"]["memory_mib"])):
            if pc is not None and pc > 80:
                sizing.append("%s's %s peak of %s is %d%% of its limit of %s, over 80%%" % (key, unit, fmt(peak), pc, fmt(lim)))
    for u in peaks.get("unsampled") or []:
        if not u.endswith("(long-running)"):
            why = (peaks.get("unsampled_why") or {}).get(u)
            sizing.append("%s ran with no cAdvisor reading, %s, so its peak is unknown" % (u, why or "it ended between reads"))
    for key, e in sorted((peaks.get("containers") or {}).items()):
        if e.get("cpu_from_start"):
            sizing.append("%s's CPU is its average since it started for %d instance(s) with one cAdvisor refresh, not a peak" % (key, e["cpu_from_start"]))
    conts = sorted({k.split(".")[1] for k in totals if k.startswith("container.")})
    for c in conts:
        for unit, suffix in (("cpu", "m"), ("memory", "mib")):
            u = "cpu_m" if unit == "cpu" else "memory_mib"
            p50 = totals.get("container.%s.usage_%s_p50_%s" % (c, unit, suffix))
            req = totals.get("container.%s.requests_%s" % (c, u), 0)
            if p50 is not None and req < p50:
                sizing.append("%s's %s request of %s is under its median use of %s" % (c, unit, fmt(req), fmt(p50)))
    if peaks and not peaks.get("measured") and (doc.get("usage") or {}).get("source") == "metrics-api":
        sizing.append("usage is the metrics API's windowed average, not a peak, so it can't show a container near its limit")
    # a warning on every cloud until load tests at the platforms' limits set the requests and limits; a near-empty cluster can't size them alone
    for s in sizing:
        near.append("sizing: %s, until load tests size the chart's requests and limits only a warning" % s)
    # these fail the run whatever the budget says, each with what caused it
    if doc.get("oom_killed"):
        over.append("a SetDrift container was OOMKilled: " + ", ".join(doc["oom_killed"]))
    for r in (doc.get("cronjob_history") or {}).get("over_limits", []):
        over.append("CronJob %s kept %d Jobs and %d pods at %s, past the %d its history limits keep" % (r["cronjob"], r["jobs"], r["pods"], r["inventory"], r["keeps"]))
    for chk in (doc.get("leftovers") or {}).get("checks", []):
        if chk.get("objects"):
            where = "in %s after its uninstall" % chk["scope"] if chk.get("stage") == "namespace" else "on the cluster after uninstalling %s" % chk["scope"]
            over.append("left %s (%s): %s" % (where, chk["label"], ", ".join(chk["objects"])))
    if totals.get("cloud_resources", 0) > 0:
        over.append("SetDrift made cloud resources: " + ", ".join(doc["cloud_resources"]["resources"]))
    if totals.get("secrets_unreadable", 0) > 0:
        over.append("the Secrets of %s couldn't be listed, so they weren't counted" % ", ".join(doc.get("secrets_unreadable") or ["an inventory"]))
    if totals.get("egress_open_pods", 0) > 0:
        over.append("a SetDrift pod's egress isn't limited: " + "; ".join(doc["egress"].get("open_pods") or ["an inventory without the egress check"]))
    if totals.get("rbac_wildcards", 0) > 0:
        over.append("SetDrift's RBAC holds a wildcard: " + ", ".join(doc["rbac"]["wildcards"]))
    if totals.get("rbac_aggregated", 0) > 0:
        over.append("SetDrift is bound to an aggregated ClusterRole, whose rules grow with any ClusterRole its selector matches: " + ", ".join(doc["rbac"].get("aggregated", [])))
    if totals.get("rbac_unresolved", 0) > 0:
        over.append("a SetDrift binding names a role that can't be read: " + ", ".join(doc["rbac"].get("unresolved", [])))
    if totals.get("egress_open_peers", 0) > 0:
        over.append("a NetworkPolicy lets SetDrift reach anywhere: " + "; ".join(
            "to %s on %s" % (",".join(r["to"]), ",".join(r["ports"])) for r in doc["egress"]["networkPolicy"] if r.get("open")))
    if totals.get("rbac_write_verbs", 0) > 0:
        over.append("SetDrift's RBAC can write: " + ", ".join(doc["rbac"]["write_verbs"]))

    prev_path = previous_of(doc, fp_path, root)
    prev = load(prev_path)["totals"] if prev_path else {}
    changes = {k: [prev.get(k), v] for k, v in sorted(doc["totals"].items()) if prev_path and prev.get(k) != v}
    with open(diff_out, "w") as f:
        json.dump({"previous": prev_path, "changes": changes}, f, indent=1, sort_keys=True)

    lines = ["## SetDrift footprint on %s" % (cloud or "the cluster"), "",
             "Measured at %s over %.1f hours in %s." % (doc["measured_at"], doc["hours"], ", ".join(doc["namespaces"]) or "no namespace"), ""]
    lines += ["| Item | This run | Budget | Last run |", "|---|---|---|---|"]
    for key, label in TABLE:
        if key in totals or key in limits:
            lines.append("| %s | %s | %s | %s |" % (label, fmt(totals.get(key)), fmt(limits.get(key)), fmt(prev.get(key)) if prev_path else "-"))
    for c in conts:
        for item, label in (("requests_cpu_m", "CPU requested (m)"), ("requests_memory_mib", "memory requested (MiB)"), ("limits_memory_mib", "memory limit (MiB)"),
                            ("usage_cpu_peak_m", "CPU used, peak (m)"), ("usage_memory_peak_mib", "memory used, peak (MiB)"), ("usage_memory_p50_mib", "memory used, median (MiB)")):
            key = "container.%s.%s" % (c, item)
            if key in totals or key in limits:
                lines.append("| %s, %s | %s | %s | %s |" % (c, label, fmt(totals.get(key)), fmt(limits.get(key)), fmt(prev.get(key)) if prev_path else "-"))
    lines.append("")
    if peaks.get("containers"):
        lines += ["### Peaks per container on %s, from the kubelet's cAdvisor" % (cloud or "the cluster"), "",
                  "Read every %ss, %d reads, %d of %d pod lists and node reads failed after %d retries. CPU is the rate between two readings, "
                  "or, marked avg, the average since the container started. Memory is the working set, "
                  "container_memory_working_set_bytes, which leaves out page cache, and its peak is the most any read saw." % (
                      peaks.get("interval_seconds"), peaks.get("reads", 0), peaks.get("read_failures", 0), peaks.get("calls", 0), peaks.get("retries", 0)), "",
                  "| Container | Kind | CPU p50 / p90 / p95 / p99 / max (m) | CPU limit (m) | CPU % of limit | Memory p50 / p90 / p95 / p99 / max (MiB) "
                  "| Memory peak, working set (MiB) | Memory limit (MiB) | Memory % of limit |",
                  "|---|---|---|---|---|---|---|---|---|"]
        def five(st):
            return " / ".join(fmt(st[k]) for k in ("p50", "p90", "p95", "p99", "max")) if st else "-"
        for key, e in sorted(peaks["containers"].items()):
            lines.append("| %s | %s | %s | %s | %s | %s | %s | %s | %s |" % (
                key, e["kind"], five(e.get("cpu_m")) + (" (avg)" if e.get("cpu_from_start") else ""), fmt(e["limits"]["cpu_m"]) if e["limits"]["cpu_m"] else "none",
                "%d%%" % e["cpu_pct_of_limit"] if e.get("cpu_pct_of_limit") is not None else "-", five(e.get("memory_mib")),
                fmt(e["memory_peak_mib"]), fmt(e["limits"]["memory_mib"]) if e["limits"]["memory_mib"] else "none",
                "%d%%" % e["memory_pct_of_limit"] if e.get("memory_pct_of_limit") is not None else "-"))
        lines.append("")
    for o in over:
        lines.append("- OVER BUDGET: " + o)
    for n in near:
        lines.append("- WARNING: " + n)
    if left_out:
        lines.append("- Allowed by name in the budget, not counted: " + ", ".join(left_out))
    if doc["rbac"].get("allowed_writes"):
        lines.append("- The role syncer's allowed writes: " + ", ".join(doc["rbac"]["allowed_writes"]))
    if doc["egress"].get("unknown_flags"):
        lines.append("- WARNING: flags that look like an address SetDrift sends to, not in footprint.py's EGRESS_FLAGS: " + ", ".join(doc["egress"]["unknown_flags"]))
    if prev_path:
        grew = ["%s %s to %s" % (k, fmt(a), fmt(b)) for k, (a, b) in changes.items() if a is not None and b is not None and b > a]
        lines.append("- Grew since the last %s run: %s" % (doc.get("run_kind") or cloud, ", ".join(grew) if grew else "none of it"))
    else:
        lines.append("- No earlier %s footprint to compare with" % (doc.get("run_kind") or cloud or "kept"))
    if not doc["usage"]["measured"]:
        lines.append("- Usage not measured: " + doc["usage"].get("note", ""))
    for image in doc["images_skipped"]:
        lines.append("- Image size not read for %s: %s" % (image, doc["images"][image].get("reason")))
    lo = doc.get("leftovers") or {}
    if lo.get("checked"):
        if not totals.get("leftovers"):
            lines.append("- Nothing of SetDrift's left after %s" % ", ".join("uninstalling %s" % c["scope"] for c in lo["checks"]))
        cn = lo.get("cloud_noted") or {}
        if cn.get("resources") or cn.get("disks"):
            lines.append("- Cloud resources the run made, for its sweeps to delete: " + ", ".join(cn.get("resources", []) + ["disk for " + d for d in cn.get("disks", [])]))
    else:
        lines.append("- No leftovers check ran; footprint.sh leftovers runs after an uninstall")
    if doc["left_after_run"]["objects"]:
        lines.append("- Left on the cluster at the end (%s): %d objects" % (doc["left_after_run"]["label"], doc["left_after_run"]["objects"]))
    lines.append("- Kube API requests not measured: " + doc["kube_api"]["reason"])
    if unmeasured:
        lines.append("- Budget items with nothing measured this run: " + ", ".join(unmeasured))
    text = "\n".join(lines) + "\n"
    with open(report, "a") as f:
        f.write("\n" + text)
    sys.stderr.write(text)
    return 3 if over else 0


# the lists the cluster stage reads whole, and those of them no cluster has empty: its namespaces and the system bindings Kubernetes makes
LEFTOVER_LISTS = ("all-namespaces", "all-rolebindings", "all-clusterrolebindings", "all-persistentvolumes")
LEFTOVER_NEVER_EMPTY = ("all-namespaces", "all-rolebindings", "all-clusterrolebindings")


def leftovers(raw, label, scope_arg, run_ns_arg, out):
    """takes the raw lists of the whole cluster after an uninstall and adds a record of what of SetDrift's is still there to leftovers.jsonl:
    anything of SetDrift's in an uninstalled namespace, anywhere a Helm release there made, bound to a ServiceAccount there or claimed from there,
    and, once every run namespace is gone, anything anywhere with SetDrift's labels or name"""
    scope = [n for n in scope_arg.split(",") if n]
    run_ns = [n for n in run_ns_arg.split(",") if n]
    present = {meta(n).get("name") for n in items(raw, "all-namespaces")}
    everything_gone = not any(n in present for n in run_ns)
    found = set()
    # what was on the cluster before the install, by UID, isn't a leftover of it; with no record of that, nothing is left out
    try:
        with open(os.path.join(os.path.dirname(out) or ".", "baseline-uids.txt")) as f:
            before = {line.strip() for line in f if line.strip()}
    except OSError:
        before = set()

    def ours(o):
        m = meta(o)
        if m.get("uid") and m["uid"] in before:
            return False
        ns = m.get("namespace")
        name = m.get("name", "")
        if o.get("kind") == "Namespace" and name in scope:
            return True
        if ns in scope and (ns, name) in {(n, "default") for n in scope} | {(n, "kube-root-ca.crt") for n in scope}:
            return False
        # a binding to a group every ServiceAccount is in isn't SetDrift's leftover, the cluster's own system:discovery is one
        labelled = is_setdrift(o, scope, set(), broad=False)
        if setdrift_subject(o, scope, set(), broad=False):
            return True
        claim = ((o.get("spec") or {}).get("claimRef") or {})
        if claim.get("namespace") in scope:
            return True
        if (m.get("annotations") or {}).get("meta.helm.sh/release-namespace") in scope:
            return True
        if ns in scope and (labelled or name.startswith("sh.helm.release.v1.")):
            return True
        return labelled and everything_gone

    for name in sorted(os.listdir(raw)):
        if name.startswith("all-") and name.endswith(".json"):
            for o in items(raw, name[:-5]):
                if name == "all-namespaces.json":
                    o = dict(o, kind="Namespace")
                if ours(o):
                    found.add("%s %s" % (o.get("kind") or name[4:-5], qname(o)))
    labelled = set()
    try:
        with open(os.path.join(raw, "secrets-labeled.txt")) as f:
            labelled = {tuple(line.split()[:2]) for line in f if len(line.split()) >= 2}
    except OSError:
        pass
    try:
        with open(os.path.join(raw, "secrets.txt")) as f:
            for line in f:
                cols = line.split()
                if len(cols) < 2:
                    continue
                ns, name = cols[0], cols[1]
                o = {"metadata": {"namespace": ns, "name": name}}
                if (ns, name) in labelled:
                    o["metadata"]["labels"] = {"app.kubernetes.io/part-of": "setdrift"}
                if ours(o):
                    found.add("Secret %s/%s" % (ns, name))
    except OSError:
        pass
    # whatever couldn't be read, a kind, a namespace's Secrets or discovery, or a list that came back empty where no cluster's is: unknown, so a leftover
    found |= {"unreadable %s" % u for u in unreadable_of(raw, LEFTOVER_LISTS, LEFTOVER_NEVER_EMPTY)}
    with open(out, "a") as f:
        f.write(json.dumps({"label": label, "at": int(time.time()), "scope": ",".join(scope), "stage": "cluster", "every_run_namespace_gone": everything_gone,
                            "objects": sorted(found)}, sort_keys=True) + "\n")
    sys.stderr.write("footprint: %s\n" % ("left after uninstalling %s: %s" % (",".join(scope), ", ".join(sorted(found))) if found else
                                          "nothing of SetDrift's left after uninstalling " + ",".join(scope)))


# what a test makes in a release namespace itself, the only objects an uninstall may leave there: the namespace's default ServiceAccount
# and CA ConfigMap, the enrollment Secret the test creates, and Events
NS_OWN = (("ServiceAccount", "default"), ("ConfigMap", "kube-root-ca.crt"), ("Secret", "setdrift-agent-enrollment"))


def ns_leftovers(objects, label, scope_arg, out):
    """takes the lines footprint.sh listed in the uninstalled namespaces, <kind> <namespace> <name> or UNREADABLE <kind> <namespace>,
    and prints how many are leftovers; with an out file other than -, adds a record of them to leftovers.jsonl"""
    scope = [n for n in scope_arg.split(",") if n]
    found = set()
    seen_sa = set()
    if not scope:
        found.add("unreadable, no namespace named to check")
    with open(objects) as f:
        for line in f:
            cols = line.split()
            if not cols:
                continue
            if cols[0] == "UNREADABLE" or len(cols) < 3:
                found.add("unreadable " + " ".join(cols[1:]))
                if len(cols) >= 3 and cols[1] == "ServiceAccount":
                    seen_sa.add(cols[2])
                continue
            kind, ns, name = cols[0], cols[1], cols[2]
            if (kind, name) == ("ServiceAccount", "default"):
                seen_sa.add(ns)
            if kind == "Event" or (kind, name) in NS_OWN:
                continue
            found.add("%s %s/%s" % (kind, ns, name))
    # every namespace has its default ServiceAccount until it's deleted, so a namespace listed without one wasn't read, or was gone already
    for ns in scope:
        if ns not in seen_sa:
            found.add("unreadable %s, no default ServiceAccount listed, so nothing in it was read" % ns)
    if out != "-":
        with open(out, "a") as f:
            f.write(json.dumps({"label": label, "at": int(time.time()), "scope": ",".join(scope), "stage": "namespace",
                                "objects": sorted(found)}, sort_keys=True) + "\n")
        sys.stderr.write("footprint: %s\n" % ("left in %s after the uninstall: %s" % (",".join(scope), ", ".join(sorted(found))) if found else
                                              "nothing left in %s after the uninstall" % ",".join(scope)))
    print(len(found))


def started_at(pid, tries=2, pause=0.5):
    """takes a pid and gives back when that process started, as ps gives it, or None when no such process runs, or ps can't say;
    a ps that fails or answers nothing is asked once more first, as one fork that failed under load or a ps that timed out says
    nothing of the process, so one bad call doesn't read as the owner gone; still nothing after that is taken as gone, failing closed"""
    import subprocess
    for n in range(tries):
        if n:
            time.sleep(pause)
        try:
            r = subprocess.run(["ps", "-o", "lstart=", "-p", str(pid)], capture_output=True, text=True, timeout=10)
        except (OSError, subprocess.SubprocessError):
            continue
        if r.stdout.strip():
            return r.stdout.strip()
    return None


def owner_alive(pid, start):
    """takes a pid and when it started and succeeds while that process, not another given its pid later, still runs;
    the kernel saying no such pid is final, a ps that can't say is asked again, see started_at, and an answer still unknown is gone"""
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        pass
    return started_at(pid) == start


def supervise(args):
    """leads a session and process group of its own and runs args, footprint.sh sample, in it; however the sampler ends, its own exit,
    a crash, a KILL, or a TERM, INT or HUP sent here, everything left in the group, its watches and their calls, is stopped with it:
    TERM, up to 3 seconds, then KILL, which ends this process too; the handler only notes the signal, the stopping is done here
    --pidfile <file> writes this process's pid there before the sampler starts, so the pid is on disk however the begin that started it ends;
    --owner <pid> <file> stops it all once the run with that pid ends, as a run killed before its cleanup leaves it, and says so in <file>"""
    import signal
    import subprocess
    pidfile, owner, owner_note = None, None, None
    while args and args[0] in ("--pidfile", "--owner"):
        if args[0] == "--pidfile" and len(args) > 1:
            pidfile, args = args[1], args[2:]
        elif args[0] == "--owner" and len(args) > 2 and args[1].isdigit() and int(args[1]) > 1:
            owner, owner_note, args = int(args[1]), args[2], args[3:]
        else:
            sys.stderr.write("usage: footprint.py supervise [--pidfile <file>] [--owner <pid> <file>] <command> ...\n")
            return 2
    os.setsid()
    pg = os.getpgid(0)
    if pidfile:
        tmp = "%s.%d" % (pidfile, os.getpid())
        with open(tmp, "w") as f:
            f.write("%d\n" % os.getpid())
        os.rename(tmp, pidfile)
    # the owner's start time, so a pid the system gives another process once the run is gone doesn't keep the sampler going
    start = started_at(owner) if owner else None
    asked = []

    def note(*_):
        if not asked:
            asked.append(time.time())
            try:
                os.killpg(pg, signal.SIGTERM)
            except OSError:
                pass

    for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(sig, note)
    child = subprocess.Popen(args)
    checked = 0.0
    while child.poll() is None and not (asked and time.time() - asked[0] >= 3):
        if owner and not asked and time.time() - checked >= 2:
            checked = time.time()
            if not start or not owner_alive(owner, start):
                try:
                    with open(owner_note, "a") as f:
                        f.write("the sampler, stopped at %d when the run that began it, pid %d, had ended without stopping it\n" % (time.time(), owner))
                except OSError:
                    pass
                note()
        time.sleep(0.2)
    # the sampler is gone, or was asked to go 3 seconds ago: the rest of the group goes now, its TERM first so a watch can end cleanly
    for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(sig, signal.SIG_IGN)
    try:
        os.killpg(pg, signal.SIGTERM)
    except OSError:
        pass
    time.sleep(0.5)
    os.killpg(pg, signal.SIGKILL)
    return 1


def main(argv):
    cmd = argv[1] if len(argv) > 1 else ""
    if cmd == "supervise" and len(argv) > 2:
        return supervise(argv[2:])
    if cmd == "reduce" and len(argv) == 6:
        reduce(*argv[2:])
        return 0
    if cmd == "aggregate" and len(argv) == 4:
        aggregate(*argv[2:])
        return 0
    if cmd == "leftovers" and len(argv) == 7:
        leftovers(*argv[2:])
        return 0
    if cmd == "ns-leftovers" and len(argv) == 6:
        ns_leftovers(*argv[2:])
        return 0
    if cmd == "check" and len(argv) == 7:
        return check(*argv[2:])
    sys.stderr.write("usage: footprint.py reduce <raw> <label> <namespaces> <out> | aggregate <dir> <out> | check <footprint.json> <budget> <history> <report> <diff>\n")
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
