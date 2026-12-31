// tests the decisions for cloud-resource objects and policy kinds, the equivalents written for buckets, and writing a translation that stopped for decisions

package translate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// ackBucket is an ACK Bucket with versioning on and public access blocked, and a setting no other cloud reads the same way
const ackBucket = `
apiVersion: s3.services.k8s.aws/v1alpha1
kind: Bucket
metadata: {name: acme-orders, namespace: shop}
spec:
  name: acme-orders.prod
  versioning: {status: Enabled}
  publicAccessBlock: {blockPublicACLs: true, blockPublicPolicy: true, ignorePublicACLs: true, restrictPublicBuckets: true}
  tagging: {tagSet: [{key: team, value: orders}]}`

// check that a held-back cloud-resource object stops the translation with keep-source, equivalent and leave-out, and gets no patch
func TestHeldCloudResourceDecision(t *testing.T) {
	src := Source{Held: []*unstructured.Unstructured{u(t, ackBucket)}}
	// invoking Translate from EKS to GKE with the Bucket held back, its defined in translate.go
	r, err := Translate(nil, platform.EKS, platform.GKE, load(t), nil, src)
	if err != nil {
		t.Fatal(err)
	}
	// invoking Undecided for the decisions left to make, its defined in translate.go
	und := r.Undecided()
	// checking if the one decision is the Bucket's, offering all three choices
	if len(und) != 1 || und[0].Feature != "cloud-resource/Bucket/shop/acme-orders" || !slices.Equal(und[0].Options, []string{KeepSource, Equivalent, LeaveOut}) {
		t.Fatalf("decision %+v", r.Decisions)
	}
	// checking if the decision says its a real AWS resource through ACK
	if !strings.Contains(und[0].What, "real AWS resource through AWS Controllers for Kubernetes (ACK)") {
		t.Errorf("what: %s", und[0].What)
	}
	// checking if anything was patched, a held-back object isnt in the generic set
	if len(r.Patches) != 0 {
		t.Errorf("a held-back object isn't in the generic set, nothing to patch: %+v", r.Patches)
	}
	// keep-source writes no object, and RESTORE.md says to set the retain setting before deleting the source's object
	r, _ = Translate(nil, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "cloud-resource/Bucket/shop/acme-orders", Choose: KeepSource}}, src)
	// checking if the decision is taken, no equivalent was written and the Bucket is listed
	if len(r.Undecided()) != 0 || len(r.Added) != 0 || len(r.CloudResources) != 1 {
		t.Fatalf("keep-source %+v", r)
	}
	// invoking restore and checking if RESTORE.md says to retain the bucket, its defined in restore.go
	if doc := restore(r, RestoreInfo{Cluster: "prod"}); !strings.Contains(doc, "services.k8s.aws/deletion-policy: retain") {
		t.Errorf("RESTORE.md doesn't say to retain the bucket:\n%s", doc)
	}
}

// check that ACK's AdoptedResource asks no decision from EKS to GKE and gets no cloud resource row, held back or in the generic set, the Bucket it made asks its own
func TestAdoptedResourceNoDecision(t *testing.T) {
	adopted := u(t, `
apiVersion: services.k8s.aws/v1alpha1
kind: AdoptedResource
metadata: {name: adopt-old-logs, namespace: shop}
spec:
  aws: {nameOrID: acme-shop-old-logs}
  kubernetes: {group: s3.services.k8s.aws, kind: Bucket, metadata: {name: acme-shop-old-logs, namespace: shop}}`)
	// invoking Translate from EKS to GKE with it held back, its defined in translate.go
	r, err := Translate(nil, platform.EKS, platform.GKE, load(t), nil, Source{Held: []*unstructured.Unstructured{adopted}})
	if err != nil {
		t.Fatal(err)
	}
	// checking if it asked nothing, listed nothing and patched nothing
	if len(r.Decisions) != 0 || len(r.CloudResources) != 0 || len(r.Patches) != 0 {
		t.Errorf("held back: decisions %+v, cloud resources %+v, patches %+v", r.Decisions, r.CloudResources, r.Patches)
	}
	// translating it from the generic set, of an older export, beside the Bucket it made
	r, _ = Translate([]*unstructured.Unstructured{adopted, u(t, ackBucket)}, platform.EKS, platform.GKE, load(t), nil, Source{})
	// checking if the only decision is the Bucket's
	if len(r.Decisions) != 1 || r.Decisions[0].Feature != "cloud-resource/Bucket/shop/acme-orders" {
		t.Errorf("decisions %+v", r.Decisions)
	}
	// checking if its left out, saying why, with no cloud resource row
	p := patchFor(r, "AdoptedResource", "adopt-old-logs")
	if p == nil || !p.Delete || len(p.Why) == 0 || !strings.Contains(p.Why[0], "isn't applied to another cluster") {
		t.Errorf("patch %+v", p)
	}
	if slices.ContainsFunc(r.CloudResources, func(c CloudResource) bool { return strings.HasPrefix(c.Ref, "AdoptedResource") }) {
		t.Errorf("cloud resources %+v", r.CloudResources)
	}
}

// check that equivalent writes the target's bucket, carrying the name, versioning and public access, and lists what to fill in and set by hand
func TestBucketEquivalents(t *testing.T) {
	src := Source{Held: []*unstructured.Unstructured{u(t, ackBucket)}}
	eq := []Decision{{Feature: "cloud-resource/Bucket/shop/acme-orders", Choose: Equivalent}}

	r, err := Translate(nil, platform.EKS, platform.GKE, load(t), eq, src)
	// checking if the translation failed or wrote other than one equivalent
	if err != nil || len(r.Added) != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	sb := r.Added[0]
	spec := sb.Object["spec"].(map[string]any)
	// checking if the StorageBucket carries the name, public access, versioning and a location placeholder
	if sb.GetKind() != "StorageBucket" || sb.GetNamespace() != "shop" || spec["resourceID"] != "acme-orders.prod" ||
		spec["publicAccessPrevention"] != "enforced" || spec["versioning"].(map[string]any)["enabled"] != true || spec["location"] != locationPlaceholder {
		t.Errorf("StorageBucket %+v", sb.Object)
	}
	notes := strings.Join(r.Notes, "\n")
	// checking if the notes say to set the location and what didnt carry over
	if !strings.Contains(notes, "set location") || !strings.Contains(notes, "set by hand what didn't carry over: tagging") {
		t.Errorf("notes %s", notes)
	}

	// on AKS a bucket is a container in a storage account, with names Azure allows
	r, _ = Translate(nil, platform.EKS, platform.AKS, load(t), eq, src)
	var kinds []string
	// listing each object written as kind/name
	for _, a := range r.Added {
		kinds = append(kinds, a.GetKind()+"/"+a.GetName())
	}
	// checking if a storage account, its blob service and the container were written, with names Azure allows
	if !slices.Equal(kinds, []string{"StorageAccount/acmeordersprod", "StorageAccountsBlobService/acmeordersprod-blob", "StorageAccountsBlobServicesContainer/acme-orders"}) {
		t.Errorf("AKS %v", kinds)
	}
	// checking if the container has the bucket's name, made valid, and no public access
	if c := r.Added[2].Object["spec"].(map[string]any); c["azureName"] != "acme-orders-prod" || c["publicAccess"] != "None" {
		t.Errorf("container %+v", c)
	}

	// a Config Connector bucket going to EKS becomes an ACK Bucket
	gcs := u(t, `
apiVersion: storage.cnrm.cloud.google.com/v1beta1
kind: StorageBucket
metadata: {name: acme-media, namespace: shop}
spec: {location: US, versioning: {enabled: false}, publicAccessPrevention: inherited}`)
	r, _ = Translate(nil, platform.GKE, platform.EKS, load(t), []Decision{{Feature: "cloud-resource/StorageBucket/shop/acme-media", Choose: Equivalent}}, Source{Held: []*unstructured.Unstructured{gcs}})
	// checking if one ACK Bucket was written
	if len(r.Added) != 1 || r.Added[0].GetKind() != "Bucket" {
		t.Fatalf("EKS %+v", r.Added)
	}
	// checking if it carries the name and has versioning suspended, with no public access block
	if spec := r.Added[0].Object["spec"].(map[string]any); spec["name"] != "acme-media" || spec["publicAccessBlock"] != nil || spec["versioning"].(map[string]any)["status"] != "Suspended" {
		t.Errorf("ACK Bucket %+v", spec)
	}

	// a kind with no equivalent SetDrift knows offers only keep-source and leave-out, and equivalent is refused
	table := u(t, `
apiVersion: dynamodb.services.k8s.aws/v1alpha1
kind: Table
metadata: {name: orders, namespace: shop}`)
	r, _ = Translate(nil, platform.EKS, platform.GKE, load(t), nil, Source{Held: []*unstructured.Unstructured{table}})
	// checking if the Table offers only keep-source and leave-out
	if !slices.Equal(r.Decisions[0].Options, []string{KeepSource, LeaveOut}) {
		t.Errorf("table options %v", r.Decisions[0].Options)
	}
	// checking if equivalent is taken for the Table
	if _, err := Translate(nil, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "cloud-resource/Table/shop/orders", Choose: Equivalent}}, Source{Held: []*unstructured.Unstructured{table}}); err == nil || !strings.Contains(err.Error(), "isn't an option here") {
		t.Errorf("equivalent for a Table: %v", err)
	}
}

// check that the target's own operator runs there, so its objects need no decision, and the export's RESTORE.md moves them
func TestTargetsOwnOperator(t *testing.T) {
	gcs := u(t, `
apiVersion: storage.cnrm.cloud.google.com/v1beta1
kind: StorageBucket
metadata: {name: acme-media, namespace: shop}`)
	r, err := Translate(nil, platform.EKS, platform.GKE, load(t), nil, Source{Held: []*unstructured.Unstructured{gcs}})
	// checking if the bucket got no decision and is listed with no choice
	if err != nil || len(r.Decisions) != 0 || len(r.CloudResources) != 1 || r.CloudResources[0].Choice != "" {
		t.Fatalf("%v %+v", err, r)
	}
	// checking if RESTORE.md points to the export's Cloud resources section
	if doc := restore(r, RestoreInfo{}); !strings.Contains(doc, `"Cloud resources" section of RESTORE.md`) {
		t.Errorf("RESTORE.md:\n%s", doc)
	}
}

// check that the overlay lists the equivalents, and a later run without them removes their files
func TestWriteEquivalents(t *testing.T) {
	root := t.TempDir()
	src := Source{Held: []*unstructured.Unstructured{u(t, ackBucket)}}
	r, _ := Translate(nil, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "cloud-resource/Bucket/shop/acme-orders", Choose: Equivalent}}, src)
	// invoking Write to write the translation, its defined in write.go
	if err := Write(root, r, []string{"namespaces/shop"}, "v0.3.0", RestoreInfo{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "translations", "te2g")
	k, _ := os.ReadFile(filepath.Join(dir, "kustomization.yaml"))
	// checking if the kustomization lists the equivalent
	if !strings.Contains(string(k), "equivalents/shop-storagebucket-acme-orders.yaml") {
		t.Errorf("kustomization doesn't list the equivalent:\n%s", k)
	}
	// checking if the equivalent's file was written
	if _, err := os.Stat(filepath.Join(dir, "equivalents", "shop-storagebucket-acme-orders.yaml")); err != nil {
		t.Error(err)
	}
	// translating again, with the Bucket left out
	r, _ = Translate(nil, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "cloud-resource/Bucket/shop/acme-orders", Choose: LeaveOut}}, src)
	if err := Write(root, r, []string{"namespaces/shop"}, "v0.3.0", RestoreInfo{}); err != nil {
		t.Fatal(err)
	}
	// checking if the equivalents directory is gone
	if _, err := os.Stat(filepath.Join(dir, "equivalents")); !os.IsNotExist(err) {
		t.Errorf("equivalents/ should be gone after leave-out: %v", err)
	}
}

// check that an export whose source enforced NetworkPolicies gets a decision, require by default, a source without enforcement none, and an unknown source a note
func TestNetworkPolicyDecision(t *testing.T) {
	np := u(t, `
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: deny-all, namespace: shop}
spec: {podSelector: {}}`)
	objs := []*unstructured.Unstructured{np}
	r, err := Translate(objs, platform.GKE, platform.EKS, load(t), nil, Source{NetworkPolicy: "GKE Dataplane V2"})
	// checking if theres one NetworkPolicy decision, require by default and taken
	if err != nil || len(r.Decisions) != 1 || r.Decisions[0].Feature != NetworkPolicyFeature || r.Decisions[0].Default != Require || len(r.Undecided()) != 0 {
		t.Fatalf("%v %+v", err, r.Decisions)
	}
	// invoking NetworkPolicyChoice and checking if require is in force and RESTORE.md has the step to turn enforcement on, its defined in translate.go
	if NetworkPolicyChoice(r.Decisions) != Require || !strings.Contains(restore(r, RestoreInfo{}), "Turn on network policy enforcement") {
		t.Error("require, and the RESTORE.md step")
	}
	// translating again with accept-unenforced chosen
	r, _ = Translate(objs, platform.GKE, platform.EKS, load(t), []Decision{{Feature: NetworkPolicyFeature, Choose: AcceptUnenforced}}, Source{NetworkPolicy: "GKE Dataplane V2"})
	// checking if accept-unenforced is in force and RESTORE.md says so
	if NetworkPolicyChoice(r.Decisions) != AcceptUnenforced || !strings.Contains(restore(r, RestoreInfo{}), "accepts them unenforced") {
		t.Error("accept-unenforced")
	}
	// checking if a source that didnt enforce them gets a decision
	r, _ = Translate(objs, platform.GKE, platform.EKS, load(t), nil, Source{NetworkPolicy: "none"})
	if len(r.Decisions) != 0 {
		t.Errorf("a source that didn't enforce: %+v", r.Decisions)
	}
	// translating from a source whose enforcement is unknown
	r, _ = Translate(objs, platform.GKE, platform.EKS, load(t), nil, Source{})
	// checking if it gets no decision but a note
	if len(r.Decisions) != 0 || !strings.Contains(strings.Join(r.Notes, " "), "doesn't record whether the source enforced its 1 NetworkPolicy") {
		t.Errorf("unknown source: %+v %v", r.Decisions, r.Notes)
	}
	// require and accept-unenforced are valid choices in the file, keep-source isnt one for this entry
	if _, err := Translate(objs, platform.GKE, platform.EKS, load(t), []Decision{{Feature: NetworkPolicyFeature, Choose: KeepSource}}, Source{NetworkPolicy: "Calico"}); err == nil {
		t.Error("keep-source for NetworkPolicies should be refused")
	}
	// writing a decisions file by hand and reading it back
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, DecisionsFile), []byte("- feature: "+NetworkPolicyFeature+"\n  choose: accept-unenforced\n"), 0o600)
	// invoking ReadDecisions and checking if accept-unenforced is read, its defined in write.go
	if ds, err := ReadDecisions(dir); err != nil || NetworkPolicyChoice(ds) != AcceptUnenforced {
		t.Errorf("%v %+v", err, ds)
	}
}

// check that another policy kind the source enforced gets a decision of its own, require by default, and leave-out takes its objects out
func TestPolicyKindDecision(t *testing.T) {
	cnp := u(t, `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: allow-dns, namespace: shop}
spec: {endpointSelector: {}}`)
	gnp := u(t, `
apiVersion: crd.projectcalico.org/v1
kind: GlobalNetworkPolicy
metadata: {name: deny-metadata}
spec: {selector: all()}`)
	antrea := u(t, `
apiVersion: crd.antrea.io/v1beta1
kind: ClusterNetworkPolicy
metadata: {name: isolate}
spec: {}`)
	// a Cilium kind, a Calico kind and an Antrea kind the table doesnt know
	objs := []*unstructured.Unstructured{cnp, gnp, antrea}
	key := "CiliumNetworkPolicy.cilium.io"
	// translating from AKS with Cilium to EKS
	r, err := Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{NetworkPolicy: "Cilium"})
	// checking if theres one decision, for the Cilium kind, require by default
	if err != nil || len(r.Decisions) != 1 || r.Decisions[0].Feature != NetworkPolicyFeature+"/"+key || r.Decisions[0].Default != Require {
		t.Fatalf("%v %+v", err, r.Decisions)
	}
	// invoking PolicyKindChoice and checking if require is in force, the kind is listed and RESTORE.md has the engines step, its defined in translate.go
	if PolicyKindChoice(r.Decisions, key) != Require || len(r.PolicyKinds) != 1 || !strings.Contains(restore(r, RestoreInfo{}), "Run the engines your other network policies need") {
		t.Errorf("require, and the RESTORE.md step: %+v", r.PolicyKinds)
	}
	notes := strings.Join(r.Notes, " ")
	// the Calico policy had no effect on a Cilium source, and Antrea's kind isnt in the table, both are said
	// checking if both notes are there
	if !strings.Contains(notes, "GlobalNetworkPolicy.crd.projectcalico.org objects weren't enforced on the source") || !strings.Contains(notes, "1 ClusterNetworkPolicy.crd.antrea.io: SetDrift doesn't know") {
		t.Errorf("notes: %v", r.Notes)
	}
	// Cilium's kinds required on AKS have the create command turn Cilium on
	// invoking needsCilium and checking if the create command turns Cilium on, its defined in infra.go
	if !r.needsCilium() {
		t.Error("needsCilium")
	}
	// translating again with the Cilium kind left out
	r, _ = Translate(objs, platform.AKS, platform.EKS, load(t), []Decision{{Feature: NetworkPolicyFeature + "/" + key, Choose: LeaveOut}}, Source{NetworkPolicy: "Cilium"})
	// checking if its objects are deleted, Cilium is no longer needed and RESTORE.md has no engines step
	if len(r.Patches) != 1 || !r.Patches[0].Delete || r.Patches[0].Kind != "CiliumNetworkPolicy" || r.needsCilium() || strings.Contains(restore(r, RestoreInfo{}), "Run the engines") {
		t.Errorf("leave-out: %+v", r.Patches)
	}
	// translating from a source whose engine is unknown
	r, _ = Translate(objs, platform.AKS, platform.EKS, load(t), nil, Source{})
	// checking if it gets no decision but a note naming the engine
	if len(r.Decisions) != 0 || !strings.Contains(strings.Join(r.Notes, " "), "only do anything where Cilium runs") {
		t.Errorf("unknown source: %+v %v", r.Decisions, r.Notes)
	}
}

// check that SIG Network's ClusterNetworkPolicy gets a decision naming every engine that enforces it, and doesnt turn on AKS's Cilium, which is too old to enforce it
func TestClusterNetworkPolicyDecision(t *testing.T) {
	cnp := u(t, `
apiVersion: policy.networking.k8s.io/v1alpha2
kind: ClusterNetworkPolicy
metadata: {name: isolate-shop}
spec: {tier: Admin, priority: 10, subject: {namespaces: {}}}`)
	key := "ClusterNetworkPolicy.policy.networking.k8s.io"
	// translating from EKS with Calico to AKS
	r, err := Translate([]*unstructured.Unstructured{cnp}, platform.EKS, platform.AKS, load(t), nil, Source{NetworkPolicy: "Calico"})
	// checking if theres one decision, for the kind, require by default
	if err != nil || len(r.Decisions) != 1 || r.Decisions[0].Feature != NetworkPolicyFeature+"/"+key || r.Decisions[0].Default != Require {
		t.Fatalf("%v %+v", err, r.Decisions)
	}
	// checking if the kind names its engines and the create command doesnt turn on Cilium for it
	if len(r.PolicyKinds) != 1 || r.PolicyKinds[0].Engines != "Calico 3.32.0 or later, Cilium 1.20.0 or later with enable-k8s-cluster-network-policy turned on, GKE Dataplane V2 on GKE 1.36.0-gke.4447000 or later, or Antrea 2.7.0 or later with featureGates.ClusterNetworkPolicy turned on" || r.needsCilium() {
		t.Errorf("%+v needsCilium %v", r.PolicyKinds, r.needsCilium())
	}
	// translating from GKE with Dataplane V2, which enforces it too
	r, _ = Translate([]*unstructured.Unstructured{cnp}, platform.GKE, platform.EKS, load(t), nil, Source{NetworkPolicy: "GKE Dataplane V2"})
	// checking if its a decision and not a note that the source didnt enforce it
	if len(r.Decisions) != 1 || strings.Contains(strings.Join(r.Notes, " "), "weren't enforced on the source") {
		t.Errorf("from Dataplane V2: %+v %v", r.Decisions, r.Notes)
	}
}

// check that AdminNetworkPolicy objects from a Calico that stopped enforcing them get a note and no decision, and from one that did, a decision with the same fingerprint as before versions were recorded
func TestAdminNetworkPolicySourceVersion(t *testing.T) {
	anp := u(t, `
apiVersion: policy.networking.k8s.io/v1alpha1
kind: AdminNetworkPolicy
metadata: {name: isolate-shop}
spec: {priority: 10, subject: {namespaces: {}}}`)
	// translating from EKS with Calico v3.32.1, which dropped the kind
	r, err := Translate([]*unstructured.Unstructured{anp}, platform.EKS, platform.AKS, load(t), nil, Source{NetworkPolicy: "Calico", NetworkPolicyVersions: map[string]string{"Calico": "v3.32.1"}})
	want := "the source ran Calico v3.32.1, which stopped enforcing AdminNetworkPolicy in v3.32.0, so its 1 AdminNetworkPolicy.policy.networking.k8s.io objects weren't enforced on the source. They're copied as they are"
	if err != nil || len(r.Decisions) != 0 || !slices.Contains(r.Notes, want) {
		t.Errorf("from 3.32.1: %v %+v %q", err, r.Decisions, r.Notes)
	}
	// translating from Calico v3.31.4, which enforced it, and from an export without versions
	r, _ = Translate([]*unstructured.Unstructured{anp}, platform.EKS, platform.AKS, load(t), nil, Source{NetworkPolicy: "Calico", NetworkPolicyVersions: map[string]string{"Calico": "v3.31.4"}})
	old, _ := Translate([]*unstructured.Unstructured{anp}, platform.EKS, platform.AKS, load(t), nil, Source{NetworkPolicy: "Calico"})
	if len(r.Decisions) != 1 || len(old.Decisions) != 1 || r.Decisions[0].Basis != old.Decisions[0].Basis {
		t.Fatalf("from 3.31.4: %+v, without versions: %+v", r.Decisions, old.Decisions)
	}
	// checking if the decision names the versions that enforce it
	if !strings.Contains(r.Decisions[0].What, "Calico 3.29.0 or later and before 3.32.0") {
		t.Errorf("decision: %s", r.Decisions[0].What)
	}
}

// check that ClusterNetworkPolicy objects from a Cilium with its switch off get a note and no decision
func TestClusterNetworkPolicyCiliumSwitchOff(t *testing.T) {
	cnp := u(t, `
apiVersion: policy.networking.k8s.io/v1alpha2
kind: ClusterNetworkPolicy
metadata: {name: isolate-shop}
spec: {tier: Admin, priority: 10, subject: {namespaces: {}}}`)
	src := Source{NetworkPolicy: "Cilium", NetworkPolicyVersions: map[string]string{"Cilium": "v1.20.0"}, NetworkPolicySettings: map[string]map[string]string{"Cilium": {}}}
	r, err := Translate([]*unstructured.Unstructured{cnp}, platform.EKS, platform.GKE, load(t), nil, src)
	if err != nil || len(r.Decisions) != 0 || !strings.Contains(strings.Join(r.Notes, " "), "the source ran Cilium v1.20.0 with enable-k8s-cluster-network-policy turned off") {
		t.Errorf("%v %+v %q", err, r.Decisions, r.Notes)
	}
}

// check that a translation that stopped for decisions left only the decisions file, and the next run writes over it
// check that a directory translate didnt write is still refused
func TestWriteAfterStopping(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "translations", "te2g")
	r, _ := Translate(nil, platform.EKS, platform.GKE, load(t), nil, Source{})
	// invoking WriteDecisions to leave only the decisions file, as a stopped translation does, its defined in write.go
	if err := WriteDecisions(dir, nil, nil); err != nil {
		t.Fatal(err)
	}
	// invoking Write and checking if it writes over the stopped translation, its defined in write.go
	if err := Write(root, r, nil, "v0.3.0", RestoreInfo{}); err != nil {
		t.Errorf("after stopping: %v", err)
	}
	// a directory with a kustomization translate didnt write
	other := t.TempDir()
	odir := filepath.Join(other, "translations", "te2g")
	_ = os.MkdirAll(odir, 0o750)
	_ = os.WriteFile(filepath.Join(odir, "kustomization.yaml"), []byte("resources: []\n"), 0o600)
	// checking if Write refuses it
	if err := Write(other, r, nil, "v0.3.0", RestoreInfo{}); err == nil || !strings.Contains(err.Error(), "wasn't written by setdrift translate") {
		t.Errorf("someone else's directory: %v", err)
	}
}

// check that EKS's VPC CNI settings are left out for another platform, and kept for EKS
func TestVPCCNISettingsLeftOut(t *testing.T) {
	cm := u(t, `
apiVersion: v1
kind: ConfigMap
metadata: {name: amazon-vpc-cni, namespace: kube-system}
data: {enable-network-policy-controller: "true"}`)
	r, _ := Translate([]*unstructured.Unstructured{cm}, platform.EKS, platform.GKE, load(t), nil, Source{})
	// checking if the ConfigMap is deleted for GKE
	if p := patchFor(r, "ConfigMap", "amazon-vpc-cni"); p == nil || !p.Delete {
		t.Errorf("for GKE: %+v", r.Patches)
	}
	// checking if RESTORE.md lists it with why
	if doc := restore(r, RestoreInfo{}); !strings.Contains(doc, "| ConfigMap kube-system/amazon-vpc-cni | EKS's VPC CNI settings, which no GKE component reads") {
		t.Errorf("RESTORE.md row:\n%s", doc)
	}
	r, _ = Translate([]*unstructured.Unstructured{cm}, platform.AKS, platform.EKS, load(t), nil, Source{})
	// checking if the ConfigMap is patched for EKS
	if patchFor(r, "ConfigMap", "amazon-vpc-cni") != nil {
		t.Errorf("for EKS it stays: %+v", r.Patches)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
