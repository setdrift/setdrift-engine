// tests what a translation says about the gaps it leaves, dropped load balancer settings and node placement it relaxes or rewrites

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a Service's load balancer settings that dont carry over are said, and its exposure isnt, since thats written for the target
func TestServiceDroppedSettingsSaid(t *testing.T) {
	svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-scheme: internal
    service.beta.kubernetes.io/aws-load-balancer-ssl-cert: arn:aws:acm:us-east-2:111122223333:certificate/abc
    service.beta.kubernetes.io/aws-load-balancer-healthcheck-path: /healthz
spec: {type: LoadBalancer, ports: [{port: 443}]}`)
	// invoking Translate from EKS to AKS, its defined in translate.go
	// its every port was TLS, which AKS can't terminate, so it's asked about, allow-plain keeps it to check its settings
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.AKS, load(t), []Decision{{Feature: "https-only/Service/shop/web", Choose: AllowPlain}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(r.Notes, "\n")
	// checking that each dropped setting is named in the notes
	for _, k := range []string{"aws-load-balancer-ssl-cert", "aws-load-balancer-healthcheck-path"} {
		// checking if this setting is missing
		if !strings.Contains(notes, k) {
			t.Errorf("%s isn't said: %s", k, notes)
		}
	}
	// checking if the exposure annotation is said as dropped
	if strings.Contains(notes, "aws-load-balancer-scheme") {
		t.Errorf("the exposure annotation is said as dropped, it's written for AKS: %s", notes)
	}
	// checking if a note quotes the certificate's value
	if strings.Contains(notes, "arn:aws:acm") {
		t.Errorf("the note quotes a value: %s", notes)
	}
}

// podSpecOf takes translated objects and a Deployment's name and gives back that Deployment's Pod spec
func podSpecOf(t *testing.T, objs []*unstructured.Unstructured, name string) map[string]any {
	t.Helper()
	// invoking find for the Deployment, its defined in roundtrip_test.go
	d := find(objs, "Deployment", name)
	// checking if theres no such Deployment
	if d == nil {
		t.Fatalf("no Deployment %s", name)
	}
	spec, _, _ := unstructured.NestedMap(d.Object, "spec", "template", "spec")
	return spec
}

// deployment takes a name and Pod spec placement YAML and builds a Deployment with that placement under spec.template.spec
func deployment(t *testing.T, name, placement string) *unstructured.Unstructured {
	t.Helper()
	return u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: `+name+`, namespace: shop}
spec:
  selector: {matchLabels: {app: `+name+`}}
  template:
    metadata: {labels: {app: `+name+`}}
    spec:
      containers: [{name: app, image: busybox}]
`+placement)
}

// check that the well-known node labels with the source's own values go, with what to ask for instead, and the ones every platform sets alike stay
// u-6tb1.metal is in no platform's instance types, so it goes too
func TestSourceValuedNodeLabels(t *testing.T) {
	d := deployment(t, "orders", `
      nodeSelector:
        node.kubernetes.io/instance-type: u-6tb1.metal
        topology.kubernetes.io/zone: us-east-2a
        kubernetes.io/arch: amd64`)
	// invoking Translate for the notes, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{d}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// invoking translated for the objects kustomize builds from the translation, its defined in roundtrip_test.go
	got := translated(t, []*unstructured.Unstructured{d}, platform.EKS, platform.GKE)
	sel := podSpecOf(t, got, "orders")["nodeSelector"].(map[string]any)
	// checking if only the arch label is left
	if len(sel) != 1 || sel["kubernetes.io/arch"] != "amd64" {
		t.Errorf("nodeSelector %v, want only kubernetes.io/arch", sel)
	}
	notes := strings.Join(r.Notes, "\n")
	// checking that the notes name each removed label and what to ask for instead
	for _, want := range []string{"node.kubernetes.io/instance-type=u-6tb1.metal", "vCPUs and memory", "topology.kubernetes.io/zone=us-east-2a", "one of the target's zones"} {
		// checking if this is missing
		if !strings.Contains(notes, want) {
			t.Errorf("notes don't say %q: %s", want, notes)
		}
	}
}

// check that a nodeAffinity's expressions get the nodeSelector's rules
// a pool key moves to the target's, a spot label becomes the target's with its toleration, and a label with the source's values goes
func TestNodeAffinityTranslated(t *testing.T) {
	d := deployment(t, "orders", `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: eks.amazonaws.com/nodegroup, operator: In, values: [batch, web]}
              - {key: kubernetes.io/arch, operator: In, values: [amd64]}
          preferredDuringSchedulingIgnoredDuringExecution:
          - weight: 50
            preference:
              matchExpressions:
              - {key: eks.amazonaws.com/capacityType, operator: In, values: [SPOT]}
          - weight: 10
            preference:
              matchExpressions:
              - {key: topology.kubernetes.io/zone, operator: In, values: [us-east-2a]}`)
	got := translated(t, []*unstructured.Unstructured{d}, platform.EKS, platform.AKS)
	spec := podSpecOf(t, got, "orders")
	na := spec["affinity"].(map[string]any)["nodeAffinity"].(map[string]any)
	req := na["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)["nodeSelectorTerms"].([]any)[0].(map[string]any)["matchExpressions"].([]any)
	// checking if the pool key became AKS's
	if k := req[0].(map[string]any)["key"]; k != "kubernetes.azure.com/agentpool" {
		t.Errorf("pool key %v", k)
	}
	// checking if the pool values stayed
	if v := req[0].(map[string]any)["values"].([]any); len(v) != 2 || v[0] != "batch" || v[1] != "web" {
		t.Errorf("pool values %v", v)
	}
	// checking if the arch expression stayed
	if k := req[1].(map[string]any)["key"]; k != "kubernetes.io/arch" {
		t.Errorf("arch %v", k)
	}
	prefs := na["preferredDuringSchedulingIgnoredDuringExecution"].([]any)
	// checking if the zone preference is gone
	if len(prefs) != 1 {
		t.Fatalf("preferences %v, want the zone one gone", prefs)
	}
	e := prefs[0].(map[string]any)["preference"].(map[string]any)["matchExpressions"].([]any)[0].(map[string]any)
	// checking if the spot preference became AKS's spot label
	if e["key"] != "kubernetes.azure.com/priority" || e["values"].([]any)[0] != "spot" {
		t.Errorf("spot %v", e)
	}
	tols, _ := spec["tolerations"].([]any)
	// checking if AKS's spot taint is tolerated
	if len(tols) != 1 || tols[0].(map[string]any)["key"] != "kubernetes.azure.com/scalesetpriority" {
		t.Errorf("tolerations %v, want AKS's spot taint tolerated", tols)
	}
}

// check that both of AKS's spot labels are read, the recommended priority and the deprecated scalesetpriority, and become GKE's with its toleration
func TestAKSSpotLabelsRead(t *testing.T) {
	for _, key := range []string{"kubernetes.azure.com/priority", "kubernetes.azure.com/scalesetpriority"} {
		d := deployment(t, "orders", `
      nodeSelector:
        `+key+`: spot`)
		spec := podSpecOf(t, translated(t, []*unstructured.Unstructured{d}, platform.AKS, platform.GKE), "orders")
		sel, _ := spec["nodeSelector"].(map[string]any)
		// checking if the selector became GKE's spot label and nothing else
		if len(sel) != 1 || sel["cloud.google.com/gke-spot"] != "true" {
			t.Errorf("%s: selector %v, want cloud.google.com/gke-spot=true", key, sel)
		}
		tols, _ := spec["tolerations"].([]any)
		// checking if GKE's spot taint is tolerated
		if len(tols) != 1 || tols[0].(map[string]any)["key"] != "cloud.google.com/gke-spot" {
			t.Errorf("%s: tolerations %v, want GKE's spot taint tolerated", key, tols)
		}
	}
}

// check that when one of the ORed required terms is left asking for no label, the requirement goes with all its terms, since that term would match any node and an empty term matches none
// check that with no other affinity beside it the affinity goes, and with a pod anti-affinity beside it only nodeAffinity does
func TestNodeAffinityRelaxed(t *testing.T) {
	only := deployment(t, "a", `
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: kubernetes.io/arch, operator: In, values: [arm64]}
            - matchExpressions:
              - {key: topology.kubernetes.io/zone, operator: In, values: [us-east-2a]}`)
	beside := deployment(t, "b", `
      affinity:
        podAntiAffinity:
          preferredDuringSchedulingIgnoredDuringExecution:
          - weight: 1
            podAffinityTerm: {topologyKey: kubernetes.io/hostname, labelSelector: {matchLabels: {app: b}}}
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - {key: node.kubernetes.io/instance-type, operator: In, values: [u-6tb1.metal]}`)
	got := translated(t, []*unstructured.Unstructured{only, beside}, platform.EKS, platform.GKE)
	// checking if a's affinity is still there
	if a, ok := podSpecOf(t, got, "a")["affinity"]; ok {
		t.Errorf("a's affinity %v, want it gone", a)
	}
	b := podSpecOf(t, got, "b")["affinity"].(map[string]any)
	// checking if b's nodeAffinity is still there
	if _, ok := b["nodeAffinity"]; ok {
		t.Errorf("b's nodeAffinity %v, want it gone", b["nodeAffinity"])
	}
	// checking if b's podAntiAffinity is gone
	if _, ok := b["podAntiAffinity"]; !ok {
		t.Error("b's podAntiAffinity is gone")
	}
}

// check that an idle timeout is carried to the target in its unit, not said, and not said as a generic setting or a default that changes
func TestServiceIdleTimeoutSaid(t *testing.T) {
	svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout: "30"
spec: {type: LoadBalancer, ports: [{port: 80}]}`)
	// invoking Translate from AKS to EKS, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// checking that 30 minutes is written as 1800 seconds on the NLB's TCP listener
	if v, ok, _ := annotationOp(patchFor(r, "Service", "web"), "service.beta.kubernetes.io/aws-load-balancer-listener-attributes.TCP-80"); !ok || v != "tcp.idle_timeout.seconds=1800" {
		t.Errorf("listener attributes %v, want tcp.idle_timeout.seconds=1800", v)
	}
	notes := strings.Join(r.Notes, "\n")
	// checking if the Classic Load Balancer's key is named, a translation for EKS always writes an NLB
	if strings.Contains(notes, "connection-idle-timeout") {
		t.Errorf("the Classic Load Balancer's key is named: %s", notes)
	}
	// checking if its said as a generic setting, a default that changes, or at all
	if strings.Contains(notes, "load balancer settings") || strings.Contains(notes, "default changes") || strings.Contains(notes, "idle") {
		t.Errorf("the idle timeout is said: %s", notes)
	}
}

// check that an NLB listener's idle timeout on EKS is read from its listener attributes and carried, the list's other attributes are said as dropped by name, and a list without it isn't one
func TestServiceListenerIdleTimeoutSaid(t *testing.T) {
	svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-listener-attributes.TCP-80: tcp.idle_timeout.seconds=600,tcp.other=1
    service.beta.kubernetes.io/aws-load-balancer-listener-attributes.TCP-81: tcp.other=1
spec: {type: LoadBalancer, ports: [{port: 80}, {port: 81}]}`)
	// invoking Translate from EKS to AKS, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// checking that 600 seconds is written as 10 minutes
	if v, ok, _ := annotationOp(patchFor(r, "Service", "web"), "service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout"); !ok || v != "10" {
		t.Errorf("azure-load-balancer-tcp-idle-timeout %v, want 10", v)
	}
	notes := strings.Join(r.Notes, "\n")
	// checking that the other list is said as a generic setting
	if s := "settings (service.beta.kubernetes.io/aws-load-balancer-listener-attributes.TCP-80's tcp.other, service.beta.kubernetes.io/aws-load-balancer-listener-attributes.TCP-81)"; !strings.Contains(notes, s) {
		t.Errorf("%q isn't said: %s", s, notes)
	}
}

// check that load balancer Services with no idle timeout get one note that the default changes, naming each, and no Service without a load balancer
func TestServiceIdleTimeoutDefaultSaid(t *testing.T) {
	svc := func(name string) *unstructured.Unstructured {
		return u(t, `
apiVersion: v1
kind: Service
metadata: {name: `+name+`, namespace: shop}
spec: {type: LoadBalancer, ports: [{port: 80}]}`)
	}
	plain := u(t, `
apiVersion: v1
kind: Service
metadata: {name: db, namespace: shop}
spec: {ports: [{port: 5432}]}`)
	// invoking Translate from AKS to EKS, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{svc("web"), svc("api"), plain}, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, n := range r.Notes {
		// checking if this is the default's note, if so its kept
		if strings.Contains(n, "idle timeout default changes") {
			said = append(said, n)
		}
	}
	// checking if its said other than once
	if len(said) != 1 {
		t.Fatalf("the default is said %d times: %v", len(said), r.Notes)
	}
	for _, s := range []string{"Services shop/web, shop/api:", "after 4 minutes", "its NLB's TCP listener closes an idle connection after 350 seconds"} {
		// checking if this part is missing
		if !strings.Contains(said[0], s) {
			t.Errorf("%q isn't said: %s", s, said[0])
		}
	}
	// checking if a load balancer a translation for EKS doesn't write is named
	if strings.Contains(said[0], "Classic") || strings.Contains(said[0], "ALB") {
		t.Errorf("a load balancer EKS's translation doesn't write is named: %s", said[0])
	}
	// checking if a Service without a load balancer is named
	if strings.Contains(said[0], "shop/db") {
		t.Errorf("a ClusterIP Service is named: %s", said[0])
	}
}

// check that a load balancer Service from EKS with no idle timeout gets its NLB's 350 seconds on AKS as 6 minutes, longer than AKS's default, and the note says which load balancers it went by
// and that one the source built as a Classic Load Balancer alone, with no Load Balancer Controller, keeps the default's note, its 60 seconds is shorter than AKS's 4 minutes
func TestServiceIdleTimeoutDefaultFromEKSSaid(t *testing.T) {
	svc := u(t, `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {type: LoadBalancer, ports: [{port: 80}]}`)
	cases := []struct {
		name  string
		src   Source
		want  any
		notes []string
	}{
		{"no components known, an NLB or a Classic one", Source{}, "6", []string{"The export doesn't show which load balancer EKS built for it (NLB or Classic Load Balancer), so SetDrift took the longest of what they keep, 350 seconds", "rounded up to 6 minutes"}},
		{"the Load Balancer Controller's NLB", Source{ComponentsKnown: true, Components: []string{"aws-load-balancer-controller"}}, "6", []string{"took the longest of what they keep, 350 seconds", "rounded up to 6 minutes"}},
		{"the legacy provider's Classic Load Balancer", Source{ComponentsKnown: true}, nil, []string{"Service shop/web: the load balancer idle timeout default changes", "On EKS a Classic Load Balancer closes an idle connection after 60 seconds, an NLB's TCP listener after 350 seconds", "on AKS its Azure load balancer closes an idle TCP connection after 4 minutes", "azure-load-balancer-tcp-idle-timeout: <minutes>, from 4 to 100"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// invoking Translate from EKS to AKS, its defined in translate.go
			r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.AKS, load(t), nil, c.src)
			if err != nil {
				t.Fatal(err)
			}
			v, written, _ := annotationOp(patchFor(r, "Service", "web"), "service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout")
			if written != (c.want != nil) || (written && v != c.want) {
				t.Errorf("azure-load-balancer-tcp-idle-timeout %v, want %v", v, c.want)
			}
			notes := strings.Join(r.Notes, "\n")
			for _, s := range c.notes {
				// checking if this part is missing
				if !strings.Contains(notes, s) {
					t.Errorf("%q isn't said: %s", s, notes)
				}
			}
		})
	}
}

// check that an idle timeout moving to GKE is said as dropped with no equivalent SetDrift knows, and no default's note, GKE's isn't known
func TestServiceIdleTimeoutToGKESaid(t *testing.T) {
	set := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout: "30"
spec: {type: LoadBalancer, ports: [{port: 80}]}`)
	unset := u(t, `
apiVersion: v1
kind: Service
metadata: {name: api, namespace: shop}
spec: {type: LoadBalancer, ports: [{port: 80}]}`)
	// invoking Translate from AKS to GKE, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{set, unset}, platform.AKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(r.Notes, "\n")
	// checking if the dropped timeout isn't said as having no known equivalent
	if !strings.Contains(notes, "SetDrift knows no annotation that sets one on GKE") {
		t.Errorf("the idle timeout isn't said as having no known equivalent: %s", notes)
	}
	// checking if a default's note is said, GKE's default isn't known
	if strings.Contains(notes, "default changes") {
		t.Errorf("a default's note is said for GKE: %s", notes)
	}
}

// check that an idle timeout that isn't a whole number is named by its key and its value is never printed, on each cloud's key
func TestServiceIdleTimeoutNotNumberHidden(t *testing.T) {
	for _, c := range []struct {
		from, to platform.Distribution
		key      string
	}{
		{platform.AKS, platform.EKS, "service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout"},
		{platform.EKS, platform.AKS, "service.beta.kubernetes.io/aws-load-balancer-connection-idle-timeout"},
	} {
		svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    `+c.key+`: hunter2
spec: {type: LoadBalancer, ports: [{port: 80}]}`)
		// invoking Translate, its defined in translate.go
		r, err := Translate([]*unstructured.Unstructured{svc}, c.from, c.to, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		notes := strings.Join(r.Notes, "\n")
		// checking if the value is printed
		if strings.Contains(notes, "hunter2") {
			t.Errorf("%s's value is printed: %s", c.key, notes)
		}
		// checking if the key isn't named as an idle timeout that isn't a number
		if !strings.Contains(notes, c.key+", whose value isn't a whole number") {
			t.Errorf("%s isn't named: %s", c.key, notes)
		}
	}
}

// check that a listener attribute with spaces around its = is still read and carried, and an entry without a name is never printed
func TestServiceListenerIdleTimeoutSpaced(t *testing.T) {
	svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-listener-attributes.TCP-80: " tcp.idle_timeout.seconds = 600 ,hunter2"
spec: {type: LoadBalancer, ports: [{port: 80}]}`)
	// invoking Translate from EKS to AKS, its defined in translate.go
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// checking that 600 seconds is written as 10 minutes
	if v, ok, _ := annotationOp(patchFor(r, "Service", "web"), "service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout"); !ok || v != "10" {
		t.Errorf("azure-load-balancer-tcp-idle-timeout %v, want 10", v)
	}
	notes := strings.Join(r.Notes, "\n")
	for _, s := range []string{"TCP-80's an unnamed entry"} {
		// checking if this part is missing
		if !strings.Contains(notes, s) {
			t.Errorf("%q isn't said: %s", s, notes)
		}
	}
	// checking if the unnamed entry is printed
	if strings.Contains(notes, "hunter2") {
		t.Errorf("an unnamed entry is printed: %s", notes)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
