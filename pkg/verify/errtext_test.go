package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// leakyGet is fakeCluster with a Get that fails for the names in errs, a refused get or an error about the object
type leakyGet struct {
	fakeCluster
	getErrs map[string]error
}

// Get gives back the error set for the name, otherwise fakeCluster's answer
func (l leakyGet) Get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if err := l.getErrs[name]; err != nil {
		return nil, err
	}
	return l.fakeCluster.Get(ctx, gvr, ns, name)
}

// check a made-up credential a webhook's or the API server's error quotes never reaches verify's report, which the terminal and its JSON print
// a refused get, a get the object rejected, a refused patch and a webhook's rejection of the dry-run, each kept as its class and status, and a fatal error too
func TestDryRunErrorsNoText(t *testing.T) {
	leak := `[{"name":"DB_PASSWORD","value":"made-up-verify-1"}]`
	gr := schema.GroupResource{Resource: "configmaps"}
	live := map[string]*unstructured.Unstructured{}
	files := map[string]string{}
	var names []string
	for _, n := range []string{"get-refused", "get-rejected", "patch-refused", "webhook"} {
		live[n] = cm(n, "v", "1")
		files[n+".yaml"] = manifest("ConfigMap", n)
		names = append(names, n+".yaml")
	}
	files["kustomization.yaml"] = kustomization(names...)
	repo := writeRepo(t, files)
	cluster := leakyGet{
		fakeCluster: fakeCluster{live: live, errs: map[string]error{
			"patch-refused": apierrors.NewForbidden(gr, "patch-refused", errors.New(leak)),
			"webhook":       apierrors.NewInternalError(fmt.Errorf(`failed calling webhook "policy.acme.io": %s`, leak)),
		}},
		getErrs: map[string]error{
			"get-refused":  apierrors.NewForbidden(gr, "get-refused", errors.New(leak)),
			"get-rejected": apierrors.NewBadRequest(leak),
		},
	}
	report, err := (DryRunVerifier{Cluster: cluster, Mapper: mapper()}).Verify(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(report)
	text := fmt.Sprintf("%+v %s", report, out)
	if strings.Contains(text, "made-up-verify-1") || strings.Contains(text, "DB_PASSWORD") {
		t.Fatalf("the report holds the error's text:\n%s", out)
	}
	for _, want := range []string{"these credentials may not get it: forbidden (HTTP 403 Forbidden; configmaps get-refused)", "bad request (HTTP 400 BadRequest)",
		"forbidden (HTTP 403 Forbidden; configmaps patch-refused)", "webhook failed (HTTP 500 InternalError; webhook policy.acme.io)"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the report lacks %q:\n%s", want, out)
		}
	}
	// checking an error that ends the run keeps only the class, the expired credential's text gone
	cluster.getErrs = map[string]error{"get-refused": apierrors.NewUnauthorized(leak)}
	_, err = (DryRunVerifier{Cluster: cluster, Mapper: mapper()}).Verify(context.Background(), repo)
	if err == nil || strings.Contains(err.Error(), "made-up-verify-1") || !strings.Contains(err.Error(), "unauthorized (HTTP 401 Unauthorized)") {
		t.Errorf("fatal error = %v", err)
	}
	// checking a dry-run that ends the run does the same
	cluster.getErrs = nil
	cluster.errs = map[string]error{"webhook": apierrors.NewUnauthorized(leak)}
	_, err = (DryRunVerifier{Cluster: cluster, Mapper: mapper()}).Verify(context.Background(), repo)
	if err == nil || strings.Contains(err.Error(), "made-up-verify-1") || !strings.Contains(err.Error(), "unauthorized (HTTP 401 Unauthorized)") {
		t.Errorf("fatal dry-run error = %v", err)
	}
}

// leakyMapper is a RESTMapper whose mapping fails with err, as one backed by discovery does when the API server's answer fails
type leakyMapper struct {
	meta.RESTMapper
	err error
}

// RESTMapping gives back the error
func (m leakyMapper) RESTMapping(schema.GroupKind, ...string) (*meta.RESTMapping, error) {
	return nil, m.err
}

// check a type the mapper couldnt map is named by its group, version and kind, never by the mapper's error, which can carry the API server's text
func TestNotServedNoErrorText(t *testing.T) {
	repo := writeRepo(t, map[string]string{"cm.yaml": manifest("ConfigMap", "cm"), "kustomization.yaml": kustomization("cm.yaml")})
	m := leakyMapper{RESTMapper: mapper(), err: apierrors.NewServiceUnavailable("token=made-up-map-1")}
	report, err := (DryRunVerifier{Cluster: fakeCluster{}, Mapper: m}).Verify(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(report)
	if strings.Contains(string(out), "made-up-map") || !strings.Contains(string(out), "type not served by the cluster: /v1, Kind=ConfigMap") {
		t.Errorf("report %s", out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
