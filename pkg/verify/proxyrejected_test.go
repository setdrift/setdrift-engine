// tests how verify finds the Pods Azure Workload Identity's webhook refuses for asking for its proxy on the node's network

package verify

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

const (
	// proxyUse is the Pod labels with the label the webhook selects on
	proxyUse = `{azure.workload.identity/use: "true"}`
	// proxyFalse is the Pod annotations asking for the proxy with "false", which still asks for it
	proxyFalse = `{azure.workload.identity/inject-proxy-sidecar: "false"}`
)

// proxyObj gives back an object of the kind, named web in shop, whose Pod has the labels, annotations, hostNetwork and node selector given as YAML flow values
func proxyObj(t *testing.T, kind, labels, anns, hostNet, selector string) *unstructured.Unstructured {
	t.Helper()
	meta := "{labels: " + labels + ", annotations: " + anns + "}"
	spec := "{hostNetwork: " + hostNet + ", nodeSelector: " + selector + ", containers: [{name: web, image: acme/web}]}"
	tmpl := "{metadata: " + meta + ", spec: " + spec + "}"
	apiVersion := map[string]string{"Pod": "v1", "ReplicationController": "v1", "Job": "batch/v1", "CronJob": "batch/v1"}[kind]
	// checking if the kind isnt core or batch, if so its apps
	if apiVersion == "" {
		apiVersion = "apps/v1"
	}
	var s string
	// checking which kind it is, a Pod, a CronJob, or a workload with a template
	switch kind {
	case "Pod":
		s = "metadata: {name: web, namespace: shop, labels: " + labels + ", annotations: " + anns + "}\nspec: " + spec
	case "CronJob":
		s = "metadata: {name: web, namespace: shop}\nspec: {schedule: '0 * * * *', jobTemplate: {spec: {template: " + tmpl + "}}}"
	default:
		s = "metadata: {name: web, namespace: shop}\nspec: {template: " + tmpl + "}"
	}
	o := map[string]any{}
	if err := yaml.Unmarshal([]byte("apiVersion: "+apiVersion+"\nkind: "+kind+"\n"+s), &o); err != nil {
		t.Fatal(err)
	}
	return &unstructured.Unstructured{Object: o}
}

// kinds are the eight kinds with a Pod spec
var kinds = []string{"Pod", "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job", "ReplicationController", "CronJob"}

// check that on AKS each kind with hostNetwork true, the use label and the key, any value, empty too, is found, and one missing any of them, or another cloud, isnt
func TestProxyRejected(t *testing.T) {
	for _, kind := range kinds {
		for name, c := range map[string]struct {
			labels, anns, hostNet string
			target                platform.Distribution
			want                  bool
		}{
			"false":           {proxyUse, proxyFalse, "true", platform.AKS, true},
			"empty value":     {proxyUse, `{azure.workload.identity/inject-proxy-sidecar: ""}`, "true", platform.AKS, true},
			"hostNetwork off": {proxyUse, proxyFalse, "false", platform.AKS, false},
			"no key":          {proxyUse, `{a: b}`, "true", platform.AKS, false},
			"no use label":    {`{app: web}`, proxyFalse, "true", platform.AKS, false},
			"use label false": {`{azure.workload.identity/use: "false"}`, proxyFalse, "true", platform.AKS, false},
			"EKS":             {proxyUse, proxyFalse, "true", platform.EKS, false},
		} {
			o := proxyObj(t, kind, c.labels, c.anns, c.hostNet, "{}")
			v := DryRunVerifier{Target: c.target}
			// invoking proxyRejected with no live object, its defined in dryrun.go
			got := v.proxyRejected([]*unstructured.Unstructured{o}, nil)
			// checking if the object is found only when it should be
			if (len(got) == 1) != c.want || len(got) > 1 {
				t.Errorf("%s %s: %+v", kind, name, got)
				continue
			}
			// checking if the reason says the webhook refuses the Pod and what to change
			if c.want && (!strings.Contains(got[0].Reasons[0], "webhook refuses to create it") || !strings.Contains(got[0].Reasons[0], "Delete the key, or set hostNetwork to false")) {
				t.Errorf("%s %s: reason %q", kind, name, got[0].Reasons[0])
			}
		}
	}
}

// check how misfits folds the reason in, a clean object wont work, a reason another check found is kept beside it, a live Pod stays clean, and a live workload that already has it is a note
func TestProxyRejectedMisfits(t *testing.T) {
	// invoking capability.Load for the map built into the binary, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	v := DryRunVerifier{Target: platform.AKS, Capability: m}
	for name, c := range map[string]struct {
		kind, selector string
		live           bool
		want           Kind
		reasons        int
	}{
		"new Deployment":       {"Deployment", "{}", false, KindWontWork, 1},
		"new Pod":              {"Pod", "{}", false, KindWontWork, 1},
		"another reason too":   {"Deployment", "{eks.amazonaws.com/nodegroup: web}", false, KindWontWork, 2},
		"live Pod":             {"Pod", "{}", true, "", 0},
		"live Deployment same": {"Deployment", "{}", true, KindAlreadyThere, 1},
	} {
		o := proxyObj(t, c.kind, proxyUse, proxyFalse, "true", c.selector)
		objs := []*unstructured.Unstructured{o}
		live := make([]*unstructured.Unstructured, 1)
		// checking if the object is in the cluster, if so the live one is the same
		if c.live {
			live[0] = o.DeepCopy()
		}
		report := &Report{Total: 1, Clean: 1}
		// invoking misfits, its defined in dryrun.go
		v.misfits(objs, live, make([]*Diff, 1), report)
		var got []Diff
		got = append(append(got, report.Diffs...), report.AlreadyThere...)
		// checking if a live Pod stays clean
		if c.want == "" {
			if len(got) != 0 || report.Clean != 1 {
				t.Errorf("%s: %+v", name, report)
			}
			continue
		}
		// checking if the object is listed once, of the kind wanted, with every reason
		if len(got) != 1 || got[0].Kind != c.want || len(got[0].Paths) != c.reasons {
			t.Errorf("%s: %+v", name, report)
			continue
		}
		// checking if a wont-work object is no longer clean, and a note still is
		wantClean := 0
		if c.want == KindAlreadyThere {
			wantClean = 1
		}
		if report.Clean != wantClean {
			t.Errorf("%s: clean %d", name, report.Clean)
		}
	}
	// an existing live Deployment without the key doesnt make the export's one a note, the export brings the reason
	o := proxyObj(t, "Deployment", proxyUse, proxyFalse, "true", "{}")
	l := proxyObj(t, "Deployment", proxyUse, `{a: b}`, "true", "{}")
	report := &Report{Total: 1, Clean: 1}
	// invoking misfits, its defined in dryrun.go
	v.misfits([]*unstructured.Unstructured{o}, []*unstructured.Unstructured{l}, make([]*Diff, 1), report)
	// checking if its a wont-work diff and not a note
	if len(report.Diffs) != 1 || report.Diffs[0].Kind != KindWontWork || len(report.AlreadyThere) != 0 {
		t.Errorf("live without key: %+v", report)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
