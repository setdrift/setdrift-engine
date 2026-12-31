// tells if a CRD is granted to the agent on its own: every served version's schema is structural and names no field like a credential

package rolesync

import (
	"fmt"
	"sort"
	"strings"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// the reasons CheckCRD gives back start with one of these, so a finding can tell them apart
const (
	// a served version has no schema, keeps unknown fields, or takes any value somewhere
	ReasonUnstructured = "unstructured"
	// a field's name looks like a credential's
	ReasonCredential = "credential-like field"
)

// DescribeReason turns a reason CheckCRD gives into the end of a sentence, like its CRD's schema has a field named like a credential, spec.auth.password in v1
func DescribeReason(reason string) string {
	if rest, ok := strings.CutPrefix(reason, ReasonCredential+" "); ok {
		return "its CRD's schema has a field named like a credential, " + rest
	}
	if rest, ok := strings.CutPrefix(reason, ReasonUnstructured+", "); ok {
		return "its CRD's schema isn't fully structural: " + rest
	}
	return "its CRD's schema " + reason
}

// CheckCRD takes a CustomResourceDefinition as JSON decodes it and tells why its resource isn't granted on its own, empty when it is
// every served version needs an openAPIV3Schema with no x-kubernetes-preserve-unknown-fields anywhere and no value of any type,
// and nothing that holds whatever its keys or names say, whatever it's called: a map of strings, a list or map of name and value objects like a container's env,
// which is any object with a value field, or with a name or key field and one other free string, like {key, data} or {name, val},
// a string named like a document, like valuesYaml, userData, script or a file's content, or encoded bytes, format: byte, since a password can sit in any of them
// no field may be named like a credential, like password or apiKey, at any depth, alone or with its parent's name, like tls.key, by redact.CredentialName,
// when it's a string, an int-or-string or a list of strings; one that's a boolean or a number, like disableAccountKeyGeneration, holds none;
// under an object or list named like one, like privateKey or tokens, and under a field that points to one kept elsewhere, like secretRef, by redact.CredentialPointer,
// every free string is taken for the credential, so only another pointer, like name, an enum, a number or a boolean passes there
// a free string is a string without an enum, or an int-or-string, but not one held to a Kubernetes quantity's pattern, like a NodePool's limits
// b, the built-in types the chart's role reads, takes out of the check each subtree that's a structural subset of one, see Builtins.Anchored,
// like a pod template, env, or a SecretKeySelector named password; nil, as when /openapi/v3 can't be read, checks every field
// the reason is ReasonUnstructured or ReasonCredential, then the version and the field's path, like credential-like field spec.auth.password in v1
func CheckCRD(crd map[string]any, b *Builtins) string {
	spec, _ := crd["spec"].(map[string]any)
	versions, _ := spec["versions"].([]any)
	for _, v := range versions {
		ver, _ := v.(map[string]any)
		if served, _ := ver["served"].(bool); !served {
			continue
		}
		name, _ := ver["name"].(string)
		sch, _ := ver["schema"].(map[string]any)
		root, _ := sch["openAPIV3Schema"].(map[string]any)
		if root == nil {
			return fmt.Sprintf("%s, version %s has no schema", ReasonUnstructured, name)
		}
		w := walker{b: b}
		if why := w.walk(root, "", true, false); why != "" {
			return fmt.Sprintf("%s in %s", why, name)
		}
	}
	return ""
}

// walker checks a schema, with the built-in types that anchor a subtree
type walker struct {
	b *Builtins
}

// walk checks one schema and everything under it, path is the field's, like spec.auth, empty at the root,
// and cred tells if it's under an object or list named like a credential, or a field that points to one, where every free string is one
func (w walker) walk(s map[string]any, path string, root, cred bool) string {
	at := path
	if at == "" {
		at = "the root"
	}
	if b, _ := s["x-kubernetes-preserve-unknown-fields"].(bool); b {
		return fmt.Sprintf("%s, it keeps unknown fields at %s", ReasonUnstructured, at)
	}
	// encoded bytes can be anything, a key, a kubeconfig or a whole file, whatever the field is called
	if s["type"] == "string" && s["format"] == "byte" {
		return fmt.Sprintf("%s, it takes encoded bytes at %s", ReasonUnstructured, at)
	}
	switch ap := s["additionalProperties"].(type) {
	case bool:
		if ap {
			return fmt.Sprintf("%s, it takes any field at %s", ReasonUnstructured, at)
		}
	case map[string]any:
		if anyValue(ap) {
			return fmt.Sprintf("%s, it takes any value at %s.*", ReasonUnstructured, at)
		}
		// a map of strings, or of lists of them, holds whatever its keys say, a password under DB_PASSWORD too, whatever the map is called
		if stringLeaf(ap) || (ap["type"] == "array" && stringLeaf(mapOf(ap["items"]))) {
			return fmt.Sprintf("%s, it takes any key with a string value at %s", ReasonUnstructured, at)
		}
		if !cred && nameValue(ap) {
			return fmt.Sprintf("%s, it takes any key with a value at %s.*", ReasonUnstructured, at)
		}
		if why := w.walk(ap, path+".*", false, cred); why != "" {
			return why
		}
	}
	props, _ := s["properties"].(map[string]any)
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	parent := lastField(path)
	for _, n := range names {
		// the root's metadata is the API server's, a CRD's schema can only narrow name and generateName there
		if root && n == "metadata" {
			continue
		}
		p := n
		if path != "" {
			p = path + "." + n
		}
		child := mapOf(props[n])
		// a subtree shaped like a built-in type the agent already reads, under the same redaction, isn't checked further
		if w.b.Anchored(n, child, cred) {
			continue
		}
		inCred := cred
		switch {
		// a field that points to a credential kept elsewhere, like secretRef or secretName, holds none itself; under a reference's, like secretRef,
		// only a reference's fields pass, otherwise only other pointers, enums and numbers, so credentialsRef.data or secretRef.value, which could hold the value, don't;
		// one that points with a string, its last word name, path or file, changes nothing under it, like an HTTPRoute's redirect path
		case redact.CredentialPointer(n):
			if referenceName(n) {
				inCred = !reference(child)
			}
		// under an object named like a credential, like tls or privateKey, any free string is taken for the credential
		case cred && stringLeaf(child):
			return fmt.Sprintf("%s %s", ReasonCredential, p)
		// a string named like a credential with its parent's name, like tls.key, holds one
		case parent != "" && stringLeaf(child) && redact.CredentialName(parent+"_"+n):
			return fmt.Sprintf("%s %s", ReasonCredential, p)
		// a string, int-or-string or list of strings named like a credential holds one, and an object or a list of them named so has its strings all taken for one;
		// a boolean or a number named so, like disableAccountKeyGeneration, holds none
		case redact.CredentialName(n):
			if child == nil || stringLeaf(child) || (child["type"] == "array" && stringLeaf(mapOf(child["items"]))) {
				return fmt.Sprintf("%s %s", ReasonCredential, p)
			}
			if objectField(child) {
				inCred = true
			}
		// a string named like a document, like values, valuesYaml, userData, script or content, holds whatever its keys or lines say
		case child != nil && child["type"] == "string" && docName(n):
			return fmt.Sprintf("%s, it takes a document at %s", ReasonUnstructured, p)
		}
		if child == nil || anyValue(child) {
			return fmt.Sprintf("%s, it takes any value at %s", ReasonUnstructured, p)
		}
		if why := w.walk(child, p, false, inCred); why != "" {
			return why
		}
	}
	if items, ok := s["items"].(map[string]any); ok {
		if anyValue(items) {
			return fmt.Sprintf("%s, it takes any value at %s[]", ReasonUnstructured, at)
		}
		// a list of name and value objects, like a container's env or Argo CD's helm parameters, holds whatever its names say
		if !cred && nameValue(items) {
			return fmt.Sprintf("%s, it takes a list of names and values at %s[]", ReasonUnstructured, at)
		}
		if cred && stringLeaf(items) && !redact.CredentialPointer(lastField(path)) {
			return fmt.Sprintf("%s %s[]", ReasonCredential, path)
		}
		if why := w.walk(items, path+"[]", false, cred); why != "" {
			return why
		}
	}
	// allOf, anyOf, oneOf and not can only narrow a structural schema, but a field named in one still counts
	for _, k := range []string{"allOf", "anyOf", "oneOf"} {
		list, _ := s[k].([]any)
		for _, it := range list {
			if m, ok := it.(map[string]any); ok {
				if why := w.walk(m, path, false, cred); why != "" {
					return why
				}
			}
		}
	}
	if m, ok := s["not"].(map[string]any); ok {
		if why := w.walk(m, path, false, cred); why != "" {
			return why
		}
	}
	return ""
}

// mapOf gives back v as a schema, nil when it isn't one
func mapOf(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// reference tells if a schema under a field named like a pointer, or a list of them, is an object that names another one: it has a field whose last word is name,
// like name or secretName, and isn't a name and a value, so issuerRef's {group, kind, name} or a secretRef's {name, key} are, and {name, data} or {value} aren't;
// a reference's fields are checked as any others are, and anything else under a pointer has its free strings taken for a credential
func reference(s map[string]any) bool {
	if s != nil && s["type"] == "array" {
		s = mapOf(s["items"])
	}
	props, _ := s["properties"].(map[string]any)
	if len(props) == 0 || nameValue(s) {
		return false
	}
	for n := range props {
		if segs := strings.Fields(strings.ToLower(splitWords(n))); len(segs) > 0 && segs[len(segs)-1] == "name" && stringLeaf(mapOf(props[n])) {
			return true
		}
	}
	return false
}

// quantityPattern is the pattern controller-gen gives a resource.Quantity, like a NodePool's limits: a number and a unit, which can't hold a credential
const quantityPattern = `^(\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))))?$`

// stringLeaf tells if a schema takes a free string, one that isn't one of a fixed list: a string without an enum, or an int-or-string,
// but not either held to a Kubernetes quantity's pattern
func stringLeaf(s map[string]any) bool {
	if s == nil || s["pattern"] == quantityPattern {
		return false
	}
	if b, _ := s["x-kubernetes-int-or-string"].(bool); b {
		return true
	}
	enum, _ := s["enum"].([]any)
	return s["type"] == "string" && len(enum) == 0
}

// nameValue tells if a schema is an object of a name and a value, whose name says what the value is: one with a value field, like an env var's {name, value} or a map's {value},
// or one with a field named like a name or a key, like name, key or headerName, and exactly one other free string, like {key, data} or {name, val}
func nameValue(s map[string]any) bool {
	props, _ := s["properties"].(map[string]any)
	named, free := false, 0
	for n, v := range props {
		if strings.EqualFold(n, "value") {
			return true
		}
		segs := strings.Fields(strings.ToLower(splitWords(n)))
		switch {
		case len(segs) > 0 && (segs[len(segs)-1] == "name" || segs[len(segs)-1] == "key"):
			named = true
		case stringLeaf(mapOf(v)):
			free++
		}
	}
	return named && free == 1
}

// splitWords puts a space before each upper-case letter that follows a lower-case one, and for each separator, so headerName and header_name both give header name
func splitWords(name string) string {
	var b strings.Builder
	var prev rune
	for _, r := range name {
		switch {
		case r == '_' || r == '-' || r == '.':
			b.WriteRune(' ')
		case r >= 'A' && r <= 'Z' && prev >= 'a' && prev <= 'z':
			b.WriteRune(' ')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
		prev = r
	}
	return b.String()
}

// docName tells if a string field's name says it holds a document, of values like values, valuesYaml or config_json, or a file's or a machine's,
// like content, userData, script or cloudConfig, each of which can set a password on any line
func docName(name string) bool {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "values") {
		return true
	}
	for _, suf := range []string{"yaml", "yml", "json", "toml", "content", "contents", "userdata", "script", "scripts", "cloudconfig"} {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

// anyValue tells if a schema takes a value of any type: no type, no int-or-string, and nothing that shapes it
func anyValue(s map[string]any) bool {
	if t, _ := s["type"].(string); t != "" {
		return false
	}
	if b, _ := s["x-kubernetes-int-or-string"].(bool); b {
		return false
	}
	for _, k := range []string{"properties", "items", "additionalProperties", "allOf", "anyOf", "oneOf"} {
		if _, ok := s[k]; ok {
			return false
		}
	}
	return true
}

// objectField tells if a schema is an object of named fields, or a list of them, judged by its fields rather than its own name
func objectField(s map[string]any) bool {
	if s == nil {
		return false
	}
	t, _ := s["type"].(string)
	if items, ok := s["items"].(map[string]any); ok && t == "array" {
		return objectField(items)
	}
	_, props := s["properties"].(map[string]any)
	return t == "object" && props
}

// lastField gives back the last field name of a path, spec.tls gives tls, and a map's or list's own path gives its field's
func lastField(path string) string {
	path = strings.TrimSuffix(strings.TrimSuffix(path, ".*"), "[]")
	if i := strings.LastIndex(path, "."); i >= 0 {
		return path[i+1:]
	}
	return path
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
