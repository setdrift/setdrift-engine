// tests reading a load balancer's exposure from the older annotations EKS and GKE still read, and that an exposure SetDrift can't read becomes a decision

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that the older exposure annotations EKS and GKE still read keep an internal load balancer internal, and that an exposure SetDrift can't read becomes a decision, never a public default
func TestOlderExposureKeys(t *testing.T) {
	// each case is a Service's annotations and class, the move, and the exposure annotation the target must get, or a decision when its empty
	cases := []struct {
		name     string
		ann      string
		class    string
		from, to platform.Distribution
		key      string
		value    string
		removed  string
	}{
		{"legacy AWS internal true", `service.beta.kubernetes.io/aws-load-balancer-internal: "true"`, "", platform.EKS, platform.AKS, "service.beta.kubernetes.io/azure-load-balancer-internal", "true", "service.beta.kubernetes.io/aws-load-balancer-internal"},
		{"legacy AWS internal range", `service.beta.kubernetes.io/aws-load-balancer-internal: 0.0.0.0/0`, "", platform.EKS, platform.GKE, "networking.gke.io/load-balancer-type", "Internal", "service.beta.kubernetes.io/aws-load-balancer-internal"},
		{"legacy GKE internal", `cloud.google.com/load-balancer-type: Internal`, "", platform.GKE, platform.EKS, "service.beta.kubernetes.io/aws-load-balancer-scheme", "internal", "cloud.google.com/load-balancer-type"},
		{"legacy GKE internal class", ``, "networking.gke.io/l4-regional-internal-legacy", platform.GKE, platform.AKS, "service.beta.kubernetes.io/azure-load-balancer-internal", "true", ""},
		{"legacy AWS value unknown", `service.beta.kubernetes.io/aws-load-balancer-internal: 10.0.0.0/8`, "", platform.EKS, platform.AKS, "", "", "service.beta.kubernetes.io/aws-load-balancer-internal"},
		{"LBC type external", `service.beta.kubernetes.io/aws-load-balancer-type: external`, "", platform.EKS, platform.AKS, "service.beta.kubernetes.io/azure-load-balancer-internal", "true", ""},
		{"LBC type nlb-ip", `service.beta.kubernetes.io/aws-load-balancer-type: nlb-ip`, "", platform.EKS, platform.GKE, "networking.gke.io/load-balancer-type", "Internal", ""},
		{"legacy AWS False", `service.beta.kubernetes.io/aws-load-balancer-internal: "False"`, "", platform.EKS, platform.GKE, "", "", "service.beta.kubernetes.io/aws-load-balancer-internal"},
		{"legacy AWS FALSE", `service.beta.kubernetes.io/aws-load-balancer-internal: "FALSE"`, "", platform.EKS, platform.AKS, "", "", "service.beta.kubernetes.io/aws-load-balancer-internal"},
		{"two keys disagree", "service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing\n    service.beta.kubernetes.io/aws-load-balancer-internal: \"true\"", "", platform.EKS, platform.GKE, "", "", "service.beta.kubernetes.io/aws-load-balancer-scheme"},
	}
	// going through the cases
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Translate([]*unstructured.Unstructured{u(t, serviceDoc(c.ann, c.class))}, c.from, c.to, load(t), nil, Source{LBCScheme: "internal"})
			if err != nil {
				t.Fatal(err)
			}
			p := patchFor(r, "Service", "web")
			// checking if the case expects a decision, if not the target's annotation must be written
			if c.key == "" {
				checkUndecided(t, r, p)
			} else {
				checkWritten(t, r, p, c.key, c.value)
			}
			// checking if the case names a source key, if so it must be removed quietly
			if c.removed != "" {
				checkRemoved(t, r, p, c.removed)
			}
		})
	}
}

// serviceDoc takes annotation lines and a class and gives back the shop/web LoadBalancer Service with them
func serviceDoc(ann, class string) string {
	doc := "apiVersion: v1\nkind: Service\nmetadata:\n  name: web\n  namespace: shop\n"
	// checking if there are annotations, if so theyre added
	if ann != "" {
		doc += "  annotations:\n    " + ann + "\n"
	}
	doc += "spec:\n  type: LoadBalancer\n"
	// checking if there is a class, if so its added
	if class != "" {
		doc += "  loadBalancerClass: " + class + "\n"
	}
	return doc
}

// exposureWaiting tells if the shop/web exposure decision is waiting for the user
func exposureWaiting(r *Result) bool {
	return slices.ContainsFunc(r.Undecided(), func(d Decision) bool { return d.Feature == "exposure/shop/web" })
}

// checkUndecided fails unless the exposure decision is waiting and no annotation is added for it
func checkUndecided(t *testing.T, r *Result, p *Patch) {
	t.Helper()
	if !exposureWaiting(r) {
		t.Fatalf("no exposure decision: %+v", r.Decisions)
	}
	// checking if theres a patch, if so none of its ops may add an annotation
	if p == nil {
		return
	}
	// an idle timeout says nothing of who can connect, so its carried whatever the exposure
	m := load(t)
	for _, op := range p.Ops {
		k := strings.ReplaceAll(strings.ReplaceAll(strings.TrimPrefix(op.Path, "/metadata/annotations/"), "~1", "/"), "~0", "~")
		if op.Op == "add" && strings.HasPrefix(op.Path, "/metadata/annotations/") && !slices.ContainsFunc(m.Platforms, func(pl capability.Platform) bool {
			_, idle := pl.Translate.LoadBalancer.IdleTimeout.KeyOf(k)
			return idle
		}) {
			t.Errorf("exposure written while undecided: %+v", op)
		}
	}
}

// checkWritten fails unless the exposure is read without a decision and the target's key gets the value
func checkWritten(t *testing.T, r *Result, p *Patch, key, value string) {
	t.Helper()
	if exposureWaiting(r) {
		t.Fatalf("unexpected decision: %+v", r.Decisions)
	}
	if p == nil {
		t.Fatal("no patch")
	}
	if op := opAt(p, "/metadata/annotations/"+escape(key)); op == nil || op.Value != value {
		t.Errorf("%s not %s: %+v", key, value, p.Ops)
	}
}

// checkRemoved fails unless the source's older key is removed and not said as a dropped setting
func checkRemoved(t *testing.T, r *Result, p *Patch, key string) {
	t.Helper()
	if p == nil {
		t.Fatalf("no patch to remove %s", key)
	}
	if op := opAt(p, "/metadata/annotations/"+escape(key)); op == nil || op.Op != "remove" {
		t.Errorf("%s not removed: %+v", key, p)
	}
	if strings.Contains(strings.Join(r.Notes, "\n"), "("+key) {
		t.Errorf("%s said as dropped: %v", key, r.Notes)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
