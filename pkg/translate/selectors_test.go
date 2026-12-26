// tests the cloud key pass never removes a label a selector in the export selects on, and still removes the labels none does

package translate

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// the GKE keys the tests put on objects, two Pod labels and a Namespace label from the catalog, each removed on EKS when nothing selects on it
const (
	model     = "ai.gke.io/model"
	server    = "ai.gke.io/inference-server"
	dataplane = "networking.gke.io/dataplane-mode"
)

// guarded is one object's label a test expects kept or removed, by kind, name and the JSON pointer of the label
type guarded struct {
	kind, name, path string
	kept             bool
}

// tmplModel is the pointer of the model label in a workload's Pod template
var tmplModel = "/spec/template/metadata/labels/ai.gke.io~1model"

// selectedLabelsCase is one case of TestSelectedLabelsKept, the documents of the export and the labels it expects kept or removed
type selectedLabelsCase struct {
	name string
	docs []string
	want []guarded
}

// selectedLabelsCases are TestSelectedLabelsKept's cases
var selectedLabelsCases = []selectedLabelsCase{
	{
		name: "Deployment matchLabels on its own template label",
		docs: []string{selDeployment("web", "{matchLabels: {app: web, ai.gke.io/model: gemma}}", "")},
		want: []guarded{{"Deployment", "web", tmplModel, true}},
	},
	{
		name: "StatefulSet matchLabels",
		docs: []string{workload("apps/v1", "StatefulSet", "db", "{matchLabels: {ai.gke.io/model: gemma}}", "serviceName: db")},
		want: []guarded{{"StatefulSet", "db", tmplModel, true}},
	},
	{
		name: "DaemonSet matchExpressions In",
		docs: []string{workload("apps/v1", "DaemonSet", "agent", "{matchExpressions: [{key: ai.gke.io/model, operator: In, values: [gemma]}]}", "")},
		want: []guarded{{"DaemonSet", "agent", tmplModel, true}},
	},
	{
		name: "ReplicaSet matchExpressions NotIn",
		docs: []string{workload("apps/v1", "ReplicaSet", "web-1", "{matchExpressions: [{key: ai.gke.io/model, operator: NotIn, values: [llama]}]}", "")},
		want: []guarded{{"ReplicaSet", "web-1", tmplModel, true}},
	},
	{
		name: "Job matchExpressions Exists",
		docs: []string{workload("batch/v1", "Job", "train", "{matchExpressions: [{key: ai.gke.io/model, operator: Exists}]}", "manualSelector: true")},
		want: []guarded{{"Job", "train", tmplModel, true}},
	},
	{
		name: "Deployment matchExpressions DoesNotExist on another workload's label",
		docs: []string{
			selDeployment("web", "{matchLabels: {app: web}, matchExpressions: [{key: ai.gke.io/model, operator: DoesNotExist}]}", ""),
			selDeployment("infer", "{matchLabels: {app: infer}}", ""),
		},
		want: []guarded{{"Deployment", "infer", tmplModel, true}, {"Deployment", "web", tmplModel, true}},
	},
	{
		name: "CronJob jobTemplate selector",
		docs: []string{`
apiVersion: batch/v1
kind: CronJob
metadata: {name: nightly, namespace: shop}
spec:
  schedule: "0 2 * * *"
  jobTemplate:
    spec:
      manualSelector: true
      selector: {matchLabels: {ai.gke.io/model: gemma}}
      template:
        metadata: {labels: {app: nightly, ai.gke.io/model: gemma}}
        spec: {restartPolicy: Never, containers: [{name: run, image: acme/shop}]}`},
		want: []guarded{{"CronJob", "nightly", "/spec/jobTemplate/spec/template/metadata/labels/ai.gke.io~1model", true}},
	},
	{
		name: "ReplicationController plain map selector",
		docs: []string{workload("v1", "ReplicationController", "legacy", "{ai.gke.io/model: gemma}", "")},
		want: []guarded{{"ReplicationController", "legacy", tmplModel, true}},
	},
	{
		name: "Service selector on a Deployment in another file",
		docs: []string{selDeployment("web", "{matchLabels: {app: web}}", ""), `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {ai.gke.io/model: gemma}, ports: [{port: 80}]}`},
		want: []guarded{{"Deployment", "web", tmplModel, true}},
	},
	{
		name: "NetworkPolicy podSelector",
		docs: []string{selDeployment("web", "{matchLabels: {app: web}}", ""), netpol("{podSelector: {matchLabels: {ai.gke.io/model: gemma}}, policyTypes: [Ingress]}")},
		want: []guarded{{"Deployment", "web", tmplModel, true}},
	},
	{
		name: "NetworkPolicy ingress from podSelector",
		docs: []string{selDeployment("web", "{matchLabels: {app: web}}", ""), netpol("{podSelector: {}, ingress: [{from: [{podSelector: {matchLabels: {ai.gke.io/model: gemma}}}]}]}")},
		want: []guarded{{"Deployment", "web", tmplModel, true}},
	},
	{
		name: "NetworkPolicy egress to namespaceSelector on a Namespace's label",
		docs: []string{namespace("payments", dataplane+": advanced"), netpol("{podSelector: {}, egress: [{to: [{namespaceSelector: {matchExpressions: [{key: networking.gke.io/dataplane-mode, operator: In, values: [advanced]}]}}]}]}")},
		want: []guarded{{"Namespace", "payments", "/metadata/labels/networking.gke.io~1dataplane-mode", true}},
	},
	{
		name: "NetworkPolicy peer in another namespace through namespaceSelector",
		docs: []string{
			namespace("payments", "team: pay"),
			strings.Replace(selDeployment("api", "{matchLabels: {app: api}}", ""), "namespace: shop", "namespace: payments", 1),
			netpol("{podSelector: {}, egress: [{to: [{namespaceSelector: {matchLabels: {team: pay}}, podSelector: {matchLabels: {ai.gke.io/model: gemma}}}]}]}"),
		},
		want: []guarded{{"Deployment", "api", tmplModel, true}},
	},
	{
		name: "PodDisruptionBudget selector",
		docs: []string{selDeployment("web", "{matchLabels: {app: web}}", ""), `
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {name: web, namespace: shop}
spec: {minAvailable: 1, selector: {matchLabels: {ai.gke.io/model: gemma}}}`},
		want: []guarded{{"Deployment", "web", tmplModel, true}},
	},
	{
		name: "topologySpreadConstraints labelSelector in the Pod template",
		docs: []string{selDeployment("web", "{matchLabels: {app: web}}", `
      topologySpreadConstraints:
      - {maxSkew: 1, topologyKey: topology.kubernetes.io/zone, whenUnsatisfiable: DoNotSchedule, labelSelector: {matchLabels: {ai.gke.io/model: gemma}}}`)},
		want: []guarded{{"Deployment", "web", tmplModel, true}},
	},
	{
		name: "podAffinity labelSelector in the Pod template",
		docs: []string{selDeployment("web", "{matchLabels: {app: web}}", `
      affinity:
        podAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
          - {topologyKey: kubernetes.io/hostname, labelSelector: {matchExpressions: [{key: ai.gke.io/model, operator: Exists}]}}`)},
		want: []guarded{{"Deployment", "web", tmplModel, true}},
	},
	{
		name: "podAntiAffinity namespaceSelector on a Namespace's label",
		docs: []string{namespace("payments", dataplane+": advanced"), selDeployment("web", "{matchLabels: {app: web}}", `
      affinity:
        podAntiAffinity:
          preferredDuringSchedulingIgnoredDuringExecution:
          - weight: 1
            podAffinityTerm: {topologyKey: kubernetes.io/hostname, labelSelector: {matchLabels: {app: web}}, namespaceSelector: {matchLabels: {networking.gke.io/dataplane-mode: advanced}}}`)},
		want: []guarded{{"Namespace", "payments", "/metadata/labels/networking.gke.io~1dataplane-mode", true}, {"Deployment", "web", tmplModel, false}},
	},
	{
		name: "Argo Rollout selector on a Pod's label",
		docs: []string{pod("canary"), `
apiVersion: argoproj.io/v1alpha1
kind: Rollout
metadata: {name: web, namespace: shop}
spec: {selector: {matchLabels: {ai.gke.io/model: gemma}}}`},
		want: []guarded{{"Pod", "canary", "/metadata/labels/ai.gke.io~1model", true}},
	},
	{
		name: "CiliumNetworkPolicy endpointSelector with a source prefix",
		docs: []string{pod("canary"), `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: web, namespace: shop}
spec: {endpointSelector: {matchLabels: {k8s:ai.gke.io/model: gemma}}}`},
		want: []guarded{{"Pod", "canary", "/metadata/labels/ai.gke.io~1model", true}},
	},
	{
		name: "CiliumNetworkPolicy toEndpoints on a Namespace's label",
		docs: []string{namespace("payments", dataplane+": advanced"), `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: web, namespace: shop}
spec:
  endpointSelector: {}
  egress: [{toEndpoints: [{matchLabels: {k8s:io.cilium.k8s.namespace.labels.networking.gke.io/dataplane-mode: advanced}}]}]`},
		want: []guarded{{"Namespace", "payments", "/metadata/labels/networking.gke.io~1dataplane-mode", true}},
	},
	{
		name: "Calico NetworkPolicy string selector",
		docs: []string{pod("canary"), `
apiVersion: projectcalico.org/v3
kind: NetworkPolicy
metadata: {name: web, namespace: shop}
spec: {selector: "app == 'canary' && has(ai.gke.io/model)", types: [Ingress]}`},
		want: []guarded{{"Pod", "canary", "/metadata/labels/ai.gke.io~1model", true}},
	},
	{
		name: "Calico GlobalNetworkPolicy namespaceSelector on a Namespace's label",
		docs: []string{namespace("payments", dataplane+": advanced"), `
apiVersion: crd.projectcalico.org/v1
kind: GlobalNetworkPolicy
metadata: {name: web}
spec:
  selector: all()
  egress: [{action: Allow, destination: {namespaceSelector: "networking.gke.io/dataplane-mode in {'advanced'}"}}]`},
		want: []guarded{{"Namespace", "payments", "/metadata/labels/networking.gke.io~1dataplane-mode", true}},
	},
	{
		name: "Calico selector that doesnt parse still guards its keys",
		docs: []string{pod("canary"), `
apiVersion: projectcalico.org/v3
kind: NetworkPolicy
metadata: {name: web, namespace: shop}
spec: {selector: "ai.gke.io/model ~= 'gemma'"}`},
		want: []guarded{{"Pod", "canary", "/metadata/labels/ai.gke.io~1model", true}},
	},
	{
		name: "Calico selector on other labels",
		docs: []string{pod("canary"), `
apiVersion: projectcalico.org/v3
kind: NetworkPolicy
metadata: {name: web, namespace: shop}
spec: {selector: "app == 'canary' && !has(tier)"}`},
		want: []guarded{{"Pod", "canary", "/metadata/labels/ai.gke.io~1model", false}},
	},
	{
		name: "selector on a label with an empty value",
		docs: []string{selDeployment("web", "{matchLabels: {app: web}}", ""), `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {ai.gke.io/model: ""}, ports: [{port: 80}]}`},
		want: []guarded{{"Deployment", "web", tmplModel, true}},
	},
	{
		name: "label on the workload itself, not its template, that a selector uses",
		docs: []string{strings.Replace(selDeployment("web", "{matchLabels: {app: web}}", ""), "namespace: shop}", "namespace: shop, labels: {gke.io/zone: a}}", 1), `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {gke.io/zone: a}, ports: [{port: 80}]}`},
		want: []guarded{{"Deployment", "web", "/metadata/labels/gke.io~1zone", true}, {"Deployment", "web", tmplModel, false}},
	},
	{
		name: "HorizontalPodAutoscaler selects no labels, it scales by name",
		docs: []string{selDeployment("web", "{matchLabels: {app: web}}", ""), `
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata: {name: web, namespace: shop}
spec: {scaleTargetRef: {apiVersion: apps/v1, kind: Deployment, name: web}, minReplicas: 1, maxReplicas: 3}`},
		want: []guarded{{"Deployment", "web", tmplModel, false}},
	},
	{
		name: "no selector uses the label",
		docs: []string{namespace("payments", dataplane+": advanced"), selDeployment("web", "{matchLabels: {app: web}}", ""), pod("canary"), `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}, ports: [{port: 80}]}`, netpol("{podSelector: {matchLabels: {app: web}}, ingress: [{from: [{namespaceSelector: {matchLabels: {team: pay}}}]}]}")},
		want: []guarded{
			{"Namespace", "payments", "/metadata/labels/networking.gke.io~1dataplane-mode", false},
			{"Deployment", "web", tmplModel, false},
			{"Pod", "canary", "/metadata/labels/ai.gke.io~1model", false},
		},
	},
}

// check that a GKE label is kept and noted on EKS when any selector in the export selects on it, and removed when none does
// each case is one selector kind, with every matchExpressions operator, and one where nothing selects on the label
func TestSelectedLabelsKept(t *testing.T) {
	for _, c := range selectedLabelsCases {
		t.Run(c.name, func(t *testing.T) {
			var objs []*unstructured.Unstructured
			for _, d := range c.docs {
				objs = append(objs, u(t, d))
			}
			r, err := Translate(objs, platform.GKE, platform.EKS, load(t), nil, Source{})
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range c.want {
				// invoking checkGuarded for the label's patch and notes, its defined below
				checkGuarded(t, r, objs, w)
			}
		})
	}
}

// checkGuarded checks one label a case expects kept with a note naming its selector, or removed with no such note
func checkGuarded(t *testing.T, r *Result, objs []*unstructured.Unstructured, w guarded) {
	t.Helper()
	notes := strings.Join(r.Notes, "\n")
	p := patchFor(r, w.kind, w.name)
	var op *Op
	if p != nil {
		op = opAt(p, w.path)
	}
	key := strings.ReplaceAll(w.path[strings.LastIndex(w.path, "/")+1:], "~1", "/")
	ref := w.kind + " " + w.name
	if w.kind != "Namespace" {
		ref = w.kind + " " + objNamespace(objs, w.kind, w.name) + "/" + w.name
	}
	noted := slices.ContainsFunc(r.Notes, func(n string) bool {
		return strings.HasPrefix(n, ref+":") && strings.Contains(n, key) && strings.Contains(n, "selects on it")
	})
	if w.kept {
		// checking if the label stays and the note names it and the selector
		if op != nil {
			t.Errorf("%s %s: %s removed though a selector uses it: %+v", w.kind, w.name, key, op)
		}
		if !noted {
			t.Errorf("%s %s: %s kept with no note, notes:\n%s", w.kind, w.name, key, notes)
		}
		return
	}
	// checking if the label nothing selects on goes, with no selector note
	if op == nil || op.Op != "remove" {
		t.Errorf("%s %s: %s not removed, patch %+v", w.kind, w.name, key, p)
	}
	if noted {
		t.Errorf("%s %s: %s noted as selected, notes:\n%s", w.kind, w.name, key, notes)
	}
}

// check that annotations are removed whatever selects on a label of the same key, since no selector reads an annotation
func TestSelectorsLeaveAnnotations(t *testing.T) {
	r, err := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop, annotations: {ai.gke.io/model: gemma}}
spec:
  selector: {matchLabels: {ai.gke.io/model: gemma}}
  template:
    metadata: {labels: {ai.gke.io/model: gemma}, annotations: {ai.gke.io/model: gemma}}
    spec: {containers: [{name: web, image: acme/shop}]}`)}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Deployment", "web")
	if p == nil {
		t.Fatal("no patch for Deployment web")
	}
	// checking if both annotations go and the label stays
	for _, path := range []string{"/metadata/annotations/ai.gke.io~1model", "/spec/template/metadata/annotations/ai.gke.io~1model"} {
		if op := opAt(p, path); op == nil || op.Op != "remove" {
			t.Errorf("%s not removed: %+v", path, p.Ops)
		}
	}
	if op := opAt(p, tmplModel); op != nil {
		t.Errorf("selected label removed: %+v", op)
	}
}

// check that the objects' order makes no difference, a selector read after the label it selects on still keeps it
func TestSelectedLabelsAnyOrder(t *testing.T) {
	docs := []string{
		namespace("payments", dataplane+": advanced"),
		selDeployment("web", "{matchLabels: {app: web}}", ""),
		selDeployment("api", "{matchLabels: {app: api}}", ""),
		`
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {ai.gke.io/model: gemma}, ports: [{port: 80}]}`,
		netpol("{podSelector: {}, egress: [{to: [{namespaceSelector: {matchLabels: {networking.gke.io/dataplane-mode: advanced}}}]}]}"),
	}
	var first *Result
	// going through every rotation and its reverse, so each object comes first and last
	for i := range docs {
		for _, rev := range []bool{false, true} {
			order := append(slices.Clone(docs[i:]), docs[:i]...)
			if rev {
				slices.Reverse(order)
			}
			var objs []*unstructured.Unstructured
			for _, d := range order {
				objs = append(objs, u(t, d))
			}
			r, err := Translate(objs, platform.GKE, platform.EKS, load(t), nil, Source{})
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(r.Notes)
			if first == nil {
				first = r
				// checking if the first order kept both labels, so the others are compared with a right answer
				for _, p := range r.Patches {
					if slices.ContainsFunc(p.Ops, func(op Op) bool {
						return strings.Contains(op.Path, "ai.gke.io~1model") || strings.Contains(op.Path, "dataplane")
					}) {
						t.Fatalf("%s %s: a selected label removed: %+v", p.Kind, p.Name, p.Ops)
					}
				}
				continue
			}
			if !reflect.DeepEqual(r.Patches, first.Patches) || !reflect.DeepEqual(r.Notes, first.Notes) {
				t.Errorf("rotation %d reversed %v differs:\n%+v\n%v\nfrom\n%+v\n%v", i, rev, r.Patches, r.Notes, first.Patches, first.Notes)
			}
		}
	}
}

// check that a leftover workload identity key is said when the translation keeps no identity, and not when it keeps one
func TestLeftoverIdentityKeyNoted(t *testing.T) {
	dep := `
apiVersion: apps/v1
kind: Deployment
metadata: {name: orders, namespace: shop}
spec:
  selector: {matchLabels: {app: orders}}
  template:
    metadata: {labels: {app: orders, azure.workload.identity/use: "true"}}
    spec: {serviceAccountName: orders, containers: [{name: orders, image: acme/shop}]}`
	sa := `
apiVersion: v1
kind: ServiceAccount
metadata: {name: orders, namespace: shop, annotations: {azure.workload.identity/client-id: 00000000-0000-0000-0000-000000000000}}`
	leftover := func(r *Result) bool {
		return slices.ContainsFunc(r.Notes, func(n string) bool {
			return strings.HasPrefix(n, "Deployment shop/orders:") && strings.Contains(n, "azure.workload.identity/use") && strings.Contains(n, "keeps no cloud identity")
		})
	}
	// with no ServiceAccount in the export, no identity is kept, so the label is said
	r, err := Translate([]*unstructured.Unstructured{u(t, dep)}, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if !leftover(r) {
		t.Errorf("leftover identity label not said, notes: %v", r.Notes)
	}
	// checking if the label is left in place either way, its the identity mapping's
	if p := patchFor(r, "Deployment", "orders"); p != nil && opAt(p, "/spec/template/metadata/labels/azure.workload.identity~1use") != nil {
		t.Errorf("identity label touched: %+v", p.Ops)
	}
	// with the ServiceAccount's identity kept, keep-source by default, the label is the identity's and not said
	r, err = Translate([]*unstructured.Unstructured{u(t, dep), u(t, sa)}, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Identities) == 0 {
		t.Fatalf("no identity kept, decisions %+v", r.Decisions)
	}
	if leftover(r) {
		t.Errorf("identity label said though an identity is kept, notes: %v", r.Notes)
	}
}

// check that a small export translated end to end, written and built as kustomize applies it, keeps every selector matching what it matched
// each workload's selector still matches its own template, each Service, NetworkPolicy and PodDisruptionBudget selects the same Pods, and a namespaceSelector the same Namespaces
// a server-side dry run isnt available in a unit test, so the matching is checked the way the API server and controllers do it
func TestSelectorsMatchAfterTranslate(t *testing.T) {
	docs := []string{
		namespace("shop", "team: shop"),
		namespace("payments", dataplane+": advanced"),
		selDeployment("web", "{matchLabels: {app: web, ai.gke.io/model: gemma}}", ""),
		strings.Replace(selDeployment("api", "{matchLabels: {app: api}}", ""), "namespace: shop", "namespace: payments", 1),
		workload("apps/v1", "StatefulSet", "db", "{matchLabels: {app: db}}", "serviceName: db"),
		`
apiVersion: v1
kind: Service
metadata: {name: models, namespace: shop}
spec: {selector: {ai.gke.io/model: gemma}, ports: [{port: 80}]}`,
		`
apiVersion: v1
kind: Service
metadata: {name: db, namespace: shop}
spec: {selector: {app: db}, ports: [{port: 5432}]}`,
		netpol("{podSelector: {matchLabels: {app: db}}, ingress: [{from: [{namespaceSelector: {matchLabels: {networking.gke.io/dataplane-mode: advanced}}}]}]}"),
		`
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {name: db, namespace: shop}
spec: {minAvailable: 1, selector: {matchLabels: {app: db}}}`,
	}
	var objs []*unstructured.Unstructured
	for _, d := range docs {
		objs = append(objs, u(t, d))
	}
	before := selections(t, objs)
	out := translated(t, objs, platform.GKE, platform.EKS)
	after := selections(t, out)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("selectors match differently after translate:\nbefore %v\nafter  %v", before, after)
	}
	// checking if each workload's selector still matches its own template, the API server refuses one that doesnt
	for _, o := range out {
		sel, ok, _ := unstructured.NestedMap(o.Object, "spec", "selector")
		tmpl, _, _ := unstructured.NestedStringMap(o.Object, "spec", "template", "metadata", "labels")
		if !ok || tmpl == nil {
			continue
		}
		if !selector(t, sel).Matches(labels.Set(tmpl)) {
			t.Errorf("%s %s: selector %v no longer matches its template's labels %v", o.GetKind(), o.GetName(), sel, tmpl)
		}
	}
	// checking if the label nothing selects on went from every workload, so the test proves the pass ran
	// and the model label, which a selector uses, stayed on every one, the guard reads the whole export, not one namespace
	for _, ref := range [][2]string{{"Deployment", "web"}, {"Deployment", "api"}, {"StatefulSet", "db"}} {
		tmpl, _, _ := unstructured.NestedStringMap(find(out, ref[0], ref[1]).Object, "spec", "template", "metadata", "labels")
		if _, ok := tmpl[server]; ok {
			t.Errorf("%s %s: unselected %s kept: %v", ref[0], ref[1], server, tmpl)
		}
		if _, ok := tmpl[model]; !ok {
			t.Errorf("%s %s: selected %s removed: %v", ref[0], ref[1], model, tmpl)
		}
	}
	if find(out, "Namespace", "payments").GetLabels()[dataplane] == "" {
		t.Errorf("Namespace payments lost its selected %s", dataplane)
	}
}

// check that RESTORE.md says what removing a label means outside the export and on a round trip, when the pass removed any
func TestRestoreSaysRemovedKeys(t *testing.T) {
	objs := []*unstructured.Unstructured{u(t, selDeployment("web", "{matchLabels: {app: web}}", ""))}
	root := writeSet(t, objs)
	r, err := Translate(objs, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if r.KeysRemoved == 0 {
		t.Fatal("nothing removed")
	}
	if err := Write(root, r, []string{"set"}, "test", RestoreInfo{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(r.Dir), "RESTORE.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Tooling outside the export that selects on a removed label stops matching", "A removed key doesn't come back on a round trip, so translate back from the original export instead"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("RESTORE.md doesn't say %q", want)
		}
	}
}

// selections takes objects and gives back what each Service, NetworkPolicy and PodDisruptionBudget selects, the Pod templates by kind and name and the Namespaces by name
func selections(t *testing.T, objs []*unstructured.Unstructured) map[string][]string {
	t.Helper()
	type podOf struct {
		ref, ns string
		labels  labels.Set
	}
	var pods []podOf
	nss := map[string]labels.Set{}
	for _, o := range objs {
		if o.GetKind() == "Namespace" {
			nss[o.GetName()] = labels.Set(o.GetLabels())
			continue
		}
		if tmpl, ok, _ := unstructured.NestedStringMap(o.Object, "spec", "template", "metadata", "labels"); ok {
			pods = append(pods, podOf{o.GetKind() + " " + o.GetName(), o.GetNamespace(), labels.Set(tmpl)})
		}
	}
	out := map[string][]string{}
	pick := func(ref, ns string, sel labels.Selector) {
		for _, p := range pods {
			if p.ns == ns && sel.Matches(p.labels) {
				out[ref] = append(out[ref], p.ref)
			}
		}
	}
	for _, o := range objs {
		ref := o.GetKind() + " " + o.GetName()
		switch o.GetKind() {
		case "Service":
			s, _, _ := unstructured.NestedStringMap(o.Object, "spec", "selector")
			pick(ref, o.GetNamespace(), labels.SelectorFromSet(s))
		case "PodDisruptionBudget":
			s, _, _ := unstructured.NestedMap(o.Object, "spec", "selector")
			pick(ref, o.GetNamespace(), selector(t, s))
		case "NetworkPolicy":
			s, _, _ := unstructured.NestedMap(o.Object, "spec", "podSelector")
			pick(ref, o.GetNamespace(), selector(t, s))
			rules, _, _ := unstructured.NestedSlice(o.Object, "spec", "ingress")
			// going through each peer's namespaceSelector, for the Namespaces it lets in
			for _, rule := range rules {
				from, _, _ := unstructured.NestedSlice(rule.(map[string]any), "from")
				for _, peer := range from {
					ns, ok, _ := unstructured.NestedMap(peer.(map[string]any), "namespaceSelector")
					if !ok {
						continue
					}
					for name, l := range nss {
						if selector(t, ns).Matches(l) {
							out[ref+" namespaces"] = append(out[ref+" namespaces"], name)
						}
					}
				}
			}
		}
	}
	for k := range out {
		slices.Sort(out[k])
		if len(out[k]) == 0 {
			t.Fatalf("%s selects nothing, the test export is wrong", k)
		}
	}
	return out
}

// selector takes a label selector as an object holds it and gives back the selector the API server would match with
func selector(t *testing.T, m map[string]any) labels.Selector {
	t.Helper()
	var ls metav1.LabelSelector
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, &ls); err != nil {
		t.Fatal(err)
	}
	s, err := metav1.LabelSelectorAsSelector(&ls)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// objNamespace takes objects, a kind and a name and gives back that object's namespace
func objNamespace(objs []*unstructured.Unstructured, kind, name string) string {
	if o := find(objs, kind, name); o != nil {
		return o.GetNamespace()
	}
	return ""
}

// selDeployment writes a Deployment in shop with the selector given, whose Pod template has the app label and the GKE model label, and more of the Pod spec if given
func selDeployment(name, sel, spec string) string {
	return workload("apps/v1", "Deployment", name, sel, "") + spec
}

// workload writes a workload of a kind in shop with the selector and extra spec given, whose Pod template has the app label and two GKE labels, model and inference server
func workload(api, kind, name, sel, extra string) string {
	if extra != "" {
		extra = "\n  " + extra
	}
	restart := ""
	if kind == "Job" {
		restart = "restartPolicy: Never\n      "
	}
	return `
apiVersion: ` + api + `
kind: ` + kind + `
metadata: {name: ` + name + `, namespace: shop}
spec:
  selector: ` + sel + extra + `
  template:
    metadata: {labels: {app: ` + name + `, ai.gke.io/model: gemma, ai.gke.io/inference-server: vllm}}
    spec:
      ` + restart + `containers: [{name: ` + name + `, image: acme/shop}]`
}

// pod writes a Pod in shop with the GKE model label
func pod(name string) string {
	return `
apiVersion: v1
kind: Pod
metadata: {name: ` + name + `, namespace: shop, labels: {app: ` + name + `, ai.gke.io/model: gemma}}
spec: {containers: [{name: ` + name + `, image: acme/shop}]}`
}

// namespace writes a Namespace with one label, given as key: value
func namespace(name, label string) string {
	return `
apiVersion: v1
kind: Namespace
metadata: {name: ` + name + `, labels: {` + label + `}}`
}

// netpol writes a NetworkPolicy in shop with the spec given
func netpol(spec string) string {
	return `
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: web, namespace: shop}
spec: ` + spec
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
