// tests that the profile lists the CSI drivers by their CSIDriver objects, the clouds' runtime threat detection by their agents and GKE's Policy Controller by its labels

package profile

import (
	"slices"
	"testing"
)

// check that each feature's marker lists it, and that look-alikes don't
func TestBuildStoragePolicySecurity(t *testing.T) {
	for _, c := range []struct {
		name string
		docs []string
		want []string
	}{
		{"csi drivers", []string{`
apiVersion: storage.k8s.io/v1
kind: CSIDriver
metadata: {name: fsx.csi.aws.com}
`, `
apiVersion: storage.k8s.io/v1
kind: CSIDriver
metadata: {name: blob.csi.azure.com}
`, `
apiVersion: storage.k8s.io/v1
kind: CSIDriver
metadata: {name: lustre.csi.storage.gke.io}
`}, []string{
			"storage aws-fsx-csi-driver <- storage.k8s.io/CSIDriver fsx.csi.aws.com",
			"storage azureblob-csi-driver <- storage.k8s.io/CSIDriver blob.csi.azure.com",
			"storage gke-managed-lustre-csi-driver <- storage.k8s.io/CSIDriver lustre.csi.storage.gke.io",
		}},
		// a driver the table has no row for is a CSI driver of the profile's, not a component
		{"other driver", []string{`
apiVersion: storage.k8s.io/v1
kind: CSIDriver
metadata: {name: driver.longhorn.io}
`}, nil},
		{"guardduty", []string{workloadDoc("DaemonSet", "amazon-guardduty", "aws-guardduty-agent", "602401143452.dkr.ecr.us-east-1.amazonaws.com/aws-guardduty-agent:v1.17.4")},
			[]string{"security guardduty-runtime-monitoring <- apps/DaemonSet amazon-guardduty/aws-guardduty-agent"}},
		{"guardduty elsewhere", []string{workloadDoc("DaemonSet", "kube-system", "aws-guardduty-agent", "acme/shop:v1")}, nil},
		{"defender", []string{workloadDoc("DaemonSet", "kube-system", "microsoft-defender-publisher-ds", "mcr.microsoft.com/azuredefender/stable/security-publisher:1.0.209")},
			[]string{"security defender-for-containers <- apps/DaemonSet kube-system/microsoft-defender-publisher-ds"}},
		{"container threat detection", []string{workloadDoc("DaemonSet", "kube-system", "container-watcher", "gke.gcr.io/watcher-daemonset:ktd_release.watcher.v0.0.1")},
			[]string{"security container-threat-detection <- apps/DaemonSet kube-system/container-watcher"}},
		{"policy controller", []string{`
apiVersion: apps/v1
kind: Deployment
metadata:
  name: gatekeeper-controller-manager
  namespace: gatekeeper-system
  labels: {app.kubernetes.io/managed-by: anthospolicycontroller.googleapis.com}
`}, []string{"policy gke-policy-controller <- apps/Deployment gatekeeper-system/gatekeeper-controller-manager"}},
		{"policy bundle", []string{`
apiVersion: constraints.gatekeeper.sh/v1beta1
kind: K8sAllowedRepos
metadata:
  name: shop-repos
  labels: {policycontroller.gke.io/bundleName: cis-gke-v1.5.0}
`}, []string{"policy gke-policy-controller <- constraints.gatekeeper.sh/K8sAllowedRepos shop-repos"}},
	} {
		var got []string
		for _, k := range Build(objects(t, c.docs...)).Components {
			got = append(got, k.Role+" "+k.Name+" <- "+k.Workload)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: components %v, want %v", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
