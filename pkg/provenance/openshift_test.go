// tests the platform rule for OpenShift, with objects shaped like the manifests of an OpenShift release

package provenance

import (
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that what the cluster version operator applies from the release is OpenShift's, a create-only object only until you change it, and nothing without the release's annotation
func TestOpenShift(t *testing.T) {
	// a cluster classified as OpenShift from its API group, and one classified as kubeadm
	openshift := &platform.Stage{Result: platform.Decide(platform.FromServer("v1.33.5", []string{"config.openshift.io"}))}
	kubeadm := &platform.Stage{Result: &platform.Classification{Distribution: platform.Kubeadm, Confidence: platform.HighConfidence}}
	const cvo = "cluster-version-operator"
	release := map[string]string{"include.release.openshift.io/self-managed-high-availability": "true", "include.release.openshift.io/single-node-developer": "true"}
	createOnly := map[string]string{"include.release.openshift.io/self-managed-high-availability": "true", openshiftCreateOnly: "true"}
	checkLocal(t, []localCase{
		{"a release namespace", localObj("v1", "Namespace", "", "openshift-dns-operator", release, cvo), openshift, "openshift", false},
		{"an operator's Deployment from the release", localObj("apps/v1", "Deployment", "openshift-dns-operator", "dns-operator", release, cvo), openshift, "openshift", false},
		{"a release object you edited, which the operator puts back", localObj("apps/v1", "Deployment", "openshift-dns-operator", "dns-operator", release, cvo, "kubectl-edit"), openshift, "openshift", false},
		{"a create-only object as the release made it", localObj("config.openshift.io/v1", "OAuth", "", "cluster", createOnly, cvo), openshift, "openshift", false},
		{"a create-only object you configured", localObj("config.openshift.io/v1", "OAuth", "", "cluster", createOnly, cvo, "kubectl-edit"), openshift, "", true},
		{"a create-only object you configured with a server-side apply", withWrites(localObj("config.openshift.io/v1", "OAuth", "", "cluster", createOnly),
			mfEntry("kubectl", applyOp, 60, contentFields), mfEntry(cvo, updateOp, 0, contentFields)), openshift, "", true},
		{"a create-only object a controller added its finalizer to", withWrites(localObj("config.openshift.io/v1", "OAuth", "", "cluster", createOnly),
			mfEntry(cvo, updateOp, 0, contentFields), mfEntry("shop-controller", updateOp, 60, finalizerFields)), openshift, "openshift", false},
		{"a create-only object you configured in the second it was created", withWrites(localObj("config.openshift.io/v1", "OAuth", "", "cluster", createOnly),
			mfEntry(cvo, updateOp, 0, contentFields), mfEntry("kubectl-edit", updateOp, 0, contentFields)), openshift, "", true},
		{"an include annotation not set to true", localObj("v1", "ConfigMap", "openshift-config", "shop",
			map[string]string{"include.release.openshift.io/self-managed-high-availability": "false"}, "kubectl-client-side-apply"), openshift, "", false},
		{"what an operator created, without the release's annotations", localObj("apps/v1", "DaemonSet", "openshift-dns", "dns-default", nil, "dns-operator"), openshift, "", false},
		{"your Deployment on OpenShift", localObj("apps/v1", "Deployment", "shop", "web", nil, "kubectl-client-side-apply"), openshift, "", false},
		{"the release's annotation on another platform", localObj("apps/v1", "Deployment", "shop", "web", release, "kubectl-client-side-apply"), kubeadm, "", false},
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
