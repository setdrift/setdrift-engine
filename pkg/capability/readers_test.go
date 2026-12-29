// tests reading a load balancer Service's exposure from the AWS Load Balancer Controller's type and the legacy AWS key

package capability

import (
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that a Service the AWS Load Balancer Controller takes by its type reads internal unless its scheme says internet-facing, and that the legacy AWS key matches only as written
func TestServiceExposureAWS(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// each case is a Service's class and annotations and the exposure it must read, empty for a decision
	cases := []struct {
		name string
		cls  string
		ann  map[string]string
		want string
	}{
		{"type external", "", map[string]string{platform.LBCTypeAnnotation: "external"}, "internal"},
		{"type nlb-ip", "", map[string]string{platform.LBCTypeAnnotation: "nlb-ip"}, "internal"},
		{"type external internet-facing", "", map[string]string{platform.LBCTypeAnnotation: "external", "service.beta.kubernetes.io/aws-load-balancer-scheme": "internet-facing"}, "external"},
		{"type nlb", "", map[string]string{platform.LBCTypeAnnotation: "nlb"}, "external"},
		{"legacy false", "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-internal": "false"}, "external"},
		{"legacy False", "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-internal": "False"}, ""},
		{"legacy True", "", map[string]string{"service.beta.kubernetes.io/aws-load-balancer-internal": "True"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, by := m.ServiceExposure(c.cls, c.ann, platform.EKS); got != c.want {
				t.Errorf("got %q by %s, want %q", got, by, c.want)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
