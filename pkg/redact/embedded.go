// drops secret values found outside Secrets, like literal env values, keys in ConfigMaps and credentials in custom resources
// each is replaced with Placeholder and recorded as a SECRET_VALUE redaction, so the resource is written for reference only (kustomize.ReferenceOnly) like a Secret, applying it would overwrite the real value
// a value counts when its unmistakably a credential (valuePatterns) anywhere, or when its non-empty under a secret-like name (secretName), a map key, the name of a name/value pair such as an env var, or a flag before it in a list
// a string with no name to go on also counts when it assigns a secret-like name, holds a credential in base64, or looks like a random token (judge in assign.go)

package redact

import (
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// skipGroups are the API groups whose objects are left alone, their content is meant to be committed (sealed ciphertext) or names secrets rather than holding them
var skipGroups = map[string]bool{
	"external-secrets.io":        true, // references to remote keys
	"bitnami.com":                true, // SealedSecrets, ciphertext thats safe in Git
	"secrets-store.csi.x-k8s.io": true, // SecretProviderClass, references only
	"apiextensions.k8s.io":       true, // CRD schemas describe fields, they hold no values
}

// HasCredential tells if s holds a value thats unmistakably a credential, by valuePatterns, for text from outside like an error message
func HasCredential(s string) bool { return matchValue(s) != "" }

// CredentialKind gives back what kind of credential s unmistakably holds, like "an AWS access key", or empty when none
// it names the first pattern that matched and never any part of s, so the result is safe to store and show
// the names are for people and may change between versions, so match on them only to show them
func CredentialKind(s string) string { return matchValue(s) }

// embeddedFinding is one redacted value, its path and why it was taken for a secret, for the finding redactEmbedded adds
type embeddedFinding struct{ path, why string }

// redactEmbedded takes an object thats not a Secret and drops the secret values found in its fields, replacing each with Placeholder
// it then adds a SECRET_IN_MANIFEST warning naming where, and how to move the value into a Secret
func redactEmbedded(o *resource.Object) {
	// checking if the object will be dropped anyway, or is in a group meant to hold references or ciphertext, if so its left alone
	if o.Partial || skipGroups[o.GroupVersionKind().Group] {
		return
	}
	var found []embeddedFinding
	// redact records one dropped value, for the finding and as a SECRET_VALUE redaction that keeps the resource out of the applied set
	redact := func(path, why string) {
		found = append(found, embeddedFinding{path, why})
		o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{
			Path:   path,
			Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE,
		})
	}
	// going through the top-level fields in a fixed order
	for _, key := range slices.Sorted(maps.Keys(o.Object)) {
		v := o.Object[key]
		// checking which top-level field this is, apiVersion, kind and status are skipped and metadata is only partly searched
		switch key {
		case "apiVersion", "kind", "status":
			continue
		case "metadata":
			// names and labels are not secret, annotations rarely are, so only unmistakable values count there
			ann := o.GetAnnotations()
			keys := slices.Sorted(maps.Keys(ann))
			changed := false
			// going through the annotations in sorted order
			for _, k := range keys {
				// invoking matchValue and checking if this annotation is unmistakably a credential, if so its value is dropped, its defined above
				if why := matchValue(ann[k]); why != "" {
					ann[k] = Placeholder
					changed = true
					redact("metadata.annotations."+k, why)
				}
			}
			// checking if any annotation was replaced, if so they are set back since GetAnnotations gives a copy
			if changed {
				o.SetAnnotations(ann)
			}
			continue
		}
		// checking if its a ConfigMap's binaryData, if so each value is decoded and judged as text
		if key == "binaryData" {
			// invoking walkBinary to judge each decoded value, its defined below
			walkBinary(v, redact)
			continue
		}
		// invoking walk to replace secret values anywhere under this field, its defined below
		o.Object[key] = walk(v, key, redact)
	}
	// checking if no value was dropped, if so the object gets no finding
	if len(found) == 0 {
		return
	}
	paths := make([]string, 0, len(found))
	// listing the first three paths with why, and how many more there are after that
	for i, f := range found {
		// checking if three are listed already, if so the rest is a count
		if i == 3 {
			paths = append(paths, fmt.Sprintf("and %d more", len(found)-3))
			break
		}
		paths = append(paths, fmt.Sprintf("%s (%s)", f.path, f.why))
	}
	// invoking AddFinding to warn where the secret values were and how to fix it, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "SECRET_IN_MANIFEST",
		"holds what looks like a secret value in %s; it was redacted, so this resource is kept out of the applied manifests. "+
			"Move the value into a Secret and reference it (env valueFrom.secretKeyRef, or a Secret volume)",
		strings.Join(paths, ", "))
}

// Values takes v, a document parsed from JSON or YAML thats not a Kubernetes object, such as an EKS add-on's configuration, and drops its secret values
// it uses the same detection as manifests, replacing each with Placeholder, and gives back v and the paths it replaced, e.g. agent.apiKey
func Values(v any) (any, []string) {
	var paths []string
	// invoking walk with a redact that only records the path, without the leading dot, its defined below
	v = walk(v, "", func(path, _ string) {
		paths = append(paths, strings.TrimPrefix(path, "."))
	})
	return v, paths
}

// FieldValue takes the path of a live object's field, as diff writes paths like spec.template.spec.containers[web].env[DB_TOKEN].value, and its value v
// it gives back v with secret values replaced by Placeholder, so values read from a cluster, which the redactor never saw, can be shown outside it
// it uses the same detection as manifests, a value thats unmistakably a credential, or a plausible value under a secret-like name, the field's own or the name of the list item its in as for an env var
// v itself is not changed
func FieldValue(path string, v any) any {
	// invoking fieldNames to get the field's own name and its list item's name, its defined below
	key, label := fieldNames(path)
	// checking if the value is a string, if so its checked here against both names
	if s, ok := v.(string); ok {
		// invoking judge and namedSecret and checking if either says secret, if so only the placeholder is given back, theyre defined in assign.go and names.go
		if judge(s) != "" || namedSecret(key, s) || namedSecret(label, s) {
			return Placeholder
		}
		return s
	}
	// invoking deepCopy and Values to search a map or list without changing the caller's value, theyre defined below and above
	out, _ := Values(deepCopy(v))
	return out
}

// fieldNames takes a path and gives back its last key and the label of the last list item in it, value and DB_TOKEN for ...env[DB_TOKEN].value
func fieldNames(path string) (key, label string) {
	key = path
	// checking if the path has a dot or a closing bracket, if so the key is what comes after the last one
	if i := strings.LastIndexAny(path, ".]"); i >= 0 {
		key = path[i+1:]
	}
	// checking if the path has a list item, if so the label is what is inside its brackets, without quotes
	if i := strings.LastIndex(path, "["); i >= 0 {
		// checking if that bracket is closed
		if j := strings.Index(path[i:], "]"); j > 0 {
			label = strings.Trim(path[i+1:i+j], `"`)
		}
	}
	return key, label
}

// deepCopy takes decoded JSON and gives back a copy, so walk's replacements dont change the caller's value
func deepCopy(v any) any {
	// checking if its a map or a list, those are copied one element at a time, anything else is a value and given back as is
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		// copying each entry, nested ones included
		for k, e := range x {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		// copying each item, nested ones included
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	}
	return v
}

// walk takes a decoded value and its path and gives it back with secret values replaced, calling redact for each one it drops
func walk(v any, path string, redact func(path, why string)) any {
	// checking what kind of value it is, maps go to walkMap, lists are walked item by item, strings are matched
	switch n := v.(type) {
	case map[string]any:
		// invoking walkMap for a map, its defined below
		return walkMap(n, path, redact)
	case []any:
		// going through each list item, labelled by its name when it has one, by its index otherwise
		for i, item := range n {
			label := fmt.Sprint(i)
			// checking if the item before is a flag with a secret-like name, like --db-pass in container args, if so this item is its value
			// invoking secretFlag and plausibleAssigned to check, theyre defined in assign.go and patterns.go
			if s, ok := item.(string); ok && i > 0 {
				if prev, ok := n[i-1].(string); ok && prev != Placeholder && secretFlag(prev) && !strings.HasPrefix(s, "-") && plausibleAssigned(s) {
					n[i] = Placeholder
					redact(fmt.Sprintf("%s[%s]", path, label), "a value after the flag "+prev)
					continue
				}
			}
			// checking if the item is a map
			if m, ok := item.(map[string]any); ok {
				// checking if it has a name, if so thats its label in the path
				if name, ok := m["name"].(string); ok {
					label = name
				}
			}
			n[i] = walk(item, fmt.Sprintf("%s[%s]", path, label), redact)
		}
		return n
	case string:
		// invoking judge and checking if the string is a secret with no name to go on, if so its dropped, its defined in assign.go
		if why := judge(n); why != "" {
			redact(path, why)
			return Placeholder
		}
	}
	return v
}

// walkMap takes a map and its path and gives it back with secret values replaced, its walk for a map
// a map holding a name and a value, like an env var, is a pair, the name says whether the value is a secret
func walkMap(n map[string]any, path string, redact func(path, why string)) map[string]any {
	pair := false
	// checking if the map has a string name
	if name, ok := n["name"].(string); ok {
		// checking if it also has a string value, if so its a pair and the value is judged by the name
		if val, ok := n["value"].(string); ok {
			pair = true
			p := path + ".value"
			// invoking namedWhy to check the value by pattern, by the name and with no name to go on, its defined below
			if why := namedWhy(name, "name", val); why != "" {
				n["value"] = Placeholder
				redact(p, why)
			}
		}
	}
	// going through the keys in sorted order
	for _, k := range slices.Sorted(maps.Keys(n)) {
		p := path + "." + k
		s, ok := n[k].(string)
		// checking what to do with this entry, anything but a string is walked, a pair's value is already done, any other string is judged by its key
		switch {
		case !ok:
			n[k] = walk(n[k], p, redact)
		case k == "value" && pair:
			// handled with its name above
		default:
			// invoking namedWhy to check the value by pattern, by its key and with no name to go on, its defined below
			if why := namedWhy(k, "key", s); why != "" {
				n[k] = Placeholder
				redact(p, why)
			}
		}
	}
	return n
}

// namedWhy takes a name, what kind of name it is, key or name, and the string under it, and tells why the string is a secret, or empty when it isnt one
// a credential pattern wins, then the name, then the checks that need no name
func namedWhy(name, kind, s string) string {
	// invoking matchValue to check the credential patterns first, so the finding names the kind of credential, its defined in patterns.go
	if why := matchValue(s); why != "" {
		return why
	}
	// invoking namedSecret to check if the name is secret-like and the value could be the secret, its defined in names.go
	if namedSecret(name, s) {
		return "secret-like " + kind + " " + name
	}
	// invoking judge for the checks that need no name, its defined in assign.go
	return judge(s)
}

// walkBinary takes a ConfigMap's binaryData and replaces each value that, decoded, holds a credential, a private key in a .pem file for one
// the patterns never match base64 itself, so each value is decoded first, binary content that isnt text is left alone
func walkBinary(v any, redact func(path, why string)) {
	m, ok := v.(map[string]any)
	// checking if binaryData is a map, anything else is left as it is
	if !ok {
		return
	}
	// going through the keys in sorted order
	for _, k := range slices.Sorted(maps.Keys(m)) {
		s, ok := m[k].(string)
		// checking if the value is a string, anything else is left as it is
		if !ok {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(s)
		// checking if it decodes, a value that doesnt isnt judged
		if err != nil {
			continue
		}
		text := string(b)
		// invoking matchValue on the decoded value, and on its text when its text, checking for a credential, its defined in patterns.go
		why := matchValue(text)
		// checking if nothing matched and its text, if so the name checks inside it run too
		if why == "" && printable(text) {
			// invoking namedWhy on the key and the decoded text, its defined above
			why = namedWhy(k, "key", text)
		}
		// checking if the decoded value holds a credential, if so its replaced with the placeholder in base64
		if why != "" {
			m[k] = base64.StdEncoding.EncodeToString([]byte(Placeholder))
			redact("binaryData."+k, why+" in binaryData")
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
