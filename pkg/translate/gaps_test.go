package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// a Service's load balancer settings that don't carry over are said, its exposure isn't, since that's written for the target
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
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(r.Notes, "\n")
	for _, k := range []string{"aws-load-balancer-ssl-cert", "aws-load-balancer-healthcheck-path"} {
		if !strings.Contains(notes, k) {
			t.Errorf("%s isn't said: %s", k, notes)
		}
	}
	if strings.Contains(notes, "aws-load-balancer-scheme") {
		t.Errorf("the exposure annotation is said as dropped, it's written for AKS: %s", notes)
	}
	if strings.Contains(notes, "arn:aws:acm") {
		t.Errorf("the note quotes a value: %s", notes)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
