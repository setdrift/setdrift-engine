// tests that a Secret's annotations other than last-applied are searched for credentials like any other kind's, and its data is still redacted once

package redact_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// check that a credential in a Secret's annotation is redacted as in a ConfigMap's, its data is redacted as before, and last-applied is still removed
// and that a Secret's labels are treated as every other kind's are
func TestSecretAnnotationsSearched(t *testing.T) {
	meta := func(kind string) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": kind,
			"metadata": map[string]any{"name": "web-config", "namespace": "shop",
				"labels": map[string]any{"app": "web", "shop.example/key": awsKey},
				"annotations": map[string]any{
					"shop.example/note": "key " + awsKey + " for the web app",
					"kubectl.kubernetes.io/last-applied-configuration": `{"stringData":{"token":"` + awsKey + `"}}`,
				}},
			"data": map[string]any{"token": "c2hvcC10b2tlbg=="}}
	}
	run := func(kind string) (map[string]any, []string) {
		b, err := json.Marshal(meta(kind))
		if err != nil {
			t.Fatal(err)
		}
		o := process(t, string(b))
		return o.Object, paths(o)
	}
	secret, secretPaths := run("Secret")
	cm, _ := run("ConfigMap")
	ann := secret["metadata"].(map[string]any)["annotations"].(map[string]any)
	// checking if the annotation lost the credential
	if strings.Contains(ann["shop.example/note"].(string), awsKey) {
		t.Errorf("a Secret's annotation kept a credential")
	}
	// checking if last-applied is still gone
	if _, ok := ann["kubectl.kubernetes.io/last-applied-configuration"]; ok {
		t.Errorf("a Secret kept its last-applied annotation")
	}
	// checking if the data was redacted as before
	if secret["data"].(map[string]any)["token"] == "c2hvcC10b2tlbg==" {
		t.Errorf("a Secret kept its data value")
	}
	want := []string{"metadata.annotations.kubectl.kubernetes.io/last-applied-configuration", "data.token", "metadata.annotations.shop.example/note"}
	// checking if each was recorded once, so nothing is redacted twice
	for _, p := range want {
		if n := len(slices.DeleteFunc(slices.Clone(secretPaths), func(s string) bool { return s != p })); n != 1 {
			t.Errorf("redaction %s recorded %d times, want 1 (redactions %v)", p, n, secretPaths)
		}
	}
	// checking if the labels match what a ConfigMap keeps
	sl := secret["metadata"].(map[string]any)["labels"].(map[string]any)["shop.example/key"]
	cl := cm["metadata"].(map[string]any)["labels"].(map[string]any)["shop.example/key"]
	if sl != cl {
		t.Errorf("a Secret's label was handled differently from a ConfigMap's")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
