// tests the storage parts of the harness without a cloud, a translated StorageClass applied for the run, claims that never make a disk,
// the storage normalizers, and the cost and place of the probe that has the cluster build a disk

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
reclaimPolicy: Delete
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
		"a class that keeps its disks":   "kind: StorageClass\nmetadata:\n  name: gp3\nreclaimPolicy: Retain\nvolumeBindingMode: WaitForFirstConsumer\n",
		"a copy of the consumer Pod":     "kind: Pod\nmetadata:\n  name: sd-gt-consumer\n  namespace: " + from + "\n  labels:\n    setdrift.io/e2e-consumer: \"true\"\nspec:\n  volumes:\n  - name: data\n    persistentVolumeClaim:\n      claimName: named\n",
	} {
		if _, err := Renamespace([]byte(doc), from, to, run); err == nil {
			t.Errorf("%s was let through", name)
		}
	}
}

// check the storage-class normalizer reads the claim's class, the defaults and the admitted class, and names a run class by its own name
func TestNormalizeStorageClass(t *testing.T) {
	f := Fact{Probe: "storage-class", Cloud: "aws", Run: "r", Raw: map[string]json.RawMessage{
		"claim": json.RawMessage(`{"metadata":{"uid":"u1"},"spec":{"storageClassName":"sd-gt-r-x-eks-gp3"},"status":{"phase":"Pending"}}`),
		"storageclasses": json.RawMessage(`{"items":[
			{"metadata":{"name":"sd-gt-r-x-eks-gp3","annotations":{"setdrift.io/e2e-class":"gp3"}},"provisioner":"ebs.csi.aws.com","parameters":{"type":"gp3","iops":"3000"},"volumeBindingMode":"WaitForFirstConsumer"},
			{"metadata":{"name":"standard","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}},"provisioner":"ebs.csi.aws.com"},
			{"metadata":{"name":"old","annotations":{"storageclass.beta.kubernetes.io/is-default-class":"true"}},"provisioner":"kubernetes.io/aws-ebs"}]}`),
		"admitted": json.RawMessage(`{"spec":{"storageClassName":"standard"}}`),
		"events":   json.RawMessage(`{"items":[{"reason":"WaitForFirstConsumer","uid":"u1"}]}`),
	}}
	got, err := Normalize(f)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"claim_class": "gp3", "claim_phase": "Pending", "class_exists": "true", "provisioner": "ebs.csi.aws.com",
		"parameters": `{"iops":"3000","type":"gp3"}`, "disk_type": "gp3", "binding_mode": "WaitForFirstConsumer", "default_classes": "old,standard", "admitted_class": "standard", "binding": "WaitForFirstConsumer"}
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
	f.Raw["claim"] = json.RawMessage(`{"spec":{},"status":{"phase":"Pending"}}`)
	delete(f.Raw, "events")
	if _, err = Normalize(f); err == nil {
		t.Error("a fact with no events normalized")
	}
}

// check the binding is read from what the cluster did with the claim, its events, its volume and the node the scheduler picked, never the class's volumeBindingMode
func TestStorageClassBinding(t *testing.T) {
	for _, c := range []struct {
		name, claim, events, want string
	}{
		{"held for a Pod", `{"metadata":{"uid":"u1"},"status":{"phase":"Pending"}}`, `[{"reason":"WaitForFirstConsumer","uid":"u1"}]`, "WaitForFirstConsumer"},
		{"held for a Pod not scheduled", `{"metadata":{"uid":"u1"},"status":{"phase":"Pending"}}`, `[{"reason":"WaitForPodScheduled","uid":"u1"}]`, "WaitForFirstConsumer"},
		{"provisioning with no node picked", `{"metadata":{"uid":"u1"},"status":{"phase":"Pending"}}`, `[{"reason":"ExternalProvisioning","uid":"u1"}]`, "Immediate"},
		{"provisioned with no node picked", `{"metadata":{"uid":"u1"},"status":{"phase":"Pending"}}`, `[{"reason":"ProvisioningSucceeded","uid":"u1"}]`, "Immediate"},
		{"provisioning on the node picked", `{"metadata":{"uid":"u1","annotations":{"volume.kubernetes.io/selected-node":"n1"}},"status":{"phase":"Pending"}}`, `[{"reason":"Provisioning","uid":"u1"}]`, "none"},
		{"bound with no node picked", `{"metadata":{"uid":"u1"},"spec":{"volumeName":"pvc-1"},"status":{"phase":"Bound"}}`, `[]`, "Immediate"},
		{"bound on the node picked", `{"metadata":{"uid":"u1","annotations":{"volume.kubernetes.io/selected-node":"n1"}},"spec":{"volumeName":"pvc-1"},"status":{"phase":"Bound"}}`, `[]`, "WaitForFirstConsumer"},
		// a class that isnt there goes to provisioning, which fails, so a claim and class translate wrote apart never read as waiting
		{"a class that isnt there", `{"metadata":{"uid":"u1"},"spec":{"storageClassName":"gp3"},"status":{"phase":"Pending"}}`, `[{"reason":"ProvisioningFailed","uid":"u1"}]`, "none"},
		// an event about another object, or a claim of the name before, never says how this one binds
		{"an event of another object", `{"metadata":{"uid":"u1"},"status":{"phase":"Pending"}}`, `[{"reason":"WaitForFirstConsumer","uid":"u2"}]`, "none"},
		{"an event of no uid", `{"metadata":{"uid":"u1"},"status":{"phase":"Pending"}}`, `[{"reason":"WaitForFirstConsumer"}]`, "none"},
		{"no events yet", `{"metadata":{"uid":"u1"},"status":{"phase":"Pending"}}`, `[]`, "none"},
	} {
		f := Fact{Probe: "storage-class", Cloud: "aws", Raw: map[string]json.RawMessage{"claim": json.RawMessage(c.claim), "storageclasses": json.RawMessage(`{"items":[]}`),
			"admitted": json.RawMessage(`{"spec":{}}`), "events": json.RawMessage(`{"items":` + c.events + `}`)}}
		got, err := Normalize(f)
		if err != nil || got["binding"] != c.want {
			t.Errorf("%s: binding %q, want %q, %v", c.name, got["binding"], c.want, err)
		}
	}
	// on a target the binding counts only through the class the run applied from the translation, never the cluster's own class that waits too
	run := `{"items":[{"metadata":{"name":"sd-gt-r-x-gp3","annotations":{"setdrift.io/e2e-class":"gp3"}},"volumeBindingMode":"WaitForFirstConsumer"},
		{"metadata":{"name":"gp2"},"volumeBindingMode":"WaitForFirstConsumer"}]}`
	for class, want := range map[string]string{"sd-gt-r-x-gp3": "WaitForFirstConsumer", "gp2": OtherClass} {
		for side, w := range map[string]string{"target": want, "source": "WaitForFirstConsumer"} {
			f := Fact{Probe: "storage-class", Cloud: "aws", Side: side, Raw: map[string]json.RawMessage{
				"claim":          json.RawMessage(`{"metadata":{"uid":"u1"},"spec":{"storageClassName":"` + class + `"},"status":{"phase":"Pending"}}`),
				"storageclasses": json.RawMessage(run), "admitted": json.RawMessage(`{"spec":{}}`),
				"events": json.RawMessage(`{"items":[{"reason":"WaitForFirstConsumer","uid":"u1"}]}`)}}
			if got, err := Normalize(f); err != nil || got["binding"] != w {
				t.Errorf("a %s claim on %s: binding %q, want %q, %v", side, class, got["binding"], w, err)
			}
		}
	}
}

// check the storage-provision normalizer reads the disk the driver made as Azure shows it, its host caching from the node VM's data disk of that id,
// never the volume's cachingMode, which echoes the translated class, the volume's reclaim policy, and the teardown
func TestNormalizeStorageProvision(t *testing.T) {
	const id = "/subscriptions/0000-1111/resourceGroups/MC_shop/providers/Microsoft.Compute/disks/pvc-1"
	vm := func(disks ...string) json.RawMessage {
		return json.RawMessage(`{"storageProfile":{"dataDisks":[` + strings.Join(disks, ",") + `]}}`)
	}
	attached := func(id, caching string) string {
		return `{"lun":0,"caching":"` + caching + `","managedDisk":{"id":"` + id + `"}}`
	}
	raw := func(disk, teardown string) map[string]json.RawMessage {
		if strings.HasPrefix(disk, "{") {
			disk = `{"id":"` + strings.ToLower(id) + `",` + disk[1:]
		}
		return map[string]json.RawMessage{
			"vm":    vm(attached("/subscriptions/0000-1111/resourceGroups/MC_shop/providers/Microsoft.Compute/disks/pvc-other", "ReadWrite"), attached(id, "None")),
			"claim": json.RawMessage(`{"metadata":{"uid":"u1"},"spec":{"storageClassName":"sd-gt-r-x-aks-gp3"},"status":{"phase":"Bound"}}`),
			"class": json.RawMessage(`{"metadata":{"name":"sd-gt-r-x-aks-gp3","annotations":{"setdrift.io/e2e-class":"gp3"}}}`),
			"pod":   json.RawMessage(`{"status":{"phase":"Running"}}`),
			// the volume's cachingMode says ReadOnly, what the class asked, so a caching read from it fails the want below
			"pv": json.RawMessage(`{"metadata":{"annotations":{"pv.kubernetes.io/provisioned-by":"disk.csi.azure.com"}},"spec":{"claimRef":{"uid":"u1"},` +
				`"csi":{"driver":"disk.csi.azure.com","volumeHandle":"` + id + `","volumeAttributes":{"cachingmode":"ReadOnly","skuname":"PremiumV2_LRS"}},"persistentVolumeReclaimPolicy":"Delete"}}`),
			"node":     json.RawMessage(`{"metadata":{"labels":{"topology.kubernetes.io/zone":"0"}}}`),
			"disk":     json.RawMessage(disk),
			"teardown": json.RawMessage(teardown),
		}
	}
	got, err := Normalize(Fact{Probe: "storage-provision", Cloud: "azure", Raw: raw(`{"sku":{"name":"PremiumV2_LRS"},"diskIopsReadWrite":3000,"diskMBpsReadWrite":125,"zones":["2","1"]}`, `{"disk_after_delete":"NotFound"}`)})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"claim_class": "gp3", "claim_phase": "Bound", "pod_phase": "Running", "driver": "disk.csi.azure.com", "disk_type": "PremiumV2_LRS",
		"iops": "3000", "throughput": "125", "caching": "None", "zones": "1,2", "node_zone": "0", "reclaim_policy": "Delete", "disk_after_delete": "NotFound", "proof": ProofProvisioned}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s=%q, want %q", k, got[k], v)
		}
	}
	if got, err = Normalize(Fact{Probe: "storage-provision", Cloud: "azure", Raw: raw(`{"sku":{"name":"PremiumV2_LRS"}}`, `{}`)}); err != nil || got["zones"] != "none" || got["iops"] != "none" || got["disk_after_delete"] != "none" {
		t.Errorf("a nonzonal disk with no performance and no teardown answer gave %v %v", got, err)
	}
	notAttached, twice := raw(`{"sku":{"name":"PremiumV2_LRS"}}`, `{}`), raw(`{"sku":{"name":"PremiumV2_LRS"}}`, `{}`)
	notAttached["vm"] = vm(attached("/subscriptions/0000-1111/resourceGroups/MC_shop/providers/Microsoft.Compute/disks/pvc-other", "None"))
	twice["vm"] = vm(attached(id, "None"), attached(id, "None"))
	noVM := raw(`{"sku":{"name":"PremiumV2_LRS"}}`, `{}`)
	delete(noVM, "vm")
	// the driver is judged only as the provisioner wrote it on this claim's volume, whose handle is the disk Azure answered for
	pvOf := func(old, new string) map[string]json.RawMessage {
		r := raw(`{"sku":{"name":"PremiumV2_LRS"}}`, `{}`)
		r["pv"] = json.RawMessage(strings.Replace(string(r["pv"]), old, new, 1))
		return r
	}
	for name, f := range map[string]Fact{
		"a disk the node's VM hasnt attached": {Probe: "storage-provision", Cloud: "azure", Raw: notAttached},
		"a disk attached twice":               {Probe: "storage-provision", Cloud: "azure", Raw: twice},
		"no VM read":                          {Probe: "storage-provision", Cloud: "azure", Raw: noVM},
		"a disk with no SKU":                  {Probe: "storage-provision", Cloud: "azure", Raw: raw(`{"diskIopsReadWrite":3000}`, `{}`)},
		"IOPS that arent numbers":             {Probe: "storage-provision", Cloud: "azure", Raw: raw(`{"sku":{"name":"PremiumV2_LRS"},"diskIopsReadWrite":"lots"}`, `{}`)},
		"no teardown":                         {Probe: "storage-provision", Cloud: "azure", Raw: raw(`{"sku":{"name":"PremiumV2_LRS"}}`, `null`)},
		"a volume of another claim":           {Probe: "storage-provision", Cloud: "azure", Raw: pvOf(`"claimRef":{"uid":"u1"}`, `"claimRef":{"uid":"u2"}`)},
		"a volume no provisioner made":        {Probe: "storage-provision", Cloud: "azure", Raw: pvOf(`"annotations":{"pv.kubernetes.io/provisioned-by":"disk.csi.azure.com"}`, `"annotations":{}`)},
		"a volume another driver made":        {Probe: "storage-provision", Cloud: "azure", Raw: pvOf(`provisioned-by":"disk.csi.azure.com"`, `provisioned-by":"file.csi.azure.com"`)},
		"a volume of another disk":            {Probe: "storage-provision", Cloud: "azure", Raw: pvOf(`disks/pvc-1"`, `disks/pvc-9"`)},
		"another cloud":                       {Probe: "storage-provision", Cloud: "aws", Raw: raw(`{"sku":{"name":"PremiumV2_LRS"}}`, `{}`)},
	} {
		if _, err := Normalize(f); err == nil {
			t.Errorf("%s normalized", name)
		}
	}
}

// check a probe that has the cluster build a disk adds its cost on the side it runs, and a read adds none
func TestEstimateProbeCost(t *testing.T) {
	base := PlanItem{Case: "c", Cloud: "aws", Cluster: "fixture", Probe: "storage-class", TargetProbe: "storage-class", Runs: []Run{{Target: "aks"}}}
	disk := base
	disk.TargetProbe = "storage-provision"
	a, b := Estimate([]PlanItem{base}), Estimate([]PlanItem{disk})
	if d := b["azure"] - a["azure"]; d < 0.0099 || d > 0.0101 {
		t.Errorf("the target's disk added $%.4f, want $0.01", d)
	}
	if d := b["aws"] - a["aws"]; d != 0 {
		t.Errorf("the source's read added $%.4f, want none", d)
	}
}

// check a probe that has the cluster build a disk is refused as a case's source probe and on any target but setdrift-fixture
func TestProvisionsOnlyOnTheFixture(t *testing.T) {
	c := &Case{Probe: "storage-class", TargetProbe: "storage-provision", Translate: &Translate{Targets: []string{"aks"}}, Meaning: MeaningExpected}
	good := c.checkProvisions()
	c.Translate.Targets = []string{"aks", "eks/standard"}
	other := c.checkProvisions()
	c.Translate.Targets, c.Probe = []string{"aks"}, "storage-provision"
	source := c.checkProvisions()
	if good != nil || other == nil || source == nil {
		t.Errorf("on the fixture %v, on EKS %v, as the source probe %v", good, other, source)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
