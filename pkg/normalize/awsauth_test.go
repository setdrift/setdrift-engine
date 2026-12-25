// tests leaving out the node role mappings in kube-system's aws-auth, with a finding naming each role, and that the user's own mappings stay as written

package normalize

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the mappings, with the example account from AWS's docs, a managed node group's, a Fargate profile's, a Windows node group's under a path, an admin role and an admin user
const (
	nodesMapping   = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-nodes\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n"
	fargateMapping = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-fargate\n  username: system:node:{{SessionName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n    - system:node-proxier\n"
	windowsMapping = "- rolearn: arn:aws:iam::111122223333:role/eks/acme-shop-windows\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - eks:kube-proxy-windows\n    - system:bootstrappers\n    - system:nodes\n"
	adminMapping   = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-admin\n  username: acme-shop-admin\n  groups:\n    - system:masters\n"
	userMapping    = "- userarn: arn:aws:iam::111122223333:user/acme-shop-ops\n  username: acme-shop-ops\n  groups:\n    - system:masters\n"
	// a role mapped with a node's groups but its own username, and one with a node's username but no node group, neither is a node's
	nodeGroupsOnly = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-ci\n  username: acme-shop-ci\n  groups:\n    - system:nodes\n"
	nodeUserOnly   = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-audit\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - acme-shop-readers\n"
)

// authMap builds a ConfigMap with the given namespace, name, data and provenance source
func authMap(ns, name string, data map[string]any, src snapshotv1alpha1.Source) *resource.Object {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": data}}
	u.SetNamespace(ns)
	u.SetName(name)
	o := resource.New(u)
	o.Provenance = &snapshotv1alpha1.Provenance{Source: src}
	return o
}

// check that the node role mappings of an exported aws-auth go with one finding naming each role, that the rest stays as written,
// and that EKS's own aws-auth, other ConfigMaps and a mapRoles that doesnt read are left alone
func TestAWSAuthNodeRoles(t *testing.T) {
	user := snapshotv1alpha1.Source_SOURCE_UNMANAGED
	for _, tc := range []struct {
		name string
		o    *resource.Object
		// the mapRoles wanted after, "" for none, and the roles the finding names, "" for no finding
		roles string
		named string
	}{
		{"a node group and an admin role", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodesMapping + adminMapping}, user), adminMapping, "acme-shop-nodes"},
		{"admin role first", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": adminMapping + nodesMapping}, user), adminMapping, "acme-shop-nodes"},
		{"Fargate and a Windows node group under a path", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": fargateMapping + adminMapping + windowsMapping}, user), adminMapping, "acme-shop-fargate, acme-shop-windows"},
		{"node roles alone, mapRoles goes", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodesMapping + fargateMapping, "mapUsers": userMapping}, user), "", "acme-shop-nodes, acme-shop-fargate"},
		{"a Helm chart's", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodesMapping + adminMapping}, snapshotv1alpha1.Source_SOURCE_HELM), adminMapping, "acme-shop-nodes"},
		{"look-alikes stay", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodeGroupsOnly + nodeUserOnly}, user), nodeGroupsOnly + nodeUserOnly, ""},
		{"EKS's own stays as captured", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodesMapping}, snapshotv1alpha1.Source_SOURCE_PLATFORM), nodesMapping, ""},
		{"another ConfigMap", authMap("shop", "aws-auth", map[string]any{"mapRoles": nodesMapping}, user), nodesMapping, ""},
		{"mapRoles that doesnt read", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": "rolearn: [\n"}, user), "rolearn: [\n", ""},
		{"no mapRoles", authMap("kube-system", "aws-auth", map[string]any{"mapUsers": userMapping}, user), "", ""},
	} {
		awsAuthNodeRoles(tc.o)
		data, _ := tc.o.Object["data"].(map[string]any)
		got, has := data["mapRoles"].(string)
		// checking if mapRoles is as wanted, gone when "" is wanted
		if got != tc.roles || has != (tc.roles != "") {
			t.Errorf("%s: mapRoles %q, want %q", tc.name, got, tc.roles)
		}
		// checking if mapUsers stays as written
		if u, ok := data["mapUsers"]; ok && u != userMapping {
			t.Errorf("%s: mapUsers %q, want %q", tc.name, u, userMapping)
		}
		var found []*snapshotv1alpha1.Finding
		// going over the findings for the dropped one
		for _, f := range tc.o.Findings {
			if f.GetCode() == AWSAuthNodeRolesDropped {
				found = append(found, f)
			}
		}
		// checking if theres no finding when none is wanted
		if tc.named == "" {
			if len(found) != 0 {
				t.Errorf("%s: got findings %v, want none", tc.name, found)
			}
			continue
		}
		// checking if theres one warning naming the roles, by name without the account
		if len(found) != 1 || found[0].GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_WARNING ||
			!strings.Contains(found[0].GetMessage(), "node role mappings for "+tc.named+", ") || strings.Contains(found[0].GetMessage(), "111122223333") {
			t.Errorf("%s: got findings %v, want one warning naming %s", tc.name, found, tc.named)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
