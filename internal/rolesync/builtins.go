// reads the schemas of the built-in types the chart's own role reads from the API server's /openapi/v3, so the CRD check can grant a subtree shaped like one

package rolesync

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/rest"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// BuiltinResources are the built-in groups' resources the chart's own role reads, named one by one, as its setdrift-agent.builtinRules renders them,
// with CoreResources for the core group; the chart and this list are checked against each other, see deploy/agent's TestBuiltinResources
var BuiltinResources = map[string][]string{
	"admissionregistration.k8s.io": {"mutatingadmissionpolicies", "mutatingadmissionpolicybindings", "mutatingwebhookconfigurations", "validatingadmissionpolicies",
		"validatingadmissionpolicybindings", "validatingwebhookconfigurations"},
	"apiextensions.k8s.io":         {"customresourcedefinitions"},
	"apiregistration.k8s.io":       {"apiservices"},
	"apps":                         {"controllerrevisions", "daemonsets", "deployments", "replicasets", "statefulsets"},
	"autoscaling":                  {"horizontalpodautoscalers"},
	"batch":                        {"cronjobs", "jobs"},
	"certificates.k8s.io":          {"certificatesigningrequests", "clustertrustbundles", "podcertificaterequests"},
	"discovery.k8s.io":             {"endpointslices"},
	"flowcontrol.apiserver.k8s.io": {"flowschemas", "prioritylevelconfigurations"},
	"internal.apiserver.k8s.io":    {"storageversions"},
	"networking.k8s.io":            {"ingressclasses", "ingresses", "ipaddresses", "networkpolicies", "servicecidrs"},
	"node.k8s.io":                  {"runtimeclasses"},
	"policy":                       {"poddisruptionbudgets"},
	"rbac.authorization.k8s.io":    {"clusterrolebindings", "clusterroles", "rolebindings", "roles"},
	"resource.k8s.io":              {"deviceclasses", "devicetaintrules", "resourceclaims", "resourceclaimtemplates", "resourceslices"},
	"scheduling.k8s.io":            {"priorityclasses"},
	"storage.k8s.io":               {"csidrivers", "csinodes", "csistoragecapacities", "storageclasses", "volumeattachments", "volumeattributesclasses"},
	"storagemigration.k8s.io":      {"storageversionmigrations"},
}

// Builtins are the schemas of the types the chart's own role reads, as this cluster's API server serves them, for the structural subset rule:
// a CRD's subtree shaped as a subset of one of these holds what the agent already reads in the built-in objects, under the same redaction
// only the types nested in a kind count, like PodTemplateSpec, ObjectMeta, EnvVar or SecretKeySelector, never a kind's own fields, like a ConfigMap's data,
// and only the types reachable from the resources the role reads, so TokenRequest's token, which no role of the agent reads, never counts
type Builtins struct {
	// Schemas are every type reachable from the resources the role reads, by the name /openapi/v3 gives it, without descriptions
	Schemas map[string]map[string]any `json:"schemas"`
	// Roots are the types of the resources the role reads, the kinds and their lists, the responses of their gets
	Roots []string `json:"roots"`

	// anchors are the types a subtree may be a subset of, every one reachable but the kinds
	anchors map[string]bool
	// byProp names the anchors that have each property
	byProp map[string][]string
	// pointers are the anchors the built-ins hold under a field named like a pointer, like secretKeyRef's SecretKeySelector or claimRef's ObjectReference
	pointers map[string]bool
}

// NewBuiltins indexes schemas reachable from roots, the closure of their $refs, for the subset rule
func NewBuiltins(schemas map[string]map[string]any, roots []string) *Builtins {
	b := &Builtins{Schemas: map[string]map[string]any{}, Roots: slices.Clone(roots), anchors: map[string]bool{}, byProp: map[string][]string{}, pointers: map[string]bool{}}
	sort.Strings(b.Roots)
	queue := slices.Clone(b.Roots)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		s, ok := schemas[name]
		if !ok || b.Schemas[name] != nil {
			continue
		}
		b.Schemas[name] = s
		refs(s, func(r string) { queue = append(queue, r) })
	}
	for name, s := range b.Schemas {
		if _, kind := s["x-kubernetes-group-version-kind"]; kind {
			continue
		}
		b.anchors[name] = true
		props, _ := s["properties"].(map[string]any)
		for p := range props {
			b.byProp[p] = append(b.byProp[p], name)
		}
	}
	for _, names := range b.byProp {
		sort.Strings(names)
	}
	// every anchor a field named like a reference holds, a list of them too, in any type the role reads, kinds included: one whose last word is ref, refs or selector,
	// like secretKeyRef or claimRef; a field ending in name, path or file points with a string, so an object under one, like hostPath's, isn't a reference
	for _, s := range b.Schemas {
		props, _ := s["properties"].(map[string]any)
		for p, v := range props {
			if !referenceName(p) {
				continue
			}
			field := mapOf(v)
			if f := b.resolve(field); f != nil && f["type"] == "array" {
				field = mapOf(f["items"])
			}
			if name := b.refName(field); b.anchors[name] {
				b.pointers[name] = true
			}
		}
	}
	return b
}

// referenceName tells if a field's name says it holds a reference to another object, its last word ref, refs or selector, like secretKeyRef or labelSelector
func referenceName(name string) bool {
	segs := strings.Fields(strings.ToLower(splitWords(name)))
	if len(segs) == 0 {
		return false
	}
	last := segs[len(segs)-1]
	return last == "ref" || last == "refs" || last == "selector"
}

// refName gives back the name of the type a schema's $ref, alone or in a one-item allOf, names at last, empty when it names none
func (b *Builtins) refName(s map[string]any) string {
	name := ""
	for range 16 {
		if s == nil {
			return name
		}
		r, ok := s["$ref"].(string)
		if !ok {
			all, _ := s["allOf"].([]any)
			if len(all) != 1 || s["type"] != nil || s["properties"] != nil {
				return name
			}
			s = mapOf(all[0])
			continue
		}
		name = strings.TrimPrefix(r, "#/components/schemas/")
		s = b.Schemas[name]
	}
	return name
}

// refs calls f with the component name of each $ref in a schema, at any depth
func refs(v any, f func(string)) {
	switch t := v.(type) {
	case map[string]any:
		if r, ok := t["$ref"].(string); ok {
			f(strings.TrimPrefix(r, "#/components/schemas/"))
		}
		for _, c := range t {
			refs(c, f)
		}
	case []any:
		for _, c := range t {
			refs(c, f)
		}
	}
}

// resolve follows a schema's $ref, alone or as the one item of an allOf as Kubernetes writes a field of a named type, to the type it names
func (b *Builtins) resolve(s map[string]any) map[string]any {
	for range 16 {
		if s == nil {
			return nil
		}
		r, ok := s["$ref"].(string)
		if !ok {
			if all, _ := s["allOf"].([]any); len(all) == 1 && s["type"] == nil && s["properties"] == nil {
				if m := mapOf(all[0]); m != nil && m["$ref"] != nil {
					s = m
					continue
				}
			}
			return s
		}
		s = b.Schemas[strings.TrimPrefix(r, "#/components/schemas/")]
	}
	return nil
}

// accepts gives back the JSON types a built-in schema takes: its type, the types of its oneOf or anyOf, as a Quantity's string or number,
// or integer and string for an int-or-string
func accepts(d map[string]any) map[string]bool {
	out := map[string]bool{}
	if t, ok := d["type"].(string); ok {
		out[t] = true
	}
	if d["format"] == "int-or-string" || d["x-kubernetes-int-or-string"] == true {
		out["integer"], out["string"] = true, true
	}
	for _, k := range []string{"oneOf", "anyOf"} {
		list, _ := d[k].([]any)
		for _, it := range list {
			if t, ok := mapOf(it)["type"].(string); ok {
				out[t] = true
			}
		}
	}
	return out
}

// namesFields tells if a schema, or a branch of one, names a field, a list item or a map value, which only properties, items and additionalProperties do
func namesFields(s map[string]any) bool {
	for _, k := range []string{"properties", "items", "additionalProperties"} {
		if _, ok := s[k]; ok {
			return true
		}
	}
	return false
}

// subset tells if every value a CRD's schema s takes, a built-in schema d takes too, field by field: each field of s is one of d's, each list item and map value
// a subset of d's, and each leaf of a type d takes, a string where d takes a string or an int-or-string, bytes only where d takes bytes
// a schema that keeps unknown fields or takes any value, on either side, is no subset, nor is an allOf, anyOf, oneOf or not of s that names a field
func (b *Builtins) subset(s, d map[string]any, depth int) bool {
	d = b.resolve(d)
	if s == nil || d == nil || depth > 64 || s["x-kubernetes-preserve-unknown-fields"] == true || d["x-kubernetes-preserve-unknown-fields"] == true {
		return false
	}
	for _, k := range []string{"allOf", "anyOf", "oneOf"} {
		list, _ := s[k].([]any)
		for _, it := range list {
			if namesFields(mapOf(it)) {
				return false
			}
		}
	}
	if namesFields(mapOf(s["not"])) {
		return false
	}
	acc := accepts(d)
	if s["x-kubernetes-int-or-string"] == true {
		return acc["string"] && (acc["integer"] || acc["number"])
	}
	switch s["type"] {
	case "string":
		return acc["string"] && (s["format"] != "byte" || d["format"] == "byte")
	case "integer":
		return acc["integer"] || acc["number"]
	case "number", "boolean":
		return acc[s["type"].(string)]
	case "array":
		return d["type"] == "array" && b.subset(mapOf(s["items"]), mapOf(d["items"]), depth+1)
	case "object":
		if d["type"] != "object" {
			return false
		}
		props, _ := s["properties"].(map[string]any)
		ap, isMap := s["additionalProperties"].(map[string]any)
		if _, set := s["additionalProperties"]; (set && !isMap) || (len(props) == 0 && !isMap) {
			return false
		}
		dprops, _ := d["properties"].(map[string]any)
		for n, c := range props {
			dc, ok := dprops[n]
			if !ok || !b.subset(mapOf(c), mapOf(dc), depth+1) {
				return false
			}
		}
		return !isMap || b.subset(ap, mapOf(d["additionalProperties"]), depth+1)
	}
	return false
}

// container tells if a schema has fields, list items or map values, the only schemas the subset rule anchors; a leaf is judged by the strict check alone
func container(s map[string]any) bool {
	return s != nil && (s["type"] == "object" || s["type"] == "array")
}

// typeMatch tells if a CRD's subtree s, an object of fields, or a list or map of them, is a subset of one anchor, a pointer type with pointers,
// that has every field the anchor requires, so a lone value isn't taken for an EnvVar by the fields it lacks
func (b *Builtins) typeMatch(s map[string]any, pointers bool) bool {
	switch {
	case s == nil:
		return false
	case s["type"] == "array":
		return b.typeMatch(mapOf(s["items"]), pointers)
	case s["type"] == "object" && s["properties"] == nil:
		if ap, ok := s["additionalProperties"].(map[string]any); ok {
			return b.typeMatch(ap, pointers)
		}
		return false
	case s["type"] != "object":
		return false
	}
	props, _ := s["properties"].(map[string]any)
	// the anchors that have the field the fewest anchors have, the only ones that can hold every field
	var candidates []string
	for n := range props {
		c := b.byProp[n]
		if len(c) == 0 {
			return false
		}
		if candidates == nil || len(c) < len(candidates) {
			candidates = c
		}
	}
	for _, name := range candidates {
		t := b.Schemas[name]
		if pointers && !b.pointers[name] {
			continue
		}
		required, _ := t["required"].([]any)
		// a name and a value, like {key, value}, is taken for a built-in type only when the type requires fields and it has them all, like an EnvVar's name
		// or a Taint's key and effect, so it isn't taken for a Toleration, which requires none
		if len(required) == 0 && nameValue(s) {
			continue
		}
		if slices.ContainsFunc(required, func(r any) bool { n, _ := r.(string); _, ok := props[n]; return !ok }) {
			continue
		}
		if b.subset(s, t, 0) {
			return true
		}
	}
	return false
}

// fieldMatch tells if an anchor has a field named n whose schema takes every value a CRD's field n takes, like a pod template's metadata or a container's env
func (b *Builtins) fieldMatch(n string, s map[string]any) bool {
	for _, name := range b.byProp[n] {
		props, _ := b.Schemas[name]["properties"].(map[string]any)
		if b.subset(s, mapOf(props[n]), 0) {
			return true
		}
	}
	return false
}

// Anchored tells if the CRD's field n, whose schema is s, is a structural subset of a built-in type the chart's role reads, so the strict check skips it:
// a subtree shaped like a type the built-ins hold under a pointer, like SecretKeySelector, whatever the field is called, a field the built-ins have by the same name
// and a shape that takes no more, like env or tolerations, or, for a field not named like a credential or a pointer and not under one, a subtree shaped like any anchor,
// like a pod template; a leaf never is, and nil Builtins, when /openapi/v3 couldn't be read, anchor nothing, so the strict check runs everywhere
func (b *Builtins) Anchored(n string, s map[string]any, cred bool) bool {
	if b == nil || !container(s) {
		return false
	}
	if b.typeMatch(s, true) || b.fieldMatch(n, s) {
		return true
	}
	if cred || redact.CredentialName(n) || redact.CredentialPointer(n) {
		return false
	}
	return b.typeMatch(s, false)
}

// BuiltinsCache keeps the built-in types for the agent, which checks CRDs before every snapshot: it reads them at first use,
// then again a day later, as a control plane upgrade can change them, and after a failure tries again at most every 10 minutes, keeping what it had
type BuiltinsCache struct {
	// reads /openapi/v3
	Client rest.Interface
	Log    *slog.Logger

	mu    sync.Mutex
	b     *Builtins
	read  time.Time
	tried time.Time
}

// how long the cache keeps the types it read, and waits after a failed read
const (
	builtinsFresh = 24 * time.Hour
	builtinsRetry = 10 * time.Minute
)

// Get gives back the built-in types, nil while they've never been read
func (c *BuiltinsCache) Get() *Builtins {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if (c.b != nil && now.Sub(c.read) < builtinsFresh) || now.Sub(c.tried) < builtinsRetry {
		return c.b
	}
	c.tried = now
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err := LoadBuiltins(ctx, c.Client)
	if err != nil {
		if c.Log != nil {
			c.Log.Warn("checking CRDs strictly, since the built-in types couldn't be read", "error", redact.Scrub(err))
		}
		return c.b
	}
	c.b, c.read = b, now
	return b
}

// openAPIIndex is /openapi/v3, the path of each group version's document
type openAPIIndex struct {
	Paths map[string]struct {
		ServerRelativeURL string `json:"serverRelativeURL"`
	} `json:"paths"`
}

// openAPIDoc is the part of one group version's document the subset rule reads: each path's get, for the types of the resources, and the types
type openAPIDoc struct {
	Paths map[string]struct {
		Get *struct {
			Responses map[string]struct {
				Content map[string]struct {
					Schema struct {
						Ref string `json:"$ref"`
					} `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"get"`
	} `json:"paths"`
	Components struct {
		Schemas map[string]map[string]any `json:"schemas"`
	} `json:"components"`
}

// LoadBuiltins reads /openapi/v3 and the document of each group version the chart's role reads, the core group's and BuiltinResources', and gives back their types
// the API server lets every authenticated user read it, through the system:discovery role, so the syncer and the agent need no grant for it
func LoadBuiltins(ctx context.Context, c rest.Interface) (*Builtins, error) {
	raw, err := c.Get().AbsPath("/openapi/v3").Do(ctx).Raw()
	if err != nil {
		return nil, fmt.Errorf("reading /openapi/v3: %w", err)
	}
	var index openAPIIndex
	if err := json.Unmarshal(raw, &index); err != nil {
		return nil, fmt.Errorf("reading /openapi/v3: %w", err)
	}
	read := readResources()
	schemas := map[string]map[string]any{}
	var roots []string
	for _, key := range sortedKeys(index.Paths) {
		group, prefix, ok := groupOf(key)
		if !ok || read[group] == nil {
			continue
		}
		body, err := c.Get().RequestURI(index.Paths[key].ServerRelativeURL).Do(ctx).Raw()
		if err != nil {
			return nil, fmt.Errorf("reading the OpenAPI document of %s: %w", key, err)
		}
		var doc openAPIDoc
		if err := json.Unmarshal(body, &doc); err != nil {
			return nil, fmt.Errorf("reading the OpenAPI document of %s: %w", key, err)
		}
		roots = append(roots, docRoots(doc, prefix, read[group])...)
		for name, s := range doc.Components.Schemas {
			stripDescriptions(s)
			schemas[name] = s
		}
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("/openapi/v3 serves none of the resources the agent's role reads")
	}
	return NewBuiltins(schemas, roots), nil
}

// readResources gives back the resources the chart's role reads, by group, the core group's under ""
func readResources() map[string]map[string]bool {
	out := map[string]map[string]bool{"": {}}
	for _, r := range CoreResources {
		out[""][r] = true
	}
	for g, rs := range BuiltinResources {
		out[g] = map[string]bool{}
		for _, r := range rs {
			out[g][r] = true
		}
	}
	return out
}

// groupOf gives back the group of one /openapi/v3 key, api/v1 or apis/<group>/<version>, and the prefix its paths start with
func groupOf(key string) (string, string, bool) {
	if key == "api/v1" {
		return "", "/api/v1/", true
	}
	parts := strings.Split(key, "/")
	if len(parts) == 3 && parts[0] == "apis" {
		return parts[1], "/" + key + "/", true
	}
	return "", "", false
}

// docRoots gives back the types the gets of a document's resources in read answer with, a resource's path being prefix, then namespaces/{namespace}/ or not,
// then the resource, alone or with /{name}, never a subresource or a watch
func docRoots(doc openAPIDoc, prefix string, read map[string]bool) []string {
	var out []string
	for path, item := range doc.Paths {
		rest, ok := strings.CutPrefix(path, prefix)
		if !ok || item.Get == nil {
			continue
		}
		rest = strings.TrimPrefix(rest, "namespaces/{namespace}/")
		parts := strings.Split(rest, "/")
		if len(parts) > 2 || (len(parts) == 2 && parts[1] != "{name}") || !read[parts[0]] {
			continue
		}
		for _, resp := range item.Get.Responses {
			if c, ok := resp.Content["application/json"]; ok && c.Schema.Ref != "" {
				out = append(out, strings.TrimPrefix(c.Schema.Ref, "#/components/schemas/"))
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// stripDescriptions drops every description from a schema, the bulk of a document, which the subset rule never reads
func stripDescriptions(v any) {
	switch t := v.(type) {
	case map[string]any:
		if _, ok := t["description"].(string); ok {
			delete(t, "description")
		}
		for _, c := range t {
			stripDescriptions(c)
		}
	case []any:
		for _, c := range t {
			stripDescriptions(c)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
