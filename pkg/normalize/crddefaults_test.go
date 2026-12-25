// tests removing the defaults a CustomResourceDefinition's schema filled into custom resources, against Karpenter's and cert-manager's real definitions

package normalize

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// loadCRD reads a CustomResourceDefinition from testdata/crds, as the collector would give it
func loadCRD(t *testing.T, name string) *resource.Object {
	t.Helper()
	raw, err := os.ReadFile("testdata/crds/" + name)
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{}
	// invoking yaml.Unmarshal to read the definition through json, as the API server sends it, its defined in sigs.k8s.io/yaml
	if err := yaml.Unmarshal(raw, &u.Object); err != nil {
		t.Fatal(err)
	}
	return resource.New(u)
}

// normalizeWith normalizes the custom resource together with the given CustomResourceDefinitions and gives back its fields as json
func normalizeWith(t *testing.T, cr string, crds ...*resource.Object) string {
	t.Helper()
	o := parse(t, cr)
	// invoking Process on the resource and the definitions, its defined in normalize.go
	if _, _, err := (Normalizer{}).Process(context.Background(), append([]*resource.Object{o}, crds...)); err != nil {
		t.Fatal(err)
	}
	return jsonOf(o.Object)
}

// nodePool gives back a NodePool as the API server returns it from a minimal manifest, with the given disruption and managedFields json
func nodePool(disruption, managed string) string {
	return `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"shop"` + managed + `},
	  "spec":{"disruption":` + disruption + `,
	    "template":{"spec":{"expireAfter":"720h","nodeClassRef":{"group":"karpenter.k8s.aws","kind":"EC2NodeClass","name":"shop"},
	      "requirements":[{"key":"kubernetes.io/arch","operator":"In","values":["amd64"]}]}}}}`
}

// filledDisruption is spec.disruption after the API server filled it in from the schema, with nothing of it sent
const filledDisruption = `{"budgets":[{"nodes":"10%"}],"consolidateAfter":"0s","consolidationPolicy":"WhenEmptyOrUnderutilized"}`

// appliedTemplate is the managedFields kubectl apply --server-side writes for the minimal NodePool, from a kind cluster
const appliedTemplate = `"f:template":{"f:spec":{"f:nodeClassRef":{"f:group":{},"f:kind":{},"f:name":{}},"f:requirements":{}}}`

// minimalTemplate is the minimal NodePool's spec.template, what stays of it once the defaults go
const minimalTemplate = `"template":{"spec":{"nodeClassRef":{"group":"karpenter.k8s.aws","kind":"EC2NodeClass","name":"shop"},` +
	`"requirements":[{"key":"kubernetes.io/arch","operator":"In","values":["amd64"]}]}}`

// applied gives back managedFields json for one server-side apply by kubectl that owns the given spec fields
func applied(spec string) string {
	return `,"managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1",
	  "fieldsV1":{"f:spec":{` + spec + `}}}]`
}

// check that the defaults of a NodePool applied from a minimal manifest go, in full where no one owns any of it and leaf by leaf where the user set part
func TestCRDDefaultsNodePool(t *testing.T) {
	crd := loadCRD(t, "karpenter-nodepools.yaml")
	tests := []struct {
		name, disruption, managed, want string
	}{
		{
			name: "nothing sent", disruption: filledDisruption, managed: applied(appliedTemplate),
			want: `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"shop"},"spec":{` + minimalTemplate + `}}`,
		},
		{
			// the user set consolidateAfter, the budgets and the policy the API server filled in go, consolidateAfter and its parent stay
			name: "part sent", disruption: `{"budgets":[{"nodes":"10%"}],"consolidateAfter":"5m","consolidationPolicy":"WhenEmptyOrUnderutilized"}`,
			managed: applied(`"f:disruption":{"f:consolidateAfter":{}},` + appliedTemplate),
			want:    `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"shop"},"spec":{"disruption":{"consolidateAfter":"5m"},` + minimalTemplate + `}}`,
		},
		{
			// the user set the default value itself, it was sent so it stays, and with disruption sent its own default doesnt apply, so theres no consolidateAfter
			name: "default sent", disruption: `{"budgets":[{"nodes":"10%"}],"consolidationPolicy":"WhenEmptyOrUnderutilized"}`,
			managed: applied(`"f:disruption":{"f:consolidationPolicy":{}},` + appliedTemplate),
			want:    `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"shop"},"spec":{"disruption":{"consolidationPolicy":"WhenEmptyOrUnderutilized"},` + minimalTemplate + `}}`,
		},
		{
			// a budget the user wrote replaces the default list, and the list is atomic, so all of it stays
			name: "budgets sent", disruption: `{"budgets":[{"nodes":"10%"}],"consolidationPolicy":"WhenEmptyOrUnderutilized"}`,
			managed: applied(`"f:disruption":{"f:budgets":{}},` + appliedTemplate),
			want:    `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"shop"},"spec":{"disruption":{"budgets":[{"nodes":"10%"}]},` + minimalTemplate + `}}`,
		},
		{
			// a value other than the default that no one owns isnt a default, so it stays
			// consolidateAfter stays too, only disruption's own default gives it, and the API server applies that only when disruption is missing
			name: "other value", disruption: `{"budgets":[{"nodes":"10%"}],"consolidateAfter":"0s","consolidationPolicy":"WhenEmpty"}`,
			managed: applied(appliedTemplate),
			want:    `{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"name":"shop"},"spec":{"disruption":{"consolidateAfter":"0s","consolidationPolicy":"WhenEmpty"},` + minimalTemplate + `}}`,
		},
	}
	// going through each case
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// checking if only what was sent is left
			if got := normalizeWith(t, nodePool(tc.disruption, tc.managed), crd); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// check that a NodePool keeps its defaults when theres no proof no one sent them, or nothing to compare them with
func TestCRDDefaultsKept(t *testing.T) {
	crd := loadCRD(t, "karpenter-nodepools.yaml")
	// kubectl create and client-side apply are updates, the API server records the defaults it filled in as theirs, from a kind cluster
	update := func(manager string) string {
		return `,"managedFields":[{"manager":"` + manager + `","operation":"Update","apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1",
		  "fieldsV1":{"f:spec":{".":{},"f:disruption":{".":{},"f:budgets":{},"f:consolidateAfter":{},"f:consolidationPolicy":{}},
		  "f:template":{".":{},"f:spec":{".":{},"f:expireAfter":{},"f:nodeClassRef":{".":{},"f:group":{},"f:kind":{},"f:name":{}},"f:requirements":{}}}}}}]`
	}
	full := `"spec":{"disruption":` + filledDisruption + `,"template":{"spec":{"expireAfter":"720h",`
	tests := []struct {
		name string
		obj  string
		crds []*resource.Object
	}{
		{name: "from files", obj: nodePool(filledDisruption, ""), crds: []*resource.Object{crd}},
		{name: "no definition", obj: nodePool(filledDisruption, applied(appliedTemplate))},
		{name: "kubectl create", obj: nodePool(filledDisruption, update("kubectl-create")), crds: []*resource.Object{crd}},
		{name: "client-side apply without annotation", obj: nodePool(filledDisruption, update("kubectl-client-side-apply")), crds: []*resource.Object{crd}},
		{name: "unread version", obj: strings.Replace(nodePool(filledDisruption, applied(appliedTemplate)), "karpenter.sh/v1", "karpenter.sh/v2", 1), crds: []*resource.Object{crd}},
		{name: "unreadable managedFields", obj: nodePool(filledDisruption, `,"managedFields":[{"manager":"kubectl","operation":"Apply","fieldsType":"FieldsV1","fieldsV1":{"f:spec":{"k:not-json":{}}}}]`), crds: []*resource.Object{crd}},
	}
	// going through each case
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// checking if the defaults are all still there
			if got := normalizeWith(t, tc.obj, tc.crds...); !strings.Contains(got, full) {
				t.Errorf("defaults removed: %s", got)
			}
		})
	}
}

// csaPool gives back a NodePool a client-side apply by manager wrote, with the given disruption and the last-applied annotation holding sent as the spec
// the managedFields are the ones kubectl apply gave the minimal NodePool on a kind cluster, the update owns every default the API server filled in
func csaPool(manager, disruption, sent string) string {
	last, _ := json.Marshal(`{"apiVersion":"karpenter.sh/v1","kind":"NodePool","metadata":{"annotations":{},"name":"shop"},"spec":` + sent + `}`)
	managed := `,"annotations":{"kubectl.kubernetes.io/last-applied-configuration":` + string(last) + `},
	  "managedFields":[{"manager":"` + manager + `","operation":"Update","apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1",
	  "fieldsV1":{"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}}},
	  "f:spec":{".":{},"f:disruption":{".":{},"f:budgets":{},"f:consolidateAfter":{},"f:consolidationPolicy":{}},
	  "f:template":{".":{},"f:spec":{".":{},"f:expireAfter":{},"f:nodeClassRef":{".":{},"f:group":{},"f:kind":{},"f:name":{}},"f:requirements":{}}}}}}]`
	return nodePool(disruption, managed)
}

// sentTemplate is the minimal NodePool's spec.template as a client-side apply sends it
const sentTemplate = `"template":{"spec":{"nodeClassRef":{"group":"karpenter.k8s.aws","kind":"EC2NodeClass","name":"shop"},"requirements":[{"key":"kubernetes.io/arch","operator":"In","values":["amd64"]}]}}`

// check that after a client-side apply, by kubectl or Argo CD, the defaults the last-applied annotation doesnt hold go, and every field it holds stays
func TestCRDDefaultsClientSideApply(t *testing.T) {
	crd := loadCRD(t, "karpenter-nodepools.yaml")
	tests := []struct {
		name, manager, disruption, sent, want string
	}{
		{
			name: "nothing sent", manager: "kubectl-client-side-apply", disruption: filledDisruption, sent: `{` + sentTemplate + `}`,
			want: `{` + minimalTemplate + `}`,
		},
		{
			// Argo CD's default sync is a client-side apply under its own manager
			name: "argo cd sync", manager: "argocd-controller", disruption: filledDisruption, sent: `{` + sentTemplate + `}`,
			want: `{` + minimalTemplate + `}`,
		},
		{
			// the parent was sent with one field, the defaults filled in beside it go
			name: "part sent", manager: "kubectl-client-side-apply",
			disruption: `{"budgets":[{"nodes":"10%"}],"consolidateAfter":"5m","consolidationPolicy":"WhenEmptyOrUnderutilized"}`,
			sent:       `{"disruption":{"consolidateAfter":"5m"},` + sentTemplate + `}`,
			want:       `{"disruption":{"consolidateAfter":"5m"},` + minimalTemplate + `}`,
		},
		{
			// the default value itself was sent, so it stays
			name: "default sent", manager: "kubectl-client-side-apply",
			disruption: `{"budgets":[{"nodes":"10%"}],"consolidationPolicy":"WhenEmptyOrUnderutilized"}`,
			sent:       `{"disruption":{"consolidationPolicy":"WhenEmptyOrUnderutilized"},` + sentTemplate + `}`,
			want:       `{"disruption":{"consolidationPolicy":"WhenEmptyOrUnderutilized"},` + minimalTemplate + `}`,
		},
		{
			// a budget sent without nodes gets the default inside it, that one goes and what was sent of the item stays
			name: "list item", manager: "kubectl-client-side-apply",
			disruption: `{"budgets":[{"nodes":"10%","reasons":["Empty"]}],"consolidationPolicy":"WhenEmptyOrUnderutilized"}`,
			sent:       `{"disruption":{"budgets":[{"reasons":["Empty"]}]},` + sentTemplate + `}`,
			want:       `{"disruption":{"budgets":[{"reasons":["Empty"]}]},` + minimalTemplate + `}`,
		},
		{
			// a value other than the default stays even though it wasnt sent
			name: "other value", manager: "kubectl-client-side-apply",
			disruption: `{"budgets":[{"nodes":"10%"}],"consolidateAfter":"0s","consolidationPolicy":"WhenEmpty"}`,
			sent:       `{` + sentTemplate + `}`,
			want:       `{"disruption":{"consolidateAfter":"0s","consolidationPolicy":"WhenEmpty"},` + minimalTemplate + `}`,
		},
	}
	// going through each case
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got struct{ Spec json.RawMessage }
			// reading the spec back, the annotation stays on the object here, the redactor removes it in a capture
			if err := json.Unmarshal([]byte(normalizeWith(t, csaPool(tc.manager, tc.disruption, tc.sent), crd)), &got); err != nil {
				t.Fatal(err)
			}
			// checking if only what was sent is left
			if string(got.Spec) != tc.want {
				t.Errorf("got  %s\nwant %s", got.Spec, tc.want)
			}
		})
	}
}

// check that a client-side applied NodePool keeps its defaults when the annotation cant be read or another manager owns them
func TestCRDDefaultsClientSideApplyKept(t *testing.T) {
	crd := loadCRD(t, "karpenter-nodepools.yaml")
	sent := `{` + sentTemplate + `}`
	// another manager that later wrote the default values owns them, so they stay
	operator := strings.Replace(csaPool("kubectl-client-side-apply", filledDisruption, sent), `}}}}}}]`,
		`}}}}}},{"manager":"shop-operator","operation":"Update","apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1",
		  "fieldsV1":{"f:spec":{"f:disruption":{"f:budgets":{},"f:consolidateAfter":{},"f:consolidationPolicy":{}},"f:template":{"f:spec":{"f:expireAfter":{}}}}}}]`, 1)
	tests := []struct{ name, obj string }{
		{name: "unparseable annotation", obj: strings.Replace(csaPool("kubectl-client-side-apply", filledDisruption, sent), `"{\"apiVersion`, `"{not json \"apiVersion`, 1)},
		{name: "other manager", obj: operator},
	}
	full := `"spec":{"disruption":` + filledDisruption + `,"template":{"spec":{"expireAfter":"720h",`
	// going through each case
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// checking if the defaults are all still there
			if got := normalizeWith(t, tc.obj, crd); !strings.Contains(got, full) {
				t.Errorf("defaults removed: %s", got)
			}
		})
	}
}

// check that the last-applied annotation is the proof only while the client-side applier is the newest spec writer
// Helm adopting a client-side applied NodePool writes the spec later and leaves the annotation stale, so the defaults stay
func TestCRDDefaultsNewestSpecWriter(t *testing.T) {
	crd := loadCRD(t, "karpenter-nodepools.yaml")
	sent := `{` + sentTemplate + `}`
	// pool gives back the client-side applied NodePool written at applied, and a Helm update of its requirements at helm, empty for no time
	pool := func(applied, helm string) string {
		obj := csaPool("kubectl-client-side-apply", filledDisruption, sent)
		// checking if the apply has a time, if so its put on the applier's entry
		if applied != "" {
			obj = strings.Replace(obj, `"operation":"Update",`, `"operation":"Update","time":"`+applied+`",`, 1)
		}
		helmTime := ""
		// checking if the Helm update has a time, if so its put on its entry
		if helm != "" {
			helmTime = `"time":"` + helm + `",`
		}
		return strings.Replace(obj, `}}}}}}]`, `}}}}}},{"manager":"helm","operation":"Update",`+helmTime+`"apiVersion":"karpenter.sh/v1","fieldsType":"FieldsV1",
		  "fieldsV1":{"f:metadata":{"f:labels":{".":{},"f:app.kubernetes.io/managed-by":{}}},"f:spec":{"f:template":{"f:spec":{"f:requirements":{}}}}}}]`, 1)
	}
	full := `"spec":{"disruption":` + filledDisruption + `,"template":{"spec":{"expireAfter":"720h",`
	tests := []struct {
		name, applied, helm string
		kept                bool
	}{
		{name: "helm adopted later", applied: "2026-12-25T15:14:09Z", helm: "2026-12-25T15:20:00Z", kept: true},
		{name: "same second", applied: "2026-12-25T15:14:09Z", helm: "2026-12-25T15:14:09Z", kept: true},
		{name: "no helm time", applied: "2026-12-25T15:14:09Z", kept: true},
		{name: "no apply time", helm: "2026-12-25T15:20:00Z", kept: true},
		{name: "applied after helm", applied: "2026-12-25T15:20:00Z", helm: "2026-12-25T15:14:09Z"},
	}
	// going through each case
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeWith(t, pool(tc.applied, tc.helm), crd)
			// checking if the defaults stayed or went as the newest writer says
			if kept := strings.Contains(got, full); kept != tc.kept {
				t.Errorf("defaults kept = %v, want %v: %s", kept, tc.kept, got)
			}
			// checking if the client-side apply was newest, if so only what was sent is left
			if !tc.kept && !strings.Contains(got, `"spec":{`+minimalTemplate+`}`) {
				t.Errorf("defaults not removed: %s", got)
			}
		})
	}
}

// check that an Issuer loses the renewal source the schema filled in, while the defaults inside its atomic solvers list stay, the user owns that list in full
// and that a Certificate, whose schema has no default, is left as it was
func TestCRDDefaultsCertManager(t *testing.T) {
	issuers, certs := loadCRD(t, "cert-manager-issuers.yaml"), loadCRD(t, "cert-manager-certificates.yaml")
	// the Issuer and the managedFields kubectl apply --server-side gave it on a kind cluster
	issuer := `{"apiVersion":"cert-manager.io/v1","kind":"Issuer","metadata":{"name":"shop","namespace":"shop",
	  "managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"cert-manager.io/v1","fieldsType":"FieldsV1",
	    "fieldsV1":{"f:spec":{"f:acme":{"f:privateKeySecretRef":{"f:name":{}},"f:server":{},"f:solvers":{}}}}}]},
	  "spec":{"acme":{"privateKeySecretRef":{"name":"shop-acme"},"renewalInformationSource":"ARI",
	    "server":"https://acme-staging-v02.api.letsencrypt.org/directory",
	    "solvers":[{"http01":{"gatewayHTTPRoute":{"parentRefs":[{"group":"gateway.networking.k8s.io","kind":"Gateway","name":"shop"}]}}}]}}}`
	want := `{"apiVersion":"cert-manager.io/v1","kind":"Issuer","metadata":{"name":"shop","namespace":"shop"},` +
		`"spec":{"acme":{"privateKeySecretRef":{"name":"shop-acme"},"server":"https://acme-staging-v02.api.letsencrypt.org/directory",` +
		`"solvers":[{"http01":{"gatewayHTTPRoute":{"parentRefs":[{"group":"gateway.networking.k8s.io","kind":"Gateway","name":"shop"}]}}}]}}}`
	// checking if only the renewal source went
	if got := normalizeWith(t, issuer, issuers, certs); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	cert := `{"apiVersion":"cert-manager.io/v1","kind":"Certificate","metadata":{"name":"shop","namespace":"shop",
	  "managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"cert-manager.io/v1","fieldsType":"FieldsV1",
	    "fieldsV1":{"f:spec":{"f:dnsNames":{},"f:issuerRef":{"f:name":{}},"f:secretName":{}}}}]},
	  "spec":{"dnsNames":["shop.example.com"],"issuerRef":{"name":"shop"},"secretName":"shop-tls"}}`
	wantCert := `{"apiVersion":"cert-manager.io/v1","kind":"Certificate","metadata":{"name":"shop","namespace":"shop"},` +
		`"spec":{"dnsNames":["shop.example.com"],"issuerRef":{"name":"shop"},"secretName":"shop-tls"}}`
	// checking if the Certificate is as it was sent
	if got := normalizeWith(t, cert, issuers, certs); got != wantCert {
		t.Errorf("got  %s\nwant %s", got, wantCert)
	}
}

// shopCRD is a small CustomResourceDefinition with a default in each place a schema can hold one, a field, a granular list's items, a map's values and an atomic list's items
const shopCRD = `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"carts.acme.example"},
  "spec":{"group":"acme.example","names":{"kind":"Cart","plural":"carts"},"scope":"Namespaced","versions":[
    {"name":"v1","served":true,"storage":true,"schema":{"openAPIV3Schema":{"type":"object","properties":{"spec":{"type":"object","properties":{
      "replicas":{"type":"integer","default":2},
      "ports":{"type":"array","x-kubernetes-list-type":"map","x-kubernetes-list-map-keys":["name"],
        "items":{"type":"object","properties":{"name":{"type":"string"},"protocol":{"type":"string","default":"TCP"}}}},
      "queues":{"type":"object","additionalProperties":{"type":"object","properties":{"depth":{"type":"integer","default":10},"name":{"type":"string"}}}},
      "tiers":{"type":"array","items":{"type":"object","properties":{"weight":{"type":"number","default":1.5},"name":{"type":"string"}}}}}}}}}}]}}`

// check the defaults in a granular list's items, a map's values and an unowned atomic list's items, and a whole number default compared with the value read
func TestCRDDefaultsNested(t *testing.T) {
	crd := parse(t, shopCRD)
	cart := `{"apiVersion":"acme.example/v1","kind":"Cart","metadata":{"name":"shop","namespace":"shop",
	  "managedFields":[{"manager":"kubectl","operation":"Apply","apiVersion":"acme.example/v1","fieldsType":"FieldsV1",
	    "fieldsV1":{"f:spec":{"f:ports":{"k:{\"name\":\"http\"}":{".":{},"f:name":{}},"k:{\"name\":\"dns\"}":{".":{},"f:name":{},"f:protocol":{}}},
	      "f:queues":{"f:orders":{"f:name":{}},"f:audit":{}}}}}]},
	  "spec":{"replicas":2,"ports":[{"name":"http","protocol":"TCP"},{"name":"dns","protocol":"TCP"}],
	    "queues":{"orders":{"name":"orders","depth":10},"audit":{"name":"audit","depth":10}},
	    "tiers":[{"name":"gold","weight":1.5}]}}`
	// replicas and the http port's protocol no one sent, the dns port's protocol and the audit queue in full were, the tiers list no one owns
	want := `{"apiVersion":"acme.example/v1","kind":"Cart","metadata":{"name":"shop","namespace":"shop"},` +
		`"spec":{"ports":[{"name":"http"},{"name":"dns","protocol":"TCP"}],"queues":{"audit":{"depth":10,"name":"audit"},"orders":{"name":"orders"}},` +
		`"tiers":[{"name":"gold"}]}}`
	// checking if only the unowned defaults went
	if got := normalizeWith(t, cart, crd); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// check a client-side applied Cart, defaults in a granular list's items, a map's values and an atomic list's items go when the annotation doesnt hold them
// and an atomic list whose length differs from the one sent keeps its items as they are, the annotation cant tell which item was sent
func TestCRDDefaultsClientSideApplyNested(t *testing.T) {
	crd := parse(t, shopCRD)
	cart := func(tiers, sentTiers string) string {
		last, _ := json.Marshal(`{"apiVersion":"acme.example/v1","kind":"Cart","metadata":{"annotations":{},"name":"shop","namespace":"shop"},` +
			`"spec":{"ports":[{"name":"http"},{"name":"dns","protocol":"TCP"}],"queues":{"orders":{"name":"orders"}},"tiers":` + sentTiers + `}}`)
		return `{"apiVersion":"acme.example/v1","kind":"Cart","metadata":{"name":"shop","namespace":"shop",
		  "annotations":{"kubectl.kubernetes.io/last-applied-configuration":` + string(last) + `},
		  "managedFields":[{"manager":"kubectl-client-side-apply","operation":"Update","apiVersion":"acme.example/v1","fieldsType":"FieldsV1",
		    "fieldsV1":{"f:metadata":{"f:annotations":{".":{},"f:kubectl.kubernetes.io/last-applied-configuration":{}}},
		      "f:spec":{".":{},"f:replicas":{},"f:ports":{".":{},"k:{\"name\":\"http\"}":{".":{},"f:name":{},"f:protocol":{}},"k:{\"name\":\"dns\"}":{".":{},"f:name":{},"f:protocol":{}}},
		      "f:queues":{".":{},"f:orders":{".":{},"f:depth":{},"f:name":{}}},"f:tiers":{}}}}]},
		  "spec":{"replicas":2,"ports":[{"name":"http","protocol":"TCP"},{"name":"dns","protocol":"TCP"}],
		    "queues":{"orders":{"name":"orders","depth":10}},"tiers":` + tiers + `}}`
	}
	tests := []struct{ name, tiers, sentTiers, want string }{
		{
			name: "same length", tiers: `[{"name":"gold","weight":1.5}]`, sentTiers: `[{"name":"gold"}]`,
			want: `{"ports":[{"name":"http"},{"name":"dns","protocol":"TCP"}],"queues":{"orders":{"name":"orders"}},"tiers":[{"name":"gold"}]}`,
		},
		{
			name: "other length", tiers: `[{"name":"gold","weight":1.5},{"name":"silver","weight":1.5}]`, sentTiers: `[{"name":"gold"}]`,
			want: `{"ports":[{"name":"http"},{"name":"dns","protocol":"TCP"}],"queues":{"orders":{"name":"orders"}},` +
				`"tiers":[{"name":"gold","weight":1.5},{"name":"silver","weight":1.5}]}`,
		},
	}
	// going through each case
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got struct{ Spec json.RawMessage }
			// reading the spec back
			if err := json.Unmarshal([]byte(normalizeWith(t, cart(tc.tiers, tc.sentTiers), crd)), &got); err != nil {
				t.Fatal(err)
			}
			// checking if only the defaults the annotation doesnt hold went
			if string(got.Spec) != tc.want {
				t.Errorf("got  %s\nwant %s", got.Spec, tc.want)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
