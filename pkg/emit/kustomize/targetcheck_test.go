// tests that the export records the kube-system uid verify's target check needs only when the snapshot has the kube-system Namespace

package kustomize

import (
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that an export taken with -n kube-system,shop keeps kube-system's uid, not shop's, and one taken with -n shop records none, so verify turns the target check off
func TestExportInfoKubeSystemByNamespaces(t *testing.T) {
	ns := func(name, uid string) *snapshotv1alpha1.Resource {
		r := resource("Namespace", "", name, false)
		r.SourceUid = uid
		return r
	}
	cm := resource("ConfigMap", "shop", "settings", false)
	cm.SourceUid = "uid-settings"
	for _, c := range []struct {
		name string
		res  []*snapshotv1alpha1.Resource
		want string
	}{
		{"-n kube-system,shop", []*snapshotv1alpha1.Resource{ns("kube-system", "uid-kube-system"), ns("shop", "uid-shop"), cm}, "uid-kube-system"},
		{"-n shop,kube-system", []*snapshotv1alpha1.Resource{ns("shop", "uid-shop"), cm, ns("kube-system", "uid-kube-system")}, "uid-kube-system"},
		{"-n shop", []*snapshotv1alpha1.Resource{ns("shop", "uid-shop"), cm}, ""},
	} {
		s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: c.res}
		// invoking exportInfo, its defined in exportinfo.go
		if got := exportInfo(s).KubeSystemUID; got != c.want {
			t.Errorf("%s: kube-system uid %q, want %q", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
