// tests that --mode target-defaults leaves a target-access decision that kept an object internal as decided, never rereads it as the target's default

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a Service and an Ingress kept internal by target-access, from an export that doesn't say its cloud, are internal by that decision under --mode target-defaults, and say so
func TestTargetDefaultsKeepsForced(t *testing.T) {
	t.Parallel()
	for _, y := range []string{
		probeSvc(`service.beta.kubernetes.io/aws-load-balancer-security-groups: sg-1`, ""),
		probeIng(`alb.ingress.kubernetes.io/security-groups: sg-1`, "ingressClassName: alb, "),
	} {
		o := u(t, y)
		r, outcome := probeDefaults(t, []*unstructured.Unstructured{o}, platform.Unknown, platform.EKS, ModeTargetDefaults, true)
		if outcome != "" {
			t.Fatalf("%s: %s", o.GetKind(), outcome)
		}
		p := patchFor(r, o.GetKind(), o.GetName())
		if p == nil {
			t.Fatalf("%s: no patch", o.GetKind())
		}
		if why := strings.Join(p.Why, "; "); !strings.Contains(why, "your decision on EKS's own keys") {
			t.Errorf("%s: %s", o.GetKind(), why)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
