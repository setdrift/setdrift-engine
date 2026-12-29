// tests that kube-system's aws-auth on EKS is EKS's until someone else writes its data, like a role added to mapRoles, and then is exported whole with a finding

package provenance

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the fields of aws-auth's writes, EKS's node role mapping, a role or user mapping added by someone else, and metadata alone
const (
	awsAuthEKSFields      = `{"f:data":{".":{},"f:mapRoles":{}}}`
	awsAuthRolesFields    = `{"f:data":{"f:mapRoles":{}}}`
	awsAuthUsersFields    = `{"f:data":{"f:mapUsers":{}}}`
	awsAuthApplyFields    = `{"f:data":{"f:mapRoles":{}},"f:metadata":{"f:annotations":{"f:kubectl.kubernetes.io/last-applied-configuration":{}}}}`
	awsAuthLabelFields    = `{"f:metadata":{"f:labels":{"f:acme.io/team":{}}}}`
	awsAuthAnnotateFields = `{"f:metadata":{"f:annotations":{"f:acme.io/owner":{}}}}`
)

// the mappings, EKS's node role and an admin role and user added by hand, with the example account from AWS's docs
const (
	awsAuthNodeRole  = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-node-role\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n  - system:bootstrappers\n  - system:nodes\n"
	awsAuthAdminRole = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-admin\n  username: acme-shop-admin\n  groups:\n  - system:masters\n"
	awsAuthAdminUser = "- userarn: arn:aws:iam::111122223333:user/acme-shop-ops\n  username: acme-shop-ops\n  groups:\n  - system:masters\n"
)

// awsAuth builds kube-system's aws-auth with the given data and writes
func awsAuth(data map[string]any, labels map[string]string, mf ...metav1.ManagedFieldsEntry) *resource.Object {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": data}}
	u.SetNamespace("kube-system")
	u.SetName("aws-auth")
	u.SetLabels(labels)
	u.SetManagedFields(mf)
	return resource.New(u)
}

// check that aws-auth EKS alone wrote is EKS's, that a write of its data by kubectl, eksctl, Terraform or Helm makes it the user's, exported whole with a finding saying so,
// and that a write of only its labels, annotations or finalizers leaves it EKS's
func TestAWSAuth(t *testing.T) {
	eks := mfEntry(eksJavaClient, updateOp, 0, awsAuthEKSFields)
	nodeOnly := map[string]any{"mapRoles": awsAuthNodeRole}
	withAdmin := map[string]any{"mapRoles": awsAuthNodeRole + awsAuthAdminRole}
	withUser := map[string]any{"mapRoles": awsAuthNodeRole, "mapUsers": awsAuthAdminUser}
	helmLabels := map[string]string{"app.kubernetes.io/managed-by": "Helm"}
	// inRelease adds the annotations Helm puts on a release's objects, for a chart named aws-auth in kube-system
	inRelease := func(o *resource.Object) *resource.Object {
		o.SetAnnotations(map[string]string{"meta.helm.sh/release-name": "aws-auth", "meta.helm.sh/release-namespace": "kube-system"})
		return o
	}
	for _, tc := range []struct {
		name string
		o    *resource.Object
		// the source and manager the classifier should give, and who the finding should name as changing it, "" for no finding
		src     snapshotv1alpha1.Source
		manager string
		changed string
	}{
		{"EKS alone", awsAuth(nodeOnly, nil, eks), snapshotv1alpha1.Source_SOURCE_PLATFORM, "eks", ""},
		{"EKS, with a status-like write by the API server", awsAuth(nodeOnly, nil, eks, mfEntry("kube-apiserver", updateOp, 30, awsAuthRolesFields)), snapshotv1alpha1.Source_SOURCE_PLATFORM, "eks", ""},
		{"kubectl edit adds a role", awsAuth(withAdmin, nil, eks, mfEntry("kubectl-edit", updateOp, 60, awsAuthRolesFields)), snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", "kubectl-edit"},
		{"kubectl apply adds a role", awsAuth(withAdmin, nil, eks, mfEntry("kubectl-client-side-apply", updateOp, 60, awsAuthApplyFields)), snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", "kubectl-client-side-apply"},
		{"kubectl server-side apply adds a user", awsAuth(withUser, nil, mfEntry("kubectl", applyOp, 60, awsAuthUsersFields), eks), snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", "kubectl"},
		{"eksctl adds a role, then EKS adds a node group", awsAuth(withAdmin, nil, mfEntry("eksctl", updateOp, 0, awsAuthRolesFields), mfEntry(eksJavaClient, updateOp, 120, awsAuthEKSFields)), snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", "eksctl"},
		{"Terraform adds a user", awsAuth(withUser, nil, eks, mfEntry("Terraform", applyOp, 60, awsAuthUsersFields)), snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", "Terraform"},
		{"HashiCorp's provider with its own field manager adds a role", awsAuth(withAdmin, nil, eks, mfEntry("hashicorp", applyOp, 60, awsAuthRolesFields)), snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", "hashicorp"},
		{"helm writes its data, without a release's labels", awsAuth(withAdmin, nil, eks, mfEntry("helm", updateOp, 60, awsAuthRolesFields)), snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", "helm"},
		{"a Helm chart writes it", inRelease(awsAuth(withAdmin, helmLabels, eks, mfEntry("helm", updateOp, 60, awsAuthRolesFields))), snapshotv1alpha1.Source_SOURCE_HELM, "", "helm"},
		{"an edit whose fields the snapshot didnt keep", awsAuth(withAdmin, nil, eks, metav1.ManagedFieldsEntry{Manager: "kubectl-edit"}), snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", "kubectl-edit"},
		{"a controller adds its finalizer", awsAuth(nodeOnly, nil, eks, mfEntry("shop-controller", updateOp, 60, finalizerFields)), snapshotv1alpha1.Source_SOURCE_PLATFORM, "eks", ""},
		{"kubectl label adds a label", awsAuth(nodeOnly, map[string]string{"acme.io/team": "shop"}, eks, mfEntry("kubectl-label", updateOp, 60, awsAuthLabelFields)), snapshotv1alpha1.Source_SOURCE_PLATFORM, "eks", ""},
		{"kubectl annotate adds an annotation", awsAuth(nodeOnly, nil, eks, mfEntry("kubectl-annotate", updateOp, 60, awsAuthAnnotateFields)), snapshotv1alpha1.Source_SOURCE_PLATFORM, "eks", ""},
		{"eksctl alone created it", awsAuth(withAdmin, nil, mfEntry("eksctl", updateOp, 0, awsAuthEKSFields)), snapshotv1alpha1.Source_SOURCE_UNMANAGED, "", ""},
	} {
		cluster := &platform.Stage{Result: &platform.Classification{Distribution: platform.EKS, Confidence: platform.HighConfidence}}
		want := tc.o.Object["data"]
		// invoking Process, as an export does, its defined in provenance.go
		out, _, err := LabelClassifier{Platform: cluster}.Process(context.Background(), []*resource.Object{tc.o})
		if err != nil || len(out) != 1 {
			t.Fatalf("%s: %v", tc.name, err)
		}
		p := out[0].Provenance
		// checking if the source is as expected, and the manager when its EKS's
		if p.GetSource() != tc.src || (tc.manager != "" && p.GetManager() != tc.manager) {
			t.Errorf("%s: got %v %q, want %v %q", tc.name, p.GetSource(), p.GetManager(), tc.src, tc.manager)
		}
		var changed []*snapshotv1alpha1.Finding
		// going over the findings for the changed one
		for _, f := range out[0].Findings {
			if f.GetCode() == "PLATFORM_OBJECT_CHANGED" {
				changed = append(changed, f)
			}
		}
		// checking if theres no changed finding when none is expected
		if tc.changed == "" {
			if len(changed) != 0 {
				t.Errorf("%s: got findings %v, want none", tc.name, changed)
			}
			continue
		}
		// checking if theres one, naming who changed it and saying the export leaves out the node role mappings
		if len(changed) != 1 || !strings.Contains(changed[0].GetMessage(), "changed since by "+tc.changed+",") ||
			!strings.Contains(changed[0].GetMessage(), "exported whole") || !strings.Contains(changed[0].GetMessage(), "without the node role mappings") {
			t.Errorf("%s: got findings %v, want one PLATFORM_OBJECT_CHANGED naming %s", tc.name, changed, tc.changed)
		}
		// checking if provenance leaves the data as it is, every mapping kept, the node role mappings are left out later by normalize
		if d, ok := out[0].Object["data"].(map[string]any); !ok || d["mapRoles"] != want.(map[string]any)["mapRoles"] || d["mapUsers"] != want.(map[string]any)["mapUsers"] {
			t.Errorf("%s: data %v, want %v", tc.name, out[0].Object["data"], want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
