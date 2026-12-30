// tests what the fifth review of the network decisions found: an IngressGroup member the snapshot read and the export doesn't build, or the capture left out by its owner, is asked about from FromSnapshot

package translate

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// snapResource takes an object and gives back its snapshot resource, unmanaged
func snapResource(t *testing.T, o *unstructured.Unstructured) *snapshotv1alpha1.Resource {
	t.Helper()
	b, err := json.Marshal(o.Object)
	if err != nil {
		t.Fatal(err)
	}
	return &snapshotv1alpha1.Resource{ApiVersion: o.GetAPIVersion(), Kind: o.GetKind(), Namespace: o.GetNamespace(), Name: o.GetName(), ManifestJson: string(b),
		Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}}
}

// groupSnapshot takes the objects and gives back an EKS snapshot of the whole cluster holding them, that listed Ingresses and recorded what it left out by owner
func groupSnapshot(t *testing.T, dropped []*snapshotv1alpha1.DroppedType, objs ...*unstructured.Unstructured) *snapshotv1alpha1.Snapshot {
	t.Helper()
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "shop-prod"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{}},
		Scope: &snapshotv1alpha1.ReadScope{Mode: "cluster", Listed: []*snapshotv1alpha1.ListedType{{Group: "networking.k8s.io", Kind: "Ingress"}},
			OwnedDropped: &snapshotv1alpha1.OwnedDropped{Types: dropped}},
	}
	for _, o := range objs {
		s.Resources = append(s.Resources, snapResource(t, o))
	}
	return s
}

// check that losing group.name on Auto Mode from a snapshot is asked about when a member, with a WAF, a public scheme or an internal one, is in the snapshot but not built, by export --unmanaged-only, as reference-only, as the platform's, or was left out by its owner, and is a note when every member is built, review five H-1
func TestAutoModeGroupHiddenMember(t *testing.T) {
	auto := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	const scheme = "alb.ingress.kubernetes.io/scheme"
	// web alone: internet-facing, or with no scheme, internal
	web := func(public bool) *unstructured.Unstructured {
		w := groupIngress(t, "web", "")
		if !public {
			ann := w.GetAnnotations()
			delete(ann, scheme)
			w.SetAnnotations(ann)
		}
		return w
	}
	members := []struct {
		name string
		// whether web sets internet-facing, and the hidden admin's annotations
		public bool
		admin  string
	}{
		// a WAF covering the group, lost when web leaves it
		{"a member's WAF", true, "    alb.ingress.kubernetes.io/wafv2-acl-arn: arn:aws:wafv2:us-east-2:111122223333:regional/webacl/shop/abc"},
		// admin internet-facing makes the group public, web alone would be internal
		{"a hidden internet-facing member", false, ""},
		// admin internal against web's internet-facing, the controller builds no load balancer for the group, so web alone would be served publicly for the first time
		{"a hidden internal member", true, "    alb.ingress.kubernetes.io/scheme: internal"},
	}
	paths := []struct {
		name string
		// hide changes admin's snapshot resource, or nil to leave it out of the snapshot
		hide func(r *snapshotv1alpha1.Resource) *snapshotv1alpha1.Resource
		// dropped is what the capture left out by owner
		dropped []*snapshotv1alpha1.DroppedType
		e       kustomize.Emitter
	}{
		{"export --unmanaged-only", func(r *snapshotv1alpha1.Resource) *snapshotv1alpha1.Resource {
			r.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_CI_CD}
			return r
		}, nil, kustomize.Emitter{UnmanagedOnly: true}},
		{"reference-only", func(r *snapshotv1alpha1.Resource) *snapshotv1alpha1.Resource {
			r.Redactions = []*snapshotv1alpha1.Redaction{{Path: "metadata.annotations.alb.ingress.kubernetes.io/auth-idp-oidc", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE}}
			return r
		}, nil, kustomize.Emitter{}},
		{"the platform's", func(r *snapshotv1alpha1.Resource) *snapshotv1alpha1.Resource {
			r.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM}
			return r
		}, nil, kustomize.Emitter{}},
		{"left out by its owner", func(*snapshotv1alpha1.Resource) *snapshotv1alpha1.Resource { return nil },
			[]*snapshotv1alpha1.DroppedType{{Group: "apps", Kind: "ReplicaSet", Count: 2}, {Group: "networking.k8s.io", Kind: "Ingress", Count: 1}}, kustomize.Emitter{}},
	}
	for _, m := range members {
		for _, p := range paths {
			snap := groupSnapshot(t, p.dropped, u(t, albClass), web(m.public), svcWith(t, "web", "{}"))
			if r := p.hide(snapResource(t, groupIngress(t, "admin", m.admin))); r != nil {
				snap.Resources = append(snap.Resources, r)
			}
			r, _, err := FromSnapshot(snap, t.TempDir(), platform.EKS, p.e, Options{Profile: auto, Mode: ModeMatch})
			if err != nil {
				t.Fatal(err)
			}
			if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, "may not hold every Ingress") {
				t.Errorf("%s, %s: not asked: %+v, notes %v", m.name, p.name, r.Decisions, r.Notes)
			}
			if slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "who can connect stays the same") }) {
				t.Errorf("%s, %s: noted as unchanged: %v", m.name, p.name, r.Notes)
			}
		}
	}
	// every member built, admin plain, nothing else of the group is lost, so its a note, which shows the snapshot's scope reaches the translation
	snap := groupSnapshot(t, []*snapshotv1alpha1.DroppedType{{Group: "apps", Kind: "ReplicaSet", Count: 2}}, u(t, albClass), web(true), groupIngress(t, "admin", ""), svcWith(t, "web", "{}"), svcWith(t, "admin", "{}"))
	r, _, err := FromSnapshot(snap, t.TempDir(), platform.EKS, kustomize.Emitter{}, Options{Profile: auto, Mode: ModeMatch})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "ingress-access/shop/web"); d != nil {
		t.Errorf("every member built, asked: %+v", d)
	}
	if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.HasPrefix(n, "shop/web leaves IngressGroup shop") }) {
		t.Errorf("every member built, not noted: %v", r.Notes)
	}
	// a snapshot from before owned drops were recorded is asked about
	snap.Scope.OwnedDropped = nil
	if r, _, err = FromSnapshot(snap, t.TempDir(), platform.EKS, kustomize.Emitter{}, Options{Profile: auto, Mode: ModeMatch}); err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, "may not hold every Ingress") {
		t.Errorf("owned drops unrecorded, not asked: %+v", r.Decisions)
	}
}

// check that losing group.name on Auto Mode is asked about when every member is held but their schemes disagree, so the group's can't be read for certain, review five L-b
func TestAutoModeGroupSchemeUnread(t *testing.T) {
	auto := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	objs := []*unstructured.Unstructured{u(t, albClass), groupIngress(t, "web", ""), groupIngress(t, "admin", "    alb.ingress.kubernetes.io/scheme: internal"), svcWith(t, "web", "{}"), svcWith(t, "admin", "{}")}
	r, err := Translate(objs, platform.EKS, platform.EKS, load(t), nil, Source{Profile: auto, IngressesKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, "whose scheme can't be read for certain") {
		t.Errorf("not asked: %+v, notes %v", r.Decisions, r.Notes)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
