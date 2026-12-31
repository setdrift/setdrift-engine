// tests the translation of single objects between platforms, the decisions it asks for, and the helpers the other tests share

package translate

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"sigs.k8s.io/yaml"
)

// u takes a YAML document and builds an object from it, for the tests
func u(t *testing.T, doc string) *unstructured.Unstructured {
	t.Helper()
	o := &unstructured.Unstructured{}
	// checking if the document parses as YAML
	if err := yaml.Unmarshal([]byte(doc), &o.Object); err != nil {
		t.Fatal(err)
	}
	return o
}

// shared is the capability map read once for every test of the package, so a test that only reads it doesnt pay for reading it again
// reading it takes about 2ms, and 40ms under -race, which thousands of table cases each paid before
var shared = sync.OnceValues(capability.Load)

// load gives back the capability map the translation runs on, shared by the package's tests, failing the test when it cant be read
// a test that changes the map takes its own from own instead, TestMain fails the run if the shared one was changed
func load(t *testing.T) *capability.Map {
	t.Helper()
	m, err := shared()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// own gives back a copy of the shared capability map for a test that changes it, without reading it again
func own(t *testing.T) *capability.Map {
	// invoking gtDeepCopy for a copy whose every map, slice and pointer is new, its defined in groundtruth_reads_test.go
	t.Helper()
	out := &capability.Map{}
	gtDeepCopy(reflect.ValueOf(out).Elem(), reflect.ValueOf(load(t)).Elem())
	return out
}

// TestMain runs the tests, then checks the shared map is still the one built into the binary, so a test that changed it fails the run
func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 {
		if err := sharedUnchanged(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}
	os.Exit(code)
}

// sharedUnchanged gives back an error when a test changed the shared capability map, nil when it wasnt changed or wasnt read
func sharedUnchanged() error {
	got, err := shared()
	if err != nil {
		return nil
	}
	want, err := capability.Load()
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("a test changed the shared capability map, a test that changes it takes its own from own(t)")
	}
	return nil
}

// patchFor takes a result, a kind and a name and gives back the patch for that object, or nil when it has none
func patchFor(r *Result, kind, name string) *Patch {
	// going through the patches for the one with this kind and name
	for i := range r.Patches {
		if r.Patches[i].Kind == kind && r.Patches[i].Name == name {
			return &r.Patches[i]
		}
	}
	return nil
}

// opAt takes a patch and a JSON pointer path and gives back the op at that path, or nil when it has none
func opAt(p *Patch, path string) *Op {
	// going through the ops for the one at this path
	for i := range p.Ops {
		if p.Ops[i].Path == path {
			return &p.Ops[i]
		}
	}
	return nil
}

// check that an EKS default gp3 class becomes GKE's pd-csi class of type dynamic, and stops being the default
func TestStorageClassToGKEIsDynamicAndNotDefault(t *testing.T) {
	// invoking Translate from EKS to GKE on a default gp3 class, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: gp3
  annotations:
    storageclass.kubernetes.io/is-default-class: "true"
provisioner: ebs.csi.eks.amazonaws.com
parameters:
  type: gp3`)}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "gp3")
	// checking if the class got a patch
	if p == nil {
		t.Fatal("no patch for gp3")
	}
	// checking if the provisioner becomes GKE's disk driver
	if op := opAt(p, "/provisioner"); op == nil || op.Value != "pd.csi.storage.gke.io" {
		t.Errorf("provisioner op %+v", op)
	}
	// checking if the parameters become type dynamic
	if op := opAt(p, "/parameters"); op == nil || op.Value.(map[string]any)["type"] != "dynamic" {
		t.Errorf("parameters op %+v", op)
	}
	// checking if the default-class annotation is removed
	if opAt(p, "/metadata/annotations/storageclass.kubernetes.io~1is-default-class") == nil {
		t.Errorf("the default-class annotation should go: %+v", p.Ops)
	}
}

// check that an AKS standard SSD class, written skuname as AKS does, is general-ssd and becomes EKS gp3
func TestStorageClassFromAKSLowercaseParameter(t *testing.T) {
	r, err := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: managed-csi}
provisioner: disk.csi.azure.com
parameters: {skuname: StandardSSD_LRS}`)}, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "managed-csi")
	// checking if the class got a patch with type gp3
	if p == nil || opAt(p, "/parameters").Value.(map[string]any)["type"] != "gp3" {
		t.Fatalf("got %+v", p)
	}
}

// check that an internal EKS load balancer stays internal on AKS, written explicitly, and loses its class, annotation and finalizer
func TestLoadBalancerStaysInternal(t *testing.T) {
	r, err := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web-lb
  namespace: shop
  finalizers: [service.eks.amazonaws.com/resources]
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-scheme: internal
spec:
  type: LoadBalancer
  loadBalancerClass: eks.amazonaws.com/nlb`)}, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Service", "web-lb")
	// checking if the Service got a patch
	if p == nil {
		t.Fatal("no patch")
	}
	// checking that the class, the AWS scheme annotation and the finalizer are each removed
	for _, path := range []string{"/spec/loadBalancerClass", "/metadata/annotations/service.beta.kubernetes.io~1aws-load-balancer-scheme", "/metadata/finalizers"} {
		// checking if this path has a remove op
		if op := opAt(p, path); op == nil || op.Op != "remove" {
			t.Errorf("%s not removed: %+v", path, p.Ops)
		}
	}
	// checking if the Azure internal annotation is set to true
	if op := opAt(p, "/metadata/annotations/service.beta.kubernetes.io~1azure-load-balancer-internal"); op == nil || op.Value != "true" {
		t.Errorf("not written internal for AKS: %+v", p.Ops)
	}
}

// check that an EKS Auto Mode class with no annotation, which means internal, doesnt become public on GKE
func TestLoadBalancerClassDefaultInternal(t *testing.T) {
	r, _ := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: v1
kind: Service
metadata: {name: api, namespace: shop}
spec: {type: LoadBalancer, loadBalancerClass: eks.amazonaws.com/nlb}`)}, platform.EKS, platform.GKE, load(t), nil, Source{})
	p := patchFor(r, "Service", "api")
	// checking if the Service got GKE's load balancer type annotation
	if p == nil || opAt(p, "/metadata/annotations/networking.gke.io~1load-balancer-type") == nil {
		t.Fatalf("internal not kept: %+v", p)
	}
}

// check that a spot node selector becomes the target's, with the toleration its spot taint needs, and a pool label keeps its name
func TestSpotAndPoolPlacement(t *testing.T) {
	r, _ := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: worker, namespace: shop}
spec:
  template:
    spec:
      nodeSelector:
        eks.amazonaws.com/capacityType: SPOT
        eks.amazonaws.com/nodegroup: batch
        kubernetes.io/arch: arm64
      containers: [{name: w, image: w}]`)}, platform.EKS, platform.GKE, load(t), nil, Source{})
	p := patchFor(r, "Deployment", "worker")
	// checking if the Deployment got a patch
	if p == nil {
		t.Fatal("no patch")
	}
	sel := opAt(p, "/spec/template/spec/nodeSelector").Value.(map[string]any)
	// checking if the selector holds GKE's spot and pool labels and the arch label, and no others
	if sel["cloud.google.com/gke-spot"] != "true" || sel["cloud.google.com/gke-nodepool"] != "batch" || sel["kubernetes.io/arch"] != "arm64" || len(sel) != 3 {
		t.Errorf("selector %v", sel)
	}
	tols := opAt(p, "/spec/template/spec/tolerations")
	// collecting the toleration keys and checking if GKE's spot key is among them
	if tols == nil || !strings.Contains(strings.Join(func() []string {
		var s []string
		// listing the key of each toleration
		for _, x := range tols.Value.([]any) {
			s = append(s, x.(map[string]any)["key"].(string))
		}
		return s
	}(), ","), "cloud.google.com/gke-spot") {
		t.Errorf("no spot toleration: %+v", tols)
	}
}

// check that a GKE preemptible selector or required affinity, the older kind of spot, becomes the target's spot label like gke-spot does
// its toleration goes, and the target's spot taint is tolerated when it has one
func TestPreemptiblePlacement(t *testing.T) {
	tol := `
      tolerations: [{key: cloud.google.com/gke-preemptible, operator: Equal, value: "true", effect: NoSchedule}]`
	placements := map[string]string{
		"nodeSelector": `
      nodeSelector:
        cloud.google.com/gke-preemptible: "true"` + tol,
		"nodeAffinity": `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: cloud.google.com/gke-preemptible, operator: In, values: ["true"]}` + tol,
	}
	// the target's spot label and the toleration key its spot taint needs, empty when it has none
	targets := map[platform.Distribution][3]string{
		platform.EKS: {"eks.amazonaws.com/capacityType", "SPOT", ""},
		platform.AKS: {"kubernetes.azure.com/priority", "spot", "kubernetes.azure.com/scalesetpriority"},
	}
	// going through each placement on each target
	for how, placement := range placements {
		for to, want := range targets {
			spec := podSpecOf(t, translated(t, []*unstructured.Unstructured{deployment(t, "orders", placement)}, platform.GKE, to), "orders")
			var key, value any
			// checking which placement it is, and reading the one label it asks for
			if how == "nodeSelector" {
				sel, _ := spec["nodeSelector"].(map[string]any)
				if len(sel) != 1 {
					t.Errorf("%s %s: selector %v, want one label", to, how, sel)
					continue
				}
				for k, v := range sel {
					key, value = k, v
				}
			} else {
				aff, _ := spec["affinity"].(map[string]any)
				// checking if the affinity is still there
				if aff == nil {
					t.Errorf("%s %s: affinity removed, want it kept", to, how)
					continue
				}
				e := aff["nodeAffinity"].(map[string]any)["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)["nodeSelectorTerms"].([]any)[0].(map[string]any)["matchExpressions"].([]any)[0].(map[string]any)
				key, value = e["key"], e["values"].([]any)[0]
			}
			// checking if it became the target's spot label
			if key != want[0] || value != want[1] {
				t.Errorf("%s %s: label %v=%v, want %s=%s", to, how, key, value, want[0], want[1])
			}
			tols, _ := spec["tolerations"].([]any)
			// checking if the preemptible toleration went, and the target's spot taint is tolerated when it has one
			if want[2] == "" && len(tols) != 0 {
				t.Errorf("%s %s: tolerations %v, want none", to, how, tols)
			}
			if want[2] != "" && (len(tols) != 1 || tols[0].(map[string]any)["key"] != want[2]) {
				t.Errorf("%s %s: tolerations %v, want %s's spot taint tolerated", to, how, tols, to)
			}
		}
	}
}

// check that an object that creates cloud resources stops the translation until the user chooses, and a keep-source choice leaves it to the source cluster
func TestCloudResourceObjectNeedsDecision(t *testing.T) {
	bucket := u(t, `
apiVersion: s3.services.k8s.aws/v1alpha1
kind: Bucket
metadata: {name: acme-orders, namespace: shop}
spec: {name: acme-orders}`)
	r, _ := Translate([]*unstructured.Unstructured{bucket}, platform.EKS, platform.GKE, load(t), nil, Source{})
	// checking if the Bucket waits for a decision
	if len(r.Undecided()) != 1 {
		t.Fatalf("undecided %+v", r.Decisions)
	}
	// translating again with keep-source chosen for the Bucket
	r, _ = Translate([]*unstructured.Unstructured{bucket}, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "cloud-resource/Bucket/shop/acme-orders", Choose: KeepSource}}, Source{})
	// checking if the decision is taken and the Bucket is deleted from the translation
	if len(r.Undecided()) != 0 || patchFor(r, "Bucket", "acme-orders") == nil || !patchFor(r, "Bucket", "acme-orders").Delete {
		t.Errorf("keep-source should leave it to the source cluster: %+v", r)
	}
}

// check that keep-source keeps another platform's object in the translation as written, and leave-out takes it out
// the App Configuration provider's own ConfigMap is what a Deployment reads, so dropping the provider on keep-source broke it
func TestForeignObjectKeepSource(t *testing.T) {
	o := u(t, `
apiVersion: azconfig.io/v1
kind: AzureAppConfigurationProvider
metadata: {name: settings, namespace: shop}
spec: {endpoint: "https://acme.azconfig.io", target: {configMapName: settings}}`)
	r, err := Translate([]*unstructured.Unstructured{o}, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Decisions) != 1 || !strings.HasPrefix(r.Decisions[0].Feature, "object/AzureAppConfigurationProvider/") {
		t.Fatalf("decisions %+v", r.Decisions)
	}
	f := r.Decisions[0].Feature
	r, _ = Translate([]*unstructured.Unstructured{o}, platform.AKS, platform.EKS, load(t), []Decision{{Feature: f, Choose: KeepSource}}, Source{})
	if p := patchFor(r, "AzureAppConfigurationProvider", "settings"); p != nil && p.Delete {
		t.Errorf("keep-source dropped it: %+v", p)
	}
	if !strings.Contains(strings.Join(r.Notes, "\n"), "kept as written, as decided (keep-source)") {
		t.Errorf("notes %v", r.Notes)
	}
	r, _ = Translate([]*unstructured.Unstructured{o}, platform.AKS, platform.EKS, load(t), []Decision{{Feature: f, Choose: LeaveOut}}, Source{})
	if p := patchFor(r, "AzureAppConfigurationProvider", "settings"); p == nil || !p.Delete {
		t.Errorf("leave-out kept it: %+v", p)
	}
}

// check that an operator's own config, like Crossplane's ProviderConfig, is decided on as another platform's object, not as a cloud resource RESTORE.md moves
func TestOperatorConfigNotCloudResource(t *testing.T) {
	pc := u(t, `
apiVersion: aws.upbound.io/v1beta1
kind: ProviderConfig
metadata: {name: default}
spec: {credentials: {source: IRSA}}`)
	r, _ := Translate([]*unstructured.Unstructured{pc}, platform.EKS, platform.GKE, load(t), nil, Source{})
	// checking if its decision is the one for another platform's object, and its not listed as a cloud resource
	if len(r.Decisions) != 1 || r.Decisions[0].Feature != "object/ProviderConfig/default" || len(r.CloudResources) != 0 {
		t.Errorf("ProviderConfig treated as a cloud resource: %+v %+v", r.Decisions, r.CloudResources)
	}
}

// check that verify counts a kept identity as explained, citing the default decision
func TestExplainerCitesDecision(t *testing.T) {
	sa := u(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: shop
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::111111111111:role/orders"}`)
	r, _ := Translate([]*unstructured.Unstructured{sa}, platform.EKS, platform.GKE, load(t), nil, Source{})
	// invoking Explainer for the translation's decisions, its defined in write.go
	got := Explainer(r.Decisions)(sa)
	// checking if the explanation names the decision and that it was the default
	if !strings.Contains(got, "identity/shop/orders is keep-source (the default)") {
		t.Errorf("got %q", got)
	}
}

// check that translating a platform for itself is refused
func TestSamePlatformRefused(t *testing.T) {
	// checking if GKE to GKE is taken
	if _, err := Translate(nil, platform.GKE, platform.GKE, load(t), nil, Source{}); err == nil {
		t.Error("translating GKE for GKE should be refused")
	}
}

// check that a choice its feature doesnt offer is refused, and a decision for what the export no longer has is dropped and reported
func TestEarlierDecisionsChecked(t *testing.T) {
	sa := u(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: shop
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::111111111111:role/orders"}`)
	// giving the identity a choice it doesnt offer
	_, err := Translate([]*unstructured.Unstructured{sa}, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "identity/shop/orders", Choose: Equivalent}}, Source{})
	// checking if the choice is refused with a message saying so
	if err == nil || !strings.Contains(err.Error(), "isn't an option here") {
		t.Errorf("got %v", err)
	}
	// giving it a choice with an ESC sequence, which the error mustnt carry to the terminal
	_, err = Translate([]*unstructured.Unstructured{sa}, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "identity/shop/orders", Choose: "\x1b[2Jequivalent\u202e"}}, Source{})
	if err == nil || strings.ContainsAny(err.Error(), "\x1b\u202e") || !strings.Contains(err.Error(), " [2Jequivalent  isn't an option here") {
		t.Errorf("got %q", err)
	}
	// giving a decision for a ServiceAccount the export doesnt have
	r, err := Translate([]*unstructured.Unstructured{sa}, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "identity/shop/gone", Choose: LeaveOut}}, Source{})
	// checking if the decision is reported stale, and only it
	if err != nil || len(r.Stale) != 1 || r.Stale[0] != "identity/shop/gone" {
		t.Errorf("stale %v, %v", r, err)
	}
}

// check that ReadDecisions explains a broken decisions file in words a person reads, and gives back no decisions when there is no file
func TestReadDecisionsPlainErrors(t *testing.T) {
	// going through broken files with the words each error must have
	for doc, want := range map[string]string{
		"this: [is: not valid":                 "isn't readable YAML",
		"- feature: a\n  chose: keep-source\n": `unknown key "chose"`,
		"- feature: a\n  choose: kep-source\n": "choose must be keep-source",
		"- choose: keep-source\n":              "has no feature",
	} {
		dir := t.TempDir()
		// writing the file in a new directory
		if err := os.WriteFile(filepath.Join(dir, DecisionsFile), []byte(strings.ReplaceAll(doc, `\n`, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
		// invoking ReadDecisions and checking if it fails with the expected words, its defined in write.go
		if _, err := ReadDecisions(dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", doc, err, want)
		}
	}
	// checking if a missing file gives no decisions and no error
	if ds, err := ReadDecisions(t.TempDir()); err != nil || ds != nil {
		t.Errorf("no file: %v, %v", ds, err)
	}
}

// check that a Pod template using a kept AWS identity gets what EKS's webhook gives, appended to what it has, without overriding its own variables
func TestKeptIdentityInjected(t *testing.T) {
	sa := u(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: shop
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::111111111111:role/orders"}`)
	// a Deployment using the identity, with its own volume, mount and AWS_REGION in its first container and none in its second
	dep := u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: orders, namespace: shop}
spec:
  template:
    spec:
      serviceAccountName: orders
      volumes: [{name: cache, emptyDir: {}}]
      containers:
      - name: app
        image: app
        env: [{name: AWS_REGION, value: us-west-2}]
        volumeMounts: [{name: cache, mountPath: /cache}]
      - name: sidecar
        image: sidecar`)
	// a Deployment using another ServiceAccount
	other := u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop}
spec: {template: {spec: {containers: [{name: web, image: web}]}}}`)
	// invoking Translate from EKS to GKE with the source region, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{dep, other, sa}, platform.EKS, platform.GKE, load(t), nil, Source{Region: "us-east-2"})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the one AWS identity is listed
	if len(r.Identities) != 1 || r.Identities[0].Cloud != "aws" {
		t.Fatalf("identities %+v", r.Identities)
	}
	// checking if the Deployment using another ServiceAccount was changed
	if patchFor(r, "Deployment", "web") != nil {
		t.Error("a Deployment using another ServiceAccount was changed")
	}
	p := patchFor(r, "Deployment", "orders")
	// checking if the Deployment using the identity got a patch
	if p == nil {
		t.Fatal("no patch for the Deployment using the identity")
	}
	paths := map[string]int{}
	var roleSet, regionOverridden bool
	// counting the ops by path and looking at the env vars they add
	for _, op := range p.Ops {
		paths[op.Path]++
		// checking if the op adds an object, if so its name is looked at
		if m, ok := op.Value.(map[string]any); ok {
			// checking if its the role variable
			if m["name"] == "AWS_ROLE_ARN" {
				roleSet = true
			}
			// checking if its a region variable appended to the first container, which already sets its own
			if m["name"] == "AWS_REGION" && strings.HasSuffix(op.Path, "/0/env/-") {
				regionOverridden = true
			}
		}
	}
	// checking that the volume and the mounts and env of both containers are each patched
	for _, want := range []string{"/spec/template/spec/volumes/-", "/spec/template/spec/containers/0/volumeMounts/-", "/spec/template/spec/containers/1/volumeMounts", "/spec/template/spec/containers/1/env"} {
		// checking if this path has no op
		if paths[want] == 0 {
			t.Errorf("no op at %s: %v", want, paths)
		}
	}
	// checking if the role is missing or the container's own region was overridden
	if !roleSet || regionOverridden {
		t.Errorf("role set %v, app's own AWS_REGION overridden %v", roleSet, regionOverridden)
	}
}

// check that the translation's RESTORE.md says what doesnt come over and why, the source version, and the trust steps for a kept identity
func TestRestoreSaysWhatStaysBehind(t *testing.T) {
	sa := u(t, `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: orders
  namespace: shop
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::111111111111:role/orders"}`)
	r, err := Translate([]*unstructured.Unstructured{sa}, platform.EKS, platform.GKE, load(t), nil, Source{Region: "us-east-2"})
	if err != nil {
		t.Fatal(err)
	}
	// invoking restore to write RESTORE.md for the translation, its defined in restore.go
	got := restore(r, RestoreInfo{Cluster: "prod", SourceVersion: "v1.37.1", Volumes: []string{"shop/data-db-0"}})
	// checking that each line RESTORE.md must have is there
	for _, want := range []string{
		"# Restoring prod on GKE",
		"The data in claim shop/data-db-0 | Its disk is an AWS EBS volume, and a GKE node can't attach it",
		"The source ran Kubernetes v1.37.1",
		"gcloud container clusters describe '<new cluster>'",
		"aws iam create-open-id-connect-provider",
		"system:serviceaccount:shop:orders",
		"apply --server-side -k translations/te2g",
		"Bring the data over",
	} {
		// checking if this line is missing
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md lacks %q", want)
		}
	}
}

// check that an internal ALB Ingress stays internal on GKE, through GKE's class annotation, and its ALB settings are listed as dropped
func TestIngressStaysInternal(t *testing.T) {
	ing := u(t, `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: shop
  namespace: shop
  annotations:
    alb.ingress.kubernetes.io/scheme: internal
    alb.ingress.kubernetes.io/certificate-arn: arn:aws:acm:us-east-2:111111111111:certificate/abc
spec:
  ingressClassName: alb
  rules: [{host: shop.acme.com}]`)
	// the LBC chart's IngressClass, with no params, which a whole-cluster export holds
	cls := u(t, `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`)
	r, err := Translate([]*unstructured.Unstructured{cls, ing}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Ingress", "shop")
	// checking if the Ingress got a patch
	if p == nil {
		t.Fatal("no patch")
	}
	// checking if the class annotation is gce-internal
	if op := opAt(p, "/metadata/annotations/kubernetes.io~1ingress.class"); op == nil || op.Value != "gce-internal" {
		t.Errorf("not gce-internal: %+v", p.Ops)
	}
	// checking if ingressClassName is removed
	if op := opAt(p, "/spec/ingressClassName"); op == nil || op.Op != "remove" {
		t.Errorf("ingressClassName not removed: %+v", p.Ops)
	}
	// checking if a note lists the dropped certificate annotation
	if !strings.Contains(strings.Join(r.Notes, " "), "certificate-arn") {
		t.Errorf("the dropped certificate isn't listed: %v", r.Notes)
	}
	// on AKS, whose Ingress controller is public only, an Ingress proven internal is left out with nothing asked
	r, _ = Translate([]*unstructured.Unstructured{cls, ing}, platform.EKS, platform.AKS, load(t), nil, Source{})
	if p := patchFor(r, "Ingress", "shop"); p == nil || !p.Delete || len(r.Decisions) > 0 {
		t.Errorf("to AKS: %+v, decisions %+v", p, r.Decisions)
	}
}

// check that another platform's IngressClass is deleted, and a VolumeSnapshotClass moves to the target's driver
func TestClassesMove(t *testing.T) {
	r, err := Translate([]*unstructured.Unstructured{
		u(t, `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`),
		u(t, `{apiVersion: snapshot.storage.k8s.io/v1, kind: VolumeSnapshotClass, metadata: {name: ebs}, driver: ebs.csi.aws.com, deletionPolicy: Delete, parameters: {tagSpecification_1: "a=b"}}`),
	}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the ALB IngressClass is deleted
	if p := patchFor(r, "IngressClass", "alb"); p == nil || !p.Delete {
		t.Errorf("IngressClass: %+v", p)
	}
	p := patchFor(r, "VolumeSnapshotClass", "ebs")
	// checking if the VolumeSnapshotClass moves to GKE's driver and its parameters are removed
	if p == nil || opAt(p, "/driver").Value != "pd.csi.storage.gke.io" || opAt(p, "/parameters") == nil {
		t.Errorf("VolumeSnapshotClass: %+v", p)
	}
}

// check that a SecretProviderClass moves to the target's provider, keeping its secret names as far as the target allows
func TestSecretProviderClassConverted(t *testing.T) {
	spc := u(t, `
apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: orders, namespace: shop}
spec:
  provider: aws
  parameters:
    objects: |
      - objectName: "prod/orders/db"
        objectType: secretsmanager`)
	r, err := Translate([]*unstructured.Unstructured{spc}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "SecretProviderClass", "orders")
	// checking if the provider becomes gcp
	if p == nil || opAt(p, "/spec/provider").Value != "gcp" {
		t.Fatalf("got %+v", p)
	}
	// reading the secrets parameter GCP's provider takes
	secrets := opAt(p, "/spec/parameters").Value.(map[string]any)["secrets"].(string)
	// checking if the AWS secret name became a GCP secret path, its slashes replaced
	if !strings.Contains(secrets, "projects/<project>/secrets/prod-orders-db/versions/latest") {
		t.Errorf("secrets %q", secrets)
	}
	// checking if a note says how the name changed
	if !strings.Contains(strings.Join(r.Notes, " "), "prod/orders/db as prod-orders-db") {
		t.Errorf("the rename isn't said: %v", r.Notes)
	}
}

// check that IdentityKept names a ServiceAccount decided keep-source, by choice or default
// check that it names no other choice, no ServiceAccount without a decision, and no other kind
func TestKeptIdentity(t *testing.T) {
	// sa builds a ServiceAccount of the given namespace and name
	sa := func(ns, name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": name, "namespace": ns}}}
	}
	// a default keep-source, a leave-out chosen over a keep-source default, and a chosen keep-source
	ds := []Decision{
		{Feature: "identity/shop/reports", Default: KeepSource},
		{Feature: "identity/shop/orders", Default: KeepSource, Choose: "leave-out"},
		{Feature: "identity/shop/web", Choose: KeepSource},
	}
	// invoking IdentityKept for the decisions, its defined in write.go
	kept := IdentityKept(ds)
	// checking if the default keep-source is named, with the trust step and the decision
	if got := kept(sa("shop", "reports")); !strings.Contains(got, TrustStep) || !strings.Contains(got, "identity/shop/reports") {
		t.Errorf("default keep-source: %q", got)
	}
	// checking if the chosen keep-source is named
	if kept(sa("shop", "web")) == "" {
		t.Error("chosen keep-source")
	}
	// checking if the leave-out or a ServiceAccount without a decision is named
	if kept(sa("shop", "orders")) != "" || kept(sa("shop", "none")) != "" {
		t.Error("leave-out or undecided must not be kept")
	}
	// a ConfigMap with the name of a kept ServiceAccount
	cm := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "reports", "namespace": "shop"}}}
	// checking if the ConfigMap is named
	if kept(cm) != "" {
		t.Error("only a ServiceAccount keeps an identity")
	}
}

// check that a decisions file that doesnt parse is refused without its content, since yaml's message can quote a value
func TestReadDecisionsParseErrorHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, DecisionsFile), []byte("? {"+v+": x}\n: y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// invoking ReadDecisions, its defined in write.go
	_, err := ReadDecisions(dir)
	if err == nil || strings.Contains(err.Error(), v[4:12]) || !strings.Contains(err.Error(), "isn't readable YAML") {
		t.Errorf("got %v, want the file named without its content", err)
	}
}

// check that an Ingress proven internal going to AKS is left out with nothing asked, its reason naming AKS's private Ingress options, not that AKS has none
// the profile's ingress.internalClass moves it to that class where AKS reads it as internal, and a public one is never used
func TestInternalIngressToAKSMessage(t *testing.T) {
	ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internal}}\nspec: {ingressClassName: alb, rules: [{host: shop.acme.com}]}")
	// the IngressClass alb loads no IngressClassParams, so the scheme annotation is certain
	cls := u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: alb}\nspec: {controller: ingress.k8s.aws/alb}")
	r, err := Translate([]*unstructured.Unstructured{cls, ing}, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Ingress", "shop")
	if len(r.Decisions) != 0 || p == nil || !p.Delete {
		t.Fatalf("decisions %+v, patch %+v", r.Decisions, p)
	}
	what := strings.Join(p.Why, " ")
	for _, want := range []string{"AKS's public Ingress class (azure-alb-external) is all translate writes", "azure-alb-internal", "internal application routing controller", "private IP", "ingress.internalClass"} {
		if !strings.Contains(what, want) {
			t.Errorf("reason lacks %q: %s", want, what)
		}
	}
	if strings.Contains(what, "only public") {
		t.Errorf("reason says AKS has only public Ingresses: %s", what)
	}
	for _, tc := range []struct{ cls, want string }{{"azure-alb-internal", "azure-alb-internal"}, {"azure-alb-external", ""}} {
		prof := profile(t, "target:\n  platform: aks\n  ingress: {internalClass: "+tc.cls+"}\n")
		r, err := Translate([]*unstructured.Unstructured{cls, ing}, platform.EKS, platform.AKS, load(t), nil, Source{Profile: prof})
		if err != nil {
			t.Fatal(err)
		}
		p := patchFor(r, "Ingress", "shop")
		if len(r.Undecided()) != 0 || p == nil {
			t.Fatalf("internalClass %s: decisions %+v, patch %+v", tc.cls, r.Undecided(), p)
		}
		if tc.want == "" {
			if !p.Delete || !strings.Contains(strings.Join(r.Notes, " "), "ingress.internalClass "+tc.cls+" wasn't used") {
				t.Errorf("internalClass %s: %+v, notes %v", tc.cls, p, r.Notes)
			}
			continue
		}
		if c, _, _ := unstructured.NestedString(rendered(t, ing, r).Object, "spec", "ingressClassName"); p.Delete || c != tc.want {
			t.Errorf("internalClass %s: class %q, %+v", tc.cls, c, p)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
