// tests that no credential in a remote repo's URL survives Kustomize's build metadata annotations, and that the rest of them is kept

package redact_test

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// check the origin and transformations annotations keep their path and ref, lose the userinfo, query and fragment of each repo, and are dropped when they cant be read
func TestOriginRepoCleaned(t *testing.T) {
	const origin = "config.kubernetes.io/origin"
	const transformations = "alpha.config.kubernetes.io/transformations"
	cases := []struct {
		name  string
		key   string
		value string
		// want is the annotation after redaction, empty means its dropped
		want string
	}{
		{"local file kept as is", origin, "path: base/deployment.yaml\n", "path: base/deployment.yaml\n"},
		{"clean remote kept as is", origin, "path: deployment.yaml\nrepo: https://github.com/acme/shop\nref: v1.2.0\n",
			"path: deployment.yaml\nrepo: https://github.com/acme/shop\nref: v1.2.0\n"},
		{"user and token", origin, "path: deployment.yaml\nrepo: https://deploy:tok3n-value@github.com/acme/shop\nref: v1.2.0\n",
			"path: deployment.yaml\nrepo: https://github.com/acme/shop\nref: v1.2.0\n"},
		{"token alone", origin, "path: deployment.yaml\nrepo: https://tok3n-value@github.com/acme/shop.git\n",
			"path: deployment.yaml\nrepo: https://github.com/acme/shop.git\n"},
		{"token with ? and #", origin, "path: deployment.yaml\nrepo: \"https://deploy:t?k#n@github.com/acme/shop?ref=main#frag\"\nref: main\n",
			"path: deployment.yaml\nrepo: https://github.com/acme/shop\nref: main\n"},
		{"credential in the query", origin, "path: deployment.yaml\nrepo: https://git.acme.dev/shop?access_token=abcdef123456\n",
			"path: deployment.yaml\nrepo: https://git.acme.dev/shop\n"},
		{"ssh user", origin, "path: deployment.yaml\nrepo: ssh://git@github.com/acme/shop\n",
			"path: deployment.yaml\nrepo: ssh://github.com/acme/shop\n"},
		{"configured by kept", origin, "configuredIn: kustomization.yaml\nconfiguredBy:\n  apiVersion: builtin\n  kind: ConfigMapGenerator\nrepo: https://u:p4ss@github.com/acme/shop\n",
			"configuredIn: kustomization.yaml\nconfiguredBy:\n  apiVersion: builtin\n  kind: ConfigMapGenerator\nrepo: https://github.com/acme/shop\n"},
		{"slash in the password dropped", origin, "path: deployment.yaml\nrepo: https://deploy:pa/ss@github.com/acme/shop\n", ""},
		{"not YAML dropped", origin, "path: [deployment.yaml\nrepo: https://deploy:tok3n@github.com/acme/shop\n", ""},
		{"not a mapping dropped", origin, "https://deploy:tok3n@github.com/acme/shop\n", ""},
		{"repo not a string dropped", origin, "path: deployment.yaml\nrepo:\n  url: https://deploy:tok3n@github.com/acme/shop\n", ""},
		{"each transformation cleaned", transformations,
			"- path: patch.yaml\n  repo: https://deploy:tok3n@github.com/acme/shop?x=1\n  ref: main\n- path: local.yaml\n",
			"- path: patch.yaml\n  repo: https://github.com/acme/shop\n  ref: main\n- path: local.yaml\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obj := resource.New(&unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata": map[string]any{
					"name":        "shop",
					"annotations": map[string]any{c.key: c.value, "acme.dev/team": "shop"},
				},
			}})
			out, _, err := redact.SecretRedactor{}.Process(context.Background(), []*resource.Object{obj})
			if err != nil {
				t.Fatal(err)
			}
			ann := out[0].GetAnnotations()
			got, ok := ann[c.key]
			// checking if it should be dropped
			if c.want == "" {
				if ok {
					t.Fatalf("annotation kept as %q, want it dropped", got)
				}
			} else if got != c.want {
				t.Fatalf("annotation\n%q\nwant\n%q", got, c.want)
			}
			// checking no part of a credential is left anywhere in the annotations
			for _, v := range ann {
				for _, s := range []string{"tok3n", "deploy:", "p4ss", "t?k", "access_token"} {
					if strings.Contains(v, s) {
						t.Fatalf("%q survived in %q", s, v)
					}
				}
			}
			if ann["acme.dev/team"] != "shop" {
				t.Fatal("other annotations changed")
			}
			// checking a cleaned URL isnt taken for a secret, which would keep the object out of the applied set
			if c.want != "" && len(out[0].Redactions) > 0 {
				t.Fatalf("unexpected redactions %v", out[0].Redactions)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
