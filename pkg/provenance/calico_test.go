// tests the platform rule for Calico, with objects shaped like the defaults Calico creates at startup, seen on RKE2 with rke2-canal

package provenance

import (
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that Calico's startup defaults are Calico's on any cluster while only Calico wrote them, and that a changed default, one you created, or another object of Calico's kinds isnt
func TestCalicoDefaults(t *testing.T) {
	// a cluster classified as RKE2 from its server version, and one nothing classified
	rke2 := &platform.Stage{Result: platform.Decide(platform.FromServer("v1.35.2+rke2r1", []string{"k3s.cattle.io"}))}
	unknown := &platform.Stage{}
	const crd = "crd.projectcalico.org/v1"
	checkLocal(t, []localCase{
		{"the default FelixConfiguration", localObj(crd, "FelixConfiguration", "", "default", nil, calicoWriter), rke2, "calico", false},
		{"the default BGPConfiguration", localObj(crd, "BGPConfiguration", "", "default", nil, calicoWriter), rke2, "calico", false},
		{"the default ClusterInformation", localObj(crd, "ClusterInformation", "", "default", nil, calicoWriter), rke2, "calico", false},
		{"the default IPAMConfig", localObj(crd, "IPAMConfig", "", "default", nil, calicoWriter), rke2, "calico", false},
		{"the default IPv4 pool", localObj(crd, "IPPool", "", "default-ipv4-ippool", nil, calicoWriter), rke2, "calico", false},
		{"the default IPv6 pool", localObj(crd, "IPPool", "", "default-ipv6-ippool", nil, calicoWriter), rke2, "calico", false},
		{"the default Tier", localObj(crd, "Tier", "", "default", nil, calicoWriter), rke2, "calico", false},
		{"the kube-admin Tier", localObj(crd, "Tier", "", "kube-admin", nil, calicoWriter), rke2, "calico", false},
		{"the kube-baseline Tier", localObj(crd, "Tier", "", "kube-baseline", nil, calicoWriter), rke2, "calico", false},
		{"a default in Calico's v3 API", localObj("projectcalico.org/v3", "IPAMConfiguration", "", "default", nil, calicoWriter), rke2, "calico", false},
		{"a default on a cluster of any other platform", localObj(crd, "FelixConfiguration", "", "default", nil, calicoWriter), unknown, "calico", false},
		{"a default you edited after", localObj(crd, "FelixConfiguration", "", "default", nil, calicoWriter, "kubectl-edit"), rke2, "", true},
		{"a default you edited after with a server-side apply", withWrites(localObj(crd, "FelixConfiguration", "", "default", nil),
			mfEntry("kubectl", applyOp, 60, contentFields), mfEntry(calicoWriter, updateOp, 0, contentFields)), rke2, "", true},
		{"a default a controller added its finalizer to", withWrites(localObj(crd, "FelixConfiguration", "", "default", nil),
			mfEntry(calicoWriter, updateOp, 0, contentFields), mfEntry("shop-controller", updateOp, 60, finalizerFields)), rke2, "calico", false},
		{"a default you and Calico wrote in one second", withWrites(localObj(crd, "FelixConfiguration", "", "default", nil),
			mfEntry(calicoWriter, updateOp, 0, contentFields), mfEntry("kubectl-edit", updateOp, 0, contentFields)), rke2, "", true},
		{"a default pool you created, Calico wrote later", withWrites(localObj(crd, "IPPool", "", "default-ipv4-ippool", nil),
			mfEntry("kubectl-create", updateOp, 0, contentFields), mfEntry(calicoWriter, updateOp, 60, contentFields)), rke2, "", false},
		{"a default pool you created before Calico started", localObj(crd, "IPPool", "", "default-ipv4-ippool", nil, "kubectl-client-side-apply"), rke2, "", false},
		{"a pool of yours", localObj(crd, "IPPool", "", "shop-pool", nil, calicoWriter), rke2, "", false},
		{"a Tier of yours", localObj(crd, "Tier", "", "shop", nil, calicoWriter), rke2, "", false},
		{"the per-node FelixConfiguration, which Calico creates only with etcd", localObj(crd, "FelixConfiguration", "", "node.shop-server-0", nil, calicoWriter), rke2, "", false},
		{"a default's name in another group", localObj("shop.acme.io/v1", "Tier", "", "default", nil, calicoWriter), rke2, "", false},
		{"a default no one is recorded writing", localObj(crd, "FelixConfiguration", "", "default", nil), rke2, "", false},
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
