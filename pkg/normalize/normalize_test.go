// tests the normalize stage, that server-set fields, defaults, controller fields and tool markers go while what a user set stays

package normalize

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// parse turns a json object into a resource.Object for a test, failing the test when the json is bad
func parse(t *testing.T, s string) *resource.Object {
	t.Helper()
	u := &unstructured.Unstructured{}
	// checking if the json parses into the object
	if err := json.Unmarshal([]byte(s), &u.Object); err != nil {
		t.Fatal(err)
	}
	return resource.New(u)
}

// run normalizes one object with the default Normalizer and gives back its fields
func run(t *testing.T, o *resource.Object) map[string]any {
	t.Helper()
	// invoking Process on the object, its defined in normalize.go
	if _, _, err := (Normalizer{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	return o.Object
}

// jsonOf gives back v as json, to compare with the expected output as one string
func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// check that fields only a controller owns are removed, while ones a user owns or shares stay
func TestPruneControllerFields(t *testing.T) {
	o := parse(t, `{
	  "apiVersion": "v1", "kind": "ConfigMap",
	  "metadata": {
	    "name": "x", "namespace": "shop",
	    "annotations": {"team": "a", "controller/stamp": "1", "shared": "y"},
	    "finalizers": ["example.com/keep", "kubernetes.io/pvc-protection"],
	    "managedFields": [
	      {"manager": "kubectl", "operation": "Update", "fieldsType": "FieldsV1",
	       "fieldsV1": {"f:metadata": {"f:annotations": {"f:team": {}, "f:shared": {}}, "f:finalizers": {"v:\"example.com/keep\"": {}}}, "f:data": {}}},
	      {"manager": "kube-controller-manager", "operation": "Update", "fieldsType": "FieldsV1",
	       "fieldsV1": {"f:metadata": {"f:annotations": {"f:controller/stamp": {}, "f:shared": {}}, "f:finalizers": {"v:\"kubernetes.io/pvc-protection\"": {}}}, "f:data": {"f:k": {}}}}
	    ]
	  },
	  "data": {"k": "v"}
	}`)
	got := run(t, o)
	want := `{"apiVersion":"v1","data":{"k":"v"},"kind":"ConfigMap","metadata":{"annotations":{"shared":"y","team":"a"},"finalizers":["example.com/keep"],"name":"x","namespace":"shop"}}`
	// checking that data.k stays, kubectl owns all of data, a prefix of data.k
	if jsonOf(got) != want {
		t.Errorf("got  %s\nwant %s", jsonOf(got), want)
	}
}

// check that an unreadable managedFields entry stops all pruning
func TestPruneUnreadableManagedFields(t *testing.T) {
	o := parse(t, `{"apiVersion": "v1", "kind": "ConfigMap",
	  "metadata": {"name": "x", "annotations": {"a": "1"}, "managedFields": [
	    {"manager": "kube-controller-manager", "fieldsType": "FieldsV1", "fieldsV1": {"f:metadata": {"f:annotations": {"f:a": {}}}}},
	    {"manager": "kubectl", "fieldsType": "FieldsV1", "fieldsV1": {"not a path": {}}}]}}`)
	// checking if the annotation the controller owns stays, since the other entry cant be read
	if got := run(t, o); jsonOf(got["metadata"]) != `{"annotations":{"a":"1"},"name":"x"}` {
		t.Errorf("an unreadable entry must stop pruning: %s", jsonOf(got))
	}
}

// check that the default pull policy is Always for no tag or latest, and IfNotPresent for a tag or digest, with registry ports not taken for tags
func TestDefaultPullPolicy(t *testing.T) {
	// going over images and the pull policy each defaults to
	for image, want := range map[string]string{
		"nginx":                            "Always",
		"nginx:latest":                     "Always",
		"nginx:1.27":                       "IfNotPresent",
		"localhost:5000/app":               "Always",
		"localhost:5000/app:2":             "IfNotPresent",
		"ghcr.io/x/app@sha256:abc":         "IfNotPresent",
		"111122223333.dkr.ecr.aws/app:1.0": "IfNotPresent",
	} {
		// checking if defaultPullPolicy gives the expected policy, its defined in defaults.go
		if got := defaultPullPolicy(image); got != want {
			t.Errorf("%s: got %s, want %s", image, got, want)
		}
	}
}

// check that values that differ from the default are kept
func TestNonDefaultsKept(t *testing.T) {
	o := parse(t, `{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "x"},
	  "spec": {"revisionHistoryLimit": 3, "progressDeadlineSeconds": 600,
	    "strategy": {"type": "RollingUpdate", "rollingUpdate": {"maxSurge": 1, "maxUnavailable": 0}},
	    "template": {"spec": {"dnsPolicy": "None", "terminationGracePeriodSeconds": 60,
	      "containers": [{"name": "a", "image": "app:1", "imagePullPolicy": "Always",
	        "readinessProbe": {"periodSeconds": 5, "timeoutSeconds": 1}}]}}}}`)
	got := jsonOf(run(t, o)["spec"])
	want := `{"revisionHistoryLimit":3,"strategy":{"rollingUpdate":{"maxSurge":1,"maxUnavailable":0},"type":"RollingUpdate"},"template":{"spec":{"containers":[{"image":"app:1","imagePullPolicy":"Always","name":"a","readinessProbe":{"periodSeconds":5}}],"dnsPolicy":"None","terminationGracePeriodSeconds":60}}}`
	// checking if every non-default value stayed and only the default ones went
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// check that Argo CD, Helm and Flux markers are removed from an object's own metadata but not from its selector or pod template
func TestToolMarkersRemoved(t *testing.T) {
	o := parse(t, `{"apiVersion": "apps/v1", "kind": "Deployment",
	  "metadata": {"name": "web", "namespace": "shop",
	    "annotations": {"argocd.argoproj.io/tracking-id": "shop:apps/Deployment:shop/web", "meta.helm.sh/release-name": "web",
	      "meta.helm.sh/release-namespace": "shop", "team": "payments"},
	    "labels": {"app.kubernetes.io/managed-by": "Helm", "app.kubernetes.io/instance": "web", "argocd.argoproj.io/instance": "web",
	      "kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system", "app": "web"}},
	  "spec": {"selector": {"matchLabels": {"app.kubernetes.io/managed-by": "Helm"}},
	    "template": {"metadata": {"labels": {"app.kubernetes.io/managed-by": "Helm"}}}}}`)
	// invoking Process with a custom Argo CD instance label, its defined in normalize.go
	if _, _, err := (Normalizer{ArgoInstanceLabel: "argocd.argoproj.io/instance"}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	// checking if the tool markers left the metadata while the user's labels and the default instance label stayed
	if got, want := jsonOf(o.Object["metadata"]), `{"annotations":{"team":"payments"},"labels":{"app":"web","app.kubernetes.io/instance":"web"},"name":"web","namespace":"shop"}`; got != want {
		t.Errorf("metadata\n got %s\nwant %s", got, want)
	}
	// checking that the pod template still matches the selector
	if got := jsonOf(o.Object["spec"]); got != `{"selector":{"matchLabels":{"app.kubernetes.io/managed-by":"Helm"}},"template":{"metadata":{"labels":{"app.kubernetes.io/managed-by":"Helm"}}}}` {
		t.Errorf("spec changed: %s", got)
	}
}

// check that the reconcile and refresh requests of Flux and Argo CD are removed, a flux reconcile shouldnt show as a difference
func TestReconcileRequestsRemoved(t *testing.T) {
	o := parse(t, `{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
	  "metadata": {"name": "web", "namespace": "shop", "annotations": {"reconcile.fluxcd.io/requestedAt": "1798155311",
	    "reconcile.fluxcd.io/forceAt": "1798155311", "reconcile.fluxcd.io/resetAt": "1798155311", "argocd.argoproj.io/refresh": "hard",
	    "team": "payments"}}}`)
	// checking if only the user's annotation stays
	if got, want := jsonOf(run(t, o)["metadata"]), `{"annotations":{"team":"payments"},"name":"web","namespace":"shop"}`; got != want {
		t.Errorf("metadata\n got %s\nwant %s", got, want)
	}
}

// check that a managed-by label naming a tool other than Helm is kept
func TestManagedByOtherToolKept(t *testing.T) {
	o := parse(t, `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "x", "labels": {"app.kubernetes.io/managed-by": "team-scripts"}}}`)
	// checking if the other tool's managed-by label stays
	if got := jsonOf(run(t, o)["metadata"]); got != `{"labels":{"app.kubernetes.io/managed-by":"team-scripts"},"name":"x"}` {
		t.Errorf("a non-Helm managed-by is the user's: %s", got)
	}
}

// check that a storage class stays without proof the default class filled it in, no managedFields, an unreadable entry, or one owning it
func TestStorageClassKeptWithoutEvidence(t *testing.T) {
	// going over each kind of missing proof
	for name, mf := range map[string]string{
		"no managedFields": ``,
		"unreadable entry": `, "managedFields": [{"manager": "x", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"not a path": {}}}]`,
		"owned by creator": `, "managedFields": [{"manager": "helm", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:spec": {"f:storageClassName": {}}}}]`,
	} {
		o := parse(t, `{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": {"name": "x"`+mf+`}, "spec": {"storageClassName": "gp3"}}`)
		// checking if the storage class stays
		if got := jsonOf(run(t, o)["spec"]); got != `{"storageClassName":"gp3"}` {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// check that completions 1 is removed only when parallelism is unset or 1
func TestJobCompletionsDefault(t *testing.T) {
	// going over completions and parallelism pairs and what each leaves
	for in, want := range map[string]string{
		`{"completions": 1, "parallelism": 1}`: `{}`,
		`{"completions": 1}`:                   `{}`,
		`{"completions": 1, "parallelism": 5}`: `{"completions":1,"parallelism":5}`,
		`{"completions": 3, "parallelism": 1}`: `{"completions":3}`,
	} {
		o := parse(t, `{"apiVersion": "batch/v1", "kind": "Job", "metadata": {"name": "x"}, "spec": `+in+`}`)
		spec, _ := run(t, o)["spec"]
		// checking if the spec went entirely, if so its compared as empty
		if spec == nil {
			spec = map[string]any{}
		}
		// checking if the spec is as expected
		if got := jsonOf(spec); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

// check that a list item only a controller wrote is removed entirely, not field by field
func TestControllerListItemRemovedWhole(t *testing.T) {
	o := parse(t, `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "x", "managedFields": [
	  {"manager": "kubectl", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:spec": {"f:env": {"k:{\"name\":\"A\"}": {".": {}, "f:name": {}, "f:value": {}}}}}},
	  {"manager": "kube-controller-manager", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:spec": {"f:env": {
	    "k:{\"name\":\"B\"}": {".": {}, "f:name": {}, "f:value": {}},
	    "k:{\"name\":\"A\"}": {"f:valueFrom": {}}}}}}]},
	  "spec": {"env": [{"name": "A", "value": "1", "valueFrom": "x"}, {"name": "B", "value": "2"}]}}`)
	// checking that B goes entirely, and in A, which kubectl owns, only the controller's valueFrom goes
	if got := jsonOf(run(t, o)["spec"]); got != `{"env":[{"name":"A","value":"1"}]}` {
		t.Errorf("got %s", got)
	}
}

// check that a key field a controller owns alone is never removed from an item a user keeps
func TestKeyFieldKept(t *testing.T) {
	o := parse(t, `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "x", "managedFields": [
	  {"manager": "kubectl", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:spec": {"f:ports": {"k:{\"port\":80,\"protocol\":\"TCP\"}": {"f:name": {}}}}}},
	  {"manager": "kube-controller-manager", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:spec": {"f:ports": {"k:{\"port\":80,\"protocol\":\"TCP\"}": {"f:port": {}, "f:protocol": {}}}}}}]},
	  "spec": {"ports": [{"name": "http", "port": 80, "protocol": "TCP"}]}}`)
	// checking if the port and protocol stay with the name the user set
	if got := jsonOf(run(t, o)["spec"]); got != `{"ports":[{"name":"http","port":80,"protocol":"TCP"}]}` {
		t.Errorf("got %s", got)
	}
}

// check that an object only cluster components wrote is kept as is, with a finding
func TestControllerCreatedKeptWhole(t *testing.T) {
	o := parse(t, `{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": {"name": "c", "namespace": "shop", "managedFields": [
	  {"manager": "kube-controller-manager", "operation": "Update", "fieldsType": "FieldsV1",
	   "fieldsV1": {"f:spec": {"f:accessModes": {}, "f:resources": {"f:requests": {".": {}, "f:storage": {}}}}}}]},
	  "spec": {"accessModes": ["ReadWriteOnce"], "resources": {"requests": {"storage": "1Gi"}}}}`)
	// checking if the spec stays as it was
	if got := jsonOf(run(t, o)["spec"]); got != `{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"1Gi"}}}` {
		t.Errorf("got %s", got)
	}
	// checking if the one finding says a controller created it
	if len(o.Findings) != 1 || o.Findings[0].Code != "CONTROLLER_CREATED" {
		t.Errorf("findings: %v", o.Findings)
	}
}

// check that a user's entry left owning an empty labels map, as the API server keeps one after another manager took the label and dropped it (seen on kind 1.37),
// doesnt hide that a controller wrote every field, the object is kept whole with the finding, the entry isnt listed as a writer, and a label the user still owns is
func TestEmptyUserEntryNotAWriter(t *testing.T) {
	const ghost = `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c", "namespace": "shop", %s"managedFields": [
	  {"manager": "kube-controller-manager", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:data": {".": {}, "f:k": {}}}},
	  {"manager": "kubectl-label", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:metadata": {"f:labels": %s}}}]},
	  "data": {"k": "v"}}`
	o := parse(t, fmt.Sprintf(ghost, "", "{}"))
	// checking if the data stays as it was
	if got := jsonOf(run(t, o)["data"]); got != `{"k":"v"}` {
		t.Errorf("empty labels entry: data %s, want it kept", got)
	}
	// checking if the one finding says a controller created it
	if len(o.Findings) != 1 || o.Findings[0].Code != "CONTROLLER_CREATED" {
		t.Errorf("empty labels entry: findings %v, want CONTROLLER_CREATED", o.Findings)
	}
	// checking if the snapshot lists only the controller as a writer
	if len(o.FieldManagers) != 1 || o.FieldManagers[0].Manager != "kube-controller-manager" {
		t.Errorf("empty labels entry: field managers %v, want only kube-controller-manager", o.FieldManagers)
	}
	// a label the user still owns is a real write, the controller's data is pruned as before
	labeled := parse(t, fmt.Sprintf(ghost, `"labels": {"team": "shop"}, `, `{".": {}, "f:team": {}}`))
	if got := run(t, labeled)["data"]; got != nil || len(labeled.Findings) != 0 || len(labeled.FieldManagers) != 2 {
		t.Errorf("labeled: data %v, findings %v, field managers %v; want the data pruned, no finding and both writers", got, labeled.Findings, labeled.FieldManagers)
	}
}

// check that a typed object's stale entry left owning a bare finalizers or owner references list, its "." after another write removed its item, doesnt hide that a controller wrote every field
// the controller names the item, so the bare list is a leftover, the object is kept whole with the finding and the stale entry isnt listed as a writer
func TestStaleBareListNotAWriter(t *testing.T) {
	const stale = `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c", "namespace": "shop", %s, "managedFields": [
	  {"manager": "kube-controller-manager", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:data": {".": {}, "f:a": {}}, "f:metadata": {"f:%s": {%s: {}}}}},
	  {"manager": "kubectl-edit", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:metadata": {"f:%s": {}}}}]},
	  "data": {"a": "1"}}`
	// each case is the list, what the object holds there and the item the controller names
	for _, c := range []struct{ list, held, item string }{
		{"finalizers", `"finalizers": ["acme.io/keep"]`, `"v:\"acme.io/keep\""`},
		{"ownerReferences", `"ownerReferences": [{"apiVersion": "acme.io/v1", "kind": "Shop", "name": "shop", "uid": "1"}]`, `"k:{\"uid\":\"1\"}"`},
	} {
		o := parse(t, fmt.Sprintf(stale, c.held, c.list, c.item, c.list))
		// checking if the data stays as it was
		if got := jsonOf(run(t, o)["data"]); got != `{"a":"1"}` {
			t.Errorf("%s: data %s, want it kept", c.list, got)
		}
		// checking if the one finding says a controller created it
		if len(o.Findings) != 1 || o.Findings[0].Code != "CONTROLLER_CREATED" {
			t.Errorf("%s: findings %v, want CONTROLLER_CREATED", c.list, o.Findings)
		}
		// checking if the snapshot lists only the controller as a writer
		if len(o.FieldManagers) != 1 || o.FieldManagers[0].Manager != "kube-controller-manager" {
			t.Errorf("%s: field managers %v, want only kube-controller-manager", c.list, o.FieldManagers)
		}
	}
}

// check that the same bare labels entry, on an object whose labels a controller set, doesnt make the user own the controller's data (seen on kind 1.37)
func TestEmptyUserEntryWithControllerLabels(t *testing.T) {
	o := parse(t, `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c", "namespace": "shop", "labels": {"app": "x"}, "managedFields": [
	  {"manager": "kube-controller-manager", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:data": {".": {}, "f:k": {}}, "f:metadata": {"f:labels": {".": {}, "f:app": {}}}}},
	  {"manager": "kubectl-label", "operation": "Update", "fieldsType": "FieldsV1", "fieldsV1": {"f:metadata": {"f:labels": {}}}}]},
	  "data": {"k": "v"}}`)
	// checking if the data stays as it was
	if got := jsonOf(run(t, o)["data"]); got != `{"k":"v"}` {
		t.Errorf("data %s, want it kept", got)
	}
	// checking if the snapshot lists only the controller as a writer
	if len(o.FieldManagers) != 1 || o.FieldManagers[0].Manager != "kube-controller-manager" {
		t.Errorf("field managers %v, want only kube-controller-manager", o.FieldManagers)
	}
}

// check that a default storage class is dropped normally and kept with a finding when KeepSourceDefaults is set
func TestKeepSourceDefaults(t *testing.T) {
	claim := `{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"data","namespace":"shop",
	  "managedFields":[{"manager":"kubectl-client-side-apply","operation":"Update","apiVersion":"v1","fieldsType":"FieldsV1",
	    "fieldsV1":{"f:spec":{"f:accessModes":{},"f:resources":{"f:requests":{".":{},"f:storage":{}}}}}}]},
	  "spec":{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"1Gi"}},"storageClassName":"gp3"}}`
	dropped := parse(t, claim)
	run(t, dropped)
	// checking if the default class went without the option
	if _, ok, _ := unstructured.NestedString(dropped.Object, "spec", "storageClassName"); ok {
		t.Error("default class kept without the option")
	}
	kept := parse(t, claim)
	// invoking Process with KeepSourceDefaults set, its defined in normalize.go
	if _, _, err := (Normalizer{KeepSourceDefaults: true}).Process(context.Background(), []*resource.Object{kept}); err != nil {
		t.Fatal(err)
	}
	// checking if the class stayed with the option
	if c, _, _ := unstructured.NestedString(kept.Object, "spec", "storageClassName"); c != "gp3" {
		t.Errorf("class %q, want gp3", c)
	}
	// checking if the one finding says the class was kept
	if len(kept.Findings) != 1 || kept.Findings[0].Code != "STORAGE_CLASS_KEPT" {
		t.Errorf("findings %v", kept.Findings)
	}
}

// check that what would break a restore elsewhere is removed, node bindings, injected CA bundles, autoscaled replicas and API server defaults, and what a user set stays
func TestRestoreFindings(t *testing.T) {
	// a Pod bound to a node, nodeName and the topology labels have no manager
	pod := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"p","namespace":"shop",
	  "labels":{"app":"p","topology.kubernetes.io/zone":"us-east-2a","topology.kubernetes.io/region":"us-east-2"},
	  "managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1",
	    "fieldsV1":{"f:metadata":{"f:labels":{"f:app":{}}},"f:spec":{"f:containers":{}}}}]},
	  "spec":{"nodeName":"i-0123","containers":[{"name":"c","image":"busybox"}]}}`)
	run(t, pod)
	// checking if the node binding went
	if _, ok, _ := unstructured.NestedString(pod.Object, "spec", "nodeName"); ok {
		t.Error("nodeName kept")
	}
	// checking if only the user's label stayed
	if l := pod.GetLabels(); len(l) != 1 || l["app"] != "p" {
		t.Errorf("labels %v", l)
	}
	// a nodeName someone set is kept
	pinned := parse(t, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"p","namespace":"shop",
	  "managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"v1","fieldsType":"FieldsV1","fieldsV1":{"f:spec":{"f:nodeName":{}}}}]},
	  "spec":{"nodeName":"i-0123","containers":[{"name":"c","image":"busybox"}]}}`)
	run(t, pinned)
	// checking if the nodeName someone set stayed
	if n, _, _ := unstructured.NestedString(pinned.Object, "spec", "nodeName"); n != "i-0123" {
		t.Error("nodeName someone set was dropped")
	}

	// a webhook whose caBundle another component injected
	webhook := parse(t, `{"apiVersion":"admissionregistration.k8s.io/v1","kind":"ValidatingWebhookConfiguration","metadata":{"name":"v",
	  "managedFields":[
	    {"manager":"helm","operation":"Update","apiVersion":"admissionregistration.k8s.io/v1","fieldsType":"FieldsV1","fieldsV1":{"f:webhooks":{"k:{\"name\":\"a\"}":{"f:clientConfig":{"f:service":{}}}}}},
	    {"manager":"external-secrets","operation":"Update","apiVersion":"admissionregistration.k8s.io/v1","fieldsType":"FieldsV1","fieldsV1":{"f:webhooks":{"k:{\"name\":\"a\"}":{"f:clientConfig":{"f:caBundle":{}}}}}}]},
	  "webhooks":[{"name":"a","clientConfig":{"caBundle":"Q0E=","service":{"name":"s","namespace":"n"}}}]}`)
	run(t, webhook)
	// checking if the injected caBundle went
	if ws := webhook.Object["webhooks"].([]any); ws[0].(map[string]any)["clientConfig"].(map[string]any)["caBundle"] != nil {
		t.Error("injected caBundle kept")
	}
	own := parse(t, `{"apiVersion":"admissionregistration.k8s.io/v1","kind":"ValidatingWebhookConfiguration","metadata":{"name":"v",
	  "managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"admissionregistration.k8s.io/v1","fieldsType":"FieldsV1","fieldsV1":{"f:webhooks":{"k:{\"name\":\"a\"}":{"f:clientConfig":{"f:caBundle":{},"f:service":{}}}}}}]},
	  "webhooks":[{"name":"a","clientConfig":{"caBundle":"Q0E=","service":{"name":"s","namespace":"n"}}}]}`)
	run(t, own)
	// checking if a caBundle set with the webhook stayed
	if ws := own.Object["webhooks"].([]any); ws[0].(map[string]any)["clientConfig"].(map[string]any)["caBundle"] == nil {
		t.Error("caBundle set with the webhook dropped")
	}

	// the replicas of a workload an HPA scales
	deploy := parse(t, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"shop"},"spec":{"replicas":4}}`)
	other := parse(t, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"shop"},"spec":{"replicas":4}}`)
	hpa := parse(t, `{"apiVersion":"autoscaling/v2","kind":"HorizontalPodAutoscaler","metadata":{"name":"api","namespace":"shop"},
	  "spec":{"scaleTargetRef":{"apiVersion":"apps/v1","kind":"Deployment","name":"api"},"maxReplicas":5}}`)
	// invoking Process on the two Deployments and the HPA together, its defined in normalize.go
	if _, _, err := (Normalizer{}).Process(context.Background(), []*resource.Object{deploy, other, hpa}); err != nil {
		t.Fatal(err)
	}
	// checking if the scaled Deployment lost its replicas with a finding
	if _, ok, _ := unstructured.NestedFieldNoCopy(deploy.Object, "spec", "replicas"); ok || len(deploy.Findings) != 1 {
		t.Errorf("HPA target replicas kept: %v", deploy.Object["spec"])
	}
	// checking if the other Deployment kept its replicas
	if _, ok, _ := unstructured.NestedFieldNoCopy(other.Object, "spec", "replicas"); !ok {
		t.Error("replicas of a workload without an HPA dropped")
	}

	// defaults the API server adds
	pvc := parse(t, `{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"d","namespace":"shop","finalizers":["kubernetes.io/pvc-protection","example.com/keep"]},"spec":{}}`)
	sts := resource.New(&unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet",
		"metadata": map[string]any{"name": "db", "namespace": "shop"},
		"spec": map[string]any{"updateStrategy": map[string]any{"type": "RollingUpdate",
			"rollingUpdate": map[string]any{"partition": int64(0), "maxUnavailable": int64(1)}}}}})
	pc := parse(t, `{"apiVersion":"scheduling.k8s.io/v1","kind":"PriorityClass","metadata":{"name":"high"},"value":10,"preemptionPolicy":"PreemptLowerPriority"}`)
	cj := parse(t, `{"apiVersion":"batch/v1","kind":"CronJob","metadata":{"name":"r","namespace":"shop"},"spec":{"schedule":"* * * * *","jobTemplate":{"metadata":{},"spec":{}}}}`)
	// going over each object to normalize it
	for _, o := range []*resource.Object{pvc, sts, pc, cj} {
		run(t, o)
	}
	// checking if only the pvc-protection finalizer went
	if f := pvc.GetFinalizers(); len(f) != 1 || f[0] != "example.com/keep" {
		t.Errorf("pvc finalizers %v", f)
	}
	// checking if the default updateStrategy went
	if _, ok := sts.Object["spec"].(map[string]any)["updateStrategy"]; ok {
		t.Error("StatefulSet default updateStrategy kept")
	}
	// checking if the default preemptionPolicy went
	if _, ok := pc.Object["preemptionPolicy"]; ok {
		t.Error("default preemptionPolicy kept")
	}
	// checking if the empty jobTemplate.metadata went
	if _, ok, _ := unstructured.NestedMap(cj.Object, "spec", "jobTemplate", "metadata"); ok {
		t.Error("empty jobTemplate.metadata kept")
	}
}

// check that a CI/CD pipeline's source annotations and the Helm post-renderer's chart repo are removed, theyre stamped at every deploy and provenance and the inventory have read them
func TestPipelineAnnotationsRemoved(t *testing.T) {
	o := parse(t, `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "x", "annotations": {
	  "setdrift.io/source-repo": "https://github.com/acme/shop", "setdrift.io/source-path": "deploy", "setdrift.io/source-branch": "main", "setdrift.io/source-tag": "v1.4.2",
	  "setdrift.io/source-revision": "3f2c1a9", "setdrift.io/deployed-by": "https://github.com/acme/shop/actions/runs/1",
	  "setdrift.io/chart-repo": "https://charts.example.com", "team": "payments"}}}`)
	// checking if every pipeline and chart repo annotation went and the user's stayed
	if got := jsonOf(run(t, o)["metadata"]); got != `{"annotations":{"team":"payments"},"name":"x"}` {
		t.Errorf("metadata: %s", got)
	}
}

// check that a single-stack Service keeps an explicit IPv6 family, while the usual IPv4 default is dropped with its policy
func TestServiceIPFamilies(t *testing.T) {
	// going over each family and whether it should stay
	for fam, keep := range map[string]bool{"IPv4": false, "IPv6": true} {
		o := parse(t, `{"apiVersion": "v1", "kind": "Service", "metadata": {"name": "x"},
		  "spec": {"ipFamilyPolicy": "SingleStack", "ipFamilies": ["`+fam+`"], "ports": [{"port": 80}]}}`)
		spec := run(t, o)["spec"].(map[string]any)
		// checking if ipFamilies stayed only for IPv6
		if _, kept := spec["ipFamilies"]; kept != keep {
			t.Errorf("%s: ipFamilies kept %v, want %v: %v", fam, kept, keep, spec)
		}
	}
}

// check that GKE's automatic NEG annotation and the load balancer controllers' finalizers go, and a NEG annotation set on purpose and other finalizers stay
func TestServicePlatformWrites(t *testing.T) {
	o := parse(t, `{"apiVersion": "v1", "kind": "Service", "metadata": {"name": "web",
	  "annotations": {"cloud.google.com/neg": "{\"ingress\":true}", "cloud.google.com/neg-status": "{\"network_endpoint_groups\":{}}", "team": "shop"},
	  "finalizers": ["service.kubernetes.io/load-balancer-cleanup", "service.eks.amazonaws.com/resources", "acme.com/keep"]},
	  "spec": {"type": "LoadBalancer", "ports": [{"port": 80}]}}`)
	md := run(t, o)["metadata"].(map[string]any)
	ann, _ := md["annotations"].(map[string]any)
	// checking if the automatic NEG annotation and its status went and the user's annotation stayed
	if _, ok := ann["cloud.google.com/neg"]; ok || ann["cloud.google.com/neg-status"] != nil || ann["team"] != "shop" {
		t.Errorf("annotations %v", ann)
	}
	// checking if only the user's finalizer stayed
	if fins, _ := md["finalizers"].([]any); len(fins) != 1 || fins[0] != "acme.com/keep" {
		t.Errorf("finalizers %v", md["finalizers"])
	}
	o = parse(t, `{"apiVersion": "v1", "kind": "Service", "metadata": {"name": "web",
	  "annotations": {"cloud.google.com/neg": "{\"exposed_ports\":{\"80\":{}}}"}}, "spec": {"ports": [{"port": 80}]}}`)
	// checking if a NEG annotation set on purpose stays
	if ann, _ := run(t, o)["metadata"].(map[string]any)["annotations"].(map[string]any); ann["cloud.google.com/neg"] == nil {
		t.Error("a NEG annotation set on purpose should stay")
	}
}

// check that the finalizers operators add themselves go on any kind, and Argo CD's resources finalizers and others stay
func TestOperatorFinalizers(t *testing.T) {
	cases := []struct {
		name, obj string
		want      []any
	}{
		{"crossplane", `{"apiVersion": "s3.aws.upbound.io/v1beta1", "kind": "Bucket", "metadata": {"name": "shop",
		  "finalizers": ["finalizer.managedresource.crossplane.io", "acme.com/keep"]}}`, []any{"acme.com/keep"}},
		{"config connector", `{"apiVersion": "dns.cnrm.cloud.google.com/v1beta1", "kind": "DNSManagedZone", "metadata": {"name": "shop", "namespace": "shop",
		  "finalizers": ["cnrm.cloud.google.com/finalizer", "cnrm.cloud.google.com/deletion-defender"]}}`, nil},
		{"config connector operator", `{"apiVersion": "core.cnrm.cloud.google.com/v1beta1", "kind": "ConfigConnector", "metadata": {"name": "configconnector.core.cnrm.cloud.google.com",
		  "finalizers": ["configconnector.cnrm.cloud.google.com/finalizer"]}}`, nil},
		{"flux", `{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "metadata": {"name": "shop", "namespace": "flux-system",
		  "finalizers": ["finalizers.fluxcd.io"]}}`, nil},
		{"cert-manager and velero", `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "shop", "namespace": "shop",
		  "finalizers": ["finalizer.acme.cert-manager.io", "restores.velero.io/external-resources-finalizer", "external-secrets.io/cleanup"]}}`, nil},
		{"argo cd", `{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application", "metadata": {"name": "shop", "namespace": "argocd",
		  "finalizers": ["resources-finalizer.argocd.argoproj.io/background", "post-delete-finalizer.argocd.argoproj.io"]}}`,
			[]any{"resources-finalizer.argocd.argoproj.io/background"}},
		{"lookalike domain", `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "shop", "namespace": "shop",
		  "finalizers": ["notcrossplane.io/keep", "crossplane.io.acme.com/keep"]}}`, []any{"notcrossplane.io/keep", "crossplane.io.acme.com/keep"}},
	}
	// going through each case to check which finalizers stayed
	for _, c := range cases {
		got, _ := run(t, parse(t, c.obj))["metadata"].(map[string]any)["finalizers"].([]any)
		// checking if the finalizers left are the expected ones
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: finalizers %v, want %v", c.name, got, c.want)
		}
	}
}

// check that the field managers are kept for the snapshot, oldest first, with their names, operations, subresources and times only, and managedFields leaves the manifest
func TestFieldManagersKept(t *testing.T) {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("v1")
	u.SetKind("ConfigMap")
	u.SetNamespace("shop")
	u.SetName("web")
	late, early := metav1.NewTime(time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC)), metav1.NewTime(time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
	fields := &metav1.FieldsV1{}
	fields.SetRawBytes([]byte(`{"f:data":{}}`))
	u.SetManagedFields([]metav1.ManagedFieldsEntry{
		{Manager: "kubectl-edit", Operation: metav1.ManagedFieldsOperationUpdate, Time: &late, FieldsType: "FieldsV1", FieldsV1: fields},
		{Manager: "helm", Operation: metav1.ManagedFieldsOperationApply, Time: &early},
	})
	o := resource.New(u)
	// invoking Process on the object, its defined in normalize.go
	if _, _, err := (Normalizer{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	// checking if managedFields left the manifest
	if len(o.GetManagedFields()) != 0 {
		t.Errorf("managedFields left in the manifest")
	}
	var got []string
	// collecting each kept field manager's name, operation and time
	for _, m := range o.FieldManagers {
		got = append(got, m.Manager+" "+m.Operation+" "+m.GetTime().AsTime().Format(time.RFC3339))
	}
	// checking if they are oldest first
	if want := []string{"helm Apply 2026-11-20T09:00:00Z", "kubectl-edit Update 2026-11-24T06:00:00Z"}; !slices.Equal(got, want) {
		t.Errorf("field managers %v, want %v", got, want)
	}
}

// check that an entry owning a whole finalizers list, as an API server with a deduced schema records it, stays a writer after an operator's finalizer it holds is removed
// and that the same bare list on an object holding no finalizers owns nothing
func TestFieldManagersBareFinalizers(t *testing.T) {
	// each case is the object's finalizers and the field managers kept
	for _, c := range []struct {
		name       string
		finalizers []string
		want       []string
	}{
		{"holding an operator's finalizer", []string{"finalizers.fluxcd.io"}, []string{"flux", "helm"}},
		{"holding none", nil, []string{"helm"}},
	} {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("metrics.acme.io/v1")
		u.SetKind("Shop")
		u.SetNamespace("shop")
		u.SetName("web")
		u.SetFinalizers(c.finalizers)
		bare, data := &metav1.FieldsV1{}, &metav1.FieldsV1{}
		bare.SetRawBytes([]byte(`{"f:metadata":{"f:finalizers":{}}}`))
		data.SetRawBytes([]byte(`{"f:spec":{}}`))
		u.SetManagedFields([]metav1.ManagedFieldsEntry{
			{Manager: "helm", Operation: metav1.ManagedFieldsOperationApply, FieldsType: "FieldsV1", FieldsV1: data},
			{Manager: "flux", Operation: metav1.ManagedFieldsOperationUpdate, FieldsType: "FieldsV1", FieldsV1: bare},
		})
		o := resource.New(u)
		// invoking Process on the object, its defined in normalize.go
		if _, _, err := (Normalizer{}).Process(context.Background(), []*resource.Object{o}); err != nil {
			t.Fatal(err)
		}
		// checking if the operator's finalizer went
		if len(o.GetFinalizers()) != 0 {
			t.Errorf("%s: finalizers %v kept", c.name, o.GetFinalizers())
		}
		var got []string
		// collecting each kept field manager's name
		for _, m := range o.FieldManagers {
			got = append(got, m.Manager)
		}
		// checking if the writers are the expected ones
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: field managers %v, want %v", c.name, got, c.want)
		}
	}
}

// check that an Argo CD Application's operation, written only while it syncs, is removed and its spec kept, and a field named operation on another kind isnt touched
func TestArgoOperation(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application", "metadata": map[string]any{"name": "shop", "namespace": "argocd"},
		"spec":      map[string]any{"project": "default"},
		"operation": map[string]any{"sync": map[string]any{"revision": "abc"}, "initiatedBy": map[string]any{"automated": true}},
	}}
	other := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Job", "metadata": map[string]any{"name": "j", "namespace": "shop"},
		"operation": "migrate",
	}}
	objs := []*resource.Object{resource.New(app), resource.New(other)}
	// invoking Process on both objects, its defined in normalize.go
	if _, _, err := (Normalizer{}).Process(context.Background(), objs); err != nil {
		t.Fatal(err)
	}
	// checking if the Application's operation went
	if _, ok := app.Object["operation"]; ok {
		t.Errorf("the Application's operation was kept")
	}
	// checking if the Application's spec stayed
	if app.Object["spec"] == nil {
		t.Errorf("the Application's spec was removed")
	}
	// checking if the other kind's operation field stayed
	if other.Object["operation"] != "migrate" {
		t.Errorf("another kind's operation field was removed")
	}
}

// check that a webhook's empty selectors go as defaults, AKS's admissions enforcer's two expressions go when its field manager wrote them, and a user's expression stays
func TestWebhookSelectors(t *testing.T) {
	const enforcer = `{"key":"control-plane","operator":"NotIn","values":["true"]},{"key":"kubernetes.azure.com/managedby","operator":"NotIn","values":["aks"]}`
	const users = `{"key":"team","operator":"In","values":["shop"]}`
	// going over each mix of selectors and field managers and the webhooks it should leave
	for _, tc := range []struct {
		name, managers, selector, want string
	}{
		{"empty selectors, the defaults", `[{"manager":"helm","operation":"Apply"}]`, `"namespaceSelector":{},"objectSelector":{}`, `[{"name":"a"}]`},
		{"AKS's expressions, written by the enforcer", `[{"manager":"helm","operation":"Apply"},{"manager":"admissionsenforcer","operation":"Update"}]`,
			`"namespaceSelector":{"matchExpressions":[` + enforcer + `]}`, `[{"name":"a"}]`},
		{"AKS's expressions beside a user's", `[{"manager":"admissionsenforcer","operation":"Update"}]`,
			`"namespaceSelector":{"matchExpressions":[` + users + `,` + enforcer + `]}`, `[{"name":"a","namespaceSelector":{"matchExpressions":[` + users + `]}}]`},
		{"the same expressions, without the enforcer, are the user's", `[{"manager":"helm","operation":"Apply"}]`,
			`"namespaceSelector":{"matchExpressions":[` + enforcer + `]}`, `[{"name":"a","namespaceSelector":{"matchExpressions":[` + enforcer + `]}}]`},
	} {
		o := parse(t, `{"apiVersion":"admissionregistration.k8s.io/v1","kind":"ValidatingWebhookConfiguration",
		  "metadata":{"name":"externalsecret-validate","managedFields":`+tc.managers+`},
		  "webhooks":[{"name":"a",`+tc.selector+`}]}`)
		// checking if the webhooks are as expected
		if got := jsonOf(run(t, o)["webhooks"]); got != tc.want {
			t.Errorf("%s: webhooks %s, want %s", tc.name, got, tc.want)
		}
	}
}

// check that EKS's network policy agent finalizer goes, on another platform no agent removes it and the policy and its namespace never delete, and another finalizer stays
func TestNetworkPolicyFinalizer(t *testing.T) {
	np := parse(t, `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"default-deny","namespace":"shop","finalizers":["networking.k8s.aws/resources","example.com/keep"]},"spec":{"podSelector":{}}}`)
	run(t, np)
	// checking if only the other finalizer stayed
	if f := np.GetFinalizers(); len(f) != 1 || f[0] != "example.com/keep" {
		t.Errorf("finalizers %v", f)
	}
}

// check the defaults a 1.37 API server was seen to fill in on downward API refs, claim templates, PersistentVolumes and webhooks go, and values that differ from them stay
func TestServerDefaults(t *testing.T) {
	// going over each object, as read back from the server, and the part of it that should be left
	for _, c := range []struct{ name, obj, path, want string }{
		{"downward API", `{"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "x"}, "spec": {
		  "containers": [{"name": "a", "image": "app:1", "env": [
		    {"name": "POD", "valueFrom": {"fieldRef": {"apiVersion": "v1", "fieldPath": "metadata.name"}}},
		    {"name": "MEM", "valueFrom": {"resourceFieldRef": {"divisor": "1Mi", "resource": "limits.memory"}}},
		    {"name": "CPU", "valueFrom": {"resourceFieldRef": {"divisor": "0", "resource": "limits.cpu"}}}]}],
		  "volumes": [
		    {"name": "d", "downwardAPI": {"items": [{"path": "name", "fieldRef": {"apiVersion": "v1", "fieldPath": "metadata.name"}}]}},
		    {"name": "p", "projected": {"sources": [{"downwardAPI": {"items": [{"path": "name", "fieldRef": {"apiVersion": "v2", "fieldPath": "metadata.name"}}]}}]}}]}}`,
			"spec", `{"containers":[{"env":[{"name":"POD","valueFrom":{"fieldRef":{"fieldPath":"metadata.name"}}},{"name":"MEM","valueFrom":{"resourceFieldRef":{"divisor":"1Mi","resource":"limits.memory"}}},{"name":"CPU","valueFrom":{"resourceFieldRef":{"resource":"limits.cpu"}}}],"image":"app:1","name":"a"}],"volumes":[{"downwardAPI":{"items":[{"fieldRef":{"fieldPath":"metadata.name"},"path":"name"}]},"name":"d"},{"name":"p","projected":{"sources":[{"downwardAPI":{"items":[{"fieldRef":{"apiVersion":"v2","fieldPath":"metadata.name"},"path":"name"}]}}]}}]}`},
		{"claim template", `{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": {"name": "db"}, "spec": {"serviceName": "db",
		  "volumeClaimTemplates": [{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": {"name": "data"},
		    "spec": {"accessModes": ["ReadWriteOnce"], "volumeMode": "Filesystem"}, "status": {"phase": "Pending"}}]}}`,
			"spec", `{"serviceName":"db","volumeClaimTemplates":[{"metadata":{"name":"data"},"spec":{"accessModes":["ReadWriteOnce"]}}]}`},
		{"persistent volume", `{"apiVersion": "v1", "kind": "PersistentVolume", "metadata": {"name": "pv1", "finalizers": ["kubernetes.io/pv-protection"]},
		  "spec": {"accessModes": ["ReadWriteOnce"], "hostPath": {"path": "/tmp", "type": ""}, "persistentVolumeReclaimPolicy": "Retain", "volumeMode": "Filesystem"}}`,
			"spec", `{"accessModes":["ReadWriteOnce"],"hostPath":{"path":"/tmp"}}`},
		{"persistent volume kept", `{"apiVersion": "v1", "kind": "PersistentVolume", "metadata": {"name": "pv1"},
		  "spec": {"hostPath": {"path": "/tmp", "type": "Directory"}, "persistentVolumeReclaimPolicy": "Delete", "volumeMode": "Block"}}`,
			"spec", `{"hostPath":{"path":"/tmp","type":"Directory"},"persistentVolumeReclaimPolicy":"Delete","volumeMode":"Block"}`},
		{"webhook", `{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "MutatingWebhookConfiguration", "metadata": {"name": "m"},
		  "webhooks": [{"name": "a.acme.com", "failurePolicy": "Fail", "matchPolicy": "Equivalent", "reinvocationPolicy": "Never", "timeoutSeconds": 10,
		    "namespaceSelector": {}, "objectSelector": {}, "rules": [{"operations": ["CREATE"], "scope": "*"}]},
		    {"name": "b.acme.com", "failurePolicy": "Ignore", "matchPolicy": "Exact", "reinvocationPolicy": "IfNeeded", "timeoutSeconds": 5,
		    "rules": [{"operations": ["CREATE"], "scope": "Namespaced"}]}]}`,
			"webhooks", `[{"name":"a.acme.com","rules":[{"operations":["CREATE"]}]},{"failurePolicy":"Ignore","matchPolicy":"Exact","name":"b.acme.com","reinvocationPolicy":"IfNeeded","rules":[{"operations":["CREATE"],"scope":"Namespaced"}],"timeoutSeconds":5}]`},
	} {
		// checking if only the defaults went
		if got := jsonOf(run(t, parse(t, c.obj))[c.path]); got != c.want {
			t.Errorf("%s: got  %s\nwant %s", c.name, got, c.want)
		}
	}
}

// check that a default map holding numbers goes when its numbers are float64, as encoding/json decodes them
func TestNestedNumberDefaults(t *testing.T) {
	// going over workloads whose default update strategy holds a number, and what each leaves of the spec
	for in, want := range map[string]string{
		`{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": {"name": "db"},
		  "spec": {"updateStrategy": {"type": "RollingUpdate", "rollingUpdate": {"partition": 0}}}}`: `{}`,
		`{"apiVersion": "apps/v1", "kind": "DaemonSet", "metadata": {"name": "agent"},
		  "spec": {"updateStrategy": {"type": "RollingUpdate", "rollingUpdate": {"maxSurge": 0, "maxUnavailable": 1}}}}`: `{}`,
		`{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": {"name": "db"},
		  "spec": {"updateStrategy": {"type": "RollingUpdate", "rollingUpdate": {"partition": 2}}}}`: `{"updateStrategy":{"rollingUpdate":{"partition":2},"type":"RollingUpdate"}}`,
	} {
		spec, _ := run(t, parse(t, in))["spec"]
		// checking if the spec went entirely, if so its compared as empty
		if spec == nil {
			spec = map[string]any{}
		}
		// checking if the spec is as expected
		if got := jsonOf(spec); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

// check that equal compares numbers by value at any depth, whatever their type, and never a string with a number
func TestEqualNumbers(t *testing.T) {
	m := func(v any) map[string]any { return map[string]any{"a": []any{map[string]any{"b": v}}} }
	// going over pairs and whether each is equal
	for _, c := range []struct {
		a, b any
		want bool
	}{
		{m(float64(0)), m(int64(0)), true},
		{m(int32(1)), m(json.Number("1")), true},
		{m(int(300)), m(float64(300)), true},
		{m(float64(0.5)), m(int64(0)), false},
		{m("0"), m(int64(0)), false},
		{m(int64(0)), m("0"), false},
		{map[string]any{"a": int64(1)}, map[string]any{"a": int64(1), "b": int64(2)}, false},
		{[]any{int64(1)}, []any{float64(1), float64(2)}, false},
	} {
		// checking if equal gives the expected answer both ways round
		if equal(c.a, c.b) != c.want || equal(c.b, c.a) != c.want {
			t.Errorf("equal(%v, %v) should be %v", jsonOf(c.a), jsonOf(c.b), c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
