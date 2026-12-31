// tests what the read scopes' listed, refused and skipped types do to a comparison

package diff

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

const rbac = "rbac.authorization.k8s.io"

// takenAt sets a snapshot's capture time, hours after a fixed start
func takenAt(s *snapshotv1alpha1.Snapshot, hours int) *snapshotv1alpha1.Snapshot {
	s.CapturedAt = timestamppb.New(time.Date(2026, 12, 1, hours, 0, 0, 0, time.UTC))
	return s
}

// shopSnap builds a snapshot of prod with a ConfigMap and the given RoleBindings in shop
func shopSnap(bindings ...string) *snapshotv1alpha1.Snapshot {
	rs := []*snapshotv1alpha1.Resource{res("v1", "ConfigMap", "shop", "web", `{}`, unmanaged, "")}
	// adding each RoleBinding
	for _, b := range bindings {
		rs = append(rs, res(rbac+"/v1", "RoleBinding", "shop", b, `{}`, unmanaged, ""))
	}
	return snap("prod", "", "", rs...)
}

// listedTypes is what the earlier capture listed
var listedTypes = []*snapshotv1alpha1.ListedType{{Kind: "ConfigMap"}, {Group: rbac, Kind: "RoleBinding"}}

// check that a type the earlier snapshot listed and the later one was refused is lost access, not every object deleted, in either order
func TestCompareLostAccess(t *testing.T) {
	then := takenAt(shopSnap("web", "worker"), 1)
	then.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster", Listed: listedTypes}
	now := takenAt(shopSnap(), 2)
	now.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster", Listed: listedTypes[:1],
		Unread: []*snapshotv1alpha1.Unread{{Namespace: "shop", Group: rbac, Kind: "RoleBinding", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN}}}
	// comparing in both orders, the later side is the one refused either way
	for _, order := range [][2]*snapshotv1alpha1.Snapshot{{then, now}, {now, then}} {
		r := mustCompare(t, order[0], order[1], Options{LabelA: order[0].CapturedAt.AsTime().Format("15h"), LabelB: order[1].CapturedAt.AsTime().Format("15h")})
		// checking if the RoleBindings are left out, not shown as in one side only
		if !r.Same() || r.Identical != 1 {
			t.Errorf("only in A %v, only in B %v, identical %d; want the RoleBindings left out", r.OnlyA, r.OnlyB, r.Identical)
		}
		want := LostAccess{Side: "02h", Listed: "01h", Type: Type{rbac, "RoleBinding"}, Namespace: "shop", Objects: 2}
		// checking if the lost access names the type, the sides and how many
		if len(r.LostAccess) != 1 || r.LostAccess[0] != want {
			t.Errorf("lost access %+v, want %+v", r.LostAccess, want)
		}
		// checking if the generic note doesnt count them again
		if n := strings.Join(r.Limited, "\n"); strings.Contains(n, "RoleBinding") {
			t.Errorf("notes count the lost type too: %s", n)
		}
	}
}

// check that a refusal is no lost access when the earlier side didnt list the type, or was refused it too, or didnt say what it listed
func TestCompareLostAccessNeedsListed(t *testing.T) {
	refused := &snapshotv1alpha1.Unread{Group: rbac, Kind: "RoleBinding", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN}
	for name, early := range map[string]*snapshotv1alpha1.ReadScope{
		"not listed":         {Mode: "cluster", Listed: listedTypes[:1]},
		"refused before":     {Mode: "cluster", Listed: listedTypes, Unread: []*snapshotv1alpha1.Unread{refused}},
		"older snapshot":     {Mode: "cluster"},
		"failed not refused": nil,
	} {
		then := takenAt(shopSnap("web"), 1)
		then.Scope = early
		now := takenAt(shopSnap(), 2)
		u := refused
		// checking if this case is a failed list, not a refusal
		if early == nil {
			then.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster", Listed: listedTypes}
			u = &snapshotv1alpha1.Unread{Group: rbac, Kind: "RoleBinding", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_ERROR}
		}
		now.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster", Unread: []*snapshotv1alpha1.Unread{u}}
		r := mustCompare(t, then, now, Options{})
		// checking if theres no lost access and the type is still left out with the generic note
		if len(r.LostAccess) != 0 || !r.Same() || !strings.Contains(strings.Join(r.Limited, "\n"), "left out where a side could not list them: RoleBinding (1)") {
			t.Errorf("%s: lost access %+v, notes %v, same %v", name, r.LostAccess, r.Limited, r.Same())
		}
	}
}

// check that cluster-scoped types a side skipped for reading with -n are left out of both sides and named
func TestCompareSkippedClusterScoped(t *testing.T) {
	cr := res(rbac+"/v1", "ClusterRole", "", "view", `{}`, unmanaged, "")
	cidr := res("networking.k8s.io/v1", "ServiceCIDR", "", "kubernetes", `{}`, unmanaged, "")
	skipped := []*snapshotv1alpha1.SkippedType{
		{Group: rbac, Kind: "ClusterRole", Reason: snapshotv1alpha1.SkipReason_SKIP_REASON_CLUSTER_SCOPED},
		{Group: "networking.k8s.io", Kind: "ServiceCIDR", Reason: snapshotv1alpha1.SkipReason_SKIP_REASON_CLUSTER_SCOPED},
		{Kind: "Event", Reason: snapshotv1alpha1.SkipReason_SKIP_REASON_RUNTIME_STATE},
	}
	// both sides read with -n, one of them holding cluster-scoped objects anyway, like a snapshot edited by hand
	a := snap("east", "", "", res("v1", "ConfigMap", "shop", "web", `{}`, unmanaged, ""), cr, cidr)
	a.Scope = &snapshotv1alpha1.ReadScope{Mode: "namespaces", Namespaces: []string{"shop"}, Skipped: skipped}
	b := snap("west", "", "", res("v1", "ConfigMap", "shop", "web", `{}`, unmanaged, ""))
	b.Scope = &snapshotv1alpha1.ReadScope{Mode: "namespaces", Namespaces: []string{"shop"}, Skipped: skipped}
	r := mustCompare(t, a, b, Options{})
	// checking if the cluster-scoped objects are left out and the note names their types
	if !r.Same() || r.Identical != 1 {
		t.Errorf("only in A %v, only in B %v, identical %d; want the cluster-scoped types left out", r.OnlyA, r.OnlyB, r.Identical)
	}
	if want := []Type{{rbac, "ClusterRole"}, {"networking.k8s.io", "ServiceCIDR"}}; len(r.NotCompared) != 2 || r.NotCompared[0] != want[0] || r.NotCompared[1] != want[1] {
		t.Errorf("not compared %v, want %v", r.NotCompared, want)
	}
	if n := strings.Join(r.Limited, "\n"); !strings.Contains(n, "not compared: ClusterRole, ServiceCIDR, both read with -n") {
		t.Errorf("notes %q", n)
	}
	// one side full, the other read with -n, the note names the side
	a.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster"}
	r = mustCompare(t, a, b, Options{})
	if n := strings.Join(r.Limited, "\n"); !strings.Contains(n, "not compared: ClusterRole, ServiceCIDR, west read with -n") {
		t.Errorf("full against -n, notes %q", n)
	}
}

// check that snapshots from before the coverage fields compare as they did, with no lost access or not compared types
func TestCompareOldScopes(t *testing.T) {
	then := takenAt(shopSnap("web"), 1)
	then.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster"}
	now := takenAt(shopSnap(), 2)
	now.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster", Unread: []*snapshotv1alpha1.Unread{{Namespace: "shop", Group: rbac, Kind: "RoleBinding"}}}
	r := mustCompare(t, then, now, Options{})
	if len(r.LostAccess)+len(r.NotCompared) != 0 || !r.Same() || len(r.Limited) != 1 || r.Limited[0] != "left out where a side could not list them: RoleBinding (1)" {
		t.Errorf("lost access %v, not compared %v, notes %v", r.LostAccess, r.NotCompared, r.Limited)
	}
}

// check that a group the later side couldnt discover, its API unavailable, leaves its resources out of both sides with the generic note, not lost access
func TestCompareUnavailableAPI(t *testing.T) {
	then := takenAt(shopSnap("web"), 1)
	then.Resources = append(then.Resources, res("shop.acme.io/v1", "Widget", "shop", "cart", `{}`, unmanaged, ""))
	then.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster", Listed: append(listedTypes, &snapshotv1alpha1.ListedType{Group: "shop.acme.io", Kind: "Widget"})}
	now := takenAt(shopSnap("web"), 2)
	now.Scope = &snapshotv1alpha1.ReadScope{Mode: "cluster", Listed: listedTypes,
		Unread: []*snapshotv1alpha1.Unread{{Group: "shop.acme.io", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_API_UNAVAILABLE}}}
	r := mustCompare(t, then, now, Options{})
	// checking if the Widget is left out, not shown as in one side only, and counted in the note rather than as lost access
	if len(r.LostAccess) != 0 || !r.Same() || len(r.Limited) != 1 || r.Limited[0] != "left out where a side could not list them: Widget (1)" {
		t.Errorf("lost access %v, only in A %v, notes %v", r.LostAccess, r.OnlyA, r.Limited)
	}
}

// check that an agent side's findings on the API groups it couldn't read are named with its label, the optional one too, so a gap in its RBAC isn't read as nothing there
func TestCompareUnreadGroups(t *testing.T) {
	a := takenAt(shopSnap(), 1)
	b := takenAt(shopSnap(), 2)
	b.Findings = []*snapshotv1alpha1.Finding{
		{Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING, Code: snapshot.UnreadGroups, Message: "the agent can't read 1 API group, so its objects aren't in this snapshot: shop.acme.example.com (Cart)"},
		{Severity: snapshotv1alpha1.Severity_SEVERITY_INFO, Code: snapshot.UnreadAggregatedResource, Message: "optional: subresources.kubevirt.io is an aggregated API"},
		{Severity: snapshotv1alpha1.Severity_SEVERITY_INFO, Code: snapshot.UnreadCRDNeedsOptIn, Message: "opt-in: payments in shop.acme.example.com (Payment) isn't read unless you opt in"},
		{Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING, Code: "LIST_FAILED", Message: "shop.acme.example.com/v1, Resource=carts: forbidden"},
	}
	r := mustCompare(t, a, b, Options{LabelA: "then", LabelB: "now"})
	want := []string{"now: the agent can't read 1 API group, so its objects aren't in this snapshot: shop.acme.example.com (Cart)", "now: optional: subresources.kubevirt.io is an aggregated API",
		"now: opt-in: payments in shop.acme.example.com (Payment) isn't read unless you opt in"}
	if strings.Join(r.UnreadGroups, "\n") != strings.Join(want, "\n") {
		t.Fatalf("unread groups %q, want %q", r.UnreadGroups, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
