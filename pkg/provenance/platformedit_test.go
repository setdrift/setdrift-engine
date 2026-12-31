// tests the changes made to the platform's own objects, the labels on a built-in namespace, the name rules' change test, a kubectl apply of an EnsureExists add-on,
// and that a change is kept only once it has lasted, with the managedFields shapes kind 1.37 wrote for them (2026-12-30)

package provenance

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the fields kind 1.37 wrote on the default namespace, the API server's name label, then kubectl label and kubectl annotate
const (
	nsAPIServerFields = `{"f:metadata":{"f:labels":{".":{},"f:kubernetes.io/metadata.name":{}}}}`
	nsLabelFields     = `{"f:metadata":{"f:labels":{"f:istio-injection":{},"f:pod-security.kubernetes.io/enforce":{}}}}`
	nsAnnotateFields  = `{"f:metadata":{"f:annotations":{".":{},"f:acme.io/team":{}}}}`
	nsLastApplied     = `{"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}}}}`
	// a StorageClass as kubectl apply wrote it, which is how the add-on manager writes too
	scApplyFields = `{"f:metadata":{"f:annotations":{".":{},"f:acme.io/tier":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}},` +
		`"f:labels":{".":{},"f:addonmanager.kubernetes.io/mode":{}}},"f:provisioner":{},"f:reclaimPolicy":{},"f:volumeBindingMode":{}}`
	// a ConfigMap's data, kubeadm's on kube-proxy and the user's change of its config.conf
	cmDataFields = `{"f:data":{".":{},"f:config.conf":{},"f:kubeconfig.conf":{}}}`
	cmConfFields = `{"f:data":{"f:config.conf":{}}}`
)

// created is when the objects in these tests were created, mfEntry's times are seconds after it
var created = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

// at gives back a managedFields entry like mfEntry, written d after created
func at(manager string, d time.Duration, fields string) metav1.ManagedFieldsEntry {
	t := metav1.NewTime(created.Add(d))
	return metav1.ManagedFieldsEntry{Manager: manager, Operation: updateOp, Time: &t, FieldsV1: metav1.NewFieldsV1(fields)}
}

// obj builds an object created at created, with the labels and writes given
func obj(apiVersion, kind, ns, name string, labels map[string]string, mf ...metav1.ManagedFieldsEntry) *resource.Object {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetLabels(labels)
	u.SetCreationTimestamp(metav1.NewTime(created))
	u.SetManagedFields(mf)
	return resource.New(u)
}

// codes gives back the codes of o's findings
func codes(o *resource.Object) []string {
	var out []string
	for _, f := range o.Findings {
		out = append(out, f.GetCode())
	}
	return out
}

// check that labels and annotations someone set on a built-in namespace make it an edit, with every other writer the platform's, and that the API server's own write or kubectl's apply record alone dont
func TestBuiltinNamespaceEdit(t *testing.T) {
	apiserver := at("kube-apiserver", 0, nsAPIServerFields)
	for _, tc := range []struct {
		name     string
		o        *resource.Object
		edit     bool
		platform []string
	}{
		{"as the API server made it", obj("v1", "Namespace", "", "default", nil, apiserver), false, nil},
		{"labeled and annotated", obj("v1", "Namespace", "", "default", nil, apiserver, at("kubectl-label", 26*time.Second, nsLabelFields),
			at("kubectl-annotate", 27*time.Second, nsAnnotateFields)), true, []string{"kube-apiserver"}},
		{"kube-system labeled by EKS and a person", obj("v1", "Namespace", "", "kube-system", nil, apiserver, at("eks", time.Second, nsLabelFields),
			at("kubectl-label", 26*time.Second, nsAnnotateFields)), true, []string{"eks", "kube-apiserver"}},
		{"labeled only by the cluster's components", obj("v1", "Namespace", "", "kube-public", nil, apiserver, at("eks", time.Second, nsLabelFields)), false, nil},
		{"applied with kubectl, nothing but its record", obj("v1", "Namespace", "", "default", nil, apiserver, at("kubectl-client-side-apply", time.Second, nsLastApplied)), false, nil},
	} {
		got := builtinNamespaceEdit(tc.o)
		if got != tc.edit {
			t.Errorf("%s: edit %v, want %v", tc.name, got, tc.edit)
			continue
		}
		if !tc.edit {
			continue
		}
		if m := slices.Sorted(maps.Keys(tc.o.PlatformManagers)); !slices.Equal(m, tc.platform) {
			t.Errorf("%s: platform managers %v, want %v", tc.name, m, tc.platform)
		}
		if !slices.Contains(codes(tc.o), "PLATFORM_OBJECT_CHANGED") || tc.o.Edit == nil || tc.o.Edit.Platform != "kubernetes" {
			t.Errorf("%s: findings %v, edit %+v, want PLATFORM_OBJECT_CHANGED and the edit noted", tc.name, codes(tc.o), tc.o.Edit)
		}
	}
}

// check that each name and label rule claims its object only while no one but its creator and the cluster wrote it, and notes the creator for normalize once someone did
func TestChangedByName(t *testing.T) {
	eks, aks, gke := confidentlyOn(platform.EKS), confidentlyOn(platform.AKS), confidentlyOn(platform.GKE)
	gp2 := func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
		o := obj("storage.k8s.io/v1", "StorageClass", "", "gp2", nil, mf...)
		o.Object["provisioner"] = "kubernetes.io/aws-ebs"
		return o
	}
	spec := `{"f:spec":{}}`
	byCreator := func(m string) metav1.ManagedFieldsEntry { return at(m, 0, spec) }
	edit := at("kubectl-edit", time.Minute, spec)
	type rule struct {
		name    string
		cluster *platform.Stage
		mk      func(...metav1.ManagedFieldsEntry) *resource.Object
		creator string
	}
	for _, r := range []rule{
		{"managed-by eks label", eks, func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
			return obj("apps/v1", "Deployment", "kube-system", "metrics-server", map[string]string{managedByLabel: "EKS"}, mf...)
		}, "eks"},
		{"eks: RBAC", eks, func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
			return obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "eks:addon-manager", nil, mf...)
		}, "kubectl-client-side-apply"},
		{"EKS's bootstrap webhook", eks, func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
			return obj("admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", "", "pod-identity-webhook", nil, mf...)
		}, "kubectl-client-side-apply"},
		{"gp2", eks, gp2, "kubectl-client-side-apply"},
		{"kubernetes.azure.com/managedby label", aks, func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
			return obj("v1", "ConfigMap", "kube-system", "azure-ip-masq-agent-config-reconciled", map[string]string{aksManagedByLabel: "aks"}, mf...)
		}, "kubectl-client-side-apply"},
		{"managed-by aks label", aks, func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
			return obj("admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", "", "vpa-webhook-config", map[string]string{managedByLabel: "aks"}, mf...)
		}, "webhook-tls-manager"},
		{"AKS's unmarked object", aks, func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
			return obj("v1", "ConfigMap", "kube-system", "overlay-upgrade-data", nil, mf...)
		}, "helm-controller"},
		{"GKE's unmarked object", gke, func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
			return obj("rbac.authorization.k8s.io/v1", "Role", "kube-system", "system:gke-kcm-ccm-leader-election", nil, mf...)
		}, "kubectl-client-side-apply"},
	} {
		c := LabelClassifier{Platform: r.cluster}
		// untouched, its the platform's
		if p := c.Classify(r.mk(byCreator(r.creator))); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM {
			t.Errorf("%s untouched: source %v, want the platform's", r.name, p.GetSource())
		}
		// a status write or a component of the cluster's after it doesnt change that
		if p := c.Classify(r.mk(byCreator(r.creator), at("kube-controller-manager", time.Minute, spec))); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM {
			t.Errorf("%s with the cluster's write: source %v, want the platform's", r.name, p.GetSource())
		}
		// edited by hand after, its the user's change, with the creator noted for normalize
		o := r.mk(byCreator(r.creator), edit)
		if p := c.Classify(o); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM {
			t.Errorf("%s edited: still the platform's", r.name)
			continue
		}
		if !slices.Contains(codes(o), "PLATFORM_OBJECT_CHANGED") || !o.PlatformManagers[r.creator] || o.PlatformManagers["kubectl-edit"] {
			t.Errorf("%s edited: findings %v, platform managers %v, want the change noted with %s the platform's", r.name, codes(o), o.PlatformManagers, r.creator)
		}
		// the write times dont tell who came first, so it stays the platform's
		if p := c.Classify(r.mk(byCreator(r.creator), at("kubectl-edit", 0, spec))); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM {
			t.Errorf("%s written in the creator's second: source %v, want the platform's", r.name, p.GetSource())
		}
	}
	// an object the add-on manager reconciles, edited by someone else, is the user's change, Reconcile mode puts back only the add-on's manifest fields and its own write sets the platform's labels
	reconciled := obj("v1", "ConfigMap", "kube-system", "azure-ip-masq-agent-config-reconciled",
		map[string]string{aksManagedByLabel: "aks", addonModeLabel: "Reconcile"}, byCreator("kubectl-client-side-apply"), edit)
	if p := (LabelClassifier{Platform: aks}).Classify(reconciled); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Contains(codes(reconciled), "PLATFORM_OBJECT_CHANGED") {
		t.Errorf("reconciled object edited: source %v findings %v, want the change kept", p.GetSource(), codes(reconciled))
	}
}

// check that an EnsureExists add-on written again more than a second after it was created is a change, as the add-on manager's README says it never writes one again,
// unless the write is the platform's own entry, the one that sets its labels, applying it again as on an upgrade, or one of the platform's own managers, like GKE's Managed Prometheus operator
func TestEditedAfterCreation(t *testing.T) {
	ensure := map[string]string{addonModeLabel: "EnsureExists"}
	aks, gke := confidentlyOn(platform.AKS), confidentlyOn(platform.GKE)
	// a kubectl write without the platform's labels, a person's apply of only what they changed
	scNoMarkers := `{"f:metadata":{"f:annotations":{".":{},"f:acme.io/tier":{}}},"f:provisioner":{},"f:reclaimPolicy":{}}`
	for _, tc := range []struct {
		name    string
		after   time.Duration
		cluster *platform.Stage
		manager string
		fields  string
		changed bool
		unsure  bool
	}{
		{"written as its created", 0, aks, "kubectl-client-side-apply", scNoMarkers, false, false},
		{"written within a second", time.Second, aks, "kubectl-client-side-apply", scNoMarkers, false, false},
		{"written two seconds after", 2 * time.Second, aks, "kubectl-client-side-apply", scNoMarkers, true, false},
		{"written an hour after", time.Hour, aks, "kubectl-client-side-apply", scNoMarkers, true, false},
		// the entry that sets the platform's labels written again, the platform on an upgrade or a person applying the manifest, they look the same, so its held and asked about
		{"the kubectl entry with the platform's labels written again", 30 * 24 * time.Hour, aks, "kubectl-client-side-apply", scApplyFields, false, true},
		{"GKE's add-on manager writing after", time.Hour, gke, "kube-addon-manager", scNoMarkers, false, false},
		{"a component of the cluster's writing after", time.Hour, aks, "pod_nanny", scNoMarkers, false, false},
	} {
		o := obj("storage.k8s.io/v1", "StorageClass", "", "managed-csi", ensure, at(tc.manager, tc.after, tc.fields))
		p := (LabelClassifier{Platform: tc.cluster}).Classify(o)
		if got := p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM; got != tc.changed {
			t.Errorf("%s: changed %v (source %v), want %v", tc.name, got, p.GetSource(), tc.changed)
		}
		if got := slices.Contains(codes(o), PlatformEditUnknown); got != tc.unsure {
			t.Errorf("%s: asked about %v, want %v, findings %v", tc.name, got, tc.unsure, codes(o))
		}
		// checking that a change of that kind is exported whole, the platform's fields share its entry
		if tc.changed && o.PlatformManagers != nil {
			t.Errorf("%s: platform managers %v, want none, the object is exported whole", tc.name, o.PlatformManagers)
		}
	}
	// GKE's add-on manager creates OperatorConfig gmp-public/config, and Managed Prometheus's operator, GKE's own in that namespace, writes it an hour later
	opConfig := obj("monitoring.googleapis.com/v1", "OperatorConfig", "gmp-public", "config", ensure,
		at("kube-addon-manager", 0, `{"f:metadata":{"f:labels":{".":{},"f:addonmanager.kubernetes.io/mode":{}}},"f:collection":{}}`),
		at("operator", time.Hour, `{"f:features":{"f:config":{}}}`))
	if m, _ := editedAfterCreation(opConfig, func(m string) bool { return gkeManagersIn("gmp-public")[m] }); m != "" {
		t.Errorf("gmp-public/config written by GKE's operator: changed by %q, want none", m)
	}
	if p := (LabelClassifier{Platform: gke}).Classify(opConfig); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM {
		t.Errorf("gmp-public/config written by GKE's operator: source %v, want the platform's", p.GetSource())
	}
	// a stored snapshot has no creation time, so nothing can be told
	o := obj("storage.k8s.io/v1", "StorageClass", "", "managed-csi", ensure, at("kubectl-client-side-apply", time.Hour, scNoMarkers))
	o.SetCreationTimestamp(metav1.Time{})
	if m, _ := editedAfterCreation(o, noManager); m != "" {
		t.Errorf("no creation time: changed by %q, want none", m)
	}
}

// process runs the stage over one object, as a capture does when the API server's time is now, and gives back its provenance
func process(t *testing.T, c LabelClassifier, o *resource.Object, now time.Time) *snapshotv1alpha1.Provenance {
	t.Helper()
	return processAt(t, c, o, now, now)
}

// processAt runs the stage over one object, as a capture read from a cluster does when the API server's time is server, zero when it gave none, and the capture's own clock reads capture
func processAt(t *testing.T, c LabelClassifier, o *resource.Object, server, capture time.Time) *snapshotv1alpha1.Provenance {
	t.Helper()
	return run1(t, c, o, resource.WithServerTime(resource.WithCaptureTime(context.Background(), capture), server))
}

// processDir runs the stage over one object, as a capture of a directory of manifests does at capture
func processDir(t *testing.T, c LabelClassifier, o *resource.Object, capture time.Time) *snapshotv1alpha1.Provenance {
	t.Helper()
	return run1(t, c, o, resource.WithCaptureTime(context.Background(), capture))
}

// run1 runs the stage over one object with ctx and gives back its provenance
func run1(t *testing.T, c LabelClassifier, o *resource.Object, ctx context.Context) *snapshotv1alpha1.Provenance {
	t.Helper()
	out, _, err := c.Process(ctx, []*resource.Object{o})
	if err != nil || len(out) != 1 {
		t.Fatalf("process: %v, %d objects", err, len(out))
	}
	return out[0].Provenance
}

// check that a change to a platform's object is kept only once it has lasted EditWindow, that a change the platform put back leaves nothing,
// and that a change written after the platform's own recent write is a conflict, never kept
func TestHoldRecentEdit(t *testing.T) {
	kubeadm := LabelClassifier{Platform: confidentlyOn(platform.Kubeadm)}
	// kubeProxy builds kube-proxy as kubeadm created it, with the writes given after
	kubeProxy := func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
		return obj("v1", "ConfigMap", "kube-system", "kube-proxy", nil, append([]metav1.ManagedFieldsEntry{at("kubeadm", 0, cmDataFields)}, mf...)...)
	}
	change := at("acme-cron", 10*time.Minute, cmConfFields)
	plat, unmanaged := snapshotv1alpha1.Source_SOURCE_PLATFORM, snapshotv1alpha1.Source_SOURCE_UNMANAGED
	for _, tc := range []struct {
		name   string
		o      *resource.Object
		now    time.Duration
		source snapshotv1alpha1.Source
		code   string // the finding it should have, "" for neither a held nor a conflict one
	}{
		{"a second short of the window", kubeProxy(change), 10*time.Minute + EditWindow - time.Second, plat, PlatformEditRecent},
		{"the window to the second", kubeProxy(change), 10*time.Minute + EditWindow, unmanaged, ""},
		{"well past the window", kubeProxy(change), 10*time.Minute + 24*time.Hour, unmanaged, ""},
		// once the platform put the field back its manager owns it again, the change's entry is gone, nothing is held or reported
		{"put back by the platform", kubeProxy(), 10*time.Minute + 30*time.Second, plat, ""},
		// the change re-applied after the platform's write: both wrote within the window, so its a fight
		{"re-applied after the platform put it back", kubeProxy(at("kubeadm", 15*time.Minute, cmConfFields), at("acme-cron", 16*time.Minute, cmConfFields)),
			20 * time.Minute, plat, PlatformEditConflict},
		// the platform's write long before, then a change that lasted, is a change like any
		{"changed after an old platform write", kubeProxy(at("kubeadm", time.Hour, cmConfFields), at("acme-cron", 3*time.Hour, cmConfFields)),
			5 * time.Hour, unmanaged, ""},
		{"a change at a time the cluster didnt record", kubeProxy(metav1.ManagedFieldsEntry{Manager: "acme-cron", Operation: updateOp, FieldsV1: metav1.NewFieldsV1(cmConfFields)}),
			24 * time.Hour, plat, PlatformEditRecent},
	} {
		p := process(t, kubeadm, tc.o, created.Add(tc.now))
		got := codes(tc.o)
		if p.GetSource() != tc.source {
			t.Errorf("%s: source %v, want %v (findings %v)", tc.name, p.GetSource(), tc.source, got)
		}
		held := slices.Contains(got, PlatformEditRecent) || slices.Contains(got, PlatformEditConflict)
		if (tc.code == "") == held || (tc.code != "" && !slices.Contains(got, tc.code)) {
			t.Errorf("%s: findings %v, want %q", tc.name, got, tc.code)
		}
		// checking that a held change says nothing of being exported, and leaves normalize nothing to prune
		if held && (slices.Contains(got, "PLATFORM_OBJECT_CHANGED") || tc.o.PlatformManagers != nil) {
			t.Errorf("%s: held, but findings %v and platform managers %v", tc.name, got, tc.o.PlatformManagers)
		}
	}
	// a fought-over change can be kept once it has lasted the window from its own write, at 12:16, so after 13:16
	o := kubeProxy(at("kubeadm", 15*time.Minute, cmConfFields), at("acme-cron", 16*time.Minute, cmConfFields))
	process(t, kubeadm, o, created.Add(20*time.Minute))
	if i := slices.Index(codes(o), PlatformEditConflict); i < 0 || !strings.Contains(o.Findings[i].GetMessage(), "export again after 2026-12-25 13:16 UTC") {
		t.Errorf("conflict findings %v, want one to export again after 13:16", o.Findings)
	}
}

// check two captures of one object, as the agent takes them, a change held at the first is kept at the second when it lasted,
// and dropped with no finding when the platform put it back in between
func TestEditAcrossSnapshots(t *testing.T) {
	kubeadm := LabelClassifier{Platform: confidentlyOn(platform.Kubeadm)}
	first := created.Add(15 * time.Minute)
	second := created.Add(2 * time.Hour)
	kubeadmMade := at("kubeadm", 0, cmDataFields)
	change := at("acme-cron", 10*time.Minute, cmConfFields)
	mk := func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
		return obj("v1", "ConfigMap", "kube-system", "kube-proxy", nil, mf...)
	}
	// the first capture holds the change, five minutes old
	o := mk(kubeadmMade, change)
	if p := process(t, kubeadm, o, first); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Contains(codes(o), PlatformEditRecent) {
		t.Fatalf("first capture: source %v findings %v, want the platform's with the change held", p.GetSource(), codes(o))
	}
	// the second, with the same write, keeps it
	o = mk(kubeadmMade, change)
	if p := process(t, kubeadm, o, second); p.GetSource() != snapshotv1alpha1.Source_SOURCE_UNMANAGED || !slices.Contains(codes(o), "PLATFORM_OBJECT_CHANGED") {
		t.Errorf("second capture, change lasted: source %v findings %v, want it kept", p.GetSource(), codes(o))
	}
	// the platform reconciled between the two, its manager owns the field again and the change's entry is gone
	o = mk(at("kubeadm", 20*time.Minute, cmDataFields))
	if p := process(t, kubeadm, o, second); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("second capture, put back: source %v findings %v, want the platform's with no finding", p.GetSource(), codes(o))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
