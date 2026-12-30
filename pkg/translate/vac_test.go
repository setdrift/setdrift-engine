// tests that a VolumeAttributesClass of another platform's driver is written for the target's, or left out with its claims' name for it

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// vacObjects are the gap hunt's probe in1, a gp3 class, an io2 VolumeAttributesClass at 40000 IOPS, and a claim naming both
func vacObjects(t *testing.T) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{u(t, `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: fast}
provisioner: ebs.csi.aws.com
parameters: {type: gp3}`), u(t, `
apiVersion: storage.k8s.io/v1
kind: VolumeAttributesClass
metadata: {name: io2-fast}
driverName: ebs.csi.aws.com
parameters: {type: io2, iops: "40000"}`), u(t, `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {storageClassName: fast, volumeAttributesClassName: io2-fast, accessModes: [ReadWriteOnce], resources: {requests: {storage: 100Gi}}}`)}
}

// check that a gp3 class becomes GKE's driver with its IOPS and throughput under the names GKE's VolumeAttributesClass reads, the throughput in Mi, and the claim keeps its name
// GKE's driver reads a bare throughput as bytes, kubernetes-sigs/gcp-compute-persistent-disk-csi-driver@7c31624 pkg/parameters/parameters.go:305-336 and pkg/convert/convert.go:21-37
func TestVACToGKE(t *testing.T) {
	objs := vacObjects(t)
	objs[1].Object["parameters"] = map[string]any{"type": "gp3", "iops": "6000", "throughput": "250"}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "storage-attributes/io2-fast", Choose: AsIs}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "VolumeAttributesClass", "io2-fast")
	if p == nil || p.Delete || opAt(p, "/driverName") == nil || opAt(p, "/driverName").Value != "pd.csi.storage.gke.io" {
		t.Fatalf("patch %+v", p)
	}
	if params := opAt(p, "/parameters").Value.(map[string]any); params["iops"] != "6000" || params["throughput"] != "250Mi" || len(params) != 2 {
		t.Errorf("parameters %+v", params)
	}
	if !strings.Contains(notes(r), "settings type=gp3 don't carry over") {
		t.Errorf("notes %s", notes(r))
	}
	if c := patchFor(r, "PersistentVolumeClaim", "data"); c != nil && opAt(c, "/spec/volumeAttributesClassName") != nil {
		t.Errorf("claim changed %+v", c)
	}
}

// belowVAC answers the left-out VolumeAttributesClass's storage-floor below-source
var belowVAC = []Decision{{Feature: "storage-floor/VolumeAttributesClass/io2-fast", Choose: BelowSource}}

// check that on AKS without zones, whose Premium SSD takes no IOPS, leaving the class out is the below-source decision, with no default, which SetDrift can't say the claims' StorageClass holds
// and below-source leaves it out, the claim losing its name for it, so it provisions
func TestVACLeftOutOnAKS(t *testing.T) {
	r, err := Translate(vacObjects(t), platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "storage-floor/VolumeAttributesClass/io2-fast"); d == nil || d.Default != "" || !strings.Contains(d.What, "iops=40000") {
		t.Errorf("decision %+v", d)
	}
	if p := patchFor(r, "VolumeAttributesClass", "io2-fast"); p != nil {
		t.Errorf("left out undecided %+v", p)
	}
	r, err = Translate(vacObjects(t), platform.EKS, platform.AKS, load(t), belowVAC, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "VolumeAttributesClass", "io2-fast"); p == nil || !p.Delete {
		t.Errorf("class %+v", p)
	}
	if c := patchFor(r, "PersistentVolumeClaim", "data"); c == nil || opAt(c, "/spec/volumeAttributesClassName") == nil {
		t.Errorf("claim %+v", c)
	}
	// with the target's zones, Premium SSD v2 takes the IOPS, and io2's 4,000 MiB/s from them, 0.256 an IOPS, is above its 2,000 MB/s, so it's asked, below-source writing 2,000
	// https://docs.aws.amazon.com/ebs/latest/userguide/provisioned-iops.html read 2026-12-29
	r, _ = Translate(vacObjects(t), platform.EKS, platform.AKS, load(t), nil, Source{Profile: zonal(platform.AKS)})
	if d := decisionOf(r, "storage-floor/VolumeAttributesClass/io2-fast"); d == nil || d.Default != "" || !strings.Contains(d.What, "the throughput iops 40000 gives, 4000 MiB/s (4195 MB/s) is above 2000") {
		t.Errorf("zonal decision %+v", d)
	}
	r, _ = Translate(vacObjects(t), platform.EKS, platform.AKS, load(t), belowVAC, Source{Profile: zonal(platform.AKS)})
	p := patchFor(r, "VolumeAttributesClass", "io2-fast")
	if p == nil || p.Delete || opAt(p, "/parameters").Value.(map[string]any)["DiskIOPSReadWrite"] != "40000" || opAt(p, "/parameters").Value.(map[string]any)["DiskMBpsReadWrite"] != "2000" {
		t.Errorf("zonal %+v", p)
	}
}

// check that a left-out class's name comes off wherever a claim spec names it, a Pod template's ephemeral volume and an operator's own kind, not only a claim and StatefulSet template
func TestVACNameOffEveryClaimSpec(t *testing.T) {
	objs := append(vacObjects(t), u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers: [{name: app, image: acme/web}]
      volumes:
      - name: scratch
        ephemeral:
          volumeClaimTemplate:
            spec: {storageClassName: fast, volumeAttributesClassName: io2-fast, accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}`), u(t, `
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata: {name: orders, namespace: shop}
spec:
  instances: 3
  storage:
    pvcTemplate: {storageClassName: fast, volumeAttributesClassName: io2-fast, accessModes: [ReadWriteOnce], resources: {requests: {storage: 100Gi}}}`))
	r, err := Translate(objs, platform.EKS, platform.AKS, load(t), belowVAC, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "Deployment", "web"); p == nil || opAt(p, "/spec/template/spec/volumes/0/ephemeral/volumeClaimTemplate/spec/volumeAttributesClassName") == nil {
		t.Errorf("ephemeral claim kept the name: %+v", p)
	}
	if p := patchFor(r, "Cluster", "orders"); p == nil || opAt(p, "/spec/storage/pvcTemplate/volumeAttributesClassName") == nil {
		t.Errorf("operator's claim spec kept the name: %+v", p)
	}
}

// check that a class moved to GKE's dynamic class, which comes out as pd-balanced on a machine without Hyperdisk, whose driver refuses IOPS there, is a decision, and leave-out takes it and its name off the claims
// kubernetes-sigs/gcp-compute-persistent-disk-csi-driver@7c31624 pkg/gce-pd-csi-driver/controller.go:434-463
func TestVACDynamicOnGKEAsked(t *testing.T) {
	objs := vacObjects(t)
	objs[1].Object["parameters"] = map[string]any{"type": "gp3", "iops": "6000"}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "storage-attributes/io2-fast"); d == nil || d.Default != "" || !strings.Contains(d.What, "pd-balanced") {
		t.Fatalf("decision %+v", d)
	}
	r, _ = Translate(objs, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "storage-attributes/io2-fast", Choose: LeaveOut}}, Source{})
	if p := patchFor(r, "VolumeAttributesClass", "io2-fast"); p == nil || !p.Delete {
		t.Errorf("class %+v", p)
	}
	if c := patchFor(r, "PersistentVolumeClaim", "data"); c == nil || opAt(c, "/spec/volumeAttributesClassName") == nil {
		t.Errorf("claim %+v", c)
	}
}

// gkeVAC is a Hyperdisk Balanced class and a VolumeAttributesClass setting the throughput as written, with a claim naming both
func gkeVAC(t *testing.T, thr string) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{u(t, `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: fast}
provisioner: pd.csi.storage.gke.io
parameters: {type: hyperdisk-balanced}`), u(t, `
apiVersion: storage.k8s.io/v1
kind: VolumeAttributesClass
metadata: {name: hd-fast}
driverName: pd.csi.storage.gke.io
parameters: {type: hyperdisk-balanced, iops: "6000", throughput: "`+thr+`"}`), u(t, `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {storageClassName: fast, volumeAttributesClassName: hd-fast, accessModes: [ReadWriteOnce], resources: {requests: {storage: 100Gi}}}`)}
}

// check that GKE's throughput, a Kubernetes quantity its driver rounds up to MiB, carries to EKS in MiB/s whatever unit its written in, and a bare number, which GKE reads as bytes, is said
// kubernetes-sigs/gcp-compute-persistent-disk-csi-driver@7c31624 pkg/parameters/parameters.go:322 and pkg/convert/convert.go:31-37
func TestVACQuantitiesFromGKE(t *testing.T) {
	for _, c := range []struct {
		thr, want string
		bare      bool
	}{{"250Mi", "250", false}, {"0.25Gi", "256", false}, {"262144000", "250", true}, {"256000k", "245", false}} {
		r, err := Translate(gkeVAC(t, c.thr), platform.GKE, platform.EKS, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		p := patchFor(r, "VolumeAttributesClass", "hd-fast")
		if p == nil || p.Delete || opAt(p, "/parameters") == nil {
			t.Fatalf("%s: patch %+v, decisions %+v", c.thr, p, r.Decisions)
		}
		if params := opAt(p, "/parameters").Value.(map[string]any); params["iops"] != "6000" || params["throughput"] != c.want {
			t.Errorf("%s: parameters %+v, want throughput %s", c.thr, params, c.want)
		}
		if said := strings.Contains(notes(r), "is a bare number, which its driver reads as bytes"); said != c.bare {
			t.Errorf("%s: bare number said %v, notes %s", c.thr, said, notes(r))
		}
	}
}

// check that a throughput EBS's driver can't read, written with a unit it refuses, is said with what to set by hand, never dropped without a word
// kubernetes-sigs/aws-ebs-csi-driver@62cb4855714e pkg/driver/controller_modify_volume.go:204
func TestVACUnreadThroughputSaid(t *testing.T) {
	objs := vacObjects(t)
	objs[1].Object["parameters"] = map[string]any{"type": "gp3", "iops": "6000", "throughput": "250Mi"}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "storage-attributes/io2-fast", Choose: AsIs}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes(r), "io2-fast's throughput isn't a whole number SetDrift can read") {
		t.Errorf("notes %s", notes(r))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
