// tests the inventory of volumes, load balancers and Helm releases built from the objects

package inventory

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// obj takes a raw manifest and wraps it in an Object
func obj(m map[string]any) *resource.Object {
	return resource.New(&unstructured.Unstructured{Object: m})
}

// check that bound claims give volumes with their CSI or in-tree ids, zone and StatefulSet, pending ones none, and only LoadBalancer Services and Ingresses give addresses
func TestBuild(t *testing.T) {
	objs := []*resource.Object{
		obj(map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": map[string]any{"name": "db", "namespace": "shop"},
			"spec": map[string]any{"volumeClaimTemplates": []any{map[string]any{"metadata": map[string]any{"name": "data"}}}}}),
		obj(map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": "data-db-0", "namespace": "shop"},
			"spec":   map[string]any{"volumeName": "pv-1", "storageClassName": "gp3", "accessModes": []any{"ReadWriteOnce"}},
			"status": map[string]any{"capacity": map[string]any{"storage": "10Gi"}}}),
		obj(map[string]any{"apiVersion": "v1", "kind": "PersistentVolume",
			"metadata": map[string]any{"name": "pv-1", "annotations": map[string]any{"pv.kubernetes.io/provisioned-by": "ebs.csi.eks.amazonaws.com"}},
			"spec": map[string]any{"persistentVolumeReclaimPolicy": "Delete", "volumeMode": "Filesystem",
				"csi": map[string]any{"driver": "ebs.csi.eks.amazonaws.com", "volumeHandle": "vol-0123456789abcdef0", "fsType": "ext4"},
				"nodeAffinity": map[string]any{"required": map[string]any{"nodeSelectorTerms": []any{map[string]any{"matchExpressions": []any{
					map[string]any{"key": "topology.kubernetes.io/zone", "operator": "In", "values": []any{"us-east-2a"}}}}}}}}}),
		// in-tree EBS, bound
		obj(map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": "legacy", "namespace": "shop"},
			"spec": map[string]any{"volumeName": "pv-2"}}),
		obj(map[string]any{"apiVersion": "v1", "kind": "PersistentVolume", "metadata": map[string]any{"name": "pv-2"},
			"spec": map[string]any{"capacity": map[string]any{"storage": "5Gi"}, "storageClassName": "gp2",
				"awsElasticBlockStore": map[string]any{"volumeID": "aws://us-east-2b/vol-0aaaaaaaaaaaaaaaa"}}}),
		// pending, no volume yet
		obj(map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": "pending", "namespace": "shop"}}),
		// bound, but its volume was not collected, like with -n
		obj(map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": "scoped", "namespace": "shop"},
			"spec": map[string]any{"volumeName": "pv-3"}}),
		obj(map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web", "namespace": "shop"},
			"spec":   map[string]any{"type": "LoadBalancer"},
			"status": map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"hostname": "a.elb.amazonaws.com"}}}}}),
		obj(map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "internal", "namespace": "shop"},
			"status": map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": "10.0.0.1"}}}}}),
		obj(map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": map[string]any{"name": "web", "namespace": "shop"},
			"status": map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": "1.2.3.4"}}}}}),
	}
	// invoking Build on the objects, its defined in inventory.go
	inv := Build(objs)
	// checking that the three bound claims gave volumes, the pending one none
	if len(inv.Volumes) != 3 {
		t.Fatalf("volumes %v", inv.Volumes)
	}
	v := inv.Volumes[0]
	// checking if the CSI volume has its claim, StatefulSet, id, zone, size, class, policy and filesystem
	if v.Claim != "data-db-0" || v.StatefulSet != "db" || v.VolumeHandle != "vol-0123456789abcdef0" || v.Zone != "us-east-2a" ||
		v.Capacity != "10Gi" || v.StorageClass != "gp3" || v.ReclaimPolicy != "Delete" || !v.DynamicallyProvisioned || v.FsType != "ext4" {
		t.Errorf("csi volume %v", v)
	}
	// checking that the in-tree volume keeps only its id, and takes capacity and class from the volume
	if l := inv.Volumes[1]; l.Claim != "legacy" || l.VolumeHandle != "vol-0aaaaaaaaaaaaaaaa" || l.Driver != "kubernetes.io/aws-ebs" || l.Capacity != "5Gi" || l.StorageClass != "gp2" {
		t.Errorf("in-tree volume %v", l)
	}
	// checking that the claim whose volume wasnt collected keeps what the claim says
	if sc := inv.Volumes[2]; sc.Claim != "scoped" || sc.PersistentVolume != "pv-3" || sc.VolumeHandle != "" {
		t.Errorf("uncollected volume %v", sc)
	}
	// checking that the Ingress and the LoadBalancer Service gave addresses, the ClusterIP Service none
	if len(inv.LoadBalancers) != 2 || inv.LoadBalancers[0].Kind != "Ingress" || inv.LoadBalancers[1].Hostnames[0] != "a.elb.amazonaws.com" {
		t.Errorf("load balancers %v", inv.LoadBalancers)
	}
	// checking that no objects give a nil inventory
	if Build(nil) != nil {
		t.Error("empty inventory is not nil")
	}
}

// check that Helm releases are listed sorted, with the chart repository filled in from the annotations when one names it
func TestHelmReleases(t *testing.T) {
	rec := obj(map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "sh.helm.release.v1.web.v3", "namespace": "shop"}})
	rec.HelmRelease = &snapshotv1alpha1.HelmRelease{Namespace: "shop", Name: "web", Chart: "nginx"}
	other := obj(map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "sh.helm.release.v1.api.v1", "namespace": "shop"}})
	other.HelmRelease = &snapshotv1alpha1.HelmRelease{Namespace: "shop", Name: "api", Chart: "api"}
	sa := obj(map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": "web", "namespace": "shop",
		"annotations": map[string]any{"meta.helm.sh/release-name": "web", "setdrift.io/chart-repo": "https://charts.example.com"}}})
	// invoking Build on the two release records and the ServiceAccount, its defined in inventory.go
	inv := Build([]*resource.Object{rec, other, sa})
	// checking if api comes first without a repository, and web gets the repository from its ServiceAccount's annotation
	if len(inv.HelmReleases) != 2 || inv.HelmReleases[0].Name != "api" || inv.HelmReleases[0].Repository != "" ||
		inv.HelmReleases[1].Repository != "https://charts.example.com" {
		t.Errorf("releases %v", inv.HelmReleases)
	}
}

// check a chart repository annotation loses its userinfo, query and fragment, and is dropped when it cant be cleaned or isnt a chart repository
func TestHelmReleaseRepoCleaned(t *testing.T) {
	cases := []struct {
		name string
		repo string
		// want is the recorded repository, empty means its dropped
		want string
	}{
		{"clean kept", "https://charts.example.com", "https://charts.example.com"},
		{"oci kept", "oci://registry.example.com/charts", "oci://registry.example.com/charts"},
		{"user and token", "https://deploy:tok3n-value@charts.example.com/acme", "https://charts.example.com/acme"},
		{"token alone", "https://tok3n-value@charts.example.com", "https://charts.example.com"},
		{"token with ? and #", "https://deploy:t?k#n@charts.example.com/acme", "https://charts.example.com/acme"},
		{"token in the query", "https://charts.example.com/acme?access_token=x", "https://charts.example.com/acme"},
		{"fragment", "oci://registry.example.com/charts#x", "oci://registry.example.com/charts"},
		{"slash in the password dropped", "https://deploy:pa/ss@charts.example.com", ""},
		{"not a URL dropped", "https://charts.example.com:bad port", ""},
		{"no scheme dropped", "charts.example.com", ""},
		{"other scheme dropped", "ssh://charts.example.com", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := obj(map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "sh.helm.release.v1.web.v1", "namespace": "shop"}})
			rec.HelmRelease = &snapshotv1alpha1.HelmRelease{Namespace: "shop", Name: "web", Chart: "shop"}
			sa := obj(map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": "web", "namespace": "shop",
				"annotations": map[string]any{"meta.helm.sh/release-name": "web", "setdrift.io/chart-repo": c.repo}}})
			// invoking Build on the release record and the annotated ServiceAccount, its defined in inventory.go
			inv := Build([]*resource.Object{rec, sa})
			// checking if the recorded repository is the cleaned one
			if got := inv.HelmReleases[0].Repository; got != c.want {
				t.Errorf("repository %q, want %q", got, c.want)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
