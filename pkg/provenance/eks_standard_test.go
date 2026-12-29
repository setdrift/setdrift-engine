// tests the platform rules on a Standard EKS cluster, one with managed node groups and not Auto Mode, with the add-ons and writers seen in the kept EKS Standard snapshots (2026-12-21)
// and a self-managed Karpenter, whose CRDs, NodePools and EC2NodeClasses stay the user's

package provenance

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the fields of the writes, a component's configuration and a controller's metadata alone, like Karpenter's hash annotations and finalizer
const (
	specFields     = `{"f:spec":{}}`
	metadataFields = `{"f:metadata":{"f:annotations":{},"f:finalizers":{}}}`
)

// check that on a Standard EKS cluster the VPC CNI, kube-proxy, CoreDNS, EBS CSI, Pod Identity and CloudWatch add-ons and aws-auth are EKS's,
// and that the user's StorageClass, Helm releases and a self-managed Karpenter's CRDs, NodePools and EC2NodeClass are the user's, an Auto Mode name or manager on them included
func TestEKSStandard(t *testing.T) {
	// a cluster classified as EKS from its managed node group's nodes, as the kept snapshots were
	eks := &platform.Stage{Result: platform.Decide(platform.FromNodes([]platform.Node{{
		ProviderID: "aws:///us-east-2a/i-0abc",
		Labels:     map[string]string{"eks.amazonaws.com/nodegroup": "shop", "eks.amazonaws.com/capacityType": "ON_DEMAND"},
	}}))}
	if !eks.Result.Is(platform.EKS) {
		t.Fatalf("nodes classified as %s, want EKS", eks.Result.Summary())
	}
	// mk builds an object with the given labels, annotations and writes
	mk := func(apiVersion, kind, ns, name string, labels, ann map[string]string, mf ...metav1.ManagedFieldsEntry) *resource.Object {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
		u.SetNamespace(ns)
		u.SetName(name)
		u.SetLabels(labels)
		u.SetAnnotations(ann)
		u.SetManagedFields(mf)
		return resource.New(u)
	}
	// by is a configuration write by manager m, karpenter is Karpenter's controller writing only its hashes and finalizer
	by := func(m string) metav1.ManagedFieldsEntry { return mfEntry(m, updateOp, 0, specFields) }
	karpenter := mfEntry("karpenter", updateOp, 1, metadataFields)
	addon := map[string]string{"app.kubernetes.io/managed-by": "EKS"}
	release := func(name string) map[string]string {
		return map[string]string{"meta.helm.sh/release-name": name, "meta.helm.sh/release-namespace": "kube-system"}
	}
	gp3 := mk("storage.k8s.io/v1", "StorageClass", "", "gp3", nil, map[string]string{"storageclass.kubernetes.io/is-default-class": "true"}, by("kubectl-client-side-apply"))
	gp3.Object["provisioner"] = "ebs.csi.aws.com"
	plat, helm, unmanaged := snapshotv1alpha1.Source_SOURCE_PLATFORM, snapshotv1alpha1.Source_SOURCE_HELM, snapshotv1alpha1.Source_SOURCE_UNMANAGED
	// going over each object and the source and platform manager it should get
	for _, tc := range []struct {
		name   string
		o      *resource.Object
		source snapshotv1alpha1.Source
		want   string // the platform manager, empty when its not the platform's
	}{
		// the VPC CNI add-on
		{"aws-node DaemonSet", mk("apps/v1", "DaemonSet", "kube-system", "aws-node", nil, nil, by("eks"), by("kube-controller-manager")), plat, "eks"},
		{"amazon-vpc-cni ConfigMap", mk("v1", "ConfigMap", "kube-system", "amazon-vpc-cni", nil, nil, by("eks")), plat, "eks"},
		{"aws-node ServiceAccount", mk("v1", "ServiceAccount", "kube-system", "aws-node", nil, nil, by("eks")), plat, "eks"},
		{"aws-node ClusterRole", mk("rbac.authorization.k8s.io/v1", "ClusterRole", "", "aws-node", nil, nil, by("eks")), plat, "eks"},
		{"ENIConfig CRD", mk("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "eniconfigs.crd.k8s.amazonaws.com", nil, nil, by("eks")), plat, "eks"},
		{"network policy controller CRD", mk("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "policyendpoints.networking.k8s.aws", nil, nil), plat, "eks"},
		{"VPC resource controller CRD", mk("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "cninodes.vpcresources.k8s.aws", nil, nil), plat, "eks"},
		{"VPC resource controller webhook", mk("admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", "", "vpc-resource-mutating-webhook", nil, nil, by("kubectl-client-side-apply")), plat, "eks"},
		// kube-proxy and CoreDNS
		{"kube-proxy DaemonSet", mk("apps/v1", "DaemonSet", "kube-system", "kube-proxy", nil, nil, by("eks")), plat, "eks"},
		{"kube-proxy-config ConfigMap", mk("v1", "ConfigMap", "kube-system", "kube-proxy-config", nil, nil, by("eks")), plat, "eks"},
		{"eks:kube-proxy-windows binding", mk("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "eks:kube-proxy-windows", nil, nil, by("kubectl-client-side-apply")), plat, "eks"},
		{"CoreDNS Deployment", mk("apps/v1", "Deployment", "kube-system", "coredns", nil, nil, by("eks"), by("kube-controller-manager")), plat, "eks"},
		{"kube-dns Service", mk("v1", "Service", "kube-system", "kube-dns", nil, nil, by("eks")), plat, "eks"},
		{"CoreDNS autoscaler Role", mk("rbac.authorization.k8s.io/v1", "Role", "kube-system", "eks:coredns-autoscaler", nil, nil, by("eks-internal")), plat, "eks"},
		// the EBS CSI driver and Pod Identity agent add-ons
		{"EBS CSI controller", mk("apps/v1", "Deployment", "kube-system", "ebs-csi-controller", addon, nil, by("eks")), plat, "eks"},
		{"EBS CSI node DaemonSet", mk("apps/v1", "DaemonSet", "kube-system", "ebs-csi-node", addon, nil, by("eks")), plat, "eks"},
		{"EBS CSIDriver", mk("storage.k8s.io/v1", "CSIDriver", "", "ebs.csi.aws.com", addon, nil, by("eks")), plat, "eks"},
		{"EBS CSI node policy", mk("admissionregistration.k8s.io/v1", "ValidatingAdmissionPolicy", "", "ebs-csi-node", addon, nil, by("eks")), plat, "eks"},
		{"Pod Identity agent", mk("apps/v1", "DaemonSet", "kube-system", "eks-pod-identity-agent", nil, nil, by("eks")), plat, "eks"},
		// the CloudWatch add-on's objects it leaves unmarked
		{"CloudWatch namespace, no writer", mk("v1", "Namespace", "", "amazon-cloudwatch", nil, nil), plat, "eks"},
		{"CloudWatch agent ServiceAccount, no writer", mk("v1", "ServiceAccount", "amazon-cloudwatch", "cloudwatch-agent", nil, nil), plat, "eks"},
		// aws-auth with only the node role mapping EKS added for the managed node group
		{"aws-auth as EKS wrote it", mk("v1", "ConfigMap", "kube-system", "aws-auth", nil, nil, mfEntry(eksJavaClient, updateOp, 0, awsAuthEKSFields)), plat, "eks"},
		// the user's own objects
		{"the user's gp3 StorageClass", gp3, unmanaged, ""},
		{"the user's Load Balancer Controller, from Helm", mk("apps/v1", "Deployment", "kube-system", "aws-load-balancer-controller", nil, release("aws-load-balancer-controller"), by("helm")), helm, ""},
		// a self-managed Karpenter, its CRDs from the karpenter-crd chart or applied with kubectl, and the user's NodePools and EC2NodeClass
		{"Karpenter NodePool CRD, from Helm", mk("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "nodepools.karpenter.sh", nil, release("karpenter-crd"), by("helm")), helm, ""},
		{"Karpenter EC2NodeClass CRD, from Helm", mk("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "ec2nodeclasses.karpenter.k8s.aws", nil, release("karpenter-crd"), by("helm")), helm, ""},
		{"Karpenter NodeClaim CRD, applied with kubectl", mk("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "nodeclaims.karpenter.sh", nil, nil, by("kubectl-client-side-apply")), unmanaged, ""},
		{"the user's NodePool Karpenter hashed", mk("karpenter.sh/v1", "NodePool", "", "shop", nil, nil, by("kubectl-client-side-apply"), karpenter), unmanaged, ""},
		{"the user's EC2NodeClass Karpenter finalized", mk("karpenter.k8s.aws/v1", "EC2NodeClass", "", "shop", nil, nil, by("kubectl-client-side-apply"), karpenter), unmanaged, ""},
		{"the user's NodePool named like Auto Mode's", mk("karpenter.sh/v1", "NodePool", "", "general-purpose", nil, nil, by("kubectl-client-side-apply")), unmanaged, ""},
		{"the user's NodePool Auto Mode's manager only annotated", mk("karpenter.sh/v1", "NodePool", "", "system", nil, nil, by("kubectl-client-side-apply"), mfEntry("eks-auto-mode", updateOp, 1, metadataFields)), unmanaged, ""},
	} {
		// invoking Classify with the EKS classification, its defined in provenance.go
		p := (LabelClassifier{Platform: eks}).Classify(tc.o)
		// checking if the source or the platform manager differs from the expected
		if p.GetSource() != tc.source || (tc.source == plat && p.GetManager() != tc.want) {
			t.Errorf("%s: source %v manager %q, want %v %q", tc.name, p.GetSource(), p.GetManager(), tc.source, tc.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
