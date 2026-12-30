// tests that a NodePool's requirements become the target Karpenter's, its instance types by shape and its vCPU, memory and family labels under the target's keys

package translate

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// aksPool is a NodePool of AKS's node auto-provisioning, asking for D-family sizes by name, vCPUs, memory and version, on spot
const aksPool = `apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: shop
spec:
  template:
    spec:
      nodeClassRef: {group: karpenter.azure.com, kind: AKSNodeClass, name: default}
      requirements:
      - {key: karpenter.azure.com/sku-family, operator: In, values: [D]}
      - {key: karpenter.azure.com/sku-cpu, operator: In, values: ["4", "8"]}
      - {key: karpenter.azure.com/sku-memory, operator: Gt, values: ["8191"]}
      - {key: karpenter.azure.com/sku-version, operator: In, values: ["5"]}
      - {key: karpenter.azure.com/sku-name, operator: In, values: [Standard_D2s_v5, Standard_D2ds_v5], minValues: 2}
      - {key: karpenter.sh/capacity-type, operator: In, values: [spot]}`

// requirementsOf takes built objects and a NodePool's name and gives back its requirements by key, as operator and values
func requirementsOf(t *testing.T, objs []*unstructured.Unstructured, name string) map[string]map[string]any {
	t.Helper()
	for _, o := range objs {
		if o.GetKind() != "NodePool" || o.GetName() != name {
			continue
		}
		reqs, _, _ := unstructured.NestedFieldNoCopy(o.Object, requirementsPath...)
		out := map[string]map[string]any{}
		for _, r := range asSlice(reqs) {
			rm := r.(map[string]any)
			out[rm["key"].(string)] = rm
		}
		return out
	}
	t.Fatalf("no NodePool %s built", name)
	return nil
}

// valuesOf takes a requirement and gives back its operator and values joined, like In m7i,m7g
func valuesOf(r map[string]any) string {
	if r == nil {
		return "missing"
	}
	var vs []string
	for _, v := range asSlice(r["values"]) {
		vs = append(vs, v.(string))
	}
	return strings.TrimSpace(r["operator"].(string) + " " + strings.Join(vs, ","))
}

// check that an AKS NodePool on EKS asks Auto Mode, the default variant, for the same shapes under its labels, a version AKS alone has is dropped with a note, and spot stays
func TestNodePoolAKSToEKSAutoMode(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, aksPool)}
	got := requirementsOf(t, translated(t, objs, platform.AKS, platform.EKS), "shop")
	want := map[string]string{
		// D has x86 and arm64 general sizes and arm64 compute ones, the Dpls sizes
		"eks.amazonaws.com/instance-family": "In m7i,m7g,c7g",
		"eks.amazonaws.com/instance-cpu":    "In 4,8",
		"eks.amazonaws.com/instance-memory": "Gt 8191",
		// both D2 sizes are 2 vCPUs and 8 GiB, so they become one type
		instanceTypeLabel:            "In m7i.large",
		"karpenter.sh/capacity-type": "In spot",
	}
	if len(got) != len(want) {
		t.Errorf("requirements %v, want %v", got, want)
	}
	for k, v := range want {
		if valuesOf(got[k]) != v {
			t.Errorf("%s is %s, want %s", k, valuesOf(got[k]), v)
		}
	}
	// checking if minValues came down to the one type left, Karpenter rejects a minValues it cant meet
	if mv, _ := asInt(got[instanceTypeLabel]["minValues"]); mv != 1 {
		t.Errorf("minValues %v, want 1", got[instanceTypeLabel]["minValues"])
	}
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the version is said as relaxed and the memory as the same MiB
	if !strings.Contains(notes(r), "karpenter.azure.com/sku-version=5 has no EKS equivalent") {
		t.Errorf("notes %s", notes(r))
	}
	if p := patchFor(r, "NodePool", "shop"); p == nil || !strings.Contains(strings.Join(p.Why, "\n"), "memory label karpenter.azure.com/sku-memory=8191 becomes eks.amazonaws.com/instance-memory, the same MiB") {
		t.Errorf("reasons %+v", p)
	}
}

// check that on EKS standard the same NodePool asks Karpenter's AWS provider, under its karpenter.k8s.aws labels
func TestNodePoolAKSToEKSStandard(t *testing.T) {
	prof := &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks", Variant: "standard"}}
	got := requirementsOf(t, translatedWith(t, []*unstructured.Unstructured{u(t, aksPool)}, platform.AKS, platform.EKS, prof), "shop")
	for k, v := range map[string]string{"karpenter.k8s.aws/instance-family": "In m7i,m7g,c7g", "karpenter.k8s.aws/instance-cpu": "In 4,8", "karpenter.k8s.aws/instance-memory": "Gt 8191"} {
		if valuesOf(got[k]) != v {
			t.Errorf("%s is %s, want %s", k, valuesOf(got[k]), v)
		}
	}
	if _, ok := got["eks.amazonaws.com/instance-cpu"]; ok {
		t.Errorf("standard got Auto Mode's label: %v", got)
	}
}

// check that an EKS Auto Mode NodePool on AKS asks node auto-provisioning for the same vCPUs, memory and family, and a family with no AKS match goes with a note
func TestNodePoolAutoModeToAKS(t *testing.T) {
	pool := u(t, `apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: batch
spec:
  template:
    spec:
      nodeClassRef: {group: eks.amazonaws.com, kind: NodeClass, name: default}
      requirements:
      - {key: eks.amazonaws.com/instance-family, operator: In, values: [c7i, m7g]}
      - {key: eks.amazonaws.com/instance-cpu, operator: Lt, values: ["17"]}
      - {key: eks.amazonaws.com/instance-memory, operator: In, values: ["16384"]}
      - {key: kubernetes.io/arch, operator: In, values: [amd64, arm64]}`)
	gpu := u(t, `apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: gpu
spec:
  template:
    spec:
      nodeClassRef: {group: eks.amazonaws.com, kind: NodeClass, name: default}
      requirements:
      - {key: eks.amazonaws.com/instance-family, operator: In, values: [p5]}`)
	objs := []*unstructured.Unstructured{pool, gpu}
	built := translated(t, objs, platform.EKS, platform.AKS)
	got := requirementsOf(t, built, "batch")
	for k, v := range map[string]string{"karpenter.azure.com/sku-family": "In F,D", "karpenter.azure.com/sku-cpu": "Lt 17", "karpenter.azure.com/sku-memory": "In 16384", "kubernetes.io/arch": "In amd64,arm64"} {
		if valuesOf(got[k]) != v {
			t.Errorf("%s is %s, want %s", k, valuesOf(got[k]), v)
		}
	}
	// checking if the GPU pool lost its family, AKS's GPU sizes arent in the shape table, and kept an empty list
	if g := requirementsOf(t, built, "gpu"); len(g) != 0 {
		t.Errorf("gpu requirements %v, want none", g)
	}
	r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes(r), "NodePool gpu: placement relaxed, eks.amazonaws.com/instance-family=p5 matches no node, p5 isn't among the EKS families SetDrift knows the types of") {
		t.Errorf("notes %s", notes(r))
	}
}

// check that a Pod's nodeSelector on Karpenter's vCPU label becomes AKS's, the same count, ORed with AKS's 4 vCPU types for its node pools, whose nodes don't carry the label
func TestShapeLabelSelectorToAKS(t *testing.T) {
	d := deployment(t, "web", `
      nodeSelector:
        karpenter.k8s.aws/instance-cpu: "4"`)
	spec := podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, platform.EKS, platform.AKS), "web")
	if sel, _ := spec["nodeSelector"].(map[string]any); len(sel) != 0 {
		t.Errorf("nodeSelector %v, want none", sel)
	}
	got := requiredTerms(spec)
	want := [][]string{{"karpenter.azure.com/sku-cpu In 4"}, {"node.kubernetes.io/instance-type In Standard_D4s_v5 Standard_D4ds_v5 Standard_D4as_v5 Standard_D4s_v4 Standard_D4s_v3 Standard_DS3_v2 Standard_F4s_v2 Standard_E4s_v5 Standard_E4ds_v5 Standard_E4as_v5 Standard_E4s_v3 Standard_B4ms Standard_D4ps_v5 Standard_D4pds_v5 Standard_D4ps_v6 Standard_D4pls_v5 Standard_E4ps_v5"}}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("required terms %v, want %v", got, want)
	}
}

// check that Karpenter's capacity-type label, which AKS's node auto-provisioning reads too, gets a term on AKS's spot node pools beside it, with the toleration their taint needs
// only node auto-provisioning's nodes carry karpenter.sh labels, Azure/karpenter-provider-azure@v1.15.2 pkg/providers/instancetype/instancetypes.go:479-512
func TestCapacityTypeTwinOnAKS(t *testing.T) {
	d := deployment(t, "web", `
      nodeSelector:
        karpenter.sh/capacity-type: spot`)
	spec := podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, platform.EKS, platform.AKS), "web")
	got := requiredTerms(spec)
	want := [][]string{{"karpenter.sh/capacity-type In spot"}, {"kubernetes.azure.com/priority In spot"}}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("required terms %v, want %v", got, want)
	}
	if tols := fmt.Sprint(spec["tolerations"]); !strings.Contains(tols, "kubernetes.azure.com/scalesetpriority") {
		t.Errorf("tolerations %s, want the spot taint's", tols)
	}
}

// check that a GPU count on AKS, which only node auto-provisioning writes, gets no node pool term, and says so
func TestGPUCountNoTwinOnAKS(t *testing.T) {
	d := deployment(t, "train", `
      nodeSelector:
        karpenter.k8s.aws/instance-gpu-count: "1"`)
	objs := []*unstructured.Unstructured{d}
	r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if got := requiredTerms(podSpecOf(t, translated(t, objs, platform.EKS, platform.AKS), "train")); len(got) > 1 {
		t.Errorf("required terms %v, want no node pool term", got)
	}
	if !strings.Contains(fmt.Sprint(r.Patches), "only matches nodes AKS's node autoprovisioner makes") {
		t.Errorf("no reason for the missing node pool term: %v", r.Patches)
	}
}

// check that the NodePool of Karpenter's AWS install, left out on AKS, is said with its requirements as AKS reads them, and on GKE, which has no Karpenter, isnt
func TestNodeProvisionerPoolRequirements(t *testing.T) {
	r, err := Translate(karpenterObjects(t), platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes(r), "Written again for AKS, NodePool general's requirements are karpenter.azure.com/sku-family In D (instance family label karpenter.k8s.aws/instance-family=m7g becomes karpenter.azure.com/sku-family=D") {
		t.Errorf("notes %s", notes(r))
	}
	r, err = Translate(karpenterObjects(t), platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(notes(r), "Written again") {
		t.Errorf("GKE notes %s", notes(r))
	}
}

// check that a NotIn on Karpenter's vCPU label, which AKS's node pools' nodes don't carry, keeps them out too, by the AKS types of the other shapes, terms being ORed
func TestShapeNotInKeepsPoolsOut(t *testing.T) {
	d := deployment(t, "web", `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: karpenter.k8s.aws/instance-cpu, operator: NotIn, values: ["4"]}`)
	got := requiredTerms(podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, platform.EKS, platform.AKS), "web"))
	if len(got) != 1 || len(got[0]) != 2 || got[0][0] != "karpenter.azure.com/sku-cpu NotIn 4" || !strings.HasPrefix(got[0][1], "node.kubernetes.io/instance-type In ") || strings.Contains(got[0][1], "Standard_D4s_v5") {
		t.Errorf("required terms %v, want sku-cpu NotIn 4 and the other shapes' types", got)
	}
}

// check that an exclusion no AKS node pool label can say, a vCPU label that doesn't exist, is a decision, and until it's made node pool nodes are kept out by Karpenter's NodePool label
func TestExclusionWithoutPoolLabelAsked(t *testing.T) {
	d := deployment(t, "web", `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: karpenter.k8s.aws/instance-cpu, operator: DoesNotExist}`)
	objs := []*unstructured.Unstructured{d}
	r, err := Translate(objs, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, "node-exclusion/Deployment/") })
	if i < 0 || r.Decisions[i].Default != "" || !slices.Equal(r.Decisions[i].Options, []string{AsIs, LeaveOut}) {
		t.Fatalf("decisions %+v", r.Decisions)
	}
	if got := fmt.Sprint(r.Patches); !strings.Contains(got, "key:karpenter.sh/nodepool operator:Exists") {
		t.Errorf("undecided, patches %s, want node pool nodes kept out", got)
	}
	r, _ = Translate(objs, platform.EKS, platform.AKS, load(t), []Decision{{Feature: r.Decisions[i].Feature, Choose: AsIs}}, Source{})
	if strings.Contains(fmt.Sprint(r.Patches), "karpenter.sh/nodepool") {
		t.Errorf("as-is still kept node pool nodes out: %v", r.Patches)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
