// tests the cloud key pass, keys no marker names are dropped or said, and a target's own keys stay

package translate

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// TestCatalogKeysDroppedOrSaid checks a GKE Deployment's Autopilot and Cloud Storage FUSE keys go on EKS, and a GKE address type is said
func TestCatalogKeysDroppedOrSaid(t *testing.T) {
	r, err := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
  annotations:
    autopilot.gke.io/no-connect: "true"
spec:
  template:
    metadata:
      annotations:
        gke-gcsfuse/cpu-limit: "500m"
      labels:
        app: web
    spec:
      containers: [{name: web, image: acme/web}]`), u(t, `
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: shop
  namespace: shop
spec:
  gatewayClassName: shop
  addresses: [{type: networking.gke.io/named-address-with-region, value: shop-ip}]`)}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Deployment", "web")
	if p == nil {
		t.Fatal("no patch for Deployment web")
	}
	// checking if both GKE keys are removed, the object's and the Pod template's
	for _, path := range []string{"/metadata/annotations/autopilot.gke.io~1no-connect", "/spec/template/metadata/annotations/gke-gcsfuse~1cpu-limit"} {
		if op := opAt(p, path); op == nil || op.Op != "remove" {
			t.Errorf("%s not removed: %+v", path, p.Ops)
		}
	}
	// checking if the app label, Kubernetes' own, is left alone
	if op := opAt(p, "/spec/template/metadata/labels/app"); op != nil {
		t.Errorf("app label touched: %+v", op)
	}
	// checking if the address type, in a list where it cant be removed alone, is said for the user
	if !strings.Contains(strings.Join(r.Notes, "\n"), "address type networking.gke.io/named-address-with-region (GKE's)") {
		t.Errorf("address type not said, notes: %v", r.Notes)
	}
	// checking if on GKE itself nothing is touched
	same, err := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: v1
kind: ConfigMap
metadata:
  name: web
  namespace: shop
  annotations:
    autopilot.gke.io/no-connect: "true"`)}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(same, "ConfigMap", "web"); p != nil {
		t.Errorf("a GKE key going to GKE was touched: %+v", p.Ops)
	}
}

// TestCatalogTranslateCoverage checks translate does something deliberate with every one of the catalog's keys that sit on Kubernetes objects
// a key of a kind with no place in a cluster, like a tag on a cloud resource, is never in a manifest, so its left out of the measure and logged
// each key is put where it sits on an example object, translated from its own platform to another, and must be removed, rewritten, said or decided
func TestCatalogTranslateCoverage(t *testing.T) {
	m := load(t)
	b, err := os.ReadFile("../capability/testdata/catalog-keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		Updated string                  `json:"updated"`
		Keys    []capability.CatalogRow `json:"keys"`
	}
	if err := json.Unmarshal(b, &snap); err != nil {
		t.Fatal(err)
	}
	missed := map[string][]string{}
	var outside []string
	n := 0
	for _, row := range snap.Keys {
		if m.Locations.OutsideCluster(row.Kind) {
			outside = append(outside, row.Name)
			continue
		}
		// invoking acted to translate the row's example and look for the key in the result, its defined below
		if !acted(t, m, row) {
			missed[row.Kind] = append(missed[row.Kind], row.Name)
			n++
		}
	}
	counted := len(snap.Keys) - len(outside)
	if counted == 0 {
		t.Fatal("no catalog keys counted")
	}
	got := 1 - float64(n)/float64(counted)
	t.Logf("catalog of %s: translate acts on %d of %d keys that sit on Kubernetes objects (%.1f%%), not acted on by kind %v", snap.Updated, counted-n, counted, got*100, missed)
	t.Logf("left out of the measure, %d keys of a kind with no place in a cluster, like a cloud resource tag, never in a manifest %v", len(outside), outside)
	// checking if any key was passed over, every one must be acted on
	if n > 0 {
		t.Errorf("translate acts on %d of %d keys, %d passed over silently: %v", counted-n, counted, n, missed)
	}
}

// acted translates one catalog row's example object and tells if the result names its key
func acted(t *testing.T, m *capability.Map, row capability.CatalogRow) bool {
	t.Helper()
	o, key := m.Sample(row)
	if o == nil {
		return false
	}
	from := m.CatalogOwners(row)[0]
	to := platform.GKE
	for _, d := range []platform.Distribution{platform.GKE, platform.EKS, platform.AKS} {
		if !slices.Contains(m.CatalogOwners(row), d) {
			to = d
			break
		}
	}
	u := &unstructured.Unstructured{Object: o.Content}
	api := "v1"
	if o.Group != "" {
		api = o.Group + "/v1"
	}
	u.SetAPIVersion(api)
	u.SetKind(o.Kind)
	u.SetNamespace("shop")
	r, err := Translate([]*unstructured.Unstructured{u}, from, to, m, nil, Source{})
	if err != nil {
		return false
	}
	esc := strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
	for _, p := range r.Patches {
		if p.Delete {
			return true
		}
		for _, op := range p.Ops {
			if strings.Contains(op.Path, esc) || op.Value == key {
				return true
			}
		}
		if slices.ContainsFunc(p.Why, func(w string) bool { return strings.Contains(w, key) }) {
			return true
		}
	}
	if slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, key) }) {
		return true
	}
	// a class name translate keeps, on a class it moved to the target's provisioner, is acted on with the class, the name is then no other platform's
	if l := m.Locations.LocationOf(row.Kind); l != nil && l.Confirm != "" && o.Group+"/"+o.Kind == l.Defines && rewrote(r, "/"+strings.ReplaceAll(l.Confirm, ".", "/")) {
		return true
	}
	// an object of another platform's kind is decided whole, its decision names the group
	if o.Group != "" && strings.HasPrefix(key, o.Group+"/") {
		key = "(" + o.Group + ")"
	}
	return slices.ContainsFunc(r.Decisions, func(d Decision) bool { return strings.Contains(d.What, key) || strings.Contains(d.Feature, key) })
}

// rewrote tells if any patch writes the value at a JSON pointer
func rewrote(r *Result, ptr string) bool {
	for _, p := range r.Patches {
		if slices.ContainsFunc(p.Ops, func(op Op) bool { return op.Path == ptr && op.Op != "remove" }) {
			return true
		}
	}
	return false
}

// TestL4StatusKeysDropped checks GKE's L4 status annotations go when a Service leaves GKE and stay on GKE, and that Kubernetes' own topology-mode beside them is never touched
// the L4 controller writes each with the name of a Google Cloud resource it made, kubernetes/ingress-gce@581ad90e594f pkg/l4/annotations/service.go:37-89
func TestL4StatusKeysDropped(t *testing.T) {
	svc := `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.kubernetes.io/backend-service: k8s2-shop-web
    service.kubernetes.io/tcp-forwarding-rule: k8s2-tcp-shop-web
    service.kubernetes.io/firewall-rule-for-hc: k8s2-l4-shared-hc-fw
    service.kubernetes.io/topology-mode: Auto
spec:
  type: ClusterIP
  ports: [{port: 80}]`
	r, err := Translate([]*unstructured.Unstructured{u(t, svc)}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Service", "web")
	for _, k := range []string{"backend-service", "tcp-forwarding-rule", "firewall-rule-for-hc"} {
		if op := opAt(p, "/metadata/annotations/service.kubernetes.io~1"+k); op == nil || op.Op != "remove" {
			t.Errorf("%s not removed: %+v", k, p)
		}
	}
	if op := opAt(p, "/metadata/annotations/service.kubernetes.io~1topology-mode"); op != nil {
		t.Errorf("topology-mode touched: %+v", op)
	}
	// checking if theyre dropped without a note, the controller wrote them, so theres nothing to set by hand, and said in the reason
	if strings.Contains(notes(r), "backend-service") {
		t.Errorf("a controller-written key is in the notes: %s", notes(r))
	}
	// a load balancer Service's keys go with its load balancer settings, the controller-written ones said only in the reason, never as settings to set by hand
	lb, err := Translate([]*unstructured.Unstructured{u(t, strings.Replace(svc, "type: ClusterIP", "type: LoadBalancer", 1))}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p = patchFor(lb, "Service", "web")
	if strings.Contains(notes(lb), "backend-service") || opAt(p, "/metadata/annotations/service.kubernetes.io~1backend-service") == nil {
		t.Errorf("load balancer Service: notes %s, ops %+v", notes(lb), p.Ops)
	}
	if !slices.ContainsFunc(p.Why, func(w string) bool {
		return strings.Contains(w, "service.kubernetes.io/backend-service") && strings.Contains(w, "load balancer controller wrote it")
	}) {
		t.Errorf("reasons %q", p.Why)
	}
	same, err := Translate([]*unstructured.Unstructured{u(t, svc)}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(same, "Service", "web"); p != nil && opAt(p, "/metadata/annotations/service.kubernetes.io~1backend-service") != nil {
		t.Errorf("a GKE key going to GKE was touched: %+v", p.Ops)
	}
}

// TestDroppedKeyCodeDefaults checks a dropped key whose docs and code disagree says the code's default, not the docs', where it goes in a reason and in a class's note
func TestDroppedKeyCodeDefaults(t *testing.T) {
	for _, c := range []struct {
		from, to platform.Distribution
		obj      string
		want     string
	}{
		{platform.EKS, platform.GKE, `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: web
  namespace: shop
  annotations: {alb.ingress.kubernetes.io/frontend-nlb-healthcheck-healthy-threshold-count: "3"}
spec: {ingressClassName: alb, rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]}`, "uses 2, not the 3 its docs list"},
		{platform.AKS, platform.EKS, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations: {service.beta.kubernetes.io/port_80_health-probe_request-path: /ready}
spec: {type: ClusterIP, ports: [{port: 80}]}`, "Azure probes /, not the /healthz"},
		{platform.EKS, platform.AKS, `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: shared}
provisioner: efs.csi.aws.com
parameters: {provisioningMode: efs-ap, fileSystemId: fs-0123456789abcdef0, directoryPerms: "700", gidRangeEnd: "2000"}`, "ends its access point IDs at 60000, from 50000, not the 7000000"},
		{platform.GKE, platform.EKS, `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: fast}
provisioner: pd.csi.storage.gke.io
parameters: {type: pd-standard, use-allowed-disk-topology: "true"}`, "its README's use-allowed-disk-topologies fails the parser"},
	} {
		r, err := Translate([]*unstructured.Unstructured{u(t, c.obj)}, c.from, c.to, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		all := slices.Clone(r.Notes)
		for _, p := range r.Patches {
			all = append(all, p.Why...)
		}
		if !strings.Contains(strings.Join(all, "\n"), c.want) {
			t.Errorf("%s to %s: no %q in %v", c.from, c.to, c.want, all)
		}
	}
}

// TestSecurityGroupPolicyGroupsFlagged checks both of EKS's SecurityGroupPolicy groups are said to be EKS's going to GKE, the VPC resources controller's as well as eks.amazonaws.com
func TestSecurityGroupPolicyGroupsFlagged(t *testing.T) {
	for _, g := range []string{"vpcresources.k8s.aws", "eks.amazonaws.com"} {
		r, err := Translate([]*unstructured.Unstructured{u(t, `
apiVersion: `+g+`/v1beta1
kind: SecurityGroupPolicy
metadata:
  name: shop
  namespace: shop
spec:
  podSelector: {matchLabels: {app: web}}`)}, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		// checking if the object is a decision naming EKS
		if len(r.Decisions) != 1 || !strings.Contains(r.Decisions[0].What, "("+g+") is an EKS object") {
			t.Errorf("%s: decisions %+v, want one saying its an EKS object", g, r.Decisions)
		}
	}
}

// TestTouchedExact checks a reason or an op on one catalog key never counts as acting on another whose name holds it or is the same at another place
// every pair of catalog keys where one name contains the other is tried, each key at the place its row says, on the object its row's example builds
// the other key's acting is the one a handler gives, an op at its path, or for a key in a list, a reason naming it at its place, like "finalizer configsync.gke.io/reconciler removed"
func TestTouchedExact(t *testing.T) {
	m := load(t)
	b, err := os.ReadFile("../capability/testdata/catalog-keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		Keys []capability.CatalogRow `json:"keys"`
	}
	if err := json.Unmarshal(b, &snap); err != nil {
		t.Fatal(err)
	}
	// the finding for each row, its key at its place on the example object
	type found struct {
		row capability.CatalogRow
		f   capability.Finding
	}
	var all []found
	for _, row := range snap.Keys {
		o, key := m.Sample(row)
		if o == nil {
			continue
		}
		l := m.Locations.LocationOf(row.Kind)
		for _, f := range m.Findings(*o, nil) {
			if f.Key == key && f.Location == l {
				all = append(all, found{row, f})
				break
			}
		}
	}
	tr := &translator{m: m, r: &Result{}}
	// acting gives back the patch a handler leaves acting on a finding, an op at its path, or a reason naming it at its place when its in a list
	acting := func(f capability.Finding) *Patch {
		if f.Pointer != "" {
			return &Patch{Ops: []Op{{Op: "remove", Path: f.Pointer}}, Why: []string{fmt.Sprintf("%s %s removed", f.Location.What, f.Key)}}
		}
		return &Patch{Why: []string{fmt.Sprintf("%s %s removed: another platform's", f.Location.What, f.Key)}}
	}
	pairs := 0
	for _, a := range all {
		p := acting(a.f)
		if !tr.touched(p, "Deployment shop/web", a.f) {
			t.Errorf("%s %s not touched by its own patch", a.row.Kind, a.f.Key)
		}
		for _, o := range all {
			if o.f.Key == a.f.Key && o.f.Location == a.f.Location || !strings.Contains(a.f.Key, o.f.Key) {
				continue
			}
			// checking if the two sit at the same path, if so theyre one key on one object, whatever the rows call them
			if o.f.Pointer != "" && (o.f.Pointer == a.f.Pointer || strings.HasPrefix(o.f.Pointer, a.f.Pointer+"/")) {
				continue
			}
			pairs++
			if tr.touched(p, "Deployment shop/web", o.f) {
				t.Errorf("acting on %s %s hides %s %s", a.f.Location.What, a.f.Key, o.f.Location.What, o.f.Key)
			}
		}
	}
	if pairs == 0 {
		t.Fatal("no pairs tried")
	}
	t.Logf("%d catalog keys, %d pairs where one name holds the other tried", len(all), pairs)
}

// TestFinalizerNeverHidesLabel checks Config Sync's reconciler finalizer, removed with a reason naming it, leaves the Pod label of the same name for its own pass, never carried over silently
func TestFinalizerNeverHidesLabel(t *testing.T) {
	d := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
  finalizers: [configsync.gke.io/reconciler]
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata:
      labels: {app: web, configsync.gke.io/reconciler: root-reconciler}
    spec:
      containers: [{name: web, image: nginx}]`
	r, err := Translate([]*unstructured.Unstructured{u(t, d)}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Deployment", "web")
	if p == nil {
		t.Fatal("no patch")
	}
	if op := opAt(p, "/spec/template/metadata/labels/configsync.gke.io~1reconciler"); op == nil || op.Op != "remove" {
		t.Errorf("Pod label not removed: %+v %q", p.Ops, p.Why)
	}
	if !slices.ContainsFunc(p.Why, func(w string) bool { return strings.HasPrefix(w, "finalizer configsync.gke.io/reconciler removed") }) {
		t.Errorf("finalizer not said: %q", p.Why)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
