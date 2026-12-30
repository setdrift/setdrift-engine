#!/usr/bin/env python3
# prints the 10k sizing mix as one JSON List per line: the CRDs first, then every other object
#
#   mix.py [namespaces]   200 team namespaces by default, 47 or 48 objects each, 100 Grafana dashboards and 400 cluster-scoped objects, 10,000 in all
#
# it's an estimate of a high-use, multi-team enterprise cluster, plain objects the way teams and CI write them: CI's annotations on each, the
# last-applied-configuration of a client-side apply (Argo CD's default), and dashboards of 10 to 70 kB of plain JSON, no encoded text
# Deployments and StatefulSets select a node pool that doesn't exist, so their 2,600 Pods stay Pending and the agent reads them, the ReplicaSets
# and the ControllerRevisions beside what the organization owns, as in a real cluster
import json
import sys

n = int(sys.argv[1]) if len(sys.argv) > 1 else 200
group = "shop.acme.io"
# what each team namespace holds, 48 objects, one ConfigMap fewer in every other one
per_ns = {"Deployment": 6, "Service": 6, "ConfigMap": 9, "ServiceAccount": 5, "Role": 3, "RoleBinding": 3, "Ingress": 2,
          "HorizontalPodAutoscaler": 3, "PodDisruptionBudget": 3, "NetworkPolicy": 2, "CronJob": 2, "StatefulSet": 1,
          "PersistentVolumeClaim": 1, "ResourceQuota": 1, "Route": 1}
assert sum(per_ns.values()) == 48
dashboards = 100
# cluster-scoped, 400 with the namespaces and the CRDs
crds = ["routes", "tenants", "quotas", "gateways", "certificates", "policies", "pipelines", "databases", "caches", "queues"]
cluster = {"ClusterRole": 100, "ClusterRoleBinding": 79, "PriorityClass": 5, "StorageClass": 5}


def meta(name, ns=None, team=None, **extra):
    m = {"name": name, "labels": {"app.kubernetes.io/part-of": "shop", "app.kubernetes.io/managed-by": "argocd"},
         "annotations": {"argocd.argoproj.io/tracking-id": "shop-%s:%s/%s" % (team or "platform", ns or "", name),
                         "github.com/repository": "acme/shop-%s" % (team or "platform"), "github.com/workflow": "deploy",
                         "github.com/sha": "4b1d9e0a" * 5, "github.com/actor": "deploy-bot"}}
    if team:
        m["labels"]["shop.acme.io/team"] = team
    if ns:
        m["namespace"] = ns
    m.update(extra)
    return m


def settings(app, i):
    # a few KB of plain settings, like a team's application.yaml
    lines = ["server:", "  port: 8080", "  shutdownGrace: 30s", "logging:", "  level: info", "features:"]
    lines += ["  flag-%d-%d: %s" % (i, k, "true" if k % 3 else "false") for k in range(40)]
    lines += ["upstreams:"] + ["  - name: %s-dep-%d\n    url: http://%s-dep-%d:8080\n    timeout: 5s" % (app, k, app, k) for k in range(12)]
    return "\n".join(lines) + "\n"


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
    ns, team = "team-%03d" % t, "team-%03d" % t
    out = []
    apps = ["web", "cart", "checkout", "search", "catalog", "orders"]
    sas = ["deployer", "web", "worker", "reader", "batch"]
    for app in apps:
        sel = {"app.kubernetes.io/name": app}
        out.append({"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta(app, ns, team),
                    "spec": {"replicas": 2, "selector": {"matchLabels": sel},
                             "template": {"metadata": {"labels": sel}, "spec": pod_spec(app, ns, "web")}}})
        out.append({"apiVersion": "v1", "kind": "Service", "metadata": meta(app, ns, team),
                    "spec": {"selector": sel, "ports": [{"name": "http", "port": 80, "targetPort": "http"}]}})
    for i in range(per_ns["ConfigMap"] - t % 2):
        app = apps[i % len(apps)]
        name = "%s-settings" % app if i < len(apps) else "%s-extra-%d" % (app, i)
        out.append({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta(name, ns, team), "data": {"application.yaml": settings(app, i)}})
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
    for app in apps[:3]:
        out.append({"apiVersion": "autoscaling/v2", "kind": "HorizontalPodAutoscaler", "metadata": meta(app, ns, team),
                    "spec": {"scaleTargetRef": {"apiVersion": "apps/v1", "kind": "Deployment", "name": app}, "minReplicas": 2, "maxReplicas": 10,
                             "metrics": [{"type": "Resource", "resource": {"name": "cpu", "target": {"type": "Utilization", "averageUtilization": 70}}}]}})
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
                "spec": {"replicas": 1, "serviceName": "cache", "selector": {"matchLabels": sel},
                         "template": {"metadata": {"labels": sel}, "spec": pod_spec("cache", ns, "worker")}}})
    out.append({"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": meta("data", ns, team),
                "spec": {"accessModes": ["ReadWriteOnce"], "resources": {"requests": {"storage": "1Gi"}}}})
    out.append({"apiVersion": "v1", "kind": "ResourceQuota", "metadata": meta("quota", ns, team),
                "spec": {"hard": {"requests.cpu": "20", "requests.memory": "40Gi", "pods": "100"}}})
    out.append({"apiVersion": "%s/v1" % group, "kind": "Route", "metadata": meta("web", ns, team),
                "spec": {"host": "web.%s.shop.acme.io" % ns, "service": "web", "port": 80, "tls": True}})
    return out


def dashboard(i):
    # a Grafana dashboard of 10 to 70 kB, as a dashboards sidecar reads them from labeled ConfigMaps
    size, panels = 10000 + (i * 6007) % 60000, []
    while len(json.dumps(panels)) < size:
        p = len(panels)
        panels.append({"id": p, "type": "timeseries", "title": "Requests by code %d" % p, "gridPos": {"h": 8, "w": 12, "x": 12 * (p % 2), "y": 8 * p},
                       "datasource": {"type": "prometheus", "uid": "prometheus"},
                       "targets": [{"expr": 'sum(rate(http_requests_total{namespace="team-%03d"}[5m])) by (code)' % ((i + p) % n), "refId": "A"}],
                       "fieldConfig": {"defaults": {"unit": "reqps", "thresholds": {"mode": "absolute", "steps": [{"color": "green"}, {"color": "red", "value": 80}]}}}})
    m = meta("dashboard-%03d" % i, "monitoring")
    m["labels"]["grafana_dashboard"] = "1"
    return {"apiVersion": "v1", "kind": "ConfigMap", "metadata": m,
            "data": {"dashboard-%03d.json" % i: json.dumps({"title": "Shop %d" % i, "schemaVersion": 39, "panels": panels})}}


def applied(o):
    # the annotation kubectl and Argo CD's client-side apply leave, the object as it was applied
    o["metadata"]["annotations"]["kubectl.kubernetes.io/last-applied-configuration"] = json.dumps(o, sort_keys=True, separators=(",", ":"))
    return o


def crd(plural):
    kind = plural[:-1].capitalize()
    scope = "Namespaced" if plural == "routes" else "Cluster"
    return {"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": meta("%s.%s" % (plural, group)),
            "spec": {"group": group, "scope": scope, "names": {"plural": plural, "singular": plural[:-1], "kind": kind, "listKind": kind + "List"},
                     "versions": [{"name": "v1", "served": True, "storage": True, "schema": {"openAPIV3Schema": {
                         "type": "object", "properties": {"spec": {"type": "object", "x-kubernetes-preserve-unknown-fields": True}}}}}]}}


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


defs = [crd(p) for p in crds]
objects = cluster_scoped() + [dashboard(i) for i in range(dashboards)]
for t in range(n):
    objects += namespaced(t)
objects = [applied(o) for o in objects]
assert len(defs) + len(objects) == 48 * n - n // 2 + dashboards + n + 1 + sum(cluster.values()) + len(crds)
print(json.dumps({"apiVersion": "v1", "kind": "List", "items": defs}))
print(json.dumps({"apiVersion": "v1", "kind": "List", "items": objects}))

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
