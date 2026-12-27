// cleans the repository URLs in the build metadata Kustomize writes on what it builds, so no credential in a remote's URL reaches an export
// config.kubernetes.io/origin names the file, repo and ref an object came from, alpha.config.kubernetes.io/transformations the same for each transformer that changed it
// a remote repo there is written as kustomize build was given it, and https://user:token@host/... carries the token along

package redact

import (
	"net/url"
	"strings"

	"go.yaml.in/yaml/v3"

	"setdrift.io/setdrift-engine/pkg/resource"
)

const (
	// originAnnotation is the annotation buildMetadata: [originAnnotations] writes, one mapping with path, repo and ref
	originAnnotation = "config.kubernetes.io/origin"
	// transformationsAnnotation is the annotation buildMetadata: [transformerAnnotations] writes, a list of mappings like the origin one
	transformationsAnnotation = "alpha.config.kubernetes.io/transformations"
)

// cleanOrigins takes an object and cleans the repo URLs in its Kustomize build metadata annotations, in place
// an annotation that cant be read is dropped, leaving it could leak the credential the cleaning is for
func cleanOrigins(o *resource.Object) {
	ann := o.GetAnnotations()
	changed := false
	// going through both annotations, the same rule applies to each
	for _, k := range []string{originAnnotation, transformationsAnnotation} {
		v, ok := ann[k]
		// checking if the object carries this one
		if !ok {
			continue
		}
		// invoking cleanOrigin to clean the repo URLs in it, its defined below
		out, keep := cleanOrigin(v)
		// checking if it couldnt be read, if so its dropped
		if !keep {
			delete(ann, k)
			changed = true
			continue
		}
		// checking if a URL was cleaned, if so the new value is set
		if out != v {
			ann[k] = out
			changed = true
		}
	}
	// checking if anything changed, if so they are set back since GetAnnotations gives a copy
	if changed {
		o.SetAnnotations(ann)
	}
}

// cleanOrigin takes the value of a build metadata annotation and gives it back with every repo URL cleaned, and false when it cant be read
// a value with no URL to clean comes back as it was, byte for byte
func cleanOrigin(v string) (string, bool) {
	var doc yaml.Node
	// invoking yaml.Unmarshal to read the annotation, Kustomize writes it as YAML
	if err := yaml.Unmarshal([]byte(v), &doc); err != nil || len(doc.Content) != 1 {
		return "", false
	}
	root := doc.Content[0]
	var entries []*yaml.Node
	// checking what shape the annotation has, origin is one mapping and transformations a list of them
	switch root.Kind {
	case yaml.MappingNode:
		entries = []*yaml.Node{root}
	case yaml.SequenceNode:
		entries = root.Content
	default:
		return "", false
	}
	changed := false
	// going through each mapping, looking for its repo
	for _, e := range entries {
		// checking if its a mapping, if not its not Kustomize's form
		if e.Kind != yaml.MappingNode {
			return "", false
		}
		// going through its keys and values, which come in pairs
		for i := 0; i+1 < len(e.Content); i += 2 {
			key, val := e.Content[i], e.Content[i+1]
			// checking if its the repo
			if key.Value != "repo" {
				continue
			}
			// checking if the repo isnt a plain string, if so it cant be cleaned
			if val.Kind != yaml.ScalarNode {
				return "", false
			}
			// invoking cleanRepo to drop the URL's userinfo, query and fragment, its defined below
			clean, ok := cleanRepo(val.Value)
			if !ok {
				return "", false
			}
			if clean != val.Value {
				val.Value = clean
				val.Style = 0
				changed = true
			}
		}
	}
	// checking if nothing was cleaned, if so the value stays as written
	if !changed {
		return v, true
	}
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	// invoking Encode to write the annotation back with the cleaned URLs
	if err := enc.Encode(&doc); err != nil {
		return "", false
	}
	if err := enc.Close(); err != nil {
		return "", false
	}
	return b.String(), true
}

// cleanRepo takes a repository URL and gives it back without its userinfo, query and fragment, and false when the result still isnt safe to keep
// the userinfo goes first, a password can hold a ? or #
func cleanRepo(repo string) (string, bool) {
	// invoking strippedRepo to drop the userinfo, query and fragment, its defined below
	r, ok := strippedRepo(repo)
	// invoking matchValue and checking if what remains still reads as a credential, its defined in patterns.go
	if !ok || matchValue(r) != "" {
		return "", false
	}
	return r, true
}

// strippedRepo takes a repository URL and gives it back without its userinfo, query and fragment, and false when its shape isnt safe to keep
// its cleanRepo without the last check for a credential, ShownURL hides the path parts that read as one before that check
func strippedRepo(repo string) (string, bool) {
	r := strings.TrimSpace(repo)
	start := 0
	// checking if theres a scheme, if so the host part starts after it
	if i := strings.Index(r, "://"); i >= 0 {
		start = i + len("://")
	}
	end := len(r)
	// checking if theres a slash after the host part, if so the host part ends there
	if i := strings.Index(r[start:], "/"); i >= 0 {
		end = start + i
	}
	// checking if the host part has an @, if so everything up to the last one is dropped
	if at := strings.LastIndex(r[start:end], "@"); at >= 0 {
		r = r[:start] + r[start+at+1:]
	}
	// checking if an @ is left, like a password with a slash in it, or a fullwidth or small one, if so its not kept, before the cut below could hide it
	if strings.ContainsAny(r, "@\uFF20\uFE6B") {
		return "", false
	}
	host := r[start:]
	// checking if theres a slash, query or fragment after the host part, if so the host part ends there
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	// checking if the host part holds an escape, as in user%3Apassword%40github.com or user%253Apassword%2540github.com, if so its not kept, no host has one
	if strings.Contains(host, "%") {
		return "", false
	}
	// checking if theres a query or fragment, if so its cut off
	if i := strings.IndexAny(r, "?#"); i >= 0 {
		r = r[:i]
	}
	// checking if a URL with a scheme no longer parses, if so its not kept
	if start > 0 {
		if _, err := url.Parse(r); err != nil {
			return "", false
		}
	}
	return r, true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
