// tests how verify finds the Pods Azure Workload Identity's webhook refuses for asking for its proxy on the node's network

package verify

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// proxyObj gives back an object from YAML
func proxyObj(t *testing.T, s string) *unstructured.Unstructured {
	t.Helper()
	o := map[string]any{}
	if err := yaml.Unmarshal([]byte(s), &o); err != nil {
		t.Fatal(err)
	}
	return &unstructured.Unstructured{Object: o}
}

// check that on AKS a Pod, Deployment or CronJob with hostNetwork true, the use label and the key, any value, wont work, and that one missing any of them, or another cloud, is fine
func TestProxyRejected(t *testing.T) {
	const (
		use  = `{azure.workload.identity/use: "true"}`
		ann  = `{azure.workload.identity/inject-proxy-sidecar: "false"}`
		none = `{app: web}`
	)
	// tmpl gives back a Pod template with the labels, annotations and hostNetwork given
	tmpl := func(labels, anns, hostNet string) string {
		return "{metadata: {labels: " + labels + ", annotations: " + anns + "}, spec: {hostNetwork: " + hostNet + ", containers: [{name: web, image: acme/web}]}}"
	}
	pod := proxyObj(t, "apiVersion: v1\nkind: Pod\nmetadata: {name: agent, namespace: shop, labels: "+use+", annotations: "+ann+"}\nspec: {hostNetwork: true, containers: [{name: agent, image: acme/agent}]}")
	dep := proxyObj(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop}\nspec: {template: "+tmpl(use, ann, "true")+"}")
	cron := proxyObj(t, "apiVersion: batch/v1\nkind: CronJob\nmetadata: {name: sync, namespace: shop}\nspec: {schedule: '0 * * * *', jobTemplate: {spec: {template: "+tmpl(use, ann, "true")+"}}}")
	podNet := proxyObj(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: api, namespace: shop}\nspec: {template: "+tmpl(use, ann, "false")+"}")
	noUse := proxyObj(t, "apiVersion: apps/v1\nkind: DaemonSet\nmetadata: {name: logs, namespace: shop}\nspec: {template: "+tmpl(none, ann, "true")+"}")
	noKey := proxyObj(t, "apiVersion: apps/v1\nkind: DaemonSet\nmetadata: {name: metrics, namespace: shop}\nspec: {template: "+tmpl(use, `{a: b}`, "true")+"}")
	objs := []*unstructured.Unstructured{pod, dep, cron, podNet, noUse, noKey}

	v := DryRunVerifier{Target: platform.AKS}
	// invoking proxyRejected, its defined in dryrun.go
	got := v.proxyRejected(objs)
	// checking if only the Pod, the Deployment and the CronJob were found
	if len(got) != 3 || got[0].Ref != Ref(pod) || got[1].Ref != Ref(dep) || got[2].Ref != Ref(cron) {
		t.Fatalf("%+v", got)
	}
	// checking if the reason says the webhook refuses the Pod and what to change
	if r := got[0].Reasons[0]; !strings.Contains(r, "webhook refuses to create it") || !strings.Contains(r, "Delete the key, or set hostNetwork to false") {
		t.Errorf("reason %q", r)
	}
	// and through misfits, a clean Deployment becomes a wont-work diff
	report := &Report{Total: len(objs), Clean: len(objs)}
	v.misfits(objs, nil, make([]*Diff, len(objs)), report)
	// checking if the three became wont-work diffs and are no longer clean
	if len(report.Diffs) != 3 || report.Diffs[1].Kind != KindWontWork || report.Clean != len(objs)-3 {
		t.Errorf("%+v", report)
	}
	// on another cloud no webhook reads the key
	v.Target = platform.EKS
	if got := v.proxyRejected(objs); len(got) != 0 {
		t.Errorf("EKS: %+v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
