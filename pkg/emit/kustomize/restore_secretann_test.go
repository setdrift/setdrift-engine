// tests RESTORE.md's secrets step for Secrets whose annotation was redacted, the way A copy, the Secrets created empty and service account tokens

package kustomize

import (
	"path/filepath"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// annotated builds a Secret whose note annotation was redacted, with a value its controller generated when controller is set
func annotated(ns, name, secretType, controller string) *snapshotv1alpha1.Resource {
	r := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "Secret", Namespace: ns, Name: name,
		ManifestJson: `{"apiVersion":"v1","kind":"Secret","type":"` + secretType + `","metadata":{"name":"` + name + `","namespace":"` + ns +
			`","annotations":{"shop.example/note":"SETDRIFT_REDACTED"}},"data":{}}`,
		Redactions: []*snapshotv1alpha1.Redaction{{Path: "metadata.annotations.shop.example/note", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE}}}
	// checking if a controller generated a value, if so its recorded first, as the redactor records data before annotations
	if controller != "" {
		r.Redactions = append([]*snapshotv1alpha1.Redaction{{Path: "data.k", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_GENERATED_VALUE, Controller: controller}}, r.Redactions...)
	}
	return r
}

// restoreMD emits the resources and gives back RESTORE.md
func restoreMD(t *testing.T, rs ...*snapshotv1alpha1.Resource) string {
	t.Helper()
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Producer: &snapshotv1alpha1.Producer{Version: "test"}, Resources: rs}
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	return string(mustRead(t, filepath.Join(ClusterDir(dir, "prod"), "RESTORE.md")))
}

// check that way A's merge copy brings a Secret's redacted annotation, and writes no empty data
func TestMergeCopiesRedactedAnnotation(t *testing.T) {
	md := restoreMD(t, annotated("shop", "web-config", "Opaque", "web-operator"))
	// checking if the copy reads the annotation from the source
	if !strings.Contains(md, `annotations: {"shop.example/note": .metadata.annotations["shop.example/note"]}`) {
		t.Errorf("way A doesn't copy the redacted annotation:\n%s", md)
	}
	// checking if an empty data map is written
	if strings.Contains(md, "data: {}") {
		t.Error("way A writes an empty data map")
	}
}

// check that a Secret its controller fills in is still created empty and its namespace restarted when an annotation was redacted, and the annotation is still to fill
// and that way A copies its whole metadata, as the create-empty apply wrote it under the same field manager
func TestFilledSecretWithRedactedAnnotation(t *testing.T) {
	r := annotated("argocd", "argocd-secret", "Opaque", "argocd-server")
	r.Findings = []*snapshotv1alpha1.Finding{{Code: "SECRET_FILLED_BY_CONTROLLER"}}
	md := restoreMD(t, r)
	for _, want := range []string{
		"**Create these empty.**",
		`kubectl --context "$DST" create --dry-run=client -o json -f redacted/namespaces/argocd/secret/argocd-secret.yaml.redacted | ` +
			`jq 'del(.metadata.annotations["shop.example/note"])' | kubectl --context "$DST" apply --server-side --field-manager=setdrift-restore -f -   # filled in by argocd-server`,
		`kubectl --context "$DST" -n argocd rollout restart deployment,statefulset,daemonset`,
		"metadata.annotations.shop.example/note",
		`labels: (.metadata.labels // {})`,
	} {
		// checking if the line is missing from RESTORE.md
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q", want)
		}
	}
	// checking if the create-empty step applies the file as it is, with the placeholder in it
	if strings.Contains(md, "argocd-secret.yaml.redacted   # filled in") {
		t.Error("the create-empty step applies the file with its placeholder")
	}
	// checking if the step still says the files have no values
	if strings.Contains(md, "The files have no values") {
		t.Error("the create-empty step says the files have no values")
	}
	// checking if the namespace is restarted twice
	if n := strings.Count(md, `-n argocd rollout restart`); n != 1 {
		t.Errorf("argocd restarted %d times, want 1", n)
	}
}

// check that a service account token Secret with a redacted annotation stays on the token path, never copied whole from the source, with its annotation to fill
func TestTokenSecretWithRedactedAnnotation(t *testing.T) {
	md := restoreMD(t, annotated("shop", "web-token", "kubernetes.io/service-account-token", ""))
	// checking if way A copies the token Secret from the source
	if strings.Contains(md, "get secret/web-token") || strings.Contains(md, "**A. Copy them") {
		t.Errorf("way A copies the token Secret from the source:\n%s", md)
	}
	for _, want := range []string{
		"Service account tokens (`shop/web-token`)",
		"metadata.annotations.shop.example/note",
		`apply --server-side --field-manager=setdrift-restore -f redacted/namespaces/shop/secret/web-token.yaml.redacted`,
	} {
		// checking if the line is missing from RESTORE.md
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q", want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
