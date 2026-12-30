// tests that a token in the kubeconfig's server URL never reaches verify's messages, the insecure warning, a terminal error or client-go's log

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/klog/v2"

	"setdrift.io/setdrift-engine/pkg/translate"
)

// tokenServer is a made-up server URL with a token in its query, like a proxy that takes one there
const tokenServer = "https://shop.acme.example/k8s/clusters/c-1?token=made-up-tok"

// tokenErr is the error client-go gives for a request to tokenServer that failed on the way, quoting the URL
func tokenErr() error {
	return &url.Error{Op: "Get", URL: tokenServer, Err: errors.New("EOF")}
}

// failingDynamic gives back a fake dynamic client whose every request fails with tokenErr
func failingDynamic(lists map[schema.GroupVersionResource]string, objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objs...)
	dyn.PrependReactor("*", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, tokenErr()
	})
	return dyn
}

// check that the network policy check's failed reads, of DaemonSets, an engine's settings ConfigMap and the VPC CNI's, name the API server, not the URL
func TestNetworkPolicyErrorsHideURLToken(t *testing.T) {
	lists := map[schema.GroupVersionResource]string{daemonSetsGVR: "DaemonSetList", configMapsGVR: "ConfigMapList"}
	// invoking targetNetworkPolicy with every list failing, its defined in verifynetpol.go
	if e, why, _, _ := targetNetworkPolicy(context.Background(), failingDynamic(lists), ""); !strings.Contains(why, "listing DaemonSets") || strings.Contains(why, "made-up-tok") {
		t.Errorf("DaemonSets: %q %q, want the failure without the token", e, why)
	}
	// a cluster running Cilium, whose settings ConfigMap and the VPC CNI's fail to read
	cilium := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": "kube-system", "name": "cilium"}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, cilium)
	dyn.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, tokenErr()
	})
	_, why, _, ev := targetNetworkPolicy(context.Background(), dyn, "")
	if !strings.Contains(why, "reading the ConfigMap kube-system/") || strings.Contains(why, "made-up-tok") {
		t.Errorf("VPC CNI ConfigMap: %q, want the failure without the token", why)
	}
	if s := ev.settingsWhy["Cilium"]; !strings.Contains(s, "reading the ConfigMap") || strings.Contains(s, "made-up-tok") {
		t.Errorf("settings ConfigMap: %q, want the failure without the token", s)
	}
}

// check that the ranges check's failed reads name the API server, not the URL
func TestRangesErrorsHideURLToken(t *testing.T) {
	lists := map[schema.GroupVersionResource]string{servicesGVR: "ServiceList", nodesGVR: "NodeList"}
	sr := &translate.StampRanges{Choice: "keep", SourcePods: []string{"10.8.0.0/14"}, SourceServices: []string{"10.0.0.0/16"}}
	// invoking checkRanges with every read failing, its defined in verifyranges.go
	c := checkRanges(context.Background(), failingDynamic(lists), sr)
	if len(c.Unread) != 2 || strings.Contains(strings.Join(c.Unread, " "), "made-up-tok") {
		t.Errorf("%q, want both reads failed without the token", c.Unread)
	}
}

// check that the insecure-skip-tls-verify warning names the server without the token in its query
func TestWarnInsecureHidesURLToken(t *testing.T) {
	var b strings.Builder
	// invoking warnInsecure, its defined in kubeconfig.go
	warnInsecure(&b, &kubeContext{name: "dev", config: &rest.Config{Host: tokenServer, TLSClientConfig: rest.TLSClientConfig{Insecure: true}}})
	if !strings.Contains(b.String(), "shop.acme.example") || strings.Contains(b.String(), "made-up-tok") {
		t.Errorf("%q, want the host without the token", b.String())
	}
}

// check that a terminal error wrapping a failed request, as discovery's are, names the API server, not the URL
func TestPrintErrorHidesURLToken(t *testing.T) {
	var b strings.Builder
	// invoking printError, its defined in main.go
	printError(&b, fmt.Errorf("discovering API groups (/apis): %w", tokenErr()))
	if !strings.Contains(b.String(), "the API server") || strings.Contains(b.String(), "made-up-tok") {
		t.Errorf("%q, want the error without the token", b.String())
	}
}

// check that client-go's own log lines, like its throttling one with the request's URL, never reach stderr
func TestClientLogsQuiet(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = stderr; klog.ClearLogger() })
	// invoking quietClientLogs, its defined in main.go
	quietClientLogs()
	klog.Background().Info("Waited before sending request", "URL", tokenServer)
	klog.ErrorS(nil, "request failed", "URL", tokenServer)
	klog.Flush()
	_ = w.Close()
	got, _ := io.ReadAll(r)
	if strings.Contains(string(got), "made-up-tok") {
		t.Errorf("stderr holds the token: %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
