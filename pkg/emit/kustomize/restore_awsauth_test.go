// tests RESTORE.md's notes on kube-system's aws-auth, and that one left empty isnt written

package kustomize

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/normalize"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// awsAuthMap builds kube-system's aws-auth with the data, as JSON, and a node roles finding naming the roles when there are any
func awsAuthMap(data string, roles ...string) *snapshotv1alpha1.Resource {
	r := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "kube-system", Name: "aws-auth",
		ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"aws-auth","namespace":"kube-system"}` + data + `}`}
	if len(roles) > 0 {
		r.Findings = []*snapshotv1alpha1.Finding{{Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING, Code: awsAuthNodeRolesDropped, Names: roles}}
	}
	return r
}

// check that the code here is normalize's
func TestAWSAuthCode(t *testing.T) {
	if awsAuthNodeRolesDropped != normalize.AWSAuthNodeRolesDropped {
		t.Errorf("code %q, normalize's %q", awsAuthNodeRolesDropped, normalize.AWSAuthNodeRolesDropped)
	}
	if awsAuthRolesUnread != normalize.AWSAuthRolesUnread {
		t.Errorf("code %q, normalize's %q", awsAuthRolesUnread, normalize.AWSAuthRolesUnread)
	}
	if awsAuthNoRoleARN != normalize.AWSAuthNoRoleARN || awsAuthNotRoleARN != normalize.AWSAuthNotRoleARN {
		t.Errorf("words %q and %q, normalize's %q and %q", awsAuthNoRoleARN, awsAuthNotRoleARN, normalize.AWSAuthNoRoleARN, normalize.AWSAuthNotRoleARN)
	}
}

// check that a written aws-auth gets the warning to merge it, and the node roles left out are named with what to give the new node role
func TestRestoreAWSAuth(t *testing.T) {
	got := restoreOf(t, "eks", awsAuthMap(`,"data":{"mapRoles":"- rolearn: arn:aws:iam::111122223333:role/acme-shop-admin\n"}`, "acme-shop-fargate", "acme-shop-nodes"))
	for _, want := range []string{
		"**ConfigMap kube-system/aws-auth replaces the new cluster's own mappings.**",
		"conflict over its `mapRoles` with the manager that wrote it,",
		"Take `configmap/aws-auth.yaml` out of `namespaces/kube-system/kustomization.yaml` before applying, then merge its entries",
		"**Node roles left out.** The export left out the source cluster's node role mappings in aws-auth, for `acme-shop-fargate` and `acme-shop-nodes`,",
		"access entry of type `EC2_LINUX` or `EC2_WINDOWS`",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md misses %q:\n%s", want, got)
		}
	}
	// checking if the node roles are named without their ARN, the account stays out
	if strings.Contains(got, "role/acme-shop-nodes") {
		t.Errorf("RESTORE.md names a node role by ARN:\n%s", got)
	}
	// an aws-auth with no node roles left out gets the warning alone, and one without mappings gets neither
	if got := restoreOf(t, "eks", awsAuthMap(`,"data":{"mapUsers":"[]"}`)); !strings.Contains(got, "conflict over its `mapUsers`") || strings.Contains(got, "Node roles left out") {
		t.Errorf("mapUsers alone:\n%s", got)
	}
	if got := restoreOf(t, "eks", awsAuthMap(`,"data":{"other":"x"}`)); strings.Contains(got, "aws-auth") {
		t.Errorf("no mappings:\n%s", got)
	}
}

// check that an aws-auth whose mapRoles normalize couldnt read gets the note to check its items by hand, and one read gets none
func TestRestoreAWSAuthUnread(t *testing.T) {
	r := awsAuthMap(`,"data":{"mapRoles":"- rolearn: arn:aws:iam::111122223333:role/acme-shop-nodes\n"}`)
	r.Findings = []*snapshotv1alpha1.Finding{{Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING, Code: awsAuthRolesUnread}}
	got := restoreOf(t, "eks", r)
	want := "**Node roles not checked.** The export couldn't read `mapRoles` in aws-auth, so it may still map the source cluster's node roles. " +
		"Check each `mapRoles` item by hand and take out any whose username is `system:node:{{EC2PrivateDNSName}}`, or `system:node:{{SessionName}}` for Fargate, before applying."
	if !strings.Contains(got, want) || !strings.Contains(got, "replaces the new cluster's own mappings") {
		t.Errorf("RESTORE.md misses %q:\n%s", want, got)
	}
	if got := restoreOf(t, "eks", awsAuthMap(`,"data":{"mapUsers":"[]"}`)); strings.Contains(got, "Node roles not checked") {
		t.Errorf("read aws-auth:\n%s", got)
	}
}

// check that an aws-auth left empty isnt written, and RESTORE.md still names its node roles, the one without a rolearn as it is
func TestEmptyAWSAuth(t *testing.T) {
	empty := awsAuthMap("", "a mapping with no rolearn", "a mapping whose rolearn isn't a role ARN", "acme-shop-nodes")
	if !EmptyAWSAuth(empty) || !NotWritten(empty) {
		t.Error("empty aws-auth written")
	}
	// invoking exportInfo and checking if .setdrift-export records aws-auth was left out, for verify, and not when it was written, its defined in exportinfo.go
	if !exportInfo(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{empty}}).AWSAuthLeftOut {
		t.Error("aws-auth left out not recorded")
	}
	if exportInfo(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{awsAuthMap(`,"data":{"mapUsers":"[]"}`, "acme-shop-nodes")}}).AWSAuthLeftOut {
		t.Error("written aws-auth recorded as left out")
	}
	// withARNs takes a resource from awsAuthMap and gives its finding the node roles' full ARNs, as normalize does, unsorted to check theyre sorted
	withARNs := func(r *snapshotv1alpha1.Resource, arns ...string) *snapshotv1alpha1.Resource {
		r.Findings[0].Arns = arns
		return r
	}
	const nodesARN, fargateARN = "arn:aws:iam::111122223333:role/acme-shop-nodes", "arn:aws:iam::111122223333:role/acme-shop-fargate"
	// checking if .setdrift-export records the full ARNs of the node roles left out, whether aws-auth was written or not, and none when none were or the finding has no ARNs, as from an earlier version
	for _, c := range []struct {
		r    *snapshotv1alpha1.Resource
		want []string
	}{
		{withARNs(awsAuthMap("", "a mapping with no rolearn", "acme-shop-nodes"), nodesARN), []string{nodesARN}},
		{withARNs(awsAuthMap(`,"data":{"mapUsers":"[]"}`, "acme-shop-fargate", "acme-shop-nodes"), nodesARN, fargateARN), []string{fargateARN, nodesARN}},
		{awsAuthMap(`,"data":{"mapUsers":"[]"}`, "acme-shop-nodes"), nil},
		{awsAuthMap(`,"data":{"mapUsers":"[]"}`), nil},
	} {
		if got := exportInfo(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{c.r}}).AWSAuthNodeRoleARNs; !slices.Equal(got, c.want) {
			t.Errorf("%s: recorded %q, want %q", c.r.GetManifestJson(), got, c.want)
		}
	}
	other := withARNs(awsAuthMap(`,"data":{"mapUsers":"[]"}`, "acme-shop-nodes"), nodesARN)
	other.Namespace = "shop"
	if got := exportInfo(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{other}}).AWSAuthNodeRoleARNs; got != nil {
		t.Errorf("shop/aws-auth recorded %q", got)
	}
	for _, r := range []*snapshotv1alpha1.Resource{awsAuthMap(""), awsAuthMap(`,"data":{"mapUsers":"[]"}`, "acme-shop-nodes"), awsAuthMap(`,"binaryData":{"x":"eA=="}`, "acme-shop-nodes")} {
		if EmptyAWSAuth(r) {
			t.Errorf("%s counted empty", r.GetManifestJson())
		}
	}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "shop", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"}, Resources: []*snapshotv1alpha1.Resource{empty}}
	dir := t.TempDir()
	if err := (Emitter{SourceContext: "shop-ctx"}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ClusterDir(dir, "shop"), "namespaces", "kube-system", "configmap", "aws-auth.yaml")); err == nil {
		t.Error("aws-auth.yaml written")
	}
	got := readFile(t, ClusterDir(dir, "shop"), "RESTORE.md")
	// checking if the labels for mappings without a role name are written as they are, and no account ID reaches RESTORE.md
	if strings.Contains(got, "111122223333") {
		t.Errorf("RESTORE.md names an account:\n%s", got)
	}
	if !strings.Contains(got, "for a mapping with no rolearn, a mapping whose rolearn isn't a role ARN and `acme-shop-nodes`,") || strings.Contains(got, "replaces the new cluster's own") {
		t.Errorf("RESTORE.md:\n%s", got)
	}
}

// crafted are aws-auth role names a cluster could hold, with a space, HTML, a link and backticks, which RESTORE.md and the README must show as code
var crafted = []string{"x y<img src=x onerror=alert(1)>[link](https://evil.example)", "a`<b>`c"}

// check that a crafted role name reaches RESTORE.md as inline code, never as markdown or HTML
func TestRestoreAWSAuthRoleMarkdown(t *testing.T) {
	got := restoreOf(t, "eks", awsAuthMap(`,"data":{"mapRoles":"- rolearn: arn:aws:iam::1:role/admin\n"}`, crafted...))
	// checking each name is written as inlineCode writes it, and not as it is
	for _, n := range crafted {
		if !strings.Contains(got, inlineCode(n)) || strings.Contains(got, "for "+n) || strings.Contains(got, "and "+n) {
			t.Errorf("RESTORE.md has %q raw:\n%s", n, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
