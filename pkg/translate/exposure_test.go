// tests reading a load balancer's exposure from the older annotations EKS and GKE still read, and that an exposure SetDrift can't read becomes a decision

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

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
		{"two keys disagree", "service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing\n    service.beta.kubernetes.io/aws-load-balancer-internal: \"true\"", "", platform.EKS, platform.GKE, "", "", "service.beta.kubernetes.io/aws-load-balancer-scheme"},
	}
	// going through the cases
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doc := "apiVersion: v1\nkind: Service\nmetadata:\n  name: web\n  namespace: shop\n"
			// checking if the case has annotations, if so theyre added
			if c.ann != "" {
				doc += "  annotations:\n    " + c.ann + "\n"
			}
			doc += "spec:\n  type: LoadBalancer\n"
			// checking if the case has a class, if so its added
			if c.class != "" {
				doc += "  loadBalancerClass: " + c.class + "\n"
			}
			r, err := Translate([]*unstructured.Unstructured{u(t, doc)}, c.from, c.to, load(t), nil, Source{})
			if err != nil {
				t.Fatal(err)
			}
			p := patchFor(r, "Service", "web")
			undecided := slices.ContainsFunc(r.Undecided(), func(d Decision) bool { return d.Feature == "exposure/shop/web" })
			// checking if the case expects a decision, if so it must be waiting and nothing written for the exposure
			if c.key == "" {
				if !undecided {
					t.Fatalf("no exposure decision: %+v", r.Decisions)
				}
				// checking that no ops add an exposure annotation for the target
				if p != nil {
					for _, op := range p.Ops {
						if op.Op == "add" && strings.HasPrefix(op.Path, "/metadata/annotations/") {
							t.Errorf("exposure written while undecided: %+v", op)
						}
					}
				}
			} else {
				if undecided {
					t.Fatalf("unexpected decision: %+v", r.Decisions)
				}
				// checking if the target's exposure annotation is written with the internal value
				if p == nil {
					t.Fatal("no patch")
				}
				if op := opAt(p, "/metadata/annotations/"+escape(c.key)); op == nil || op.Value != c.value {
					t.Errorf("%s not %s: %+v", c.key, c.value, p.Ops)
				}
			}
			// checking if the source's older key is removed and not said as a dropped setting
			if c.removed != "" {
				if op := opAt(p, "/metadata/annotations/"+escape(c.removed)); op == nil || op.Op != "remove" {
					t.Errorf("%s not removed: %+v", c.removed, p)
				}
				if strings.Contains(strings.Join(r.Notes, "\n"), "("+c.removed) {
					t.Errorf("%s said as dropped: %v", c.removed, r.Notes)
				}
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
