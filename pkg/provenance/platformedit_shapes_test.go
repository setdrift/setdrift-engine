// tests the changes to platform objects with the managedFields shapes kind 1.30 wrote on 2026-12-29: a platform's server-side apply whose content someone took,
// a user's label on a Reconcile add-on, a user's apply carrying the platform's labels, and managedFields someone cleared

package provenance

import (
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the fields kind 1.30 wrote for these shapes
const (
	// a server-side apply left with its labels after someone took its data
	eksLabelsFields = `{"f:metadata":{"f:labels":{"f:eks.amazonaws.com/component":{},"f:k8s-app":{}}}}`
	eksMBFields     = `{"f:metadata":{"f:labels":{"f:app.kubernetes.io/managed-by":{}}}}`
	aksLabelFields  = `{"f:metadata":{"f:labels":{"f:kubernetes.azure.com/managedby":{}}}}`
	corefileFields  = `{"f:data":{"f:Corefile":{}}}`
	dataKFields     = `{"f:data":{"f:k":{}}}`
	// a forced server-side apply of the managed-by label and the Corefile
	forcedFields = `{"f:data":{"f:Corefile":{}},"f:metadata":{"f:labels":{"f:app.kubernetes.io/managed-by":{}}}}`
	// a kubectl apply of a ConfigMap with AKS's label, its record and data
	aksCSAFields = `{"f:data":{".":{},"f:k":{}},"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}},` +
		`"f:labels":{".":{},"f:kubernetes.azure.com/managedby":{}}}}`
	aksCSALabelsOnly = `{"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}},"f:labels":{".":{},"f:kubernetes.azure.com/managedby":{}}}}`
	aksSSAFields     = `{"f:data":{"f:k":{}},"f:metadata":{"f:labels":{"f:kubernetes.azure.com/managedby":{}}}}`
	// the add-on manager's kubectl apply of a Reconcile ConfigMap, and the record of it
	rcCSAFields = `{"f:data":{".":{},"f:k":{}},"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}},` +
		`"f:labels":{".":{},"f:addonmanager.kubernetes.io/mode":{}}}}`
	rcLastApplied = `{"apiVersion":"v1","data":{"k":"v"},"kind":"ConfigMap","metadata":{"annotations":{},"labels":{"addonmanager.kubernetes.io/mode":"Reconcile"},"name":"rc","namespace":"kube-system"}}`
	userLabel     = `{"f:metadata":{"f:labels":{"f:acme.io/team":{}}}}`
)

// applyAt gives back a server-side apply entry like at
func applyAt(manager string, d time.Duration, fields string) metav1.ManagedFieldsEntry {
	e := at(manager, d, fields)
	e.Operation = applyOp
	return e
}

// check that a platform's server-side apply whose content someone's Update or forced apply took is asked about, whatever the change's age,
// with EKS's own labels, with the managed-by label, with it and a forced apply, and with a Helm server-side apply of an object AKS's label claims
func TestForcedApplyShapes(t *testing.T) {
	eks, aks := LabelClassifier{Platform: confidentlyOn(platform.EKS)}, LabelClassifier{Platform: confidentlyOn(platform.AKS)}
	for _, tc := range []struct {
		name    string
		c       LabelClassifier
		labels  map[string]string
		mf      []metav1.ManagedFieldsEntry
		manager string
	}{
		{"EKS's coredns, kubectl edit of its Corefile", eks, map[string]string{"eks.amazonaws.com/component": "coredns", "k8s-app": "kube-dns"},
			[]metav1.ManagedFieldsEntry{applyAt("eks", 0, eksLabelsFields), at("kubectl-edit", 2*time.Second, corefileFields)}, "eks"},
		{"managed-by eks, kubectl edit", eks, map[string]string{managedByLabel: "eks"},
			[]metav1.ManagedFieldsEntry{applyAt("eks", 0, eksMBFields), at("kubectl-edit", 2*time.Second, corefileFields)}, "eks"},
		{"managed-by eks, forced apply", eks, map[string]string{managedByLabel: "eks"},
			[]metav1.ManagedFieldsEntry{applyAt("eks", 0, eksMBFields), applyAt("acme-gitops", 2*time.Second, forcedFields)}, "eks"},
		{"Helm's apply with AKS's label, kubectl patch", aks, map[string]string{aksManagedByLabel: "aks"},
			[]metav1.ManagedFieldsEntry{applyAt("helm", 0, aksLabelFields), at("kubectl-patch", 2*time.Second, dataKFields)}, "aks"},
	} {
		for _, after := range []time.Duration{time.Minute, 30 * 24 * time.Hour} {
			o := obj("v1", "ConfigMap", "kube-system", "coredns", tc.labels, tc.mf...)
			p := process(t, tc.c, o, created.Add(after))
			if p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || p.GetManager() != tc.manager || !slices.Equal(codes(o), []string{PlatformEditUnknown}) {
				t.Errorf("%s, %v after: %v %q findings %v, want %s's, asked about", tc.name, after, p.GetSource(), p.GetManager(), codes(o), tc.manager)
			}
		}
	}
	// someone's object that EKS's apply labeled later isnt a field taken from EKS's apply
	o := obj("v1", "ConfigMap", "shop", "acme", nil, at("kubectl-create", 0, dataKFields), applyAt("eks", time.Hour, eksLabelsFields), at("kubectl-edit", 2*time.Hour, dataKFields))
	if p := process(t, eks, o, created.Add(5*time.Hour)); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || slices.Contains(codes(o), PlatformEditUnknown) {
		t.Errorf("a user's ConfigMap EKS labeled: %v findings %v, want it the user's, not asked about", p.GetSource(), codes(o))
	}
	// a platform that created it with an Update of its content and labels it with an apply kept its fields, the edit is exported as a change
	o = obj("v1", "ConfigMap", "kube-system", "coredns", map[string]string{managedByLabel: "eks"},
		applyAt("eks", 0, eksMBFields), at("eks", 0, `{"f:data":{"f:Corefile":{},"f:acme":{}}}`), at("kubectl-edit", 2*time.Second, dataKFields))
	if p := process(t, eks, o, created.Add(5*time.Hour)); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Contains(codes(o), "PLATFORM_OBJECT_CHANGED") {
		t.Errorf("EKS's coredns it wrote with an Update: %v findings %v, want the change exported", p.GetSource(), codes(o))
	}
}

// check that a label someone set on a Reconcile add-on is kept once it lasted and held before, the add-on manager puts back only its manifest's fields,
// and that a change to a field the manifest names is dropped with no finding, whatever its age
func TestReconcileEdit(t *testing.T) {
	kubeadm := LabelClassifier{Platform: confidentlyOn(platform.Kubeadm)}
	rc := func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
		o := obj("v1", "ConfigMap", "kube-system", "rc", map[string]string{addonModeLabel: "Reconcile"}, append([]metav1.ManagedFieldsEntry{at("kubectl-client-side-apply", 0, rcCSAFields)}, mf...)...)
		o.SetAnnotations(map[string]string{lastAppliedAnnotation: rcLastApplied})
		return o
	}
	// a label 3 hours old is kept, and only it is exported
	o := rc(at("kubectl-label", time.Hour, userLabel))
	if p := process(t, kubeadm, o, created.Add(4*time.Hour)); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || o.Edit == nil ||
		!slices.Equal(o.Edit.Changers, []string{"kubectl-label"}) || !o.PlatformManagers["kubectl-client-side-apply"] || o.PlatformManagers["kubectl-label"] {
		t.Errorf("Reconcile add-on labeled 3 hours ago: %v edit %+v platform managers %v, want the label kept alone", p.GetSource(), o.Edit, o.PlatformManagers)
	}
	// two minutes old, its held
	o = rc(at("kubectl-label", time.Hour, userLabel))
	if p := process(t, kubeadm, o, created.Add(time.Hour+2*time.Minute)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Equal(codes(o), []string{PlatformEditRecent}) {
		t.Errorf("Reconcile add-on labeled 2 minutes ago: %v findings %v, want the change held", p.GetSource(), codes(o))
	}
	// an edit of the manifest's own key, 3 hours old, the add-on manager puts it back, so its no change
	o = rc(at("kubectl-edit", time.Hour, dataKFields))
	if p := process(t, kubeadm, o, created.Add(4*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("Reconcile add-on with its key edited: %v findings %v, want the platform's with none", p.GetSource(), codes(o))
	}
	// the redactor takes the annotation out and keeps its shape, which tells the same
	o = rc(at("kubectl-edit", time.Hour, dataKFields))
	o.SetAnnotations(nil)
	o.AppliedShape = map[string]any{"apiVersion": true, "kind": true, "data": map[string]any{"k": true}, "metadata": map[string]any{"name": true}}
	if p := process(t, kubeadm, o, created.Add(4*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("Reconcile add-on with its key edited, shape kept: %v findings %v, want the platform's with none", p.GetSource(), codes(o))
	}
	// with no record of the manifest, the edit is a change like any
	o = rc(at("kubectl-edit", time.Hour, dataKFields))
	o.SetAnnotations(nil)
	if p := process(t, kubeadm, o, created.Add(4*time.Hour)); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM {
		t.Errorf("Reconcile add-on edited, no manifest record: %v findings %v, want the change kept", p.GetSource(), codes(o))
	}
	// a user's kubectl apply merges into the add-on manager's entry, Reconcile mode applies it again, so its not asked about
	o = rc()
	o.SetManagedFields([]metav1.ManagedFieldsEntry{at("kubectl-client-side-apply", time.Hour, rcCSAFields)})
	if p := process(t, kubeadm, o, created.Add(4*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("Reconcile add-on applied again: %v findings %v, want the platform's with none", p.GetSource(), codes(o))
	}
}

// check that a user's apply carrying AKS's label, with kubectl, server-side with force, or kubectl after AKS's server-side apply, is asked about, not taken as AKS's
func TestMarkerApplyShapes(t *testing.T) {
	aks := LabelClassifier{Platform: confidentlyOn(platform.AKS)}
	for _, tc := range []struct {
		name string
		mf   []metav1.ManagedFieldsEntry
	}{
		{"kubectl apply over the platform's kubectl apply", []metav1.ManagedFieldsEntry{at("kubectl-client-side-apply", 3*time.Second, aksCSAFields)}},
		{"forced server-side apply over the platform's kubectl apply", []metav1.ManagedFieldsEntry{
			at("kubectl-client-side-apply", 0, aksCSALabelsOnly), applyAt("acme-gitops", 3*time.Second, aksSSAFields)}},
		{"kubectl apply over the platform's server-side apply", []metav1.ManagedFieldsEntry{
			applyAt("platform-ssa", 0, aksLabelFields), at("kubectl-client-side-apply", 3*time.Second, aksCSAFields)}},
	} {
		o := obj("v1", "ConfigMap", "kube-system", "acme", map[string]string{aksManagedByLabel: "aks"}, tc.mf...)
		if p := process(t, aks, o, created.Add(3*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || p.GetManager() != "aks" || !slices.Equal(codes(o), []string{PlatformEditUnknown}) {
			t.Errorf("%s: %v %q findings %v, want AKS's, asked about", tc.name, p.GetSource(), p.GetManager(), codes(o))
		}
	}
	// the platform's own kubectl apply when it created the object is AKS's with no finding
	o := obj("v1", "ConfigMap", "kube-system", "acme", map[string]string{aksManagedByLabel: "aks"}, at("kubectl-client-side-apply", 0, aksCSAFields))
	if p := process(t, aks, o, created.Add(3*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("AKS's own apply: %v findings %v, want AKS's with none", p.GetSource(), codes(o))
	}
	// EKS's own manager writing its add-on again is EKS updating it, not asked about
	eks := LabelClassifier{Platform: confidentlyOn(platform.EKS)}
	o = obj("v1", "ConfigMap", "kube-system", "coredns", map[string]string{managedByLabel: "eks", clusterServiceLabel: "true"},
		applyAt("eks", time.Hour, `{"f:data":{"f:Corefile":{}},"f:metadata":{"f:labels":{"f:kubernetes.io/cluster-service":{}}}}`))
	if p := process(t, eks, o, created.Add(3*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("EKS's add-on updated by EKS: %v findings %v, want EKS's with none", p.GetSource(), codes(o))
	}
}

// check that AKS's own Flux writing its add-on again, as on an upgrade, is AKS's with no finding, its labels name AKS's control plane,
// and that a Flux you run, whose labels name a namespace of the cluster, or a kubectl apply, writing an object with AKS's label is still asked about
// the shape setdrift-fixture's workload identity webhook has, helm-controller writing it with AKS's label (AKS 1.37, 2026-12-29)
func TestAKSFluxRewrite(t *testing.T) {
	aks := LabelClassifier{Platform: confidentlyOn(platform.AKS)}
	fields := `{"f:metadata":{"f:labels":{".":{},"f:helm.toolkit.fluxcd.io/namespace":{},"f:kubernetes.azure.com/managedby":{}}},"f:webhooks":{".":{},"k:{\"name\":\"mutation.azure-workload-identity.io\"}":{".":{},"f:name":{}}}}`
	for _, tc := range []struct {
		ns, manager string
		asked       bool
	}{
		{"6b29709c4fd5d7000100ec03", "helm-controller", false},
		{"flux-system", "helm-controller", true},
		// someone's kubectl apply of AKS's Flux object is still asked about
		{"6b29709c4fd5d7000100ec03", "kubectl-client-side-apply", true},
	} {
		o := obj("admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", "", "azure-wi-webhook-mutating-webhook-configuration",
			map[string]string{aksManagedByLabel: "aks", fluxHelmNS: tc.ns}, at(tc.manager, 7*24*time.Hour, fields))
		p := process(t, aks, o, created.Add(8*24*time.Hour))
		if tc.asked != slices.Contains(codes(o), PlatformEditUnknown) || !tc.asked && (p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0) {
			t.Errorf("%s writing it again, Flux namespace %s: %v findings %v, want asked about %v", tc.manager, tc.ns, p.GetSource(), codes(o), tc.asked)
		}
	}
}

// check that an object a label rule claims with its managedFields cleared is asked about on a live capture, and stays the platform's with no finding from a directory
func TestClearedManagedFields(t *testing.T) {
	aks := LabelClassifier{Platform: confidentlyOn(platform.AKS)}
	for _, labels := range []map[string]string{{aksManagedByLabel: "aks"}, {addonModeLabel: "EnsureExists"}, {addonModeLabel: "Reconcile"}} {
		o := obj("v1", "ConfigMap", "kube-system", "acme", labels)
		if p := process(t, aks, o, created.Add(time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Equal(codes(o), []string{PlatformEditUnknown}) || o.Edit != nil {
			t.Errorf("%v, cleared, live: %v findings %v edit %+v, want the platform's, asked about", labels, p.GetSource(), codes(o), o.Edit)
		}
		o = obj("v1", "ConfigMap", "kube-system", "acme", labels)
		if p := processDir(t, aks, o, created.Add(time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 || o.Edit != nil {
			t.Errorf("%v, from a directory: %v findings %v edit %+v, want the platform's with none", labels, p.GetSource(), codes(o), o.Edit)
		}
	}
}

// check that a changer with an entry that cant be read isnt taken as put back, though its other entry is all fields the platform's apply owns,
// what it changed isnt known, so its judged by age, and lasting its kept
func TestUnreadableChangerEntry(t *testing.T) {
	o := obj("v1", "ConfigMap", "kube-system", "coredns", nil,
		applyAt("eno", 0, corefileFields), at("acme", time.Minute, corefileFields), applyAt("acme", time.Minute, `{"f:data":{"bad":{}}}`))
	o.Edit = &resource.PlatformEdit{Platform: "aks", Changers: []string{"acme"}}
	o.PlatformManagers = map[string]bool{"eno": true}
	p := &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}
	if got := holdRecentEdit(o, p, created.Add(3*time.Hour), true); got != p || o.Edit == nil || !slices.Equal(o.Edit.Changers, []string{"acme"}) {
		t.Errorf("changer with an unreadable entry: %v edit %+v, want its change kept", got.GetSource(), o.Edit)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
