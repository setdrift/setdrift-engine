// tests that translate never writes over a class the target platform comes with, leaving out one that is that class and asking about any other with its name

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// builtinCase takes a source platform, a StorageClass's name and the rest of its YAML, and earlier decisions, translates the class with a claim of it to GKE, and gives back the class's patch and the builtin-class decision, nil when theres none
func builtinCase(t *testing.T, from platform.Distribution, name, rest string, earlier []Decision) (*Patch, *Decision) {
	t.Helper()
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: "+name+"}\n"+rest),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: "+name+", accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}"),
	}
	r, err := Translate(objs, from, platform.GKE, load(t), earlier, Source{})
	if err != nil {
		t.Fatal(err)
	}
	var d *Decision
	for i := range r.Decisions {
		if r.Decisions[i].Feature == "builtin-class/"+name {
			d = &r.Decisions[i]
		}
	}
	return patchFor(r, "StorageClass", name), d
}

// check that a class that is the built-in, another platform's stock class of its kind of storage or GKE's own driver and parameters, with every other field absent, at its default or the built-in's own, is left out with a reason
func TestBuiltinClassLeftOut(t *testing.T) {
	for name, rest := range map[string]string{
		"EKS's stock premium SSD":         "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: io2, iops: \"3000\"}",
		"EKS's, with the API's defaults":  "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: io2, iops: \"3000\"}\nreclaimPolicy: Delete\nvolumeBindingMode: Immediate",
		"GKE's own driver and parameters": "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}",
	} {
		p, d := builtinCase(t, platform.EKS, "premium-rwo", rest, nil)
		if p == nil || !p.Delete || d != nil || !strings.Contains(strings.Join(p.Why, " "), "stands in for it") {
			t.Errorf("%s: patch %+v, decision %+v", name, p, d)
		}
	} // checking if a field the built-in is documented to set, standard-rwo's binding mode, still matches it
	p, d := builtinCase(t, platform.EKS, "standard-rwo", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}\nvolumeBindingMode: WaitForFirstConsumer", nil)
	if p == nil || !p.Delete || d != nil {
		t.Errorf("GKE's standard-rwo with its binding mode: patch %+v, decision %+v", p, d)
	}
}

// check that a class named like the built-in that isn't it is asked about with no default, naming what differs, and isn't written over the target's class or dropped until its chosen
// whatever its driver: another platform's, the target's own or a third party's
func TestBuiltinClassAsks(t *testing.T) {
	for name, c := range map[string]struct {
		from             platform.Distribution
		class, rest, why string
	}{
		"its own IOPS":             {platform.EKS, "premium-rwo", "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: io2, iops: \"16000\"}", "iops=16000"},
		"another kind of storage":  {platform.EKS, "premium-rwo", "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3}", "type=gp3"},
		"a parameter of its own":   {platform.EKS, "premium-rwo", "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: io2, iops: \"3000\", kmsKeyId: acme-key}", "kmsKeyId=acme-key"},
		"Retain":                   {platform.EKS, "standard-rwo", "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3}\nreclaimPolicy: Retain\nvolumeBindingMode: WaitForFirstConsumer\nallowVolumeExpansion: true", "reclaimPolicy=Retain"},
		"mount options":            {platform.EKS, "standard-rwo", "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: gp3}\nmountOptions: [noatime]", "mountOptions"},
		"marked default":           {platform.EKS, "premium-rwo", "provisioner: ebs.csi.eks.amazonaws.com\nparameters: {type: io2, iops: \"3000\"}\nmetadata: {name: premium-rwo, annotations: {storageclass.kubernetes.io/is-default-class: \"true\"}}", "is-default-class=true"},
		"a third-party driver":     {platform.EKS, "premium-rwo", "provisioner: driver.longhorn.io\nparameters: {numberOfReplicas: \"3\"}", "driver.longhorn.io"},
		"a setting not known":      {platform.EKS, "premium-rwo", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}\nallowVolumeExpansion: true", "allowVolumeExpansion=true"},
		"GKE's driver, other disk": {platform.EKS, "premium-rwo", "provisioner: pd.csi.storage.gke.io\nparameters: {type: pd-balanced}", "type=pd-balanced"},
		"a third-party standard":   {platform.AKS, "standard", "provisioner: rancher.io/local-path", "rancher.io/local-path"},
	} {
		from := c.from
		p, d := builtinCase(t, from, c.class, c.rest, nil)
		if d == nil || d.Default != "" || d.Choose != "" || !strings.Contains(d.What, c.why) {
			t.Errorf("%s: want a builtin-class decision with no default naming %s, got %+v", name, c.why, d)
			continue
		}
		if p != nil && (p.Delete || len(p.Ops) > 0) {
			t.Errorf("%s: changed before it was decided: %+v", name, p)
		}
		// checking if choosing leave-out leaves it out
		p, _ = builtinCase(t, from, c.class, c.rest, []Decision{{Feature: "builtin-class/" + c.class, Choose: LeaveOut, Basis: d.Basis}})
		if p == nil || !p.Delete {
			t.Errorf("%s: leave-out chosen, but the class wasn't left out: %+v", name, p)
		}
	}
}

// check that a class named like a built-in of another platform is written on a target that doesn't come with it, the way away from its home platform
func TestBuiltinClassAway(t *testing.T) {
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: premium-rwo}\nprovisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: premium-rwo, accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}"),
	}
	r, err := Translate(objs, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "premium-rwo")
	if p == nil || p.Delete || opAt(p, "/provisioner") == nil {
		t.Errorf("GKE's premium-rwo to EKS: want it written with EKS's provisioner, got %+v", p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
