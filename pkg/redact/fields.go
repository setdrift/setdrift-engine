// replaces the fields an API defines to hold a secret in plain text, whatever the value looks like, so the object stays readable and the secret doesn't
// the walk judges a value by its key and shape, and a short or plain secret in a field named like keyValue slips past that, so these go by their path
// GKE's BackendConfig takes its IAP OAuth client secret and its Cloud CDN signing keys inline, beside a secretName form, as
// kubernetes/ingress-gce pkg/apis/backendconfig/v1/types.go defines (OAuthClientCredentials.ClientSecret and SignedUrlKey.KeyValue, at tag v1.44.3)

package redact

import (
	"fmt"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// plainSecretField is one field an API defines to hold a secret in plain text, by its path, a list's items marked by "[]", and what it holds, for the redaction's why
type plainSecretField struct {
	path []string
	what string
}

// plainSecretFields are the fields, by group and kind, that hold a secret in plain text by their API's own definition
var plainSecretFields = map[schema.GroupKind][]plainSecretField{
	{Group: "cloud.google.com", Kind: "BackendConfig"}: {
		// in the order the walk goes, by key
		{[]string{"spec", "cdn", "signedUrlKeys", "[]", "keyValue"}, "a Cloud CDN URL signing key"},
		{[]string{"spec", "iap", "oauthclientCredentials", "clientSecret"}, "an IAP OAuth client secret"},
	},
}

// blankPlainSecretFields takes an object and replaces each non-empty string in the fields plainSecretFields names for its kind, calling redact with its path and why
// the paths are written as the walk writes them, a list item by its index, so a value the walk would also have taken is recorded once
func blankPlainSecretFields(o *resource.Object, redact func(path, why string)) {
	gvk := o.GroupVersionKind()
	for _, f := range plainSecretFields[gvk.GroupKind()] {
		blankAt(o.Object, f.path, "", f.what, redact)
	}
}

// blankAt goes down v along path, written so far as at, and replaces the string at its end with Placeholder
func blankAt(v any, path []string, at, what string, redact func(path, why string)) {
	if len(path) == 0 {
		return
	}
	join := func(key string) string {
		if at == "" {
			return key
		}
		return at + "." + key
	}
	switch n := v.(type) {
	case map[string]any:
		key := path[0]
		if len(path) == 1 {
			// a value already replaced, or empty, holds nothing to take
			if s, ok := n[key].(string); ok && s != "" && s != Placeholder {
				n[key] = Placeholder
				redact(join(key), what)
			}
			return
		}
		// a list's items are labelled by their index, as the walk labels an item with no name
		if path[1] == "[]" {
			items, _ := n[key].([]any)
			for i, it := range items {
				blankAt(it, path[2:], fmt.Sprintf("%s[%d]", join(key), i), what, redact)
			}
			return
		}
		blankAt(n[key], path[1:], join(key), what, redact)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
