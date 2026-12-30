// tests the changes to platform objects with the managedFields shapes read from an AKS 1.36 cluster on 2026-12-29, kube-system, coredns and a built-in StorageClass,
// and the edge cases around them, a cert injector, the API server's clock, and a change judged per field manager

package provenance

import (
	"encoding/json"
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

// aksKubeSystem is kube-system as AKS made it, the API server's write, then the add-on manager's kubectl apply 79 seconds later setting its labels, Reconcile among them
const aksKubeSystem = `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-system","creationTimestamp":"2026-12-21T06:36:55Z",
  "annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{}"},
  "labels":{"addonmanager.kubernetes.io/mode":"Reconcile","control-plane":"true","kubernetes.azure.com/managedby":"aks","kubernetes.io/cluster-service":"true","kubernetes.io/metadata.name":"kube-system"},
  "managedFields":[
    {"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:labels":{".":{},"f:kubernetes.io/metadata.name":{}}}},"manager":"kube-apiserver","operation":"Update","time":"2026-12-21T06:36:55Z"},
    {"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}},
      "f:labels":{"f:addonmanager.kubernetes.io/mode":{},"f:control-plane":{},"f:kubernetes.azure.com/managedby":{},"f:kubernetes.io/cluster-service":{}}}},
     "manager":"kubectl-client-side-apply","operation":"Update","time":"2026-12-21T06:38:14Z"}]}}`

// aksCoreDNS is kube-system's coredns as Eno applies it on AKS, its Corefile and labels in one server-side apply
const aksCoreDNS = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"coredns","namespace":"kube-system","creationTimestamp":"2026-12-21T06:37:15Z",
  "labels":{"app.kubernetes.io/managed-by":"Eno","k8s-app":"kube-dns","kubernetes.io/cluster-service":"true"},
  "managedFields":[{"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:data":{"f:Corefile":{}},"f:metadata":{"f:labels":{"f:app.kubernetes.io/managed-by":{},"f:k8s-app":{},"f:kubernetes.io/cluster-service":{}}}},
    "manager":"eno","operation":"Apply","time":"2026-12-21T06:37:15Z"}]},
  "data":{"Corefile":".:53 {}"}}`

// fixture builds an object from one of the shapes above, with more writes added
func fixture(t *testing.T, manifest string, more ...metav1.ManagedFieldsEntry) *resource.Object {
	t.Helper()
	u := &unstructured.Unstructured{}
	if err := json.Unmarshal([]byte(manifest), &u.Object); err != nil {
		t.Fatal(err)
	}
	u.SetManagedFields(append(u.GetManagedFields(), more...))
	return resource.New(u)
}

// userWrite gives back a write by manager at t of the fields
func userWrite(manager string, t time.Time, fields string) metav1.ManagedFieldsEntry {
	mt := metav1.NewTime(t)
	return metav1.ManagedFieldsEntry{Manager: manager, Operation: updateOp, Time: &mt, FieldsV1: metav1.NewFieldsV1(fields)}
}

// check that AKS's kube-system is the cluster's, the add-on manager reconciles it and its kubectl apply set only AKS's own labels,
// and that on a namespace the add-on manager doesnt reconcile, a writer of the platform's labels is the platform's, and only a person's labels are exported
func TestAKSKubeSystem(t *testing.T) {
	aks := LabelClassifier{Platform: confidentlyOn(platform.AKS)}
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	o := fixture(t, aksKubeSystem)
	if p := process(t, aks, o, now); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || p.GetManager() != "kubernetes" || len(o.Findings) != 0 {
		t.Errorf("AKS's kube-system: %v %q findings %v, want the cluster's with none", p.GetSource(), p.GetManager(), codes(o))
	}
	// the same with a person's label, still the cluster's, the add-on manager reconciles it
	o = fixture(t, aksKubeSystem, userWrite("kubectl-label", now.Add(-3*time.Hour), `{"f:metadata":{"f:labels":{"f:acme.io/team":{}}}}`))
	if p := process(t, aks, o, now); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM {
		t.Errorf("AKS's kube-system labeled by a person: %v, want the cluster's", p.GetSource())
	}
	// without the Reconcile label, the add-on manager's kubectl apply alone is still the platform's, it sets the platform's labels
	unreconciled := func(more ...metav1.ManagedFieldsEntry) *resource.Object {
		o := fixture(t, aksKubeSystem, more...)
		labels := o.GetLabels()
		delete(labels, addonModeLabel)
		o.SetLabels(labels)
		return o
	}
	o = unreconciled()
	if builtinNamespaceEdit(o) {
		t.Errorf("kube-system with only the platform's labels: an edit, findings %v", codes(o))
	}
	// and with a person's label, only theirs is the change, the add-on manager's kubectl entry goes with the platform's
	o = unreconciled(userWrite("kubectl-label", now.Add(-3*time.Hour), `{"f:metadata":{"f:labels":{"f:acme.io/team":{}}}}`))
	if !builtinNamespaceEdit(o) || !slices.Equal(o.Edit.Changers, []string{"kubectl-label"}) ||
		!o.PlatformManagers["kubectl-client-side-apply"] || o.PlatformManagers["kubectl-label"] {
		t.Errorf("kube-system labeled by a person: edit %+v platform managers %v, want kubectl-label's change alone", o.Edit, o.PlatformManagers)
	}
}

// check that a change to a field Eno applies doesnt count whatever its age, Eno forces its fields back, while a change to a field Eno doesnt apply does
func TestEnoReconciledEdit(t *testing.T) {
	aks := LabelClassifier{Platform: confidentlyOn(platform.AKS)}
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	o := fixture(t, aksCoreDNS, userWrite("kubectl-edit", now.Add(-2*time.Hour), `{"f:data":{"f:Corefile":{}}}`))
	if p := process(t, aks, o, now); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("coredns Corefile edited: %v findings %v, want AKS's with none", p.GetSource(), codes(o))
	}
	o = fixture(t, aksCoreDNS, userWrite("kubectl-edit", now.Add(-2*time.Hour), `{"f:data":{"f:acme.server":{}}}`))
	if p := process(t, aks, o, now); p.GetSource() != snapshotv1alpha1.Source_SOURCE_UNMANAGED || !slices.Contains(codes(o), "PLATFORM_OBJECT_CHANGED") {
		t.Errorf("coredns given a key Eno doesnt apply: %v findings %v, want the change kept", p.GetSource(), codes(o))
	}
}

// check that ages are measured to the API server's time, a capture clock two hours ahead doesnt make a minute-old change look lasting,
// and that a write newer than the server time read stands in for it
func TestServerClock(t *testing.T) {
	kubeadm := LabelClassifier{Platform: confidentlyOn(platform.Kubeadm)}
	kubeProxy := func() *resource.Object {
		return obj("v1", "ConfigMap", "kube-system", "kube-proxy", nil, at("kubeadm", 0, cmDataFields), at("acme-cron", 10*time.Minute, cmConfFields))
	}
	server := created.Add(11 * time.Minute)
	o := kubeProxy()
	if p := processAt(t, kubeadm, o, server, server.Add(2*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Contains(codes(o), PlatformEditRecent) {
		t.Errorf("capture clock 2h ahead: %v findings %v, want the change held", p.GetSource(), codes(o))
	}
	// the server time was read before the change, so the change's own write is the newest time known
	o = kubeProxy()
	if p := processAt(t, kubeadm, o, created, created.Add(5*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM {
		t.Errorf("server time older than the change: %v findings %v, want the change held", p.GetSource(), codes(o))
	}
	if got := captureNow(created, created.Add(5*time.Hour), []*resource.Object{kubeProxy()}); !got.Equal(created.Add(10 * time.Minute)) {
		t.Errorf("captureNow %v, want the newest write's %v", got, created.Add(10*time.Minute))
	}
}

// check that a cert injector writing only a webhook's CA bundle doesnt change the platform's object, its the cluster's CA, and that a write with more does
func TestCAInjector(t *testing.T) {
	inject := `{"f:webhooks":{"k:{\"name\":\"x\"}":{"f:clientConfig":{"f:caBundle":{}}}}}`
	for _, d := range []platform.Distribution{platform.AKS, platform.GKE} {
		o := obj("admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", "", "acme-hook", map[string]string{addonModeLabel: "EnsureExists"},
			at("kubectl-create", 0, `{"f:metadata":{"f:labels":{".":{},"f:addonmanager.kubernetes.io/mode":{}}},"f:webhooks":{}}`), at("cainjector", 40*time.Second, inject))
		if p := process(t, LabelClassifier{Platform: confidentlyOn(d)}, o, created.Add(3*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
			t.Errorf("%s: injected webhook %v findings %v, want the platform's with none", d, p.GetSource(), codes(o))
		}
	}
	for _, tc := range []struct {
		fields string
		only   bool
	}{
		{inject, true},
		{`{"f:spec":{"f:caBundle":{}}}`, true},
		{`{"f:webhooks":{"k:{\"name\":\"x\"}":{"f:clientConfig":{"f:caBundle":{},"f:service":{}}}}}`, false},
		{`{"f:metadata":{"f:labels":{"f:acme.io/team":{}}}}`, false},
	} {
		m := at("cainjector", 0, tc.fields)
		if got := onlyCABundle(&m); got != tc.only {
			t.Errorf("%s: only a CA bundle %v, want %v", tc.fields, got, tc.only)
		}
	}
}

// check that each who changed an object is judged on its own write, a recent touch by one doesnt hold back another's lasting change,
// the recent one is pruned with the platform's and asked about, and the time to export again is when the newest has lasted, rounded up to the minute
func TestEditWindowPerManager(t *testing.T) {
	kubeadm := LabelClassifier{Platform: confidentlyOn(platform.Kubeadm)}
	o := obj("v1", "ConfigMap", "kube-system", "kube-proxy", nil, at("kubeadm", 0, cmDataFields),
		at("acme-cron", 10*time.Minute, cmConfFields), at("acme-tune", 2*time.Hour+50*time.Minute+30*time.Second, `{"f:data":{"f:kubeconfig.conf":{}}}`))
	p := process(t, kubeadm, o, created.Add(3*time.Hour))
	if p.GetSource() != snapshotv1alpha1.Source_SOURCE_UNMANAGED || o.Edit == nil || !slices.Equal(o.Edit.Changers, []string{"acme-cron"}) {
		t.Fatalf("source %v edit %+v, want acme-cron's change kept", p.GetSource(), o.Edit)
	}
	if !o.PlatformManagers["acme-tune"] || o.PlatformManagers["acme-cron"] {
		t.Errorf("platform managers %v, want acme-tune's recent change pruned and acme-cron's kept", o.PlatformManagers)
	}
	var recent *snapshotv1alpha1.Finding
	for _, f := range o.Findings {
		if f.GetCode() == PlatformEditRecent {
			recent = f
		}
	}
	// written 12:50:30, it has lasted at 13:50:30, so the export to keep it is after 13:51
	if recent == nil || !slices.Equal(recent.GetNames(), []string{"acme-tune"}) || !strings.Contains(recent.GetMessage(), "export again after 2026-12-25 15:51 UTC") {
		t.Errorf("recent finding %v, want acme-tune's, to export after 15:51", recent)
	}
}

// check that a component of the cluster writing the object after a lasting change, within the window, isnt taken for a fight, the change came before it
func TestPlatformWroteAfterChange(t *testing.T) {
	eks := LabelClassifier{Platform: confidentlyOn(platform.EKS)}
	o := obj("v1", "ConfigMap", "kube-system", "amazon-vpc-cni", nil, at("eks", 0, `{"f:data":{".":{},"f:enable-network-policy-controller":{}}}`),
		at("kubectl-edit", 10*time.Minute, `{"f:data":{"f:enable-windows-ipam":{}}}`), at("cluster-autoscaler", 70*time.Minute, `{"f:data":{"f:acme-status":{}}}`))
	if p := process(t, eks, o, created.Add(80*time.Minute)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_UNMANAGED || slices.Contains(codes(o), PlatformEditConflict) {
		t.Errorf("cluster wrote after the change: %v findings %v, want the change kept", p.GetSource(), codes(o))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
