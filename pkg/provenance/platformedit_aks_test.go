// tests the changes to platform objects with the managedFields shapes read from an AKS 1.36 cluster on 2026-12-29 and from server-side applies on kind 1.37 on 2026-12-30,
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

// kindKubeSystem is kube-system read from a kind 1.37 cluster on 2026-12-30 after AKS's labels were set on it with kubectl apply, as AKS's add-on manager does, then kubectl label set a Pod Security level two seconds later
const kindKubeSystem = `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-system","creationTimestamp":"2026-12-30T01:33:14Z",
  "labels":{"addonmanager.kubernetes.io/mode":"Reconcile","control-plane":"true","kubernetes.azure.com/managedby":"aks","kubernetes.io/cluster-service":"true","kubernetes.io/metadata.name":"kube-system","pod-security.kubernetes.io/enforce":"baseline"},
  "managedFields":[
    {"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:labels":{".":{},"f:kubernetes.io/metadata.name":{}}}},"manager":"kube-apiserver","operation":"Update","time":"2026-12-30T01:33:14Z"},
    {"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}},"f:labels":{"f:addonmanager.kubernetes.io/mode":{},"f:control-plane":{},"f:kubernetes.azure.com/managedby":{},"f:kubernetes.io/cluster-service":{}}}},"manager":"kubectl-client-side-apply","operation":"Update","time":"2026-12-30T01:34:49Z"},
    {"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:labels":{"f:pod-security.kubernetes.io/enforce":{}}}},"manager":"kubectl-label","operation":"Update","time":"2026-12-30T01:34:51Z"}]}}`

// kindEnoEdited is a ConfigMap shaped like AKS's coredns, read from a kind 1.37 cluster on 2026-12-30: applied server-side with force as eno, then its Corefile changed with a kubectl-edit Update two seconds later
// the Update took data.Corefile from eno's Apply entry, which is left with its labels, eno applying again with force takes it back and the kubectl-edit entry goes
const kindEnoEdited = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"coredns","namespace":"kube-system","creationTimestamp":"2026-12-30T01:34:24Z",
  "labels":{"app.kubernetes.io/managed-by":"Eno","k8s-app":"kube-dns","kubernetes.io/cluster-service":"true"},
  "managedFields":[
    {"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{"f:labels":{"f:app.kubernetes.io/managed-by":{},"f:k8s-app":{},"f:kubernetes.io/cluster-service":{}}}},"manager":"eno","operation":"Apply","time":"2026-12-30T01:34:24Z"},
    {"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:data":{"f:Corefile":{}}},"manager":"kubectl-edit","operation":"Update","time":"2026-12-30T01:34:26Z"}]},
  "data":{"Corefile":".:53 { log }\n"}}`

// kindEnoShared is the same ConfigMap applied as eno, then kubectl apply --server-side of the same Corefile and a key of its own, so both own data.Corefile, read the same day
const kindEnoShared = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"coredns","namespace":"kube-system","creationTimestamp":"2026-12-30T01:40:12Z",
  "labels":{"app.kubernetes.io/managed-by":"Eno","k8s-app":"kube-dns","kubernetes.io/cluster-service":"true"},
  "managedFields":[
    {"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:data":{"f:Corefile":{}},"f:metadata":{"f:labels":{"f:app.kubernetes.io/managed-by":{},"f:k8s-app":{},"f:kubernetes.io/cluster-service":{}}}},"manager":"eno","operation":"Apply","time":"2026-12-30T01:40:12Z"},
    {"apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:data":{"f:Corefile":{},"f:acme.server":{}}},"manager":"kubectl","operation":"Apply","time":"2026-12-30T01:40:14Z"}]},
  "data":{"Corefile":".:53 {}\n","acme.server":"acme.io:53 { forward . 10.0.0.10 }\n"}}`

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

// check that AKS's kube-system is the cluster's, its add-on manager's kubectl apply set only AKS's own labels, though the add-on manager reconciles it,
// and that a person's label on it that lasted is kept, Reconcile mode puts back only the fields of the add-on's manifest, while a label two seconds old is held back
func TestAKSKubeSystem(t *testing.T) {
	aks := LabelClassifier{Platform: confidentlyOn(platform.AKS)}
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	o := fixture(t, aksKubeSystem)
	if p := process(t, aks, o, now); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || p.GetManager() != "kubernetes" || len(o.Findings) != 0 {
		t.Errorf("AKS's kube-system: %v %q findings %v, want the cluster's with none", p.GetSource(), p.GetManager(), codes(o))
	}
	// a Pod Security label set 30 days ago, the change is kept and only its key is exported, the add-on manager's kubectl entry goes with the platform's
	o = fixture(t, aksKubeSystem, userWrite("kubectl-label", now.Add(-30*24*time.Hour), `{"f:metadata":{"f:labels":{"f:pod-security.kubernetes.io/enforce":{}}}}`))
	if p := process(t, aks, o, now); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || o.Edit == nil || !slices.Equal(o.Edit.Changers, []string{"kubectl-label"}) ||
		!o.PlatformManagers["kubectl-client-side-apply"] || o.PlatformManagers["kubectl-label"] {
		t.Errorf("AKS's kube-system labeled 30 days ago: %v edit %+v platform managers %v, want kubectl-label's change kept alone", p.GetSource(), o.Edit, o.PlatformManagers)
	}
	// the shape read from kind, captured a minute after the label, its held back
	o = fixture(t, kindKubeSystem)
	if p := process(t, aks, o, time.Date(2026, 12, 30, 1, 35, 51, 0, time.UTC)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Contains(codes(o), PlatformEditRecent) {
		t.Errorf("kube-system labeled a minute ago: %v findings %v, want the change held", p.GetSource(), codes(o))
	}
	// and two hours after, its kept
	o = fixture(t, kindKubeSystem)
	if p := process(t, aks, o, time.Date(2026, 12, 30, 3, 34, 51, 0, time.UTC)); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Equal(o.Edit.Changers, []string{"kubectl-label"}) {
		t.Errorf("kube-system labeled two hours ago: %v edit %+v, want kubectl-label's change kept", p.GetSource(), o.Edit)
	}
}

// check that a field someone took from the platform's server-side apply, like the Corefile of AKS's coredns after a kubectl edit, is held back and asked about whatever its age,
// the cluster doesnt say if Eno applies it again, and that a field the platform's apply still shares is put back, while a key of the user's own is kept
func TestEnoEdit(t *testing.T) {
	aks := LabelClassifier{Platform: confidentlyOn(platform.AKS)}
	edited := time.Date(2026, 12, 30, 1, 34, 26, 0, time.UTC)
	for _, after := range []time.Duration{time.Minute, 2 * time.Hour, 30 * 24 * time.Hour} {
		o := fixture(t, kindEnoEdited)
		p := process(t, aks, o, edited.Add(after))
		if p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || p.GetManager() != "aks" || !slices.Equal(codes(o), []string{PlatformEditUnknown}) {
			t.Errorf("coredns Corefile edited %v ago: %v %q findings %v, want AKS's, asked about", after, p.GetSource(), p.GetManager(), codes(o))
		}
	}
	// without the managed-by label naming the Apply entry's manager, eno's apply when the object was created, before the edit, still shows its the platform applying, so its asked about
	o := fixture(t, kindEnoEdited)
	o.SetLabels(map[string]string{"k8s-app": "kube-dns"})
	if p := process(t, aks, o, edited.Add(2*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Equal(codes(o), []string{PlatformEditUnknown}) {
		t.Errorf("coredns without Eno's label: %v findings %v, want AKS's, asked about", p.GetSource(), codes(o))
	}
	// eno's labels-only apply long after the object was created, by someone else, is eno labeling it, not a field taken from eno's apply, so its not asked about
	o = fixture(t, strings.Replace(kindEnoEdited, `"manager":"eno","operation":"Apply","time":"2026-12-30T01:34:24Z"`, `"manager":"eno","operation":"Apply","time":"2026-12-30T01:34:25Z"`, 1))
	o.SetLabels(map[string]string{"k8s-app": "kube-dns"})
	o.SetCreationTimestamp(metav1.NewTime(edited.Add(-time.Hour)))
	if process(t, aks, o, edited.Add(2*time.Hour)); slices.Contains(codes(o), PlatformEditUnknown) {
		t.Errorf("coredns eno labeled an hour after it was created: findings %v, want no ask", codes(o))
	}
	// eno's apply still owns the Corefile, so a writer with no time, which keeps the writes from telling a creator, isnt asked about as a field taken from eno
	o = fixture(t, strings.Replace(kindEnoShared, `"manager":"kubectl","operation":"Apply","time":"2026-12-30T01:40:14Z"`, `"manager":"kubectl","operation":"Apply"`, 1))
	if process(t, aks, o, edited.Add(2*time.Hour)); slices.Contains(codes(o), PlatformEditUnknown) {
		t.Errorf("coredns eno still applies, with an untimed writer: findings %v, want no ask", codes(o))
	}
	// kubectl's apply shares the Corefile with eno and owns a key of its own, so its change is kept
	shared := time.Date(2026, 12, 30, 1, 40, 14, 0, time.UTC)
	o = fixture(t, kindEnoShared)
	if p := process(t, aks, o, shared.Add(2*time.Hour)); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Contains(codes(o), "PLATFORM_OBJECT_CHANGED") {
		t.Errorf("coredns with kubectl's key: %v findings %v, want the change kept", p.GetSource(), codes(o))
	}
	// with only the Corefile, the same value as eno's, eno's next apply keeps it its own, so its no change and theres no finding
	o = fixture(t, strings.Replace(kindEnoShared, `"f:data":{"f:Corefile":{},"f:acme.server":{}}`, `"f:data":{"f:Corefile":{}}`, 1))
	if p := process(t, aks, o, shared.Add(2*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("coredns with kubectl's shared Corefile: %v findings %v, want AKS's with none", p.GetSource(), codes(o))
	}
}

// check that ages are measured to the earlier of the API server's clock and the capture's, so either one ahead doesnt make a minute-old change look lasting,
// that a live capture with no server time holds every change back, that a write time in the future moves nothing, and that a directory of manifests uses the capture's clock
func TestServerClock(t *testing.T) {
	kubeadm := LabelClassifier{Platform: confidentlyOn(platform.Kubeadm)}
	kubeProxy := func(mf ...metav1.ManagedFieldsEntry) *resource.Object {
		return obj("v1", "ConfigMap", "kube-system", "kube-proxy", nil, append([]metav1.ManagedFieldsEntry{at("kubeadm", 0, cmDataFields), at("acme-cron", 10*time.Minute, cmConfFields)}, mf...)...)
	}
	right := created.Add(11 * time.Minute)
	for _, tc := range []struct {
		name            string
		server, capture time.Time
	}{
		{"capture clock 2h ahead", right, right.Add(2 * time.Hour)},
		{"server clock 2h ahead", right.Add(2 * time.Hour), right},
		{"no server time", time.Time{}, right.Add(5 * time.Hour)},
	} {
		o := kubeProxy()
		if p := processAt(t, kubeadm, o, tc.server, tc.capture); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Contains(codes(o), PlatformEditRecent) {
			t.Errorf("%s: %v findings %v, want the change held", tc.name, p.GetSource(), codes(o))
		}
	}
	// a writer that set its time to 2099 makes only its own change look new
	o := kubeProxy(userWrite("acme-future", time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), `{"f:data":{"f:kubeconfig.conf":{}}}`))
	o.SetLabels(nil)
	if p := processAt(t, kubeadm, o, created.Add(3*time.Hour), created.Add(3*time.Hour)); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || o.Edit == nil ||
		!slices.Equal(o.Edit.Changers, []string{"acme-cron"}) {
		t.Errorf("a write dated 2099: %v edit %+v, want acme-cron's change kept and acme-future's held", p.GetSource(), o.Edit)
	}
	// a directory of manifests, read 3h after the change, keeps it by the capture's clock
	o = kubeProxy()
	if p := processDir(t, kubeadm, o, created.Add(3*time.Hour)); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || slices.Contains(codes(o), PlatformEditRecent) {
		t.Errorf("directory read 3h later: %v findings %v, want the change kept", p.GetSource(), codes(o))
	}
	for _, tc := range []struct {
		server, capture, want time.Time
		live                  bool
	}{
		{right, right.Add(time.Hour), right, true},
		{right.Add(time.Hour), right, right, true},
		{time.Time{}, right, time.Time{}, true},
		{time.Time{}, right, right, false},
	} {
		if got := captureNow(tc.server, tc.live, tc.capture); !got.Equal(tc.want) {
			t.Errorf("captureNow(%v, %v, %v) = %v, want %v", tc.server, tc.live, tc.capture, got, tc.want)
		}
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

// check that an object exported whole, which cant be split by writer, isnt held back by a recent change when another lasted, like aws-auth with eksctl's mapRoles change 5 hours old and acme-sync's mapUsers change 10 minutes old,
// its exported whole, with the newer change too, and the finding names every writer and says so
func TestUnsplitEditWithRecent(t *testing.T) {
	eks := LabelClassifier{Platform: confidentlyOn(platform.EKS)}
	o := obj("v1", "ConfigMap", "kube-system", "aws-auth", nil, at(eksJavaClient, 0, `{"f:data":{".":{},"f:mapRoles":{}}}`),
		at("eksctl", time.Hour, `{"f:data":{"f:mapRoles":{}}}`), at("acme-sync", 5*time.Hour+50*time.Minute, `{"f:data":{"f:mapUsers":{}}}`))
	p := process(t, eks, o, created.Add(6*time.Hour))
	if p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || o.PlatformManagers != nil {
		t.Fatalf("aws-auth: %v platform managers %v, want it exported whole", p.GetSource(), o.PlatformManagers)
	}
	var recent *snapshotv1alpha1.Finding
	for _, f := range o.Findings {
		if f.GetCode() == PlatformEditRecent {
			recent = f
		}
	}
	if recent == nil || !slices.Equal(recent.GetNames(), []string{"eksctl", "acme-sync"}) || !strings.Contains(recent.GetMessage(), "exported whole") {
		t.Errorf("aws-auth recent finding %v, want one naming eksctl and acme-sync, exported whole", recent)
	}
}

// check that a cert injector's write of only a CA bundle doesnt stop the writers rule claiming an EKS object, its no writer of the object
func TestCAInjectorNotAWriter(t *testing.T) {
	eks := LabelClassifier{Platform: confidentlyOn(platform.EKS)}
	o := obj("admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration", "", "acme-hook", nil,
		at("eks", 0, `{"f:webhooks":{"k:{\"name\":\"x\"}":{".":{},"f:name":{},"f:clientConfig":{"f:service":{}}}}}`),
		at("cainjector", time.Minute, `{"f:webhooks":{"k:{\"name\":\"x\"}":{"f:clientConfig":{"f:caBundle":{}}}}}`))
	if p := process(t, eks, o, created.Add(3*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || p.GetManager() != "eks" {
		t.Errorf("EKS webhook with an injected bundle: %v %q, want EKS's", p.GetSource(), p.GetManager())
	}
}

// check that an EnsureExists add-on whose write times dont tell who created it, two writers in its first second, is exported whole, never split by a guessed creator
func TestEnsureExistsUntimedCreator(t *testing.T) {
	aks := LabelClassifier{Platform: confidentlyOn(platform.AKS)}
	o := obj("v1", "ConfigMap", "kube-system", "coredns-custom", map[string]string{addonModeLabel: "EnsureExists"},
		at("kubectl-create", 0, cmDataFields), at("acme-seed", 0, `{"f:data":{"f:acme.override":{}}}`), at("kubectl-edit", 2*time.Hour, cmConfFields))
	if p := process(t, aks, o, created.Add(5*time.Hour)); p.GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || o.PlatformManagers != nil {
		t.Errorf("coredns-custom with no timed creator: %v platform managers %v, want it exported whole", p.GetSource(), o.PlatformManagers)
	}
}

// check that a writer setting AKS's own labels after the creator isnt taken as a change, on an object AKS's label claims, but its content written later cant be told from the platform's,
// so its asked about and stays AKS's, while one setting only the labels is the platform's with no finding
func TestMarkerWriterAfterCreator(t *testing.T) {
	aks := LabelClassifier{Platform: confidentlyOn(platform.AKS)}
	o := obj("storage.k8s.io/v1", "StorageClass", "", "managed-csi", map[string]string{aksManagedByLabel: "aks"},
		at("kubectl-create", 0, `{"f:provisioner":{},"f:parameters":{}}`),
		at("kubectl-client-side-apply", 79*time.Second, `{"f:metadata":{"f:labels":{"f:kubernetes.azure.com/managedby":{}}},"f:reclaimPolicy":{}}`))
	if p := process(t, aks, o, created.Add(3*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || !slices.Equal(codes(o), []string{PlatformEditUnknown}) {
		t.Errorf("managed-csi with a later write setting AKS's labels: %v findings %v, want AKS's, asked about", p.GetSource(), codes(o))
	}
	o = obj("storage.k8s.io/v1", "StorageClass", "", "managed-csi", map[string]string{aksManagedByLabel: "aks"},
		at("kubectl-create", 0, `{"f:provisioner":{},"f:parameters":{}}`),
		at("kubectl-client-side-apply", 79*time.Second, `{"f:metadata":{"f:labels":{"f:kubernetes.azure.com/managedby":{}}}}`))
	if p := process(t, aks, o, created.Add(3*time.Hour)); p.GetSource() != snapshotv1alpha1.Source_SOURCE_PLATFORM || len(o.Findings) != 0 {
		t.Errorf("managed-csi with AKS's own labeling write: %v findings %v, want AKS's with none", p.GetSource(), codes(o))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
