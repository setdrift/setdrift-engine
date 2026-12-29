// tests that translate reads its source from an export as setdrift translate does, its platform, the versions its components run and only regular files

package translate

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that translate's source is the platform whose directory the export's platform set is, and unknown without one
func TestTranslateSourcePlatform(t *testing.T) {
	// invoking capability.Load for the map that names the platforms, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	dir := m.For(platform.EKS).Translate.Dir
	// invoking sourcePlatform on an export with the EKS platform set, its defined in translate.go
	if got := SourcePlatform(m, &kustomize.ExportInfo{PlatformDir: dir}); got != platform.EKS {
		t.Errorf("SourcePlatform(%s) = %q, want eks", dir, got)
	}
	// checking an export without a recorded platform set, or none at all, is from an unknown platform
	if got := SourcePlatform(m, &kustomize.ExportInfo{}); got != platform.Unknown {
		t.Errorf("SourcePlatform(no set) = %q", got)
	}
	if got := SourcePlatform(m, nil); got != platform.Unknown {
		t.Errorf("SourcePlatform(nil) = %q", got)
	}
}

// check that oneVersion gives the version only when the workloads and the profile agree on one, and leaves it unknown when the profile lists another or its tag isnt a version
func TestOneVersion(t *testing.T) {
	for _, c := range []struct {
		name     string
		versions []string
		listed   string
		want     string
	}{
		{"workloads and profile agree", []string{"v0.22.0"}, "v0.22.0", "v0.22.0"},
		{"profile lists none", []string{"v0.22.0"}, "", "v0.22.0"},
		{"profile lists another", []string{"v0.22.0"}, "v0.21.0", ""},
		{"profile's tag isnt a version", []string{"v0.22.0"}, "latest", ""},
		{"no workloads", nil, "v0.22.0", ""},
		{"workloads disagree", []string{"v0.22.0", "v0.21.0"}, "v0.22.0", ""},
		{"a workload's tag isnt a version", []string{"v0.22.0", ""}, "v0.22.0", ""},
	} {
		if got := oneVersion(c.versions, c.listed); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// check that imageVersions reads only the apps group's workloads, not another group's kind of the same name or a Pod
func TestImageVersionsGroups(t *testing.T) {
	d := map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "dns", "namespace": "external-dns"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "main", "image": "registry.k8s.io/external-dns/external-dns:v0.22.0"}}}}}}
	m, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "external-dns", Name: "dns", ManifestJson: string(m)},
		{ApiVersion: "shop.example.com/v1", Kind: "Deployment", Namespace: "external-dns", Name: "dns", ManifestJson: strings.Replace(string(m), "v0.22.0", "v0.21.0", 1)},
		{ApiVersion: "v1", Kind: "Pod", Namespace: "external-dns", Name: "dns", ManifestJson: strings.Replace(string(m), "v0.22.0", "v0.21.0", 1)},
	}}
	if got := imageVersions(s); len(got) != 1 || !slices.Equal(got["external-dns"], []string{"v0.22.0"}) {
		t.Errorf("versions %v, want external-dns at v0.22.0 alone", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
