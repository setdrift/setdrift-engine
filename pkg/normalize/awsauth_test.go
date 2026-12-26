// tests leaving out the node role mappings in kube-system's aws-auth, with a finding naming each role, and that the user's own mappings stay as written

package normalize

import (
	"slices"
	"strconv"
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
	// a node's username and groups that also grant cluster admin, its not only a node's so it stays
	nodeMasters = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-break-glass\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n    - system:masters\n"
	// a node group's mapping with its keys capitalized, aws-iam-authenticator still reads it, and one with no rolearn
	nodesCapitalized = "- RoleARN: arn:aws:iam::111122223333:role/acme-shop-legacy\n  UserName: system:node:{{EC2PrivateDNSName}}\n  Groups:\n    - system:bootstrappers\n    - system:nodes\n"
	nodesNoARN       = "- username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n"
	// a node group's groups anchored and a deploy role reusing them by alias, the deploy role stays with the groups written out
	nodesAnchored = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-nodes\n  username: system:node:{{EC2PrivateDNSName}}\n  groups: &g [system:bootstrappers, system:nodes]\n"
	deployAlias   = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-deploy\n  username: acme-shop-deploy\n  groups: *g\n"
	deployOut     = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-deploy\n  username: acme-shop-deploy\n  groups: ['system:bootstrappers', 'system:nodes']\n"
	// node mappings whose rolearn isnt an IAM role's ARN, an STS session's and a bare account ID, named without the account
	nodesSession = "- rolearn: arn:aws:sts::111122223333:assumed-role/acme/sess\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:nodes\n"
	nodesAccount = "- rolearn: 111122223333\n  username: system:node:{{SessionName}}\n  groups:\n    - system:nodes\n"
	// a username repeated in another case, aws-iam-authenticator reads the lowercase one, admin, so it stays
	nodesDupUser = "- rolearn: arn:aws:iam::111122223333:role/acme-shop-dup\n  username: acme-shop-admin\n  Username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:nodes\n"
	// a comment above the list with no document start, the parser puts it on the first mapping
	topComment = "# acme/shop's mappings\n"
	// a comment and a document start above the list
	rolesHeader = "# acme/shop's mappings\n---\n"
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
		{"a node role that is also cluster admin stays", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodesMapping + nodeMasters}, user), nodeMasters, "acme-shop-nodes"},
		{"capitalized keys", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodesCapitalized + adminMapping}, user), adminMapping, "acme-shop-legacy"},
		{"no rolearn", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": adminMapping + nodesNoARN}, user), adminMapping, "a mapping with no rolearn"},
		{"an alias to a dropped mapping's anchor", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodesAnchored + deployAlias}, user), deployOut, "acme-shop-nodes"},
		{"an anchor on a kept mapping", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": "- &a\n  " + adminMapping[2:] + "- *a\n" + nodesMapping}, user), adminMapping + adminMapping, "acme-shop-nodes"},
		{"an STS session's rolearn", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodesSession + adminMapping}, user), adminMapping, "a mapping whose rolearn isn't a role ARN"},
		{"a bare account ID as rolearn", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": adminMapping + nodesAccount}, user), adminMapping, "a mapping whose rolearn isn't a role ARN"},
		{"a repeated key stays", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodesDupUser}, user), nodesDupUser, ""},
		{"a top comment stays when the first mapping goes", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": topComment + nodesMapping + adminMapping}, user), topComment + adminMapping, "acme-shop-nodes"},
		{"comment and document start stay", authMap("kube-system", "aws-auth", map[string]any{"mapRoles": rolesHeader + nodesMapping + adminMapping}, user), rolesHeader + adminMapping, "acme-shop-nodes"},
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
			continue
		}
		// checking if the finding's names are the roles, sorted
		if want := strings.Split(tc.named, ", "); !slices.Equal(found[0].GetNames(), slices.Sorted(slices.Values(want))) || strings.Contains(strings.Join(found[0].GetNames(), " "), "111122223333") {
			t.Errorf("%s: names %v, want %v", tc.name, found[0].GetNames(), want)
		}
		// checking if the finding's arns are each named role's full ARN, sorted, and none for a mapping with no role ARN
		var want []string
		for _, n := range found[0].GetNames() {
			if a, ok := roleARNs[n]; ok {
				want = append(want, a)
			}
		}
		if !slices.Equal(found[0].GetArns(), slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: arns %v, want %v", tc.name, found[0].GetArns(), want)
		}
	}
}

// roleARNs maps each node role the mappings above name to its full ARN
var roleARNs = map[string]string{
	"acme-shop-nodes":   "arn:aws:iam::111122223333:role/acme-shop-nodes",
	"acme-shop-fargate": "arn:aws:iam::111122223333:role/acme-shop-fargate",
	"acme-shop-windows": "arn:aws:iam::111122223333:role/eks/acme-shop-windows",
	"acme-shop-legacy":  "arn:aws:iam::111122223333:role/acme-shop-legacy",
}

// check that AWSAuthNodeRoles gives back the names and full ARNs of the node roles it removes, and no ARNs when a removed mapping has no role ARN
func TestAWSAuthNodeRoleARNs(t *testing.T) {
	for _, tc := range []struct {
		name        string
		roles       string
		names, arns []string
	}{
		{"two node roles", nodesMapping + fargateMapping + adminMapping, []string{"acme-shop-fargate", "acme-shop-nodes"}, []string{"arn:aws:iam::111122223333:role/acme-shop-fargate", "arn:aws:iam::111122223333:role/acme-shop-nodes"}},
		{"no rolearn", nodesMapping + nodesNoARN, []string{"a mapping with no rolearn", "acme-shop-nodes"}, nil},
		{"an STS session's rolearn", nodesMapping + nodesSession, []string{"a mapping whose rolearn isn't a role ARN", "acme-shop-nodes"}, nil},
		{"no node role", adminMapping, nil, nil},
	} {
		o := authMap("kube-system", "aws-auth", map[string]any{"mapRoles": tc.roles}, snapshotv1alpha1.Source_SOURCE_UNMANAGED)
		names, arns := AWSAuthNodeRoles(o.Object)
		if !slices.Equal(names, tc.names) || !slices.Equal(arns, tc.arns) {
			t.Errorf("%s: got %v and %v, want %v and %v", tc.name, names, arns, tc.names, tc.arns)
		}
	}
}

// check that a mapping written with a merge key is judged as aws-iam-authenticator reads it, with the keys it merges in
// a later key replaces a merged one and a merged key replaces one above it, of a list of merged mappings the first wins, and a quoted << is a plain key
func TestAWSAuthMergeKeys(t *testing.T) {
	base := "- &n\n  rolearn: arn:aws:iam::111122223333:role/acme-shop-nodes\n  username: system:node:{{EC2PrivateDNSName}}\n  groups:\n    - system:bootstrappers\n    - system:nodes\n"
	baseOut := "  <<:\n    rolearn: arn:aws:iam::111122223333:role/acme-shop-nodes\n    username: system:node:{{EC2PrivateDNSName}}\n    groups:\n      - system:bootstrappers\n      - system:nodes\n"
	inline := "{rolearn: arn:aws:iam::111122223333:role/acme-shop-x, username: 'system:node:{{EC2PrivateDNSName}}', groups: [system:nodes]}"
	for _, tc := range []struct{ name, roles, want, named string }{
		{"a node mapping merged from another", base + "- <<: *n\n  rolearn: arn:aws:iam::111122223333:role/acme-shop-nodes-b\n" + adminMapping, adminMapping, "acme-shop-nodes, acme-shop-nodes-b"},
		{"a merge into an inline mapping", "- <<: " + inline + "\n" + adminMapping, adminMapping, "acme-shop-x"},
		{"a key below replaces a merged one", base + "- <<: *n\n  rolearn: arn:aws:iam::111122223333:role/acme-shop-ci\n  groups: [system:masters]\n",
			"- " + baseOut[2:] + "  rolearn: arn:aws:iam::111122223333:role/acme-shop-ci\n  groups: ['system:masters']\n", "acme-shop-nodes"},
		{"a merged key replaces one above it", base + "- username: acme-shop-ci\n  <<: *n\n" + adminMapping, adminMapping, "acme-shop-nodes, acme-shop-nodes"},
		{"the first of merged mappings wins", "- <<: [{username: acme-shop-ci}, " + inline + "]\n",
			"- <<: [{username: acme-shop-ci}, " + inline + "]\n", ""},
		{"a quoted << is a plain key", "- '<<': " + inline + "\n", "- '<<': " + inline + "\n", ""},
		{"a merge of a plain value is kept", "- <<: acme-shop\n  rolearn: arn:aws:iam::111122223333:role/acme-shop-x\n  username: system:node:{{EC2PrivateDNSName}}\n  groups: [system:nodes]\n",
			"- <<: acme-shop\n  rolearn: arn:aws:iam::111122223333:role/acme-shop-x\n  username: system:node:{{EC2PrivateDNSName}}\n  groups: [system:nodes]\n", ""},
	} {
		o := authMap("kube-system", "aws-auth", map[string]any{"mapRoles": tc.roles}, snapshotv1alpha1.Source_SOURCE_UNMANAGED)
		awsAuthNodeRoles(o)
		// checking if mapRoles is left with the mappings that arent a node's
		if got, _ := o.Object["data"].(map[string]any)["mapRoles"].(string); got != tc.want {
			t.Errorf("%s: mapRoles %q, want %q", tc.name, got, tc.want)
		}
		// checking if the finding names the node roles, or theres none
		var named string
		for _, f := range o.Findings {
			if f.GetCode() == AWSAuthNodeRolesDropped {
				named, _, _ = strings.Cut(strings.TrimPrefix(f.GetMessage(), "left out the node role mappings for "), ", which")
			}
		}
		if named != tc.named {
			t.Errorf("%s: named %q, want %q", tc.name, named, tc.named)
		}
	}
}

// unreadFinding checks that o has one AWSAuthRolesUnread warning saying to check by hand, naming no account, and no node roles dropped
func unreadFinding(t *testing.T, name string, o *resource.Object) {
	t.Helper()
	if len(o.Findings) != 1 || o.Findings[0].GetCode() != AWSAuthRolesUnread || o.Findings[0].GetSeverity() != snapshotv1alpha1.Severity_SEVERITY_WARNING ||
		!strings.Contains(o.Findings[0].GetMessage(), "check it by hand") || strings.ContainsAny(o.Findings[0].GetMessage(), ";:") || strings.Contains(o.Findings[0].GetMessage(), "111122223333") {
		t.Errorf("%s: got findings %v, want one %s warning", name, o.Findings, AWSAuthRolesUnread)
	}
}

// check that a mapRoles whose aliases add more than the cap, or that doesnt write back, is kept as written with one warning saying to check it by hand
func TestAWSAuthRolesUnread(t *testing.T) {
	// a node mapping and an admin role, then four levels of ten aliases each, 10000 groups once expanded, past the cap of 10000 added nodes
	ten := func(s string) string { return strings.TrimSuffix(strings.Repeat(s+", ", 10), ", ") }
	bomb := nodesMapping + adminMapping +
		"- rolearn: arn:aws:iam::111122223333:role/acme-shop-bomb\n  username: acme-shop-bomb\n  groups: &a [" + ten("acme-shop") + "]\n" +
		"- &b [" + ten("*a") + "]\n- &c [" + ten("*b") + "]\n- &d [" + ten("*c") + "]\n- [" + ten("*d") + "]\n"
	// a kept mapping with a key written twice, it parses but doesnt read back into values, so it cant be written back without the node mapping
	dupKey := nodesMapping + "- rolearn: arn:aws:iam::111122223333:role/acme-shop-admin\n  username: acme-shop-admin\n  username: acme-shop-admin\n"
	for _, tc := range []struct{ name, roles string }{{"an alias bomb", bomb}, {"a kept mapping that doesnt write back", dupKey}} {
		o := authMap("kube-system", "aws-auth", map[string]any{"mapRoles": tc.roles}, snapshotv1alpha1.Source_SOURCE_UNMANAGED)
		awsAuthNodeRoles(o)
		data, _ := o.Object["data"].(map[string]any)
		// checking if mapRoles stays exactly as written
		if got := data["mapRoles"]; got != tc.roles {
			t.Errorf("%s: mapRoles %q, want it as written", tc.name, got)
		}
		unreadFinding(t, tc.name, o)
	}
}

// check that a big aws-auth without aliases, 1300 roles, is read in full and its node mapping still goes
func TestAWSAuthManyRoles(t *testing.T) {
	var b strings.Builder
	for i := range 1300 {
		b.WriteString(strings.Replace(adminMapping, "acme-shop-admin", "acme-shop-admin-"+strconv.Itoa(i), 2))
	}
	o := authMap("kube-system", "aws-auth", map[string]any{"mapRoles": nodesMapping + b.String()}, snapshotv1alpha1.Source_SOURCE_UNMANAGED)
	awsAuthNodeRoles(o)
	data, _ := o.Object["data"].(map[string]any)
	if got := data["mapRoles"]; got != b.String() {
		t.Errorf("mapRoles not the 1300 admin roles, %d bytes, want %d", len(got.(string)), b.Len())
	}
	if len(o.Findings) != 1 || o.Findings[0].GetCode() != AWSAuthNodeRolesDropped || !slices.Equal(o.Findings[0].GetNames(), []string{"acme-shop-nodes"}) {
		t.Errorf("got findings %v, want acme-shop-nodes dropped", o.Findings)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
