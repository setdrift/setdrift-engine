// tests the storage parts of the harness without a cloud, a translated StorageClass applied for the run, claims that never make a disk,
// the storage normalizers and the cost of a probe that makes a disk

package compare

import (
	"encoding/json"
	"strings"
	"testing"
)

// check a translated class is applied under the case's namespace, never default, and the overlay's claims follow it
func TestRenamespaceStorageClass(t *testing.T) {
	const from, to, run = "sd-gt-abcd1234-st-x", "sd-gt-abcd1234-st-x-eks", "abcd1234"
	in := `apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: gp3
  annotations:
    storageclass.kubernetes.io/is-default-class: "true"
provisioner: ebs.csi.aws.com
volumeBindingMode: WaitForFirstConsumer
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: named
  namespace: ` + from + `
spec:
  storageClassName: gp3
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: classless
  namespace: ` + from + `
spec: {}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: cluster
  namespace: ` + from + `
spec:
  storageClassName: standard
`
	out, err := Renamespace([]byte(in), from, to, run)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	class := RunClass(to, "gp3")
	for _, want := range []string{"name: " + class + "\n", ClassNameKey + ": gp3", NamespaceLabel + ": " + to, "storageClassName: standard"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "is-default-class") || strings.Count(s, "storageClassName: "+class) != 2 {
		t.Errorf("the class stayed default, or the claims didnt follow it:\n%s", s)
	}
	for name, doc := range map[string]string{
		"a class that binds at once":     "kind: StorageClass\nmetadata:\n  name: gp3\nvolumeBindingMode: Immediate\n",
		"a class that sets no binding":   "kind: StorageClass\nmetadata:\n  name: gp3\n",
		"a class with a namespace":       "kind: StorageClass\nmetadata:\n  name: gp3\n  namespace: " + from + "\nvolumeBindingMode: WaitForFirstConsumer\n",
		"a class with no name":           "kind: StorageClass\nmetadata: {}\nvolumeBindingMode: WaitForFirstConsumer\n",
		"two default classes":            "kind: StorageClass\nmetadata:\n  name: a\n  annotations:\n    storageclass.kubernetes.io/is-default-class: \"true\"\nvolumeBindingMode: WaitForFirstConsumer\n---\nkind: StorageClass\nmetadata:\n  name: b\n  annotations:\n    storageclass.kubernetes.io/is-default-class: \"true\"\nvolumeBindingMode: WaitForFirstConsumer\n",
		"a Deployment mounting a claim":  "kind: Deployment\nmetadata:\n  name: shop\n  namespace: " + from + "\nspec:\n  template:\n    spec:\n      volumes:\n      - name: d\n        persistentVolumeClaim:\n          claimName: named\n",
		"a Pod with an ephemeral volume": "kind: Pod\nmetadata:\n  name: shop\n  namespace: " + from + "\nspec:\n  volumes:\n  - name: d\n    ephemeral: {}\n",
	} {
		if _, err := Renamespace([]byte(doc), from, to, run); err == nil {
			t.Errorf("%s was let through", name)
		}
	}
}

// check the storage-class normalizer reads the claim's class, the defaults and the admitted class, and names a run class by its own name
func TestNormalizeStorageClass(t *testing.T) {
	f := Fact{Probe: "storage-class", Cloud: "aws", Run: "r", Raw: map[string]json.RawMessage{
		"claim": json.RawMessage(`{"spec":{"storageClassName":"sd-gt-r-x-eks-gp3"},"status":{"phase":"Pending"}}`),
		"storageclasses": json.RawMessage(`{"items":[
			{"metadata":{"name":"sd-gt-r-x-eks-gp3","annotations":{"setdrift.io/e2e-class":"gp3"}},"provisioner":"ebs.csi.aws.com","parameters":{"type":"gp3","iops":"3000"},"volumeBindingMode":"WaitForFirstConsumer"},
			{"metadata":{"name":"standard","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}},"provisioner":"ebs.csi.aws.com"},
			{"metadata":{"name":"old","annotations":{"storageclass.beta.kubernetes.io/is-default-class":"true"}},"provisioner":"kubernetes.io/aws-ebs"}]}`),
		"admitted": json.RawMessage(`{"spec":{"storageClassName":"standard"}}`),
	}}
	got, err := Normalize(f)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"claim_class": "gp3", "claim_phase": "Pending", "class_exists": "true", "provisioner": "ebs.csi.aws.com",
		"parameters": `{"iops":"3000","type":"gp3"}`, "disk_type": "gp3", "binding_mode": "WaitForFirstConsumer", "default_classes": "old,standard", "admitted_class": "standard"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s=%q, want %q", k, got[k], v)
		}
	}
	f.Raw["claim"] = json.RawMessage(`{"spec":{},"status":{"phase":"Pending"}}`)
	f.Raw["storageclasses"] = json.RawMessage(`{"items":[]}`)
	f.Raw["admitted"] = json.RawMessage(`{"spec":{}}`)
	if got, err = Normalize(f); err != nil || got["claim_class"] != "none" || got["class_exists"] != "false" || got["default_classes"] != "none" || got["admitted_class"] != "none" {
		t.Errorf("a claim naming none, on a cluster with no class, gave %v %v", got, err)
	}
	f.Raw["claim"] = json.RawMessage(`{"spec":{}}`)
	if _, err = Normalize(f); err == nil {
		t.Error("a claim with no phase normalized")
	}
}

// check the disk-baseline normalizer reads each cloud's disk as its API names the type, IOPS and throughput
func TestNormalizeDiskBaseline(t *testing.T) {
	claim := json.RawMessage(`{"spec":{"storageClassName":"managed-csi"}}`)
	class := json.RawMessage(`{"metadata":{"name":"managed-csi"}}`)
	for _, tc := range []struct {
		cloud, disk string
		want        [3]string
	}{
		{"azure", `{"sku":{"name":"StandardSSD_LRS"},"diskIopsReadWrite":500,"diskMBpsReadWrite":100}`, [3]string{"StandardSSD_LRS", "500", "100"}},
		{"aws", `{"VolumeType":"gp3","Iops":3000,"Throughput":125}`, [3]string{"gp3", "3000", "125"}},
		{"aws", `{"VolumeType":"st1","Iops":null}`, [3]string{"st1", "none", "none"}},
		{"gcp", `{"type":"https://www.googleapis.com/compute/v1/projects/shop/zones/us-central1-a/diskTypes/hyperdisk-balanced","provisionedIops":"3000","provisionedThroughput":"140"}`, [3]string{"hyperdisk-balanced", "3000", "140"}},
	} {
		got, err := Normalize(Fact{Probe: "disk-baseline", Cloud: tc.cloud, Raw: map[string]json.RawMessage{"claim": claim, "class": class, "disk": json.RawMessage(tc.disk)}})
		if err != nil {
			t.Errorf("%s: %v", tc.cloud, err)
			continue
		}
		if g := [3]string{got["disk_type"], got["iops"], got["throughput"]}; g != tc.want || got["claim_class"] != "managed-csi" {
			t.Errorf("%s: %v, want %v", tc.cloud, got, tc.want)
		}
	}
	for name, disk := range map[string]string{"no type": `{"Iops":3000}`, "IOPS that arent a number": `{"VolumeType":"gp3","Iops":"lots"}`} {
		if _, err := Normalize(Fact{Probe: "disk-baseline", Cloud: "aws", Raw: map[string]json.RawMessage{"claim": claim, "class": class, "disk": json.RawMessage(disk)}}); err == nil {
			t.Errorf("a disk with %s normalized", name)
		}
	}
}

// check a probe that makes a disk adds its cost on each side it runs, and a read adds none
func TestEstimateProbeCost(t *testing.T) {
	base := PlanItem{Case: "c", Cloud: "azure", Cluster: "fixture", Probe: "storage-class", TargetProbe: "storage-class", Runs: []Run{{Target: "eks/standard"}}}
	disk := base
	disk.Probe, disk.TargetProbe = "disk-baseline", "disk-baseline"
	a, b := Estimate([]PlanItem{base}), Estimate([]PlanItem{disk})
	if d := b["azure"] - a["azure"]; d < 0.0099 || d > 0.0101 {
		t.Errorf("the source's disk added $%.4f, want $0.01", d)
	}
	if d := b["aws"] - a["aws"]; d < 0.0099 || d > 0.0101 {
		t.Errorf("the target's disk added $%.4f, want $0.01", d)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
