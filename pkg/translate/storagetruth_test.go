// tests storage classes against what each cloud's CSI driver reads, the expected results taken from the drivers' sources, not from SetDrift's tables

package translate

import (
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// zonedClass is an EKS class pinned to one zone by the EBS driver's own topology key
// the key and its zone name are AWS's: kubernetes-sigs/aws-ebs-csi-driver@v1.70.0 pkg/driver/driver.go:52-68 names topology.kubernetes.io/zone and the deprecated topology.ebs.csi.aws.com/zone,
// GKE's driver reports topology.gke.io/zone (kubernetes-sigs/gcp-compute-persistent-disk-csi-driver@v1.26.15 pkg/constants/constants.go:27) with zones like us-central1-a,
// and Azure's topology.disk.csi.azure.com/zone with zones like eastus2-1 (kubernetes-sigs/azuredisk-csi-driver@v1.36.4 deploy/example/topology/README.md:7)
const zonedClass = `apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: fast}
provisioner: ebs.csi.aws.com
parameters: {type: gp3}
volumeBindingMode: WaitForFirstConsumer
allowedTopologies:
- matchLabelExpressions:
  - key: topology.ebs.csi.aws.com/zone
    values: [us-east-1a]`

// check that a class pinned to the source's zones isn't copied to another cloud, where no node has that key or zone and its claims would stay Pending
// the user decides, and leave-out takes the pin off the class, with what was lost said
func TestAllowedTopologiesCrossCloud(t *testing.T) {
	for _, to := range []platform.Distribution{platform.GKE, platform.AKS} {
		r := translateObjs(t, platform.EKS, to, nil, Source{}, zonedClass)
		d := decisionFor(r, "storage-zones/fast")
		if d == nil || !slices.Equal(d.Options, []string{LeaveOut}) || d.Default != "" || !strings.Contains(d.What, "us-east-1a") {
			t.Fatalf("%s: %+v", to, r.Decisions)
		}
		d.Choose = LeaveOut
		r = translateObjs(t, platform.EKS, to, []Decision{*d}, Source{}, zonedClass)
		p := patchFor(r, "StorageClass", "fast")
		if p == nil || opAt(p, "/allowedTopologies") == nil || opAt(p, "/allowedTopologies").Op != "remove" {
			t.Fatalf("%s: the pin stays: %+v", to, p)
		}
		if !slices.ContainsFunc(r.Lost, func(l Lost) bool { return strings.Contains(l.What, "fast") && strings.Contains(l.Why, "us-east-1a") }) {
			t.Errorf("%s: lost %+v", to, r.Lost)
		}
	}
	// target-defaults takes the target's zones without asking, said in what was lost
	r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{Mode: ModeTargetDefaults}, zonedClass)
	if decisionFor(r, "storage-zones/fast") != nil {
		t.Errorf("target-defaults asked: %+v", r.Decisions)
	}
	if p := patchFor(r, "StorageClass", "fast"); p == nil || opAt(p, "/allowedTopologies") == nil {
		t.Errorf("target-defaults kept the pin: %+v", p)
	}
}

// check that EBS's newer volume types read as their kind of storage, not as a class SetDrift doesn't know
// aws-ebs-csi-driver@v1.70.0 pkg/cloud/cloud.go:61-68 names gp3a a general purpose SSD and io2a a provisioned IOPS SSD, docs/parameters.md:11 lists both for type
func TestEBSNewTypes(t *testing.T) {
	for typ, tier := range map[string]string{"gp3a": "general-ssd", "io2a": "premium-ssd"} {
		cls := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: " + typ + "}"
		r := translateObjs(t, platform.EKS, platform.GKE, nil, Source{}, cls)
		if d := decisionFor(r, "storage/fast"); d != nil {
			t.Errorf("%s: asked as unknown: %+v", typ, d)
		}
		p := patchFor(r, "StorageClass", "fast")
		if p == nil || !strings.Contains(strings.Join(p.Why, " "), "("+tier+")") {
			t.Errorf("%s: %+v", typ, p)
		}
	}
}

// check that an EBS Multi-AZ class reads as keeping its disks in several zones, so the user decides on a target that keeps each in one
// aws-ebs-csi-driver@v1.70.0 pkg/driver/controller.go:238-243 takes configurationType multi-az-1, docs/parameters.md:28 says it keeps a standby in a second zone
func TestEBSMultiAZ(t *testing.T) {
	cls := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: ebs.csi.aws.com\nparameters: {type: gp3, configurationType: multi-az-1}"
	r := translateObjs(t, platform.EKS, platform.AKS, nil, Source{}, cls)
	if d := decisionFor(r, "zone-redundancy/fast"); d == nil || !strings.Contains(d.What, "multi-az-1") {
		t.Fatalf("%+v", r.Decisions)
	}
	// the setting is the zone decision's, not a dropped one
	if slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "configurationType=multi-az-1") }) {
		t.Errorf("noted as dropped: %q", r.Notes)
	}
}

// check that gp3a, io2a and configurationType are read for the open-source driver only, the one whose source has them, and gp3a's least IOPS is its own, with the 125 MiB/s AWS gives it
// gp3a's least is 1,000 IOPS and 125 MiB/s, https://docs.aws.amazon.com/ebs/latest/userguide/general-purpose.html
// aws-ebs-csi-driver@v1.70.0 pkg/cloud/cloud.go:61-68 names gp3a and io2a, :89 and :3307-3309 give gp3a 1000 IOPS at least, gp3 3000, pkg/driver/controller.go:238-243 reads configurationType
// EKS Auto Mode's ebs.csi.eks.amazonaws.com and the in-tree kubernetes.io/aws-ebs aren't that driver, so nothing is claimed for them
func TestEBSOpenSourceOnly(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, st := m.TierOf("ebs.csi.aws.com", map[string]string{"type": "gp3a"}); st == nil || st.Performance == nil || st.Performance.BaseIOPS != 1000 || st.Performance.BaseThroughput != 125 {
		t.Errorf("gp3a: %+v", st)
	}
	if _, st := m.TierOf("ebs.csi.aws.com", map[string]string{"type": "gp3"}); st == nil || st.Performance.BaseIOPS != 3000 {
		t.Errorf("gp3: %+v", st)
	}
	for _, prov := range []string{"ebs.csi.eks.amazonaws.com", "kubernetes.io/aws-ebs"} {
		for _, typ := range []string{"gp3a", "io2a"} {
			if tier, _ := m.TierOf(prov, map[string]string{"type": typ}); tier != "" {
				t.Errorf("%s %s read as %s", prov, typ, tier)
			}
		}
		if _, st := m.TierOf(prov, map[string]string{"type": "gp3"}); st == nil || st.ZoneParameter != "" {
			t.Errorf("%s reads configurationType: %+v", prov, st)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
