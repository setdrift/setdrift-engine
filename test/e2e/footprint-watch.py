# measures what SetDrift costs a cluster and finds what its CronJobs leave behind, used by footprint-watch.sh
#
#   sample CONTEXT SAMPLES            adds one sample, SetDrift's pods and what every pod of their namespaces uses
#   watch CONTEXT SAMPLES SECONDS     samples every SECONDS until killed
#   report CONTEXT SAMPLES OUT        writes OUT, footprint.json, prints its table, exits 1 when a SetDrift container has no requests
#                                     or memory limit, went over a limit, or was never measured
#   leftovers OBJECTS PREFIX|- [NS...]  prints what CronJobs left in OBJECTS, a kubectl get of cronjobs,jobs,pods,configmaps,
#                                     PREFIX and NS name the run's namespaces, LEFTOVERS_GONE=1 says SetDrift is uninstalled
#
# usage comes from the metrics API, else the kubelet's own stats, so a cluster without metrics-server is measured too
import datetime, json, os, re, statistics, subprocess, sys, time

CRON_ANNOTATION = "batch.kubernetes.io/cronjob-scheduled-timestamp"
# how long past its TTL a finished Job may stay, the TTL controller and the garbage collector take a moment
GRACE = 300


def setdrift(meta, spec):
    """is this object SetDrift's, by the chart's labels or the image it runs, never by its namespace"""
    labels = meta.get("labels") or {}
    name = labels.get("app.kubernetes.io/name", "")
    if re.match(r"setdrift-(agent|gatekeeper)($|-)", name) or labels.get("app.kubernetes.io/part-of") == "setdrift":
        return True
    if labels.get("helm.sh/chart", "").startswith("setdrift-agent-"):
        return True
    containers = (spec.get("containers") or []) + (spec.get("initContainers") or [])
    return any(c.get("image", "").startswith("ghcr.io/setdrift/") for c in containers)


def template(obj):
    """the Pod template of a workload, a CronJob's is under its Job template"""
    spec = obj.get("spec") or {}
    if obj.get("kind") == "CronJob":
        spec = (spec.get("jobTemplate") or {}).get("spec") or {}
    t = spec.get("template") or {}
    return t.get("metadata") or {}, t.get("spec") or {}


def quantity(q):
    """a Kubernetes quantity as a number, cores or bytes, None when unset"""
    if q is None:
        return None
    m = re.fullmatch(r"([0-9.]+(?:e[0-9]+)?)([numkKMGTPE]i?)?", str(q))
    if not m:
        raise ValueError("not a quantity: %r" % q)
    scale = {None: 1, "n": 1e-9, "u": 1e-6, "m": 1e-3, "k": 1e3, "K": 1e3, "M": 1e6, "G": 1e9, "T": 1e12,
             "Ki": 2**10, "Mi": 2**20, "Gi": 2**30, "Ti": 2**40}
    return float(m.group(1)) * scale[m.group(2)]


def kubectl(context, *args):
    out = subprocess.run(["kubectl", "--context", context, "--request-timeout=60s", *args],
                         capture_output=True, text=True, stdin=subprocess.DEVNULL, check=True).stdout
    return json.loads(out)


def usage(context, namespace, nodes, summaries):
    """(pod, container) to (cores, bytes) for every pod of the namespace, and where it was read"""
    try:
        got = kubectl(context, "get", "--raw", "/apis/metrics.k8s.io/v1beta1/namespaces/%s/pods" % namespace)
        out = {(p["metadata"]["name"], c["name"]): (quantity(c["usage"]["cpu"]), quantity(c["usage"]["memory"]))
               for p in got["items"] for c in p["containers"]}
        if out:
            return out, "metrics-server"
    except (subprocess.CalledProcessError, ValueError, KeyError):
        pass
    out = {}
    for node in nodes:
        if node not in summaries:
            try:
                summaries[node] = kubectl(context, "get", "--raw", "/api/v1/nodes/%s/proxy/stats/summary" % node)
            except (subprocess.CalledProcessError, ValueError):
                summaries[node] = {}
        for p in summaries[node].get("pods") or []:
            if p["podRef"]["namespace"] != namespace:
                continue
            for c in p.get("containers") or []:
                cpu, mem = (c.get("cpu") or {}).get("usageNanoCores"), (c.get("memory") or {}).get("workingSetBytes")
                if cpu is not None and mem is not None:
                    out[(p["podRef"]["name"], c["name"])] = (cpu * 1e-9, float(mem))
    return out, "kubelet"


def sample(context, path):
    pods = kubectl(context, "get", "pods", "-A", "-o", "json")["items"]
    ours = [p for p in pods if setdrift(p["metadata"], p["spec"])]
    spaces = sorted({p["metadata"]["namespace"] for p in ours})
    record = {"pods": ours, "usage": [], "count": {}, "sources": []}
    summaries = {}
    for ns in spaces:
        inside = [p for p in pods if p["metadata"]["namespace"] == ns and (p.get("status") or {}).get("phase") == "Running"]
        used, source = usage(context, ns, sorted({p["spec"].get("nodeName") for p in inside if p["spec"].get("nodeName")}), summaries)
        record["usage"] += [[ns, pod, container, cpu, mem] for (pod, container), (cpu, mem) in used.items()]
        record["count"][ns] = len(inside)
        record["sources"].append(source)
    # one write, so a watch killed mid-sample never leaves half a line for the report to read as data
    with open(path, "a") as f:
        f.write(json.dumps(record) + "\n")


def watch(context, path, every):
    parent = os.getppid()
    # a run that dies takes its watch with it
    while os.getppid() == parent:
        try:
            sample(context, path)
        except (subprocess.CalledProcessError, ValueError, OSError) as e:
            print("footprint: a sample failed: %s" % e, file=sys.stderr)
        time.sleep(every)


def workload(pod):
    """the name of what runs the pod, the same across its restarts, rollouts and schedules"""
    meta = pod["metadata"]
    owners = meta.get("ownerReferences") or []
    if not owners:
        return meta["name"]
    name, kind = owners[0]["name"], owners[0]["kind"]
    if kind == "ReplicaSet":
        h = (meta.get("labels") or {}).get("pod-template-hash", "")
        return name.removesuffix("-" + h) if h else name
    if kind == "Job":
        return re.sub(r"-(\d{8,}|[a-z0-9]{5})$", "", name)
    return name


def report(context, samples_path, out_path):
    samples = []
    with open(samples_path) as f:
        for line in f:
            try:
                samples.append(json.loads(line))
            except ValueError:
                pass
    rows, problems, pods_seen = {}, [], {}

    def row(ns, name, c, init, job):
        r = rows.setdefault((ns, name, c["name"]), {"namespace": ns, "workload": name, "container": c["name"], "init": init,
                                                     "job": job, "cpu": [], "memory": [], "imageBytes": None, "oomKilled": False})
        res = c.get("resources") or {}
        r["image"], r["requests"], r["limits"] = c.get("image"), res.get("requests") or {}, res.get("limits") or {}
        return r

    for s in samples:
        names = {}
        for p in s["pods"]:
            ns, pod = p["metadata"]["namespace"], p["metadata"]["name"]
            job = any(o["kind"] == "Job" for o in p["metadata"].get("ownerReferences") or [])
            name = names[(ns, pod)] = workload(p)
            pods_seen[(ns, pod)] = p
            status = p.get("status") or {}
            statuses = {c["name"]: c for c in (status.get("containerStatuses") or []) + (status.get("initContainerStatuses") or [])}
            for key, init in (("containers", False), ("initContainers", True)):
                for c in p["spec"].get(key) or []:
                    r = row(ns, name, c, init, job)
                    st = statuses.get(c["name"]) or {}
                    r["imageID"] = st.get("imageID", r.get("imageID", ""))
                    r["statusImage"] = st.get("image", r.get("statusImage", ""))
                    r["node"] = p["spec"].get("nodeName")
                    if any((st.get(k) or {}).get("terminated", {}).get("reason") == "OOMKilled" for k in ("state", "lastState")):
                        r["oomKilled"] = True
        for ns, pod, container, cpu, mem in s["usage"]:
            r = rows.get((ns, names.get((ns, pod)), container))
            if r:
                r["cpu"].append(cpu)
                r["memory"].append(mem)

    # what a workload declares counts even when none of its pods ran at a sample, like a CronJob's
    workloads = kubectl(context, "get", "deployments,statefulsets,daemonsets,cronjobs", "-A", "-o", "json")["items"]
    for w in workloads:
        meta, spec = template(w)
        ns, name = w["metadata"]["namespace"], w["metadata"]["name"]
        if not (setdrift(w["metadata"], spec) or setdrift(meta, spec)):
            continue
        for key, init in (("containers", False), ("initContainers", True)):
            for c in spec.get(key) or []:
                if (ns, name, c["name"]) not in rows:
                    row(ns, name, c, init, w.get("kind") == "CronJob")

    nodes = {n["metadata"]["name"]: (n.get("status") or {}).get("images") or [] for n in kubectl(context, "get", "nodes", "-o", "json")["items"]}
    for r in rows.values():
        digest = r.get("imageID", "").rsplit("@", 1)[-1]
        wanted = {r.get("image"), r.get("statusImage"), r.get("imageID")}
        for images in [nodes.get(r.get("node"), [])] + list(nodes.values()):
            found = [i["sizeBytes"] for i in images if any(n in wanted or (digest.startswith("sha256:") and n.endswith("@" + digest)) for n in i.get("names") or [])]
            if found:
                r["imageBytes"] = found[0]
                break

    def stats(values):
        return {"median": statistics.median(values), "peak": max(values)} if values else None

    out = []
    for key in sorted(rows):
        r = rows[key]
        who = "%s/%s container %s" % key
        for kind, field, res in (("request", "requests", "cpu"), ("request", "requests", "memory"), ("limit", "limits", "cpu"), ("limit", "limits", "memory")):
            if quantity(r[field].get(res)) is None:
                problems.append("%s has no %s %s" % (who, res, kind))
        cpu, mem = stats(r["cpu"]), stats(r["memory"])
        for res, got in (("cpu", cpu), ("memory", mem)):
            limit = quantity(r["limits"].get(res))
            # CPU is throttled at its limit, so a sample a little over it is only the sampling's window
            if got and limit is not None and got["peak"] > limit * (1.1 if res == "cpu" else 1):
                problems.append("%s used %s %.6g, over its limit %s" % (who, res, got["peak"], r["limits"][res]))
        if r["oomKilled"]:
            problems.append("%s was OOMKilled" % who)
        # a Job's container may start and end between two samples, one that keeps running has to be measured
        if not mem and not r["init"] and not r["job"]:
            problems.append("%s was never measured, no usage came from metrics-server or the kubelet" % who)
        out.append({"namespace": key[0], "workload": key[1], "container": key[2], "init": r["init"], "image": r["image"],
                    "imageBytes": r["imageBytes"], "requests": r["requests"], "limits": r["limits"],
                    "cpuCores": cpu, "memoryBytes": mem, "samples": len(r["memory"])})
    if not pods_seen:
        problems.append("no SetDrift pod was found in any sample, so nothing was measured")

    totals = {}
    for ns in sorted({ns for ns, _ in pods_seen}):
        cpu, mem, count = [], [], []
        for s in samples:
            used = [u for u in s["usage"] if u[0] == ns]
            if used:
                cpu.append(sum(u[3] for u in used))
                mem.append(sum(u[4] for u in used))
            if ns in s["count"]:
                count.append(s["count"][ns])
        totals[ns] = {"cpuCores": stats(cpu), "memoryBytes": stats(mem), "pods": stats(count),
                      "setdriftPods": len({pod for n, pod in pods_seen if n == ns})}
    result = {"samples": len(samples), "sources": sorted({x for s in samples for x in s["sources"]}),
              "containers": out, "namespaces": totals, "problems": problems}
    with open(out_path, "w") as f:
        json.dump(result, f, indent=2)
        f.write("\n")

    def m(v, scale, unit):
        return "-" if v is None else "%.0f%s" % (v * scale, unit)

    def pair(v, scale, unit):
        return "-" if not v else "%s/%s" % (m(v["median"], scale, ""), m(v["peak"], scale, unit))

    table = [["container", "cpu med/peak", "mem med/peak", "requests", "limits", "image"]]
    for c in out:
        table.append(["%s/%s %s" % (c["namespace"], c["workload"], c["container"]),
                      pair(c["cpuCores"], 1000, "m"), pair(c["memoryBytes"], 2**-20, "Mi"),
                      "%s %s" % (c["requests"].get("cpu", "-"), c["requests"].get("memory", "-")),
                      "%s %s" % (c["limits"].get("cpu", "-"), c["limits"].get("memory", "-")),
                      m(c["imageBytes"], 2**-20, "Mi")])
    for ns, t in totals.items():
        table.append(["namespace %s, all %s pods" % (ns, "-" if not t["pods"] else "%g" % t["pods"]["peak"]),
                      pair(t["cpuCores"], 1000, "m"), pair(t["memoryBytes"], 2**-20, "Mi"), "", "", ""])
    widths = [max(len(r[i]) for r in table) for i in range(len(table[0]))]
    for r in table:
        print("    " + "  ".join(v.ljust(w) for v, w in zip(r, widths)).rstrip())
    print("    %d samples from %s" % (len(samples), ", ".join(result["sources"]) or "nothing"))
    for p in problems:
        print("    PROBLEM: " + p)
    return 1 if problems else 0


def age(stamp, now):
    return (now - datetime.datetime.fromisoformat(stamp.replace("Z", "+00:00"))).total_seconds()


def finished(job):
    """('Complete' or 'Failed', when it ended) of a finished Job, else None"""
    for c in (job.get("status") or {}).get("conditions") or []:
        if c.get("type") in ("Complete", "Failed") and c.get("status") == "True":
            return c["type"], c.get("lastTransitionTime")
    return None


def leftovers(objects_path, prefix, namespaces):
    with open(objects_path) as f:
        items = json.load(f)["items"]
    now = datetime.datetime.fromisoformat(os.environ["LEFTOVERS_NOW"]) if os.environ.get("LEFTOVERS_NOW") else datetime.datetime.now(datetime.timezone.utc)
    gone = os.environ.get("LEFTOVERS_GONE") == "1"
    by = {k: {o["metadata"]["uid"]: o for o in items if o["kind"] == k} for k in ("CronJob", "Job", "Pod", "ConfigMap")}
    owners = lambda o, kind: [r["uid"] for r in o["metadata"].get("ownerReferences") or [] if r["kind"] == kind]

    def from_cron(o):
        if o["kind"] == "CronJob":
            return True
        if o["kind"] == "Job":
            return bool(owners(o, "CronJob")) or CRON_ANNOTATION in (o["metadata"].get("annotations") or {})
        jobs = [by["Job"][u] for u in owners(o, "Job") if u in by["Job"]]
        return bool(owners(o, "CronJob")) or any(from_cron(j) for j in jobs)

    def ours(o):
        if o["kind"] == "ConfigMap":
            return setdrift(o["metadata"], {})
        if o["kind"] == "Pod":
            return setdrift(o["metadata"], o["spec"])
        meta, spec = template(o)
        return setdrift(o["metadata"], spec) or setdrift(meta, spec)

    out = set()

    def left(o, why):
        out.add("cronjob-garbage %s %s/%s %s" % (o["kind"], o["metadata"]["namespace"], o["metadata"]["name"], why))

    for o in items:
        ns = o["metadata"].get("namespace", "")
        if ((prefix != "-" and ns.startswith(prefix)) or ns in namespaces) and from_cron(o):
            left(o, "is still in a namespace of the run")
            continue
        if o["kind"] == "CronJob":
            if not ours(o):
                continue
            if gone:
                left(o, "outlived SetDrift's uninstall")
                continue
            spec = o["spec"]
            if spec.get("successfulJobsHistoryLimit") is None or spec.get("failedJobsHistoryLimit") is None:
                left(o, "sets no Job history limit")
            if (spec["jobTemplate"]["spec"]).get("ttlSecondsAfterFinished") is None:
                left(o, "sets no ttlSecondsAfterFinished on its Jobs")
            done = {"Complete": [], "Failed": []}
            for j in by["Job"].values():
                if o["metadata"]["uid"] in owners(j, "CronJob") and finished(j):
                    done[finished(j)[0]].append(j)
            for state, field, default in (("Complete", "successfulJobsHistoryLimit", 3), ("Failed", "failedJobsHistoryLimit", 1)):
                limit = spec.get(field, default)
                if len(done[state]) > limit:
                    left(o, "keeps %d %s Jobs, over its history limit %d" % (len(done[state]), state.lower(), limit))
        elif o["kind"] == "Job":
            if not (ours(o) or any(ours(by["CronJob"][u]) for u in owners(o, "CronJob") if u in by["CronJob"])):
                continue
            ttl, end = o["spec"].get("ttlSecondsAfterFinished"), finished(o)
            if gone:
                left(o, "outlived SetDrift's uninstall")
            elif any(u not in by["CronJob"] for u in owners(o, "CronJob")):
                left(o, "outlived its CronJob")
            elif end and ttl is None:
                left(o, "finished and has no ttlSecondsAfterFinished")
            elif end and end[1] and age(end[1], now) > ttl + GRACE:
                left(o, "is past its ttlSecondsAfterFinished")
        else:
            job_owned = owners(o, "Job") + owners(o, "CronJob")
            mine = ours(o) or any(ours(by["Job"][u]) for u in owners(o, "Job") if u in by["Job"])
            if not mine or (o["kind"] == "ConfigMap" and not job_owned):
                continue
            if gone and (job_owned or o["kind"] == "Pod"):
                left(o, "outlived SetDrift's uninstall")
            elif any(u not in by["Job"] for u in owners(o, "Job")) or any(u not in by["CronJob"] for u in owners(o, "CronJob")):
                left(o, "outlived what made it")
    for line in sorted(out):
        print(line)


if __name__ == "__main__":
    cmd, args = sys.argv[1], sys.argv[2:]
    if cmd == "sample":
        sample(*args)
    elif cmd == "watch":
        watch(args[0], args[1], float(args[2]))
    elif cmd == "report":
        sys.exit(report(*args))
    elif cmd == "leftovers":
        leftovers(args[0], args[1], set(args[2:]))
    else:
        sys.exit("unknown command " + cmd)

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
