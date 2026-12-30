#!/usr/bin/env python3
# prints the 10k sizing mix as one JSON List per line: the CRDs first, then every other object
#
#   mix.py [namespaces]   200 team namespaces by default, 120 monitoring objects and 400 cluster-scoped objects, 10,000 in all
#
# it's a heavy but realistic high-use, multi-team enterprise cluster, every object plain text the way teams, CI and operators write them:
#   - 40 CRDs whose schemas run from 100 kB to about 900 kB, like cert-manager's, Crossplane's or a service mesh's
#   - ConfigMaps from a few kB of settings to 50-300 kB of data files and alert rules, and 100 Grafana dashboards of 10 to 70 kB
#   - CI's annotations and change notes on every object, and the last-applied-configuration of a client-side apply (Argo CD's default),
#     left off objects over 100 kB as kubectl's own annotation limit would
#   - 4,400 Pods, 22 a team: 3 replicas of each Deployment, 2 of each StatefulSet and 2 bare Pods, all Pending on a node pool that doesn't exist,
#     so the agent reads them, the ReplicaSets and the ControllerRevisions beside what the organization owns, as in a real cluster
# the bare Pods have no owner, so they count among the 10,000
import json
import sys

n = int(sys.argv[1]) if len(sys.argv) > 1 else 200
group = "shop.acme.io"
# what each team namespace holds, 47 objects, and one data ConfigMap more in 2 of every 5
per_ns = {"Deployment": 6, "Service": 6, "ConfigMap": 8, "ServiceAccount": 4, "Role": 3, "RoleBinding": 3, "Ingress": 2,
          "HorizontalPodAutoscaler": 2, "PodDisruptionBudget": 3, "NetworkPolicy": 2, "CronJob": 2, "StatefulSet": 1,
          "PersistentVolumeClaim": 1, "ResourceQuota": 1, "Route": 1, "Pod": 2}
assert sum(per_ns.values()) == 47
dashboards, rules = 100, 20
# cluster-scoped, 400 with the namespaces
crd_count = 40
cluster = {"ClusterRole": 75, "ClusterRoleBinding": 74, "PriorityClass": 5, "StorageClass": 5}
words = ("the controller reconciles this field on every change and reports the result in the status, so a value set here is kept until "
         "someone changes it again; leave it empty to take the default the operator documents for the cluster's version").split()


def text(seed, size):
    # plain English of about size bytes, different for each seed
    out, i = [], seed
    while sum(len(w) + 1 for w in out) < size:
        out.append(words[i % len(words)])
        i = i * 7 + 3
    return " ".join(out)


def meta(name, ns=None, team=None):
    m = {"name": name, "labels": {"app.kubernetes.io/part-of": "shop", "app.kubernetes.io/managed-by": "argocd"},
         "annotations": {"argocd.argoproj.io/tracking-id": "shop-%s:%s/%s" % (team or "platform", ns or "", name),
                         "github.com/repository": "acme/shop-%s" % (team or "platform"), "github.com/workflow": "deploy",
                         "github.com/sha": "4b1d9e0a" * 5, "github.com/actor": "deploy-bot"}}
    if team:
        m["labels"]["shop.acme.io/team"] = team
    if ns:
        m["namespace"] = ns
    return m


def settings(app, i):
    # a few kB of plain settings, like a team's application.yaml
    lines = ["server:", "  port: 8080", "  shutdownGrace: 30s", "logging:", "  level: info", "features:"]
    lines += ["  flag-%d-%d: %s" % (i, k, "true" if k % 3 else "false") for k in range(40)]
    lines += ["upstreams:"] + ["  - name: %s-dep-%d\n    url: http://%s-dep-%d:8080\n    timeout: 5s" % (app, k, app, k) for k in range(12)]
    return "\n".join(lines) + "\n"


def data_file(seed, size):
    # a plain CSV of about size bytes, like a seed catalog or a lookup table a team ships in a ConfigMap
    rows, total, i = ["sku,name,region,price,stock"], 0, 0
    while total < size:
        row = "SKU-%06d,%s item %d,us-east-%d,%d.%02d,%d" % (seed * 100000 + i, words[i % len(words)], i, 1 + i % 2, i % 500, i % 100, i % 90)
        rows.append(row)
        total += len(row) + 1
        i += 1
    return "\n".join(rows) + "\n"


def alert_rules(seed, size):
    # plain Prometheus alert rules of about size bytes
    out, total, i = ["groups:"], 0, 0
    while total < size:
        group_rules = ["  - name: shop-%d-%d" % (seed, i), "    rules:", "      - alert: HighErrorRate%d" % i,
                       '        expr: sum(rate(http_requests_total{code=~"5..",namespace="team-%03d"}[5m])) / sum(rate(http_requests_total{namespace="team-%03d"}[5m])) > 0.05'
                       % (i % n, i % n),
                       "        for: 10m", "        labels: {severity: page}", "        annotations: {summary: %s}" % text(seed + i, 120)]
        out += group_rules
        total += sum(len(r) + 1 for r in group_rules)
        i += 1
    return "\n".join(out) + "\n"


def pod_spec(app, ns, sa):
    return {
        "serviceAccountName": sa,
        "nodeSelector": {"shop.acme.io/pool": "reserved"},
        "securityContext": {"runAsNonRoot": True, "seccompProfile": {"type": "RuntimeDefault"}},
        "containers": [
            {"name": "app", "image": "registry.acme.io/shop/%s:1.%d.0" % (app, len(app)),
             "ports": [{"name": "http", "containerPort": 8080}],
             "env": [{"name": "SHOP_ENV", "value": "prod"}, {"name": "SHOP_REGION", "value": "us-east-1"},
                     {"name": "SHOP_NAMESPACE", "valueFrom": {"fieldRef": {"fieldPath": "metadata.namespace"}}}]
                    + [{"name": "SHOP_UPSTREAM_%d" % k, "value": "http://%s-dep-%d.%s.svc.cluster.local:8080" % (app, k, ns)} for k in range(12)],
             "envFrom": [{"configMapRef": {"name": "%s-settings" % app}}],
             "resources": {"requests": {"cpu": "100m", "memory": "128Mi"}, "limits": {"memory": "256Mi"}},
             "readinessProbe": {"httpGet": {"path": "/ready", "port": "http"}, "periodSeconds": 10},
             "livenessProbe": {"httpGet": {"path": "/live", "port": "http"}, "periodSeconds": 20},
             "securityContext": {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True}},
            {"name": "proxy", "image": "registry.acme.io/platform/proxy:2.4.1", "ports": [{"name": "metrics", "containerPort": 9090}],
             "resources": {"requests": {"cpu": "20m", "memory": "32Mi"}, "limits": {"memory": "64Mi"}}},
        ],
    }


def namespaced(t):
    ns = team = "team-%03d" % t
    out = []
    apps = ["web", "cart", "checkout", "search", "catalog", "orders"]
    sas = ["deployer", "web", "worker", "batch"]
    for k, app in enumerate(apps):
        sel = {"app.kubernetes.io/name": app}
        m = meta(app, ns, team)
        # CI's notes on the last few releases, a few kB
        m["annotations"]["shop.acme.io/change-notes"] = text(t * 10 + k, 3000)
        out.append({"apiVersion": "apps/v1", "kind": "Deployment", "metadata": m,
                    "spec": {"replicas": 3, "selector": {"matchLabels": sel},
                             "template": {"metadata": {"labels": sel}, "spec": pod_spec(app, ns, "web")}}})
        out.append({"apiVersion": "v1", "kind": "Service", "metadata": meta(app, ns, team),
                    "spec": {"selector": sel, "ports": [{"name": "http", "port": 80, "targetPort": "http"}]}})
    for i in range(per_ns["ConfigMap"]):
        app = apps[i % len(apps)]
        name = "%s-settings" % app if i < len(apps) else "%s-extra-%d" % (app, i)
        out.append({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta(name, ns, team), "data": {"application.yaml": settings(app, i)}})
    if t % 5 < 2:
        out.append({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("catalog-seed", ns, team),
                    "data": {"catalog.csv": data_file(t, 50000 + (t * 7919) % 250000)}})
    for sa in sas:
        out.append({"apiVersion": "v1", "kind": "ServiceAccount", "metadata": meta(sa, ns, team)})
    for i, verbs in enumerate([["get", "list", "watch"], ["get", "list", "watch", "create", "update", "patch"], ["get"]]):
        out.append({"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": meta("role-%d" % i, ns, team),
                    "rules": [{"apiGroups": ["", "apps"], "resources": ["configmaps", "deployments", "services"], "verbs": verbs}]})
        out.append({"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": meta("role-%d" % i, ns, team),
                    "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "role-%d" % i},
                    "subjects": [{"kind": "ServiceAccount", "name": sas[i], "namespace": ns}]})
    for app in apps[:2]:
        out.append({"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": meta(app, ns, team),
                    "spec": {"rules": [{"host": "%s.%s.shop.acme.io" % (app, ns), "http": {"paths": [
                        {"path": "/", "pathType": "Prefix", "backend": {"service": {"name": app, "port": {"name": "http"}}}}]}}]}})
        out.append({"apiVersion": "autoscaling/v2", "kind": "HorizontalPodAutoscaler", "metadata": meta(app, ns, team),
                    "spec": {"scaleTargetRef": {"apiVersion": "apps/v1", "kind": "Deployment", "name": app}, "minReplicas": 3, "maxReplicas": 10,
                             "metrics": [{"type": "Resource", "resource": {"name": "cpu", "target": {"type": "Utilization", "averageUtilization": 70}}}]}})
    for app in apps[:3]:
        out.append({"apiVersion": "policy/v1", "kind": "PodDisruptionBudget", "metadata": meta(app, ns, team),
                    "spec": {"minAvailable": 1, "selector": {"matchLabels": {"app.kubernetes.io/name": app}}}})
    out.append({"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta("default-deny", ns, team),
                "spec": {"podSelector": {}, "policyTypes": ["Ingress"]}})
    out.append({"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta("allow-ingress", ns, team),
                "spec": {"podSelector": {"matchLabels": {"app.kubernetes.io/name": "web"}}, "policyTypes": ["Ingress"],
                         "ingress": [{"from": [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "ingress-nginx"}}}]}]}})
    for job in ["report", "cleanup"]:
        out.append({"apiVersion": "batch/v1", "kind": "CronJob", "metadata": meta(job, ns, team),
                    "spec": {"schedule": "15 3 * * *", "suspend": True, "jobTemplate": {"spec": {"template": {"spec": dict(
                        pod_spec(job, ns, "batch"), restartPolicy="OnFailure")}}}}})
    sel = {"app.kubernetes.io/name": "cache"}
    out.append({"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": meta("cache", ns, team),
                "spec": {"replicas": 2, "serviceName": "cache", "podManagementPolicy": "Parallel", "selector": {"matchLabels": sel},
                         "template": {"metadata": {"labels": sel}, "spec": pod_spec("cache", ns, "worker")}}})
    # Pods someone made by hand or from a script, with no controller
    for k, job in enumerate(["debug", "migrate"]):
        out.append({"apiVersion": "v1", "kind": "Pod", "metadata": meta("%s-%d" % (job, k), ns, team), "spec": pod_spec(job, ns, "worker")})
    out.append({"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": meta("data", ns, team),
                "spec": {"accessModes": ["ReadWriteOnce"], "resources": {"requests": {"storage": "1Gi"}}}})
    out.append({"apiVersion": "v1", "kind": "ResourceQuota", "metadata": meta("quota", ns, team),
                "spec": {"hard": {"requests.cpu": "20", "requests.memory": "40Gi", "pods": "100"}}})
    out.append({"apiVersion": "%s/v1" % group, "kind": "Route", "metadata": meta("web", ns, team),
                "spec": {"host": "web.%s.shop.acme.io" % ns, "service": "web", "port": 80, "tls": True}})
    return out


def dashboard(i):
    # a Grafana dashboard of 10 to 70 kB, as a dashboards sidecar reads them from labeled ConfigMaps
    size, panels, total = 10000 + (i * 6007) % 60000, [], 0
    while total < size:
        p = len(panels)
        panel = {"id": p, "type": "timeseries", "title": "Requests by code %d" % p, "gridPos": {"h": 8, "w": 12, "x": 12 * (p % 2), "y": 8 * p},
                 "datasource": {"type": "prometheus", "uid": "prometheus"},
                 "targets": [{"expr": 'sum(rate(http_requests_total{namespace="team-%03d"}[5m])) by (code)' % ((i + p) % n), "refId": "A"}],
                 "fieldConfig": {"defaults": {"unit": "reqps", "thresholds": {"mode": "absolute", "steps": [{"color": "green"}, {"color": "red", "value": 80}]}}}}
        panels.append(panel)
        total += len(json.dumps(panel))
    m = meta("dashboard-%03d" % i, "monitoring")
    m["labels"]["grafana_dashboard"] = "1"
    return {"apiVersion": "v1", "kind": "ConfigMap", "metadata": m,
            "data": {"dashboard-%03d.json" % i: json.dumps({"title": "Shop %d" % i, "schemaVersion": 39, "panels": panels})}}


def rules_map(i):
    return {"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("alert-rules-%02d" % i, "monitoring"),
            "data": {"rules.yaml": alert_rules(i, 100000 + (i * 15013) % 200000)}}


def crd_size(i):
    # most CRDs are 100 to 250 kB, 8 are 300 to 600 kB and 2 are about 900 kB, as with the big operators
    if i < 30:
        return 100000 + (i * 5003) % 150000
    if i < 38:
        return 300000 + (i * 37501) % 300000
    return 880000 + i * 500


def crd(i):
    plural = "routes" if i == 0 else "widget%02ds" % i
    kind = "Route" if i == 0 else "Widget%02d" % i
    scope = "Namespaced" if i == 0 else "Cluster"
    props, k, total = {}, 0, 0
    # fields with long descriptions, nested a level, the way generated CRD schemas look
    while total < crd_size(i):
        field = {"type": "object", "description": text(i * 1000 + k, 600), "properties": {
            "name": {"type": "string", "description": text(i * 1000 + k + 1, 200)},
            "value": {"type": "string", "description": text(i * 1000 + k + 2, 200)},
            "enabled": {"type": "boolean", "description": text(i * 1000 + k + 3, 120)}}}
        props["field%04d" % k] = field
        total += len(json.dumps(field)) + 12
        k += 1
    schema = {"type": "object", "properties": {"spec": {"type": "object", "x-kubernetes-preserve-unknown-fields": True, "properties": props}}}
    return {"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": meta("%s.%s" % (plural, group)),
            "spec": {"group": group, "scope": scope, "names": {"plural": plural, "singular": plural[:-1], "kind": kind, "listKind": kind + "List"},
                     "versions": [{"name": "v1", "served": True, "storage": True, "schema": {"openAPIV3Schema": schema}}]}}


def cluster_scoped():
    out = [{"apiVersion": "v1", "kind": "Namespace", "metadata": meta("team-%03d" % t)} for t in range(n)]
    out.append({"apiVersion": "v1", "kind": "Namespace", "metadata": meta("monitoring")})
    for i in range(cluster["ClusterRole"]):
        out.append({"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": meta("shop-role-%03d" % i),
                    "rules": [{"apiGroups": ["", "apps", group], "resources": ["configmaps", "deployments", "routes"], "verbs": ["get", "list", "watch"]}]})
    for i in range(cluster["ClusterRoleBinding"]):
        out.append({"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": meta("shop-role-%03d" % i),
                    "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "shop-role-%03d" % i},
                    "subjects": [{"kind": "Group", "name": "shop-team-%03d" % i, "apiGroup": "rbac.authorization.k8s.io"}]})
    for i in range(cluster["PriorityClass"]):
        out.append({"apiVersion": "scheduling.k8s.io/v1", "kind": "PriorityClass", "metadata": meta("shop-tier-%d" % i), "value": 1000 * (i + 1)})
    for i in range(cluster["StorageClass"]):
        out.append({"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass", "metadata": meta("shop-disk-%d" % i),
                    "provisioner": "rancher.io/local-path", "volumeBindingMode": "WaitForFirstConsumer", "reclaimPolicy": "Delete"})
    return out


def applied(o):
    # the annotation kubectl and Argo CD's client-side apply leave, the object as it was applied
    # kubectl can't apply one over its annotation limit without server-side apply, which leaves none, so those over 100 kB go without
    body = json.dumps(o, sort_keys=True, separators=(",", ":"))
    if len(body) <= 100000:
        o["metadata"]["annotations"]["kubectl.kubernetes.io/last-applied-configuration"] = body
    return o


defs = [crd(i) for i in range(crd_count)]
objects = cluster_scoped() + [dashboard(i) for i in range(dashboards)] + [rules_map(i) for i in range(rules)]
for t in range(n):
    objects += namespaced(t)
objects = [applied(o) for o in objects]
want = 47 * n + sum(1 for t in range(n) if t % 5 < 2) + dashboards + rules + n + 1 + sum(cluster.values()) + crd_count
assert len(defs) + len(objects) == want, (len(defs) + len(objects), want)
print(json.dumps({"apiVersion": "v1", "kind": "List", "items": defs}))
print(json.dumps({"apiVersion": "v1", "kind": "List", "items": objects}))

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
