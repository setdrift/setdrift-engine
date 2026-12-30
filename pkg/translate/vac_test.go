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

// check that a gp3 class becomes GKE's driver with its IOPS and throughput under the names GKE's VolumeAttributesClass reads, bare numbers, and the claim keeps its name
// kubernetes-sigs/gcp-compute-persistent-disk-csi-driver@7c31624 pkg/parameters/parameters.go:305-336
func TestVACToGKE(t *testing.T) {
	objs := vacObjects(t)
	objs[1].Object["parameters"] = map[string]any{"type": "gp3", "iops": "6000", "throughput": "250"}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "VolumeAttributesClass", "io2-fast")
	if p == nil || p.Delete || opAt(p, "/driverName") == nil || opAt(p, "/driverName").Value != "pd.csi.storage.gke.io" {
		t.Fatalf("patch %+v", p)
	}
	if params := opAt(p, "/parameters").Value.(map[string]any); params["iops"] != "6000" || params["throughput"] != "250" || len(params) != 2 {
		t.Errorf("parameters %+v", params)
	}
	if !strings.Contains(notes(r), "settings type=gp3 don't carry over") {
		t.Errorf("notes %s", notes(r))
	}
	if c := patchFor(r, "PersistentVolumeClaim", "data"); c != nil && opAt(c, "/spec/volumeAttributesClassName") != nil {
		t.Errorf("claim changed %+v", c)
	}
}

// check that on AKS without zones, whose Premium SSD takes no IOPS, the class is left out and the claim loses its name for it, so it provisions
func TestVACLeftOutOnAKS(t *testing.T) {
	r, err := Translate(vacObjects(t), platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "VolumeAttributesClass", "io2-fast"); p == nil || !p.Delete {
		t.Errorf("class %+v", p)
	}
	if c := patchFor(r, "PersistentVolumeClaim", "data"); c == nil || opAt(c, "/spec/volumeAttributesClassName") == nil {
		t.Errorf("claim %+v", c)
	}
	// with the target's zones, Premium SSD v2 takes the IOPS
	r, _ = Translate(vacObjects(t), platform.EKS, platform.AKS, load(t), nil, Source{Profile: zonal(platform.AKS)})
	p := patchFor(r, "VolumeAttributesClass", "io2-fast")
	if p == nil || p.Delete || opAt(p, "/parameters").Value.(map[string]any)["DiskIOPSReadWrite"] != "40000" {
		t.Errorf("zonal %+v", p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
