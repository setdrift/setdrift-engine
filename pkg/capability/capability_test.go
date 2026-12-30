// tests loading the capability map, finding misfits, naming translations and telling a lone identity annotation apart

package capability

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
	"sigs.k8s.io/yaml"
)

// obj takes a group, kind and YAML document and builds an Object from them, for the tests
func obj(t *testing.T, group, kind, doc string) Object {
	t.Helper()
	var c map[string]any
	// checking if the YAML doesnt parse, if so the test stops with a terminal error
	if err := yaml.Unmarshal([]byte(doc), &c); err != nil {
		t.Fatalf("test object: %v", err)
	}
	return Object{Ref: kind + " " + group, Group: group, Kind: kind, Content: c}
}

// check that the map loads with a named entry for each of EKS, AKS and GKE
func TestLoadParsesEveryPlatform(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	got := map[platform.Distribution]bool{}
	// noting each platform loaded and checking it has a name
	for _, p := range m.Platforms {
		got[p.Distribution] = true
		if p.Name == "" {
			t.Errorf("%s has no name", p.Distribution)
		}
	}
	// checking if any of the three platforms is missing
	for _, d := range []platform.Distribution{platform.EKS, platform.AKS, platform.GKE} {
		if !got[d] {
			t.Errorf("no capability map for %s", d)
		}
	}
}

// check that Misfits finds what the M1 run found for an EKS export on GKE, the load balancer, the identity, the secret store and the storage class, and a Karpenter node selector too
func TestMisfitsFindsWhatM1Found(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	objs := []Object{
		obj(t, "", "Service", `
metadata:
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-scheme: internal
spec:
  type: LoadBalancer
  loadBalancerClass: eks.amazonaws.com/nlb`),
		obj(t, "", "ServiceAccount", `
metadata:
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::111111111111:role/reports`),
		obj(t, "external-secrets.io", "ClusterSecretStore", `
spec:
  provider:
    aws:
      service: SecretsManager`),
		obj(t, "storage.k8s.io", "StorageClass", `
provisioner: ebs.csi.eks.amazonaws.com
parameters:
  type: gp3`),
		obj(t, "apps", "Deployment", `
spec:
  template:
    spec:
      nodeSelector:
        karpenter.sh/capacity-type: spot
        kubernetes.io/arch: arm64
      containers: [{name: app, image: app}]`),
		obj(t, "", "ConfigMap", `
data:
  a: b`),
	}
	got := m.Misfits(objs, platform.GKE)
	// each misfit's Ref and a piece of the reason it should give, the ConfigMap fits and isnt one
	want := map[string]string{
		"Service ":                               "eks.amazonaws.com/nlb belongs to EKS, and on GKE no controller",
		"ServiceAccount ":                        "eks.amazonaws.com/role-arn belongs to EKS",
		"ClusterSecretStore external-secrets.io": "secret store provider aws belongs to EKS",
		"StorageClass storage.k8s.io":            "claims for this class wait forever",
		"Deployment apps":                        "karpenter.sh/capacity-type belongs to AKS and EKS",
	}
	// checking if the number of misfits is wrong, if so the rest cant be compared
	if len(got) != len(want) {
		t.Fatalf("got %d misfits, want %d: %+v", len(got), len(want), got)
	}
	// checking each misfit is expected and gives its reason
	for _, mf := range got {
		w, ok := want[mf.Ref]
		if !ok {
			t.Errorf("unexpected misfit %s: %v", mf.Ref, mf.Reasons)
			continue
		}
		if !strings.Contains(strings.Join(mf.Reasons, "\n"), w) {
			t.Errorf("%s: reasons %q, want one containing %q", mf.Ref, mf.Reasons, w)
		}
	}
	// the internal-scheme annotation is flagged too, since GKE would make the load balancer public
	for _, mf := range got {
		if mf.Ref == "Service " && !strings.Contains(strings.Join(mf.Reasons, "\n"), "aws-load-balancer-scheme") {
			t.Errorf("the AWS scheme annotation wasn't flagged: %v", mf.Reasons)
		}
	}
}

// check that the same objects fit on EKS, Karpenter's names fit on AKS too, and an unknown target gets no misfits
func TestMisfitsNoneOnTheirOwnPlatform(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	objs := []Object{
		obj(t, "", "Service", `
metadata:
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-scheme: internal
spec:
  loadBalancerClass: eks.amazonaws.com/nlb`),
		obj(t, "karpenter.sh", "NodePool", `
spec: {}`),
	}
	if got := m.Misfits(objs, platform.EKS); len(got) != 0 {
		t.Errorf("on EKS: %+v", got)
	}
	if got := m.Misfits(objs[1:], platform.AKS); len(got) != 0 {
		t.Errorf("Karpenter on AKS: %+v", got)
	}
	if got := m.Misfits(objs, platform.Unknown); len(got) != 0 {
		t.Errorf("unknown target checked anyway: %+v", got)
	}
}

// check that on a cluster thats no cloud's, like kind, a cloud's marker is a misfit
func TestMisfitsOnKind(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	got := m.Misfits([]Object{obj(t, "storage.k8s.io", "StorageClass", `provisioner: pd.csi.storage.gke.io`)}, platform.Kind)
	if len(got) != 1 || !strings.Contains(got[0].Reasons[0], "belongs to GKE, and on kind") {
		t.Errorf("got %+v", got)
	}
}

// check that every platform has its own code, and the translations between them are named as the user chose, t, the source, 2, the target
func TestTranslationCodes(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	// checking if any platform's code is empty, taken by another or the unknown one
	for _, p := range m.Platforms {
		if p.Code == "" || p.Code == UnknownCode || seen[p.Code] {
			t.Errorf("%s: code %q is empty, taken or the unknown one", p.Distribution, p.Code)
		}
		seen[p.Code] = true
	}
	// checking each pair of platforms gets its code
	for want, pair := range map[string][2]platform.Distribution{
		"ta2e": {platform.AKS, platform.EKS}, "ta2g": {platform.AKS, platform.GKE}, "te2a": {platform.EKS, platform.AKS},
		"te2g": {platform.EKS, platform.GKE}, "tg2a": {platform.GKE, platform.AKS}, "tg2e": {platform.GKE, platform.EKS},
		"tx2g": {platform.Unknown, platform.GKE},
	} {
		if got := m.TranslationCode(pair[0], pair[1]); got != want {
			t.Errorf("%v: %s, want %s", pair, got, want)
		}
	}
	if d := m.TranslationDir(platform.EKS, platform.GKE); d != "translations/te2g" {
		t.Errorf("dir %s", d)
	}
}

// check that OnlyIdentity is true only when every reason is an identity annotation's, as reasons writes them
func TestOnlyIdentity(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	sa := Object{Ref: "v1 ServiceAccount shop/reports", Kind: "ServiceAccount", Content: map[string]any{"metadata": map[string]any{"annotations": map[string]any{"eks.amazonaws.com/role-arn": "arn:aws:iam::111122223333:role/reports"}}}}
	got := m.Misfits([]Object{sa}, platform.AKS)
	if len(got) != 1 || !OnlyIdentity(got[0].Reasons) {
		t.Fatalf("an identity annotation alone: %+v", got)
	}
	if OnlyIdentity(nil) || OnlyIdentity(append(got[0].Reasons, "finalizer x belongs to EKS")) {
		t.Error("no reasons, or another reason, isn't only an identity")
	}
}

// check that each cloud's spot and GPU taints are read as what they mark, and other taints as nothing
func TestTaintMeaning(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for taint, want := range map[string]string{
		"cloud.google.com/gke-spot=true:NoSchedule":             "spot",
		"kubernetes.azure.com/scalesetpriority=spot:NoSchedule": "spot",
		"nvidia.com/gpu=present:NoSchedule":                     "gpu",
		"nvidia.com/gpu:NoSchedule":                             "gpu",
		"sku=gpu:NoSchedule":                                    "gpu",
		"kubernetes.azure.com/scalesetpriority=spot:NoExecute":  "",
		"CriticalAddonsOnly=true:NoSchedule":                    "",
	} {
		// checking if the taint reads as what it marks
		if got := m.TaintMeaning(taint); got != want {
			t.Errorf("%s: got %q, want %q", taint, got, want)
		}
	}
}

// check that every tier's redundant class says what its disks get, since source-floor writes one only when it gives the source's floor, and one without it would never be written
// and that AKS has none, its ZRS disks exist only in regions with zones and set their performance by size, so it names them as the way by hand instead
func TestRedundantClassesHavePerformance(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range m.Platforms {
		for _, st := range p.Translate.Storage {
			if st.Redundant != nil && (st.RedundantPerformance == nil || st.RedundantPerformance.BaseIOPS == 0) {
				t.Errorf("%s %s: redundant class %v has no performance", p.Distribution, st.Tier, st.Redundant)
			}
			if st.Redundant == nil && st.RedundantPerformance != nil {
				t.Errorf("%s %s: performance for no redundant class", p.Distribution, st.Tier)
			}
			if p.Distribution == platform.AKS && st.Redundant != nil {
				t.Errorf("AKS %s: redundant class %v", st.Tier, st.Redundant)
			}
		}
	}
	for _, tier := range []string{"general-ssd", "premium-ssd"} {
		for _, st := range m.For(platform.AKS).Translate.Storage {
			if st.Tier == tier && (!strings.Contains(st.ZoneByHand, "ZRS") || !strings.Contains(st.ZoneByHand, "availability zones")) {
				t.Errorf("AKS %s: %q", tier, st.ZoneByHand)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
