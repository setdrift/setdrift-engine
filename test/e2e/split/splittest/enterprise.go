// the "large-enterprise" reference snapshot: one of a large company's platform clusters, generated the same every time, with no cluster needed
//
// per cluster: 100 teams with 2 namespaces each, about 1,000 apps with about 2,500 Pods, a sidecar on 4 of 5, RBAC, a ResourceQuota, a LimitRange and
// NetworkPolicies in every namespace, a large Grafana's dashboards, Velero Schedules with 30 days of Backups, CronJobs, and CI's labels and annotations
// the sizes of the objects are chosen to look like what such a platform holds, they aren't measured from one

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the reference's counts for one cluster, "large-enterprise-2x" and on multiply all but the last two
const (
	teams      = 100
	apps       = 1000
	dashboards = 200
	cronJobs   = 300
	schedules  = 40
	hourly     = 4
	nsPerTeam  = 2
	days       = 30
)

// scaleOf gives how many times the reference a shape's name asks for: large-enterprise is once, large-enterprise-2x twice, up to 4
func scaleOf(shape string) (int, bool) {
	rest, ok := strings.CutPrefix(shape, "large-enterprise")
	switch {
	case !ok:
		return 0, false
	case rest == "":
		return 1, true
	case len(rest) == 3 && rest[0] == '-' && rest[1] >= '1' && rest[1] <= '4' && rest[2] == 'x':
		return int(rest[1] - '0'), true
	}
	return 0, false
}

type obj = map[string]any

func object(apiVersion, kind, namespace, name string, rest obj) obj {
	meta := obj{"name": name, "labels": obj{"app.kubernetes.io/part-of": "shop", "app.kubernetes.io/managed-by": "github-actions"},
		"annotations": obj{"github.com/repository": "acme/" + name, "github.com/workflow": "deploy", "github.com/run-id": "8812734" + fmt.Sprint(len(name)*7919),
			"github.com/sha": strings.Repeat("4b1d9e0a", 5), "github.com/actor": "deploy-bot"}}
	if namespace != "" {
		meta["namespace"] = namespace
	}
	o := obj{"apiVersion": apiVersion, "kind": kind, "metadata": meta}
	for k, v := range rest {
		o[k] = v
	}
	return o
}

func namespaceOf(i, k int) string {
	return fmt.Sprintf("team-%03d-%d", i%(teams*k), (i/(teams*k))%nsPerTeam)
}

// replicasOf gives 2 or 3, about 2,500 Pods over all the apps
func replicasOf(i int) int { return 2 + i%2 }

// dashboard gives back a Grafana dashboard's JSON of about n bytes
func dashboard(i, n, k int) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{"title":"shop %d","schemaVersion":39,"panels":[`, i)
	for p := 0; b.Len() < n; p++ {
		fmt.Fprintf(&b, `{"id":%d,"type":"timeseries","title":"Requests by code %d","gridPos":{"h":8,"w":12,"x":0,"y":%d},"datasource":{"type":"prometheus","uid":"prometheus"},`+
			`"targets":[{"expr":"sum(rate(http_requests_total{namespace=\"%s\"}[5m])) by (code)","legendFormat":"{{code}}","refId":"A"}],`+
			`"fieldConfig":{"defaults":{"unit":"reqps","thresholds":{"mode":"absolute","steps":[{"color":"green","value":null},{"color":"red","value":80}]}},"overrides":[]}},`, p, p, p*8, namespaceOf(i+p, k))
	}
	b.WriteString(`{"id":0}]}`)
	return b.String()
}

// dashboardSize makes 3 of 4 dashboards 20 to 60 kB and the rest 100 to 500 kB
func dashboardSize(i int) int {
	if i%4 == 0 {
		return 100_000 + (i/4%9)*50_000
	}
	return 20_000 + (i%5)*10_000
}

func container(name, image string, env int) obj {
	var vars []any
	for j := range env {
		vars = append(vars, obj{"name": fmt.Sprintf("SHOP_SETTING_%d", j), "value": fmt.Sprintf("shop-api-%d.shop.svc.cluster.local:8080", j)})
	}
	port := 8080
	if name == "proxy" {
		port = 9090
	}
	return obj{"name": name, "image": image, "env": vars, "ports": []any{obj{"containerPort": port, "name": "http-" + name[:min(len(name), 8)]}},
		"resources":       obj{"requests": obj{"cpu": "10m", "memory": "16Mi"}, "limits": obj{"cpu": "200m", "memory": "256Mi"}},
		"readinessProbe":  obj{"httpGet": obj{"path": "/ready", "port": 8080}, "periodSeconds": 10},
		"livenessProbe":   obj{"httpGet": obj{"path": "/healthz", "port": 8080}, "periodSeconds": 20},
		"securityContext": obj{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true, "runAsNonRoot": true, "capabilities": obj{"drop": []any{"ALL"}}},
		"volumeMounts":    []any{obj{"name": "config", "mountPath": "/etc/shop/" + name}}}
}

// largeEnterprise gives the cluster's objects, in an order kubectl can create them in; Pods, ReplicaSets and CronJobs' Jobs come from the cluster itself
func largeEnterprise(k int) []obj {
	var out []obj
	add := func(o ...obj) { out = append(out, o...) }
	for _, kind := range [][2]string{{"Schedule", "schedules"}, {"Backup", "backups"}} {
		add(obj{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": obj{"name": kind[1] + ".velero.io"},
			"spec": obj{"group": "velero.io", "scope": "Namespaced", "names": obj{"kind": kind[0], "plural": kind[1], "singular": strings.ToLower(kind[0])},
				"versions": []any{obj{"name": "v1", "served": true, "storage": true,
					"schema": obj{"openAPIV3Schema": obj{"type": "object", "x-kubernetes-preserve-unknown-fields": true}}}}}})
	}
	add(object("v1", "Namespace", "", "velero", nil), object("v1", "Namespace", "", "monitoring", nil))
	for n := range teams * k * nsPerTeam {
		ns := fmt.Sprintf("team-%03d-%d", n%(teams*k), n/(teams*k))
		add(object("v1", "Namespace", "", ns, nil),
			object("v1", "ResourceQuota", ns, "quota", obj{"spec": obj{"hard": obj{"requests.cpu": "40", "requests.memory": "80Gi", "limits.cpu": "80", "limits.memory": "160Gi", "pods": "200", "services": "50"}}}),
			object("v1", "LimitRange", ns, "limits", obj{"spec": obj{"limits": []any{obj{"type": "Container", "default": obj{"cpu": "500m", "memory": "512Mi"}, "defaultRequest": obj{"cpu": "10m", "memory": "32Mi"}}}}}))
		for _, p := range []struct {
			name string
			spec obj
		}{
			{"default-deny", obj{"podSelector": obj{}, "policyTypes": []any{"Ingress", "Egress"}}},
			{"allow-dns", obj{"podSelector": obj{}, "policyTypes": []any{"Egress"}, "egress": []any{obj{"ports": []any{obj{"port": 53, "protocol": "UDP"}}}}}},
			{"allow-ingress", obj{"podSelector": obj{}, "policyTypes": []any{"Ingress"}, "ingress": []any{obj{"from": []any{obj{"namespaceSelector": obj{"matchLabels": obj{"kubernetes.io/metadata.name": "ingress"}}}}}}}},
			{"allow-team", obj{"podSelector": obj{}, "policyTypes": []any{"Ingress"}, "ingress": []any{obj{"from": []any{obj{"podSelector": obj{}}}}}}},
		} {
			add(object("networking.k8s.io/v1", "NetworkPolicy", ns, p.name, obj{"spec": p.spec}))
		}
		rules := []any{obj{"apiGroups": []any{"", "apps", "batch"}, "resources": []any{"pods", "pods/log", "deployments", "services", "configmaps", "jobs", "cronjobs"}, "verbs": []any{"get", "list", "watch"}}}
		for _, role := range []string{"developer", "operator"} {
			add(object("rbac.authorization.k8s.io/v1", "Role", ns, role, obj{"rules": rules}),
				object("rbac.authorization.k8s.io/v1", "RoleBinding", ns, role, obj{"roleRef": obj{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": role},
					"subjects": []any{obj{"apiGroup": "rbac.authorization.k8s.io", "kind": "Group", "name": "team-" + ns + "-" + role}}}))
		}
	}
	for i := range apps * k {
		ns, name := namespaceOf(i, k), fmt.Sprintf("shop-%04d", i)
		sel := obj{"app.kubernetes.io/name": name}
		containers := []any{container("api", "ghcr.io/acme/"+name+":1.8.2", 25)}
		if i%5 != 0 {
			containers = append(containers, container("proxy", "ghcr.io/acme/proxy:1.4.0", 8))
		}
		add(object("v1", "ServiceAccount", ns, name, nil),
			object("v1", "ConfigMap", ns, name+"-config", obj{"data": obj{"application.yaml": strings.Repeat("server:\n  port: 8080\n  timeout: 30s\nfeatures:\n  checkout: true\n", 50)}}),
			object("apps/v1", "Deployment", ns, name, obj{"spec": obj{"replicas": replicasOf(i), "selector": obj{"matchLabels": sel},
				"template": obj{"metadata": obj{"labels": sel, "annotations": obj{"prometheus.io/scrape": "true"}},
					// no node has the label, so the Pods stay Pending and cost the kind cluster nothing but their objects
					"spec": obj{"serviceAccountName": name, "nodeSelector": obj{"acme.example/pool": "none"}, "containers": containers,
						"volumes": []any{obj{"name": "config", "configMap": obj{"name": name + "-config"}}}}}}}),
			object("v1", "Service", ns, name, obj{"spec": obj{"selector": sel, "ports": []any{obj{"port": 80, "targetPort": 8080}}}}))
		if i%5 < 3 {
			add(object("autoscaling/v2", "HorizontalPodAutoscaler", ns, name, obj{"spec": obj{"minReplicas": replicasOf(i), "maxReplicas": 10,
				"scaleTargetRef": obj{"apiVersion": "apps/v1", "kind": "Deployment", "name": name},
				"metrics":        []any{obj{"type": "Resource", "resource": obj{"name": "cpu", "target": obj{"type": "Utilization", "averageUtilization": 70}}}}}}),
				object("policy/v1", "PodDisruptionBudget", ns, name, obj{"spec": obj{"minAvailable": 1, "selector": obj{"matchLabels": sel}}}))
		}
		if i%5 < 2 {
			add(object("networking.k8s.io/v1", "Ingress", ns, name, obj{"spec": obj{"ingressClassName": "nginx", "rules": []any{obj{"host": name + ".shop.example.com",
				"http": obj{"paths": []any{obj{"path": "/", "pathType": "Prefix", "backend": obj{"service": obj{"name": name, "port": obj{"number": 80}}}}}}}}}}))
		}
	}
	for i := range dashboards * k {
		add(object("v1", "ConfigMap", "monitoring", fmt.Sprintf("dashboard-%03d", i), obj{"data": obj{fmt.Sprintf("dashboard-%03d.json", i): dashboard(i, dashboardSize(i), k)}}))
	}
	for i := range cronJobs * k {
		add(object("batch/v1", "CronJob", namespaceOf(i*3, k), fmt.Sprintf("report-%03d", i), obj{"spec": obj{"schedule": "0 */6 * * *", "suspend": true,
			"successfulJobsHistoryLimit": 3, "failedJobsHistoryLimit": 1,
			"jobTemplate": obj{"spec": obj{"template": obj{"spec": obj{"restartPolicy": "Never", "containers": []any{container("report", "ghcr.io/acme/report:2.1.0", 12)}, "volumes": []any{obj{"name": "config", "emptyDir": obj{}}}}}}}}}))
	}
	for i := range schedules * k {
		name, every, runs := fmt.Sprintf("team-%02d", i), "0 2 * * *", days
		if i < hourly*k {
			every, runs = "0 * * * *", days*24
		}
		spec := obj{"includedNamespaces": []any{namespaceOf(i, k), namespaceOf(i+teams*k, k)}, "snapshotVolumes": true, "ttl": "720h0m0s", "storageLocation": "default"}
		add(object("velero.io/v1", "Schedule", "velero", name, obj{"spec": obj{"schedule": every, "template": spec}}))
		for r := range runs {
			b := object("velero.io/v1", "Backup", "velero", fmt.Sprintf("%s-%04d", name, r), obj{"spec": spec})
			b["metadata"].(obj)["labels"].(obj)["velero.io/schedule-name"] = name
			add(b)
		}
	}
	return out
}

// enterpriseSnapshot is the reference as the collector would hold it, without the CRDs' own objects, which it reads too
func enterpriseSnapshot(k int) *snapshotv1alpha1.Snapshot {
	s := &snapshotv1alpha1.Snapshot{
		Id: uuid.Must(uuid.NewV7()).String(), CapturedAt: timestamppb.Now(),
		Cluster:  &snapshotv1alpha1.Cluster{Name: "acme"},
		Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.0.0-crafted"},
	}
	for _, o := range largeEnterprise(k) {
		meta := o["metadata"].(obj)
		namespace, _ := meta["namespace"].(string)
		b, err := json.Marshal(o)
		if err != nil {
			panic(err)
		}
		s.Resources = append(s.Resources, &snapshotv1alpha1.Resource{ApiVersion: o["apiVersion"].(string), Kind: o["kind"].(string),
			Namespace: namespace, Name: meta["name"].(string), ManifestJson: string(b)})
	}
	return s
}

// manifests prints the reference's objects for kubectl create
func manifests(k int) {
	enc := json.NewEncoder(os.Stdout)
	for _, o := range largeEnterprise(k) {
		if err := enc.Encode(o); err != nil {
			panic(err)
		}
	}
}

// generate writes the reference snapshot to a file, compressed, and prints what it holds
func generate(path string) {
	s := enterpriseSnapshot(1)
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(s)
	if err != nil {
		panic(err)
	}
	z, err := snapshot.Compress(raw)
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile(path, z, 0o600); err != nil {
		panic(err)
	}
	count, size, pods := map[string]int{}, map[string]int{}, 0
	for _, r := range s.Resources {
		count[r.Kind]++
		size[r.Kind] += len(r.ManifestJson)
	}
	for i := range apps {
		pods += replicasOf(i)
	}
	kinds := make([]string, 0, len(count))
	for k := range count {
		kinds = append(kinds, k)
	}
	slices.SortFunc(kinds, func(a, b string) int { return size[b] - size[a] })
	for _, k := range kinds {
		fmt.Printf("%-28s %6d objects %8.2f MiB\n", k, count[k], float64(size[k])/(1<<20))
	}
	fmt.Printf("total %d objects, %d Pods, %.1f MiB raw, %.2f MiB compressed\n", len(s.Resources), pods, float64(len(raw))/(1<<20), float64(len(z))/(1<<20))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
