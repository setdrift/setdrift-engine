// tests the notes on binding subjects only the source cloud resolves

package translate

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// check that each cloud's subject shapes are recognized, and ServiceAccounts, system names, other clouds' shapes and plain names aren't
func TestSubjectIdentity(t *testing.T) {
	cases := []struct {
		cloud, kind, name, want string
	}{
		{"aws", "User", "arn:aws:iam::111122223333:role/shop-admins", "IAM role (EKS)"},
		{"aws", "Group", "arn:aws:iam::111122223333:role/shop-admins", "IAM role (EKS)"},
		{"aws", "User", "arn:aws-us-gov:iam::111122223333:user/ops", "IAM user (EKS)"},
		{"aws", "User", "arn:aws:sts::111122223333:assumed-role/shop-admins/{{SessionName}}", "IAM role session (EKS)"},
		{"aws", "Group", "shop-admins", ""},
		{"aws", "User", "dev@acme.example.com", ""},
		{"azure", "Group", "6f1c2a3b-4d5e-4f60-8a7b-9c0d1e2f3a4b", "Entra ID object (AKS)"},
		{"azure", "User", "6F1C2A3B-4D5E-4F60-8A7B-9C0D1E2F3A4B", "Entra ID object (AKS)"},
		{"azure", "User", "dev@acme.example.com", "Entra ID user (AKS)"},
		{"azure", "Group", "dev@acme.example.com", ""},
		{"gcp", "User", "dev@acme.example.com", "Google account (GKE)"},
		{"gcp", "User", "shop@my-project.iam.gserviceaccount.com", "Google service account"},
		{"gcp", "Group", "shop-devs@acme.example.com", "Google Group"},
		{"gcp", "Group", "6f1c2a3b-4d5e-4f60-8a7b-9c0d1e2f3a4b", ""},
		{"gcp", "ServiceAccount", "dev@acme.example.com", ""},
		{"gcp", "Group", "system:authenticated", ""},
		{"aws", "Group", "system:masters", ""},
		{"azure", "User", "system:serviceaccount:shop:web", ""},
		{"none", "User", "dev@acme.example.com", ""},
	}
	for _, c := range cases {
		if got := subjectIdentity(c.cloud, c.kind, c.name); got != c.want {
			t.Errorf("%s %s %s: got %q, want %q", c.cloud, c.kind, c.name, got, c.want)
		}
	}
}

// check that a translation to another cloud notes a binding naming a source cloud identity, copied as it is, and one within the cloud doesnt
func TestCloudSubjectsNoted(t *testing.T) {
	rb := "apiVersion: rbac.authorization.k8s.io/v1\nkind: RoleBinding\nmetadata: {name: shop-devs, namespace: shop}\nroleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: edit}\nsubjects: [{kind: Group, name: shop-devs@acme.example.com}, {kind: User, name: dev@acme.example.com}, {kind: ServiceAccount, name: web, namespace: shop}]"
	crb := "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata: {name: viewers}\nroleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: view}\nsubjects: [{kind: Group, name: system:authenticated}]"
	r := translateObjs(t, platform.GKE, platform.AKS, nil, Source{}, rb, crb)
	n := notes(r)
	if !strings.Contains(n, "RoleBinding shop/shop-devs binds Group shop-devs@acme.example.com as a Google Group, User dev@acme.example.com as a Google account (GKE), which only GKE resolves") || !strings.Contains(n, "grants access to no one on AKS") {
		t.Errorf("not noted:\n%s", n)
	}
	if strings.Contains(n, "viewers") || strings.Contains(n, "ServiceAccount web") {
		t.Errorf("a system name or ServiceAccount noted:\n%s", n)
	}
	// checking if the binding is copied as it is
	for _, p := range r.Patches {
		if p.Kind == "RoleBinding" || p.Kind == "ClusterRoleBinding" {
			t.Errorf("binding patched: %+v", p)
		}
	}
	// checking if a translation within the cloud, with a profile, leaves it unnoted
	prof := &targetprofile.Profile{Target: targetprofile.Target{Platform: "gke"}}
	if n := notes(translateObjs(t, platform.GKE, platform.GKE, nil, Source{Profile: prof}, rb)); strings.Contains(n, "only GKE resolves") {
		t.Errorf("same cloud noted:\n%s", n)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
