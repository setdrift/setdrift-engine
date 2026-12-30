package kustomize

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that only a resource a kustomization would list is left out for a key kustomize cant build, CH-1
// a Secret going to redacted/ and a ConfigMap the platform manages are never built, so they keep their keys and raise nothing
func TestSkipUnbuildableListedOnly(t *testing.T) {
	keyed := func(kind, name string, redacted bool) *snapshotv1alpha1.Resource {
		r := resource(kind, "shop", name, redacted)
		r.ManifestJson = `{"apiVersion":"v1","kind":"` + kind + `","metadata":{"name":"` + name + `","namespace":"shop","labels":{"9":"x","app":"shop"}}}`
		return r
	}
	platformOwned := keyed("ConfigMap", "eks-config", false)
	platformOwned.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "eks"}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "c"}, Resources: []*snapshotv1alpha1.Resource{
		resource("ConfigMap", "shop", "plain", false),
		keyed("ConfigMap", "weird", false),
		keyed("Secret", "db-creds", true),
		platformOwned,
	}}
	if err := (Emitter{}).SkipUnbuildable(s); err != nil {
		t.Fatal(err)
	}
	var names []string
	// collecting what the snapshot keeps
	for _, r := range s.Resources {
		names = append(names, r.Kind+"/"+r.Name)
	}
	if got := strings.Join(names, " "); got != "ConfigMap/plain Secret/db-creds ConfigMap/eks-config" {
		t.Errorf("kept %s, want all but the weird ConfigMap", got)
	}
	// checking theres one finding, naming the weird ConfigMap and its key, never the value
	if len(s.Findings) != 1 || s.Findings[0].Code != collect.UnbuildableKeys {
		t.Fatalf("findings %v, want one %s", s.Findings, collect.UnbuildableKeys)
	}
	msg := s.Findings[0].Message
	for _, want := range []string{"ConfigMap shop/weird", `metadata.labels: "9"`, "kubectl apply -f"} {
		if !strings.Contains(msg, want) {
			t.Errorf("finding %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, `"x"`) {
		t.Errorf("finding names a value: %q", msg)
	}
	// checking the rest builds once written, invoking Emit with the snapshot as it is now
	if err := (Emitter{}).Emit(s, t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
