// tests the tally of the article 2 harness on fixture JSON in testdata, shaped like an AKS Automatic cluster with a surge node

package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestMeasure checks the customer nodes are those with a placeholder pod, and each column sums the right pods
func TestMeasure(t *testing.T) {
	rows, err := measureFiles("testdata/nodes.json", "testdata/pods.json", "a2-placeholder")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("got %d rows, want 4", len(rows))
	}
	wantOrder := []string{"aks-article2-a", "aks-article2-b", "aks-article2-c", "aks-system-surge-x"}
	for i, r := range rows {
		if r.Name != wantOrder[i] {
			t.Errorf("row %d is %s, want %s", i, r.Name, wantOrder[i])
		}
	}
	a, b, c, surge := rows[0], rows[1], rows[2], rows[3]
	if a.Class != "customer" || surge.Class != "other" {
		t.Errorf("classes %s and %s, want customer and other", a.Class, surge.Class)
	}
	if surge.Pool != "system-surge" || a.Instance != "Standard_D2as_v7" || a.OS != "Ubuntu 24.04.3 LTS" {
		t.Errorf("node details not read: pool %q instance %q os %q", surge.Pool, a.Instance, a.OS)
	}
	// 8148440Ki is 7957 MiB and 6044632Ki is 5902 MiB, so 2055 MiB and 70m are reserved
	if a.Capacity != (res{2000, 7957}) || a.Reserved != (res{70, 2055}) || surge.Reserved.CPU != 100 {
		t.Errorf("capacity %v reserved %v surge reserved %v", a.Capacity, a.Reserved, surge.Reserved)
	}
	if a.DaemonSets != (res{150, 192}) || a.DaemonSetPods != 1 || surge.DaemonSets != (res{150, 192}) {
		t.Errorf("daemonsets %v (%d) surge %v", a.DaemonSets, a.DaemonSetPods, surge.DaemonSets)
	}
	// the sidecar adds to the container, the regular init container with the sidecar is larger in CPU, then the overhead is added
	if a.Platform != (res{530, 125}) {
		t.Errorf("platform on a is %v, want {530 125}", a.Platform)
	}
	if a.Placeholder != (res{1000, 4096}) || b.Harness != (res{250, 512}) || b.Platform != (res{}) {
		t.Errorf("placeholder %v harness %v platform on b %v", a.Placeholder, b.Harness, b.Platform)
	}
	// the Succeeded Job pod on c holds nothing, and the pending pod is on no node
	if c.Platform != (res{}) || c.AllPods != 2 {
		t.Errorf("c platform %v with %d pods, want none and 2", c.Platform, c.AllPods)
	}
	if surge.Platform != (res{200, 256}) {
		t.Errorf("surge platform %v", surge.Platform)
	}
}

// TestMeasurePreempted checks a node of the customer pool whose placeholder a platform pod preempted still counts as a customer node
// the surge node is in another pool and stays other
func TestMeasurePreempted(t *testing.T) {
	var nl struct{ Items []node }
	var pl struct{ Items []pod }
	if err := readJSON("testdata/nodes.json", &nl); err != nil {
		t.Fatal(err)
	}
	if err := readJSON("testdata/pods.json", &pl); err != nil {
		t.Fatal(err)
	}
	// dropping the placeholder pods of node c, as istiod preempting them did on AKS Standard
	kept := pl.Items[:0]
	for _, p := range pl.Items {
		if p.Metadata.Namespace == "a2-placeholder" && p.Spec.NodeName == "aks-article2-c" {
			continue
		}
		kept = append(kept, p)
	}
	rows := measure(nl.Items, kept, "a2-placeholder")
	classes := map[string]string{}
	for _, r := range rows {
		classes[r.Name] = r.Class
	}
	if classes["aks-article2-c"] != "customer" || classes["aks-system-surge-x"] != "other" {
		t.Errorf("c is %s and the surge node %s, want customer and other", classes["aks-article2-c"], classes["aks-system-surge-x"])
	}
}

// TestPrintNodes checks the totals count only the 3 customer nodes and leave the placeholder out of the shares
func TestPrintNodes(t *testing.T) {
	rows, err := measureFiles("testdata/nodes.json", "testdata/pods.json", "a2-placeholder")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printNodes(&out, rows)
	for _, want := range []string{
		"customer nodes: 3, capacity 6000m CPU, 23871 MiB",
		"reserved by the node:      210m (3.5%) CPU, 6165 MiB (25.8%)",
		"DaemonSet requests:        450m (7.5%) CPU, 576 MiB (2.4%)",
		"other platform requests:   530m (8.8%) CPU, 125 MiB (0.5%)",
		"placeholder, subtracted:   3000m CPU, 12288 MiB",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
}

// TestDiff checks platform objects are counted by kind and the added objects are split into the platform's and the rest
func TestDiff(t *testing.T) {
	d, err := diffFiles("testdata/export-a.json", "testdata/export-b.json")
	if err != nil {
		t.Fatal(err)
	}
	if d.KindsA["DaemonSet"] != 1 || d.KindsB["DaemonSet"] != 2 || d.KindsA["ConfigMap"] != 1 || d.KindsB["ConfigMap"] != 0 {
		t.Errorf("kinds A %v B %v", d.KindsA, d.KindsB)
	}
	if len(d.Added) != 3 || len(d.Removed) != 1 || d.Removed[0].Key != "ConfigMap/kube-system/old-config" {
		t.Fatalf("added %v removed %v", d.Added, d.Removed)
	}
	var out bytes.Buffer
	printDiff(&out, d)
	s := out.String()
	platform, rest := s[strings.Index(s, "added by the platform"):strings.Index(s, "added, not")], s[strings.Index(s, "added, not"):strings.Index(s, "\nremoved")]
	if !strings.Contains(platform, "aks  DaemonSet/kube-system/ama-logs") || strings.Contains(platform, "aws-load-balancer-controller") {
		t.Errorf("platform section wrong:\n%s", platform)
	}
	if !strings.Contains(rest, "kube-system/aws-load-balancer-controller  Deployment/kube-system/aws-load-balancer-controller") || !strings.Contains(rest, "Namespace//a2-identity") {
		t.Errorf("installed-by-you section wrong:\n%s", rest)
	}
	// A has 4 platform objects and B 4, a DaemonSet added and a ConfigMap gone
	if !strings.Contains(s, "\ntotal ") || strings.Join(strings.Fields(s[strings.Index(s, "\ntotal "):strings.Index(s, "\n\nadded")]), " ") != "total 4 4 +0" {
		t.Errorf("total line wrong:\n%s", s)
	}
}

// TestAdmission checks what the platform set shows and what every API server fills in doesnt
func TestAdmission(t *testing.T) {
	var out bytes.Buffer
	if err := admissionFiles(&out, "testdata/sent.json", "testdata/live.json", "testdata/pod.json"); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{
		"Deployment/no-requests: 8 changed",
		`spec.template.spec.containers[0].resources.requests.cpu: null -> "500m"`,
		`spec.template.spec.containers[0].resources.limits.memory: null -> "2Gi"`,
		"spec.template.spec.affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[0].weight: null -> 100",
		`pod.metadata.annotations.autopilot.gke.io/resource-adjustment: null -> "{}"`,
		`pod.spec.containers[0].resources.requests.memory: null -> "2Gi"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	for _, not := range []string{"imagePullPolicy", "uid", "progressDeadlineSeconds", "pod-template-hash", "nodeName", "tolerations", "status", "revision", "dnsPolicy"} {
		if strings.Contains(s, not) {
			t.Errorf("%s should be ignored:\n%s", not, s)
		}
	}
}

// TestIsIgnored checks a leading dot matches a field at any depth and a plain path matches only from the top
func TestIsIgnored(t *testing.T) {
	for path, want := range map[string]bool{
		"spec.template.spec.containers[0].imagePullPolicy":             true,
		"spec.template.spec.containers[0].livenessProbe.periodSeconds": true,
		"spec.nodeName":                                           true,
		"spec.template.spec.dnsPolicy":                            true,
		"spec.selector.matchLabels.app":                           false,
		"spec.template.spec.containers[0].resources.requests.cpu": false,
		"metadata.labels.kubernetes.azure.com/x":                  false,
	} {
		if got := isIgnored(path); got != want {
			t.Errorf("isIgnored(%q) = %v, want %v", path, got, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
