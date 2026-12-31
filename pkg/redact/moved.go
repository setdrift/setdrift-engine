// tells which redacted values the export can move out of a workload into a Secret, so the workload is still applied
// a container's env value moves to valueFrom.secretKeyRef, a command or args item to an env var read from the Secret and named in the item as $(VAR)
// anything else, an annotation, a ConfigMap key, a probe header, keeps the resource for reference only

package redact

import (
	"setdrift.io/setdrift-engine/internal/workcount"
	"strconv"
	"strings"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// podSpecs are, for each kind the export can move values out of, where its Pod spec is, as a redaction path starts
var podSpecs = map[string]string{
	"/Pod":                   "spec",
	"/ReplicationController": "spec.template.spec",
	"apps/Deployment":        "spec.template.spec",
	"apps/StatefulSet":       "spec.template.spec",
	"apps/DaemonSet":         "spec.template.spec",
	"apps/ReplicaSet":        "spec.template.spec",
	"batch/Job":              "spec.template.spec",
	"batch/CronJob":          "spec.jobTemplate.spec.template.spec",
}

// movedPath matches what comes after the Pod spec in a path that can move, a container's env value or a command or args item
var movedPath = workcount.MustCompile(`^\.(containers|initContainers)\[([a-z0-9]([-a-z0-9]*[a-z0-9])?)\]\.(?:env\[(.+)\]\.value|(command|args)\[(\d+)\])$`)

// MovedValue is one redacted value the export moves into a Secret, where it was in the workload
type MovedValue struct {
	// PodSpec is the path to the Pod spec, like spec.template.spec
	PodSpec string
	// List is containers or initContainers, Container the container's name
	List, Container string
	// Env is the env var's name for an env value, empty for a command or args item
	Env string
	// Field is command or args for an item, Index its place in the list
	Field string
	Index int
}

// Movable takes a resource's group, kind and a redaction path, and tells where the value was when the export can move it into a Secret
func Movable(group, kind, path string) (MovedValue, bool) {
	spec, ok := podSpecs[group+"/"+kind]
	// checking if its a kind with a Pod spec and the path is under it
	if !ok || !strings.HasPrefix(path, spec) {
		return MovedValue{}, false
	}
	m := movedPath.FindStringSubmatch(path[len(spec):])
	// checking if the rest is an env value or a command or args item
	if m == nil {
		return MovedValue{}, false
	}
	v := MovedValue{PodSpec: spec, List: m[1], Container: m[2], Env: m[4], Field: m[5]}
	// checking if the container or env var is labelled by its index, if so it has no name to find it by, or its name looked like a secret and was replaced
	if isDigits(v.Container) || isDigits(v.Env) {
		return MovedValue{}, false
	}
	// checking if its an item, if so its index is read
	if v.Field != "" {
		v.Index, _ = strconv.Atoi(m[6])
		return v, true
	}
	// any env var name can move, pkg/emit/kustomize/movesecrets.go makes a valid Secret key from it
	return v, true
}

// PodSpec takes a group and a kind and gives back where its Pod spec is, like spec.template.spec, ok is false for a kind the export moves no values out of
func PodSpec(group, kind string) (string, bool) {
	spec, ok := podSpecs[group+"/"+kind]
	return spec, ok
}

// Expands tells if s holds $(VAR) or $$, which Kubernetes expands in a literal env value or a command or args item, never in a value read from a Secret
// so a value holding either cant move into a Secret, it would be restored with $(VAR) or $$ left as it was
func Expands(s string) bool {
	return strings.Contains(s, "$(") || strings.Contains(s, "$$")
}

// heldValues takes a workload's object before redaction and where a value is, and gives back the values there, each env var by that name or the item
func heldValues(obj map[string]any, v MovedValue) []string {
	var spec any = obj
	// going down the Pod spec's path
	for _, k := range strings.Split(v.PodSpec, ".") {
		m, _ := spec.(map[string]any)
		spec = m[k]
	}
	m, _ := spec.(map[string]any)
	list, _ := m[v.List].([]any)
	var out []string
	// going through the containers to find the one by name
	for _, c := range list {
		cm, _ := c.(map[string]any)
		// checking if its the container
		if cm == nil || cm["name"] != v.Container {
			continue
		}
		// checking if its an item, if so its the one at its index
		if v.Field != "" {
			items, _ := cm[v.Field].([]any)
			// checking if the item is there and a string
			if v.Index < len(items) {
				if s, ok := items[v.Index].(string); ok {
					out = append(out, s)
				}
			}
			continue
		}
		env, _ := cm["env"].([]any)
		// going through the env vars, a name can be there more than once
		for _, e := range env {
			// checking if its an env var by this name with a string value
			if em, _ := e.(map[string]any); em != nil && em["name"] == v.Env {
				if s, ok := em["value"].(string); ok {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

// expandForms says which forms the marked values used, $(VAR) and $$, so the finding names each reason
type expandForms struct{ vars, dollars bool }

// markExpands takes a workload's object before redaction and its redactions, and marks each value that can move but holds $(VAR) or $$, so the export keeps it in place
// it gives back which of the two the marked values used
func markExpands(obj map[string]any, group, kind string, reds []*snapshotv1alpha1.Redaction) expandForms {
	var forms expandForms
	// going through the redactions, judging each that can move
	for _, red := range reds {
		v, ok := Movable(group, kind, red.Path)
		// checking if it can move
		if !ok {
			continue
		}
		// invoking heldValues to find what the value was, its defined above
		for _, s := range heldValues(obj, v) {
			// invoking Expands, its defined above
			if Expands(s) {
				red.Expands = true
				forms.vars = forms.vars || strings.Contains(s, "$(")
				forms.dollars = forms.dollars || strings.Contains(s, "$$")
			}
		}
	}
	return forms
}

// MovedSecretName gives the name of the Secret the export moves a workload's redacted values to, the workload's name and kind with -secrets
// the name is cut so it stays within the 253 characters a name can have
func MovedSecretName(kind, name string) string {
	suffix := "-" + strings.ToLower(kind) + "-secrets"
	// checking if the name is too long with the suffix, if so its cut and kept ending in a letter or digit
	if len(name)+len(suffix) > 253 {
		name = strings.TrimRight(name[:253-len(suffix)], "-.")
	}
	return name + suffix
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
