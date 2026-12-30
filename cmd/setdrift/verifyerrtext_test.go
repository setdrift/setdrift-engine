// tests verify's ranges and network policy checks keep an API server's error as its structure, never its text

package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/translate"
)

// webhookLeak is a webhook's failure whose message quotes an env var with a made-up value
var webhookLeak = &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: 500, Reason: metav1.StatusReasonInternalError,
	Message: `failed calling webhook "audit.acme.io": [{"name":"DB_PASSWORD","value":"made-up-verify-2"}]`}}

// check a failed read of the API's Service, the nodes, a DaemonSet list or a ConfigMap says the failure's class and the webhook, never what it sent
func TestVerifyChecksNoErrorText(t *testing.T) {
	lists := map[schema.GroupVersionResource]string{servicesGVR: "ServiceList", nodesGVR: "NodeList", daemonSetsGVR: "DaemonSetList", configMapsGVR: "ConfigMapList"}
	failing := func() *dynamicfake.FakeDynamicClient {
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists)
		dyn.PrependReactor("*", "*", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, webhookLeak })
		return dyn
	}
	c := checkRanges(context.Background(), failing(), &translate.StampRanges{Choice: "keep", SourceServices: []string{"10.0.0.0/16"}})
	_, why, _, ev := targetNetworkPolicy(context.Background(), failing(), "")
	ds := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": "kube-system", "name": "cilium"}}}
	_, settingsWhy := engineSettings(context.Background(), failing(), []*unstructured.Unstructured{ds})
	all := fmt.Sprintf("%+v %s %+v %+v", c, why, ev, settingsWhy)
	if strings.Contains(all, "made-up") || strings.Contains(all, "DB_PASSWORD") {
		t.Fatalf("an error's text kept: %s", all)
	}
	for _, want := range []string{"reading default/kubernetes: webhook failed (HTTP 500 InternalError; webhook audit.acme.io)", "listing nodes: webhook failed"} {
		if !strings.Contains(all, want) {
			t.Errorf("want %q in %s", want, all)
		}
	}
	if got := settingsWhy["Cilium"]; got != "reading the ConfigMap kube-system/cilium-config failed: webhook failed (HTTP 500 InternalError; webhook audit.acme.io)" {
		t.Errorf("engine settings: %q", got)
	}
	if !strings.Contains(why, "failed: webhook failed (HTTP 500 InternalError; webhook audit.acme.io)") {
		t.Errorf("network policy: %s", why)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
