// tests that a token in a URL's query, like an Argo CD repoURL or a Flux source URL, is redacted the way a URL with a password is, and an ordinary query is kept

package redact_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// check that each URL with a credential in its query is replaced and recorded, keeping the object out of the applied set, and that each ordinary URL is left as it was
func TestURLQueryCredentials(t *testing.T) {
	// the values are built here, never written whole in the source, so secret scanners dont flag this file
	tok := "s3cr" + strings.Repeat("Et9x", 6)
	hex := strings.Repeat("0a1b2c3d", 8)
	presigned := "https://acme-charts.s3.amazonaws.com/index.yaml?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Date=20261225T000000Z&X-Amz-Expires=3600&X-Amz-SignedHeaders=host"
	argo := func(u string) map[string]any {
		return map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application", "metadata": map[string]any{"name": "shop", "namespace": "argocd"},
			"spec": map[string]any{"source": map[string]any{"repoURL": u, "targetRevision": "main", "path": "deploy"}}}
	}
	flux := func(kind, u string) map[string]any {
		return map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": kind, "metadata": map[string]any{"name": "shop", "namespace": "flux-system"},
			"spec": map[string]any{"interval": "5m", "url": u}}
	}
	for _, c := range []struct {
		name string
		obj  map[string]any
		// path is where the credential sits, empty when the URL is ordinary and must be kept
		path, leak string
	}{
		{"argo access_token", argo("https://git.acme.dev/shop.git?access_token=" + tok), "spec.source.repoURL", tok},
		{"argo token", argo("https://git.acme.dev/shop.git?ref=main&token=" + tok), "spec.source.repoURL", tok},
		{"gitlab private_token", flux("GitRepository", "https://gitlab.acme.dev/shop.git?private_token="+tok), "spec.url", tok},
		{"gitlab job_token", flux("GitRepository", "https://gitlab.acme.dev/shop.git?job_token="+tok), "spec.url", tok},
		{"oauth_token", flux("GitRepository", "https://git.acme.dev/shop.git?oauth_token="+tok), "spec.url", tok},
		{"azure sas", flux("HelmRepository", "https://acmecharts.blob.core.windows.net/charts?sv=2022-11-02&sp=r&sig="+tok+"%3D"), "spec.url", tok},
		{"s3 presigned", flux("HelmRepository", presigned+"&X-Amz-Signature="+hex), "spec.url", hex},
		{"s3 session token", flux("Bucket", "https://acme-charts.s3.amazonaws.com/?X-Amz-Security-Token="+tok), "spec.url", tok},
		{"gcs signed", flux("HelmRepository", "https://storage.googleapis.com/acme-charts/index.yaml?X-Goog-Algorithm=GOOG4-RSA-SHA256&X-Goog-Signature="+hex), "spec.url", hex},
		{"cloudfront signed", flux("HelmRepository", "https://charts.acme.dev/index.yaml?Expires=1798761600&Signature="+tok+"~&Key-Pair-Id=K2JCJMDEHXQW5F"), "spec.url", tok},
		{"ref main", argo("https://git.acme.dev/shop.git?ref=main"), "", ""},
		{"no query", flux("GitRepository", "https://git.acme.dev/shop.git"), "", ""},
		{"presigned without signature", flux("HelmRepository", presigned), "", ""},
		{"token reference", argo("https://git.acme.dev/shop.git?token=${GIT_TOKEN}"), "", ""},
		{"signature version", flux("HelmRepository", "https://charts.acme.dev/index.yaml?signature_version=v4&region=us-east-1"), "", ""},
		{"short sig", flux("HelmRepository", "https://charts.acme.dev/index.yaml?sig=abc"), "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := json.Marshal(c.obj)
			if err != nil {
				t.Fatal(err)
			}
			o := process(t, string(b))
			out, err := json.Marshal(o.Object)
			if err != nil {
				t.Fatal(err)
			}
			// checking if its an ordinary URL, if so nothing is redacted
			if c.path == "" {
				if len(o.Redactions) != 0 {
					t.Errorf("redacted %v", paths(o))
				}
				return
			}
			// checking if the credential survived anywhere in the object
			if strings.Contains(string(out), c.leak) {
				t.Errorf("credential survived: %s", out)
			}
			// checking if the redaction is recorded at the URL's path, so the object is kept out of the applied set
			if !slices.Contains(paths(o), c.path) || !strings.Contains(string(out), redact.Placeholder) {
				t.Errorf("redactions = %v, want %s", paths(o), c.path)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
