// tests the map's checks on clouds and platforms, that each platform owns what it writes, and how --to names are read

package capability

import (
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a platform or cloud missing a required setting, or naming a strategy SetDrift doesnt know, fails when the map loads
// a new one thats incomplete is then caught here, not with a generic answer in someone's translation
func TestCheckRefusesWhatsMissing(t *testing.T) {
	// each case spoils one setting of a freshly loaded map
	for name, spoil := range map[string]func(m *Map){
		"no cloud":                func(m *Map) { m.Platforms[0].Cloud = "" },
		"an unknown cloud":        func(m *Map) { m.Platforms[0].Cloud = "oracle" },
		"no disk name":            func(m *Map) { m.Platforms[0].Translate.DiskName = "" },
		"no create command":       func(m *Map) { m.Platforms[0].Translate.CreateCommand = "" },
		"an unknown image copy":   func(m *Map) { m.Platforms[0].Translate.Images.Strategy = "rsync" },
		"no enforcement wording":  func(m *Map) { m.Platforms[0].Translate.NetworkPolicy.HowToEnforce = "" },
		"a shared alias":          func(m *Map) { m.Platforms[1].Aliases = append(m.Platforms[1].Aliases, m.Platforms[0].Aliases[0]) },
		"a tier naming no tier":   func(m *Map) { m.Platforms[0].Translate.Storage[0].Fallback = "tape" },
		"no federation":           func(m *Map) { m.Clouds[0].Identity.Federation = "" },
		"a token without a path":  func(m *Map) { m.Clouds[0].Identity.TokenDir = "" },
		"an unknown trust":        func(m *Map) { m.Clouds[0].Identity.Trust = "hope" },
		"an unknown bucket":       func(m *Map) { m.Clouds[0].Buckets = "s4" },
		"a registry without sign": func(m *Map) { m.Clouds[0].Registry.Login.Password = "" },
		"a policy naming no engine": func(m *Map) {
			m.Policies.Kinds[1].EnforcedBy = []EngineRange{{Engine: "Cilum"}}
		},
		"a policy listed twice":   func(m *Map) { m.Policies.Kinds = append(m.Policies.Kinds, m.Policies.Kinds[1]) },
		"a policy with no engine": func(m *Map) { m.Policies.Kinds[1].EnforcedBy = nil },
		"a policy with both":      func(m *Map) { m.Policies.Kinds[0].EnforcedBy = []EngineRange{{Engine: "Calico"}} },
		"a policy version that doesn't parse": func(m *Map) {
			m.Policies.Kinds[1].EnforcedBy = []EngineRange{{Engine: "Cilium", Min: "1.20"}}
		},
		"a policy setting SetDrift doesn't read": func(m *Map) {
			m.Policies.Kinds[1].EnforcedBy = []EngineRange{{Engine: "Cilium", Setting: "enable-everything"}}
		},
		"a setting default without a setting": func(m *Map) {
			m.Policies.Kinds[1].EnforcedBy = []EngineRange{{Engine: "Cilium", SettingOffBefore: "1.21.0"}}
		},
		"off by default without a setting": func(m *Map) {
			m.Policies.Kinds[1].EnforcedBy = []EngineRange{{Engine: "Cilium", SettingOffByDefault: true}}
		},
		"both setting defaults": func(m *Map) {
			m.Policies.Kinds[1].EnforcedBy = []EngineRange{{Engine: "Cilium", Setting: "enable-k8s-cluster-network-policy", SettingOffBefore: "1.21.0", SettingOffByDefault: true}}
		},
		"a shape label holding something else": func(m *Map) {
			m.Platforms[0].Translate.Nodes.ShapeLabels = []ShapeLabel{{Key: "acme.com/cpu", Of: "cores"}}
		},
		"a family label without its pattern": func(m *Map) {
			m.Platforms[0].Translate.Nodes.ShapeLabels = []ShapeLabel{{Key: "acme.com/family", Of: ShapeFamily}}
		},
		"a family pattern without a group": func(m *Map) {
			m.Platforms[0].Translate.Nodes.ShapeLabels = []ShapeLabel{{Key: "acme.com/family", Of: ShapeFamily, FamilyOf: "^shop"}}
		},
		"a shape label of a variant the platform doesn't have": func(m *Map) {
			m.Platforms[0].Translate.Nodes.ShapeLabels = []ShapeLabel{{Key: "acme.com/cpu", Of: ShapeCPU, Variant: "shop"}}
		},
		"a node class without a check": func(m *Map) {
			m.Platforms[0].Translate.Nodes.NodeClasses = []NodeClass{{Group: "acme.com", Kind: "ShopClass"}}
		},
		"a node class of a variant the platform doesn't have": func(m *Map) {
			m.Platforms[0].Translate.Nodes.NodeClasses = []NodeClass{{Group: "acme.com", Kind: "ShopClass", Variant: "shop", Check: "create it"}}
		},
		"a read ConfigMap of a variant the platform doesn't have": func(m *Map) {
			m.Platforms[0].ReadConfigMaps = []ReadConfigMap{{Name: "shop-dns", Variant: "shop", Why: "it's read", Then: "check it"}}
		},
		"a policy range ending before it starts": func(m *Map) {
			m.Policies.Kinds[1].EnforcedBy = []EngineRange{{Engine: "Cilium", Min: "1.20.0", MaxExclusive: "1.20.0"}}
		},
	} {
		m, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		spoil(m)
		// checking if the spoiled map still passes
		if err := m.check(); err == nil {
			t.Errorf("%s: the map loaded", name)
		}
	}
}

// check that none is a value a platform or cloud can say explicitly, for what it has no such thing for, like a platform with no cloud
func TestCheckTakesNone(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	m.Platforms[0].Cloud = None
	m.Clouds[0].Buckets, m.Clouds[0].SecretManager.Format = None, None
	if err := m.check(); err != nil {
		t.Error(err)
	}
}

// check that what a platform writes is its own, every class, provisioner, driver and label key a translation to it writes, the platform's markers own
// otherwise an object translated to it would read as no platform's, and a translation away from it would leave it as it was, on a cluster where no controller serves it
func TestEachPlatformOwnsWhatItWrites(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// checking each platform
	for _, p := range m.Platforms {
		// owns fails the test when a value the platform writes isnt among its markers
		owns := func(what, v string, owners []platform.Distribution) {
			if v != "" && !slices.Contains(owners, p.Distribution) {
				t.Errorf("%s writes %s %s, and its markers don't own it", p.Distribution, what, v)
			}
		}
		tr := p.Translate
		for _, st := range tr.Storage {
			owns("provisioner", st.Class.Provisioner, m.ProvisionerOwners(st.Class.Provisioner))
		}
		owns("snapshot driver", tr.SnapshotDriver, m.ProvisionerOwners(tr.SnapshotDriver))
		owns("load balancer class", tr.LoadBalancer.Class, m.LoadBalancerClassOwners(tr.LoadBalancer.Class))
		for _, ann := range []map[string]string{tr.LoadBalancer.Internal, tr.LoadBalancer.External} {
			for k := range ann {
				owns("Service annotation", k, m.ServiceAnnotationOwners(k))
			}
		}
		for _, cls := range []string{tr.Ingress.ClassName, tr.Ingress.InternalClass, tr.Ingress.ExternalClass} {
			owns("ingress class", cls, m.IngressClassOwners(cls))
		}
		for _, ann := range []map[string]string{tr.Ingress.Internal, tr.Ingress.External} {
			for k := range ann {
				owns("Ingress annotation", k, m.IngressAnnotationOwners(k))
			}
		}
		if len(tr.Nodes.Pools) > 0 {
			owns("node pool label", tr.Nodes.Pools[0], m.NodeLabelOwners(tr.Nodes.Pools[0]))
		}
		if len(tr.Nodes.Spot) > 0 {
			owns("spot label", tr.Nodes.Spot[0].Key, m.NodeLabelOwners(tr.Nodes.Spot[0].Key))
		}
		if c := m.CloudOf(p.Distribution); c != nil {
			owns("ServiceAccount annotation", c.Identity.Annotation, m.ServiceAccountAnnotationOwners(c.Identity.Annotation))
			owns("secret provider", c.SecretManager.Provider, m.SecretProviderClassOwners(c.SecretManager.Provider))
		}
	}
}

// check that --to reads a platform's distribution or its aliases, without regard to case, and the names are the map's
func TestDistributionAndNames(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]platform.Distribution{"EKS": platform.EKS, " gcp ": platform.GKE, "google-cloud": platform.GKE, "azure": platform.AKS} {
		if got, ok := m.Distribution(in); !ok || got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if _, ok := m.Distribution("openshift"); ok {
		t.Error("openshift read as a platform")
	}
	if got := m.Names("or"); !strings.Contains(got, "eks") || !strings.Contains(got, " or ") {
		t.Errorf("names %q", got)
	}
}

// TestIdentityAnnotation checks each cloud's workload identity annotation is the one its platform reads on a ServiceAccount
func TestIdentityAnnotation(t *testing.T) {
	for cloud, want := range map[string]string{
		AWS:   "eks.amazonaws.com/role-arn",
		Azure: "azure.workload.identity/client-id",
		GCP:   "iam.gke.io/gcp-service-account",
	} {
		if got := IdentityAnnotation(cloud); got != want {
			t.Errorf("%s: %q, want %q", cloud, got, want)
		}
	}
}

// check that each family label reads the family of its platform's types, like m7i from m7i.large and D from Standard_D2s_v5
func TestShapeLabelFamilies(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]string{
		"karpenter.k8s.aws/instance-family": {"m7i.large": "m7i", "c7g.2xlarge": "c7g", "t3a.medium": "t3a"},
		"eks.amazonaws.com/instance-family": {"r6i.xlarge": "r6i"},
		"karpenter.azure.com/sku-family":    {"Standard_D2s_v5": "D", "Standard_DS2_v2": "D", "Standard_F4s_v2": "F", "Standard_E8ps_v5": "E", "m7i.large": ""},
	}
	for _, p := range m.Platforms {
		for _, l := range p.Translate.Nodes.ShapeLabels {
			for name, fam := range want[l.Key] {
				if got := l.FamilyIn(name); got != fam {
					t.Errorf("%s reads %s as %q, want %q", l.Key, name, got, fam)
				}
			}
			delete(want, l.Key)
		}
	}
	if len(want) > 0 {
		t.Errorf("no shape labels %v", want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
