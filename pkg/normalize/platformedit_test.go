// tests that a platform's object someone changed keeps only the change, with the managedFields shapes the EKS VPC CNI add-on and kind 1.37 write

package normalize

import (
	"context"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// awsNode is kube-system's aws-node as the VPC CNI add-on applies it, as eks, with server-side apply, then a person's kubectl set env
// WARM_ENI_TARGET was the add-on's and kubectl set env changed it, so eks keeps the item and its name and kubectl-set took the value
// WARM_IP_TARGET is new, kubectl-set owns all of it
const awsNode = `{
  "apiVersion": "apps/v1", "kind": "DaemonSet",
  "metadata": {"name": "aws-node", "namespace": "kube-system", "labels": {"k8s-app": "aws-node", "app.kubernetes.io/name": "aws-node"},
    "managedFields": [
      {"manager": "eks", "operation": "Apply", "apiVersion": "apps/v1", "time": "2026-12-01T10:00:00Z", "fieldsType": "FieldsV1", "fieldsV1": {
        "f:metadata": {"f:labels": {"f:k8s-app": {}, "f:app.kubernetes.io/name": {}}},
        "f:spec": {"f:selector": {}, "f:template": {"f:metadata": {"f:labels": {"f:k8s-app": {}}},
          "f:spec": {"f:containers": {"k:{\"name\":\"aws-node\"}": {".": {}, "f:name": {}, "f:image": {},
            "f:env": {"k:{\"name\":\"WARM_ENI_TARGET\"}": {".": {}, "f:name": {}}, "k:{\"name\":\"AWS_VPC_K8S_CNI_LOGLEVEL\"}": {".": {}, "f:name": {}, "f:value": {}}}}}}}}}},
      {"manager": "kubectl-set", "operation": "Update", "apiVersion": "apps/v1", "time": "2026-12-20T10:00:00Z", "fieldsType": "FieldsV1", "fieldsV1": {
        "f:spec": {"f:template": {"f:spec": {"f:containers": {"k:{\"name\":\"aws-node\"}": {
          "f:env": {"k:{\"name\":\"WARM_ENI_TARGET\"}": {"f:value": {}}, "k:{\"name\":\"WARM_IP_TARGET\"}": {".": {}, "f:name": {}, "f:value": {}}}}}}}}}}
    ]},
  "spec": {"selector": {"matchLabels": {"k8s-app": "aws-node"}}, "template": {"metadata": {"labels": {"k8s-app": "aws-node"}},
    "spec": {"containers": [{"name": "aws-node", "image": "602401143452.dkr.ecr.us-west-2.amazonaws.com/amazon-k8s-cni:v1.20.0",
      "env": [{"name": "AWS_VPC_K8S_CNI_LOGLEVEL", "value": "DEBUG"}, {"name": "WARM_ENI_TARGET", "value": "2"}, {"name": "WARM_IP_TARGET", "value": "5"}]}]}}}
}`

// defaultNamespace is kind 1.37's default namespace after kubectl label and kubectl annotate, as read on 2026-12-30
const defaultNamespace = `{
  "apiVersion": "v1", "kind": "Namespace",
  "metadata": {"name": "default", "annotations": {"acme.io/team": "shop"},
    "labels": {"istio-injection": "enabled", "kubernetes.io/metadata.name": "default", "pod-security.kubernetes.io/enforce": "baseline"},
    "managedFields": [
      {"manager": "kube-apiserver", "operation": "Update", "apiVersion": "v1", "time": "2026-12-30T00:32:15Z", "fieldsType": "FieldsV1",
       "fieldsV1": {"f:metadata": {"f:labels": {".": {}, "f:kubernetes.io/metadata.name": {}}}}},
      {"manager": "kubectl-label", "operation": "Update", "apiVersion": "v1", "time": "2026-12-30T00:32:41Z", "fieldsType": "FieldsV1",
       "fieldsV1": {"f:metadata": {"f:labels": {"f:istio-injection": {}, "f:pod-security.kubernetes.io/enforce": {}}}}},
      {"manager": "kubectl-annotate", "operation": "Update", "apiVersion": "v1", "time": "2026-12-30T00:32:42Z", "fieldsType": "FieldsV1",
       "fieldsV1": {"f:metadata": {"f:annotations": {".": {}, "f:acme.io/team": {}}}}}
    ]},
  "spec": {"finalizers": ["kubernetes"]}, "status": {"phase": "Active"}
}`

// editFinding gives back the names of o's PLATFORM_EDIT_ONLY finding, and whether it has one
func editFinding(o *resource.Object) ([]string, bool) {
	for _, f := range o.Findings {
		if f.GetCode() == PlatformEditOnly {
			return f.GetNames(), true
		}
	}
	return nil, false
}

// check that a platform's object provenance noted the managers of keeps only the fields someone else changed, named in its finding, and that one it didnt note stays whole
func TestPlatformEdit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		in       string
		platform map[string]bool
		want     string
		fields   []string
	}{
		{"aws-node with env set by hand", awsNode, map[string]bool{"eks": true},
			`{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"aws-node","namespace":"kube-system"},` +
				`"spec":{"template":{"spec":{"containers":[{"env":[{"name":"WARM_ENI_TARGET","value":"2"},{"name":"WARM_IP_TARGET","value":"5"}],"name":"aws-node"}]}}}}`,
			[]string{"spec.template.spec.containers[aws-node].env[WARM_ENI_TARGET].value", "spec.template.spec.containers[aws-node].env[WARM_IP_TARGET].value"}},
		{"the default namespace labeled by hand", defaultNamespace, map[string]bool{"kube-apiserver": true},
			`{"apiVersion":"v1","kind":"Namespace","metadata":{"annotations":{"acme.io/team":"shop"},"labels":{"istio-injection":"enabled","pod-security.kubernetes.io/enforce":"baseline"},"name":"default"}}`,
			[]string{"metadata.annotations.acme.io/team", "metadata.labels.istio-injection", "metadata.labels.pod-security.kubernetes.io/enforce"}},
		// a kubectl edit that also added a finalizer to the namespace, the export still carries its labels alone, never the namespace's spec
		{"the default namespace edited with a finalizer", `{"apiVersion": "v1", "kind": "Namespace",
		  "metadata": {"name": "default", "labels": {"istio-injection": "enabled"}, "managedFields": [
		    {"manager": "kubectl-edit", "operation": "Update", "time": "2026-12-30T00:40:00Z", "fieldsType": "FieldsV1",
		     "fieldsV1": {"f:metadata": {"f:labels": {"f:istio-injection": {}}}, "f:spec": {"f:finalizers": {"v:\"acme.io/hold\"": {}}}}}]},
		  "spec": {"finalizers": ["kubernetes", "acme.io/hold"]}}`, map[string]bool{"kube-apiserver": true},
			`{"apiVersion":"v1","kind":"Namespace","metadata":{"labels":{"istio-injection":"enabled"},"name":"default"}}`,
			[]string{"metadata.labels.istio-injection"}},
	} {
		o := parse(t, tc.in)
		o.PlatformManagers = tc.platform
		if _, _, err := (Normalizer{}).Process(context.Background(), []*resource.Object{o}); err != nil {
			t.Fatal(err)
		}
		if got := jsonOf(o.Object); got != tc.want {
			t.Errorf("%s:\ngot  %s\nwant %s", tc.name, got, tc.want)
		}
		if names, ok := editFinding(o); !ok || !slices.Equal(names, tc.fields) {
			t.Errorf("%s: finding names %v (%v), want %v", tc.name, names, ok, tc.fields)
		}
	}
	// with no platform managers noted, aws-node keeps every field the add-on applied, as before
	o := parse(t, awsNode)
	run(t, o)
	if _, ok, _ := unstructured.NestedFieldNoCopy(o.Object, "spec", "selector"); !ok {
		t.Errorf("aws-node not noted as an edit lost its selector: %s", jsonOf(o.Object))
	}
	if _, ok := editFinding(o); ok {
		t.Error("aws-node not noted as an edit has a PLATFORM_EDIT_ONLY finding")
	}
}

// check that a change to a platform's webhook carries no CA bundle, the bundle is the source cluster's CA, and that an object only the platform wrote stays whole with no edit finding
func TestPlatformEditEdges(t *testing.T) {
	// a person's kubectl edit of a webhook's timeout and port that also pasted in the source cluster's CA bundle, so its no injector's write
	o := parse(t, `{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "MutatingWebhookConfiguration",
	  "metadata": {"name": "acme-hook", "managedFields": [
	    {"manager": "kubectl-create", "operation": "Update", "time": "2026-12-01T10:00:00Z", "fieldsType": "FieldsV1",
	     "fieldsV1": {"f:webhooks": {"k:{\"name\":\"acme.io\"}": {".": {}, "f:name": {}, "f:clientConfig": {"f:service": {}}}}}},
	    {"manager": "kubectl-edit", "operation": "Update", "time": "2026-12-20T10:00:00Z", "fieldsType": "FieldsV1",
	     "fieldsV1": {"f:webhooks": {"k:{\"name\":\"acme.io\"}": {"f:timeoutSeconds": {}, "f:clientConfig": {"f:caBundle": {}, "f:service": {"f:port": {}}}}}}}]},
	  "webhooks": [{"name": "acme.io", "timeoutSeconds": 5, "clientConfig": {"caBundle": "Y2E=", "service": {"name": "acme", "namespace": "acme", "port": 8443}}}]}`)
	o.PlatformManagers = map[string]bool{"kubectl-create": true}
	if _, _, err := (Normalizer{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	want := `{"apiVersion":"admissionregistration.k8s.io/v1","kind":"MutatingWebhookConfiguration","metadata":{"name":"acme-hook"},"webhooks":[{"clientConfig":{"service":{"name":"acme","namespace":"acme","port":8443}},"name":"acme.io","timeoutSeconds":5}]}`
	if got := jsonOf(o.Object); got != want {
		t.Errorf("webhook edit:\ngot  %s\nwant %s", got, want)
	}
	// aws-node with only the add-on's write, provenance noted eks, pruning keeps it whole and its not the change alone
	o = parse(t, awsNode)
	entries := o.GetManagedFields()
	o.SetManagedFields(entries[:1])
	o.PlatformManagers = map[string]bool{"eks": true}
	if _, _, err := (Normalizer{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	if _, ok := editFinding(o); ok || !slices.ContainsFunc(o.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.GetCode() == "CONTROLLER_CREATED" }) {
		t.Errorf("aws-node only eks wrote: findings %v, want CONTROLLER_CREATED and no %s", o.Findings, PlatformEditOnly)
	}
}

// check that fieldPaths names fields by list item names and never carries a value
func TestFieldPaths(t *testing.T) {
	got := fieldPaths(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "coredns", "namespace": "kube-system"},
		"data": map[string]any{"Corefile": "secret-looking value"}, "spec": map[string]any{"ports": []any{map[string]any{"port": 53}}}})
	want := []string{"data.Corefile", "spec.ports[0].port"}
	if !slices.Equal(got, want) {
		t.Errorf("paths %v, want %v", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
