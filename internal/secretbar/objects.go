// builds the object each case sits on, and reads the value back out of the object an output holds

package secretbar

import (
	"encoding/base64"
	"fmt"
	"strings"
)

// Namespace is the namespace every namespaced case object is in
const Namespace = "shop"

// ObjectName is the name of the object case i sits on, a CustomResourceDefinition's is its plural and group
func (c Case) ObjectName(i int) string {
	if c.kind() == "CustomResourceDefinition" {
		return fmt.Sprintf("sb%04ds.acme.io", i)
	}
	return fmt.Sprintf("sb-%04d", i)
}

// kind is the kind of the object the case sits on
func (c Case) kind() string {
	switch c.Where {
	case "env", "args":
		return "Deployment"
	case "configmap", "embedded":
		return "ConfigMap"
	case "crd":
		if c.Kind == "" {
			return "Widget"
		}
	case "annotation", "label":
		if c.Kind == "" {
			return "ConfigMap"
		}
	}
	return c.Kind
}

// Object gives back the object case i sits on, nil for error text, which sits on none
func (c Case) Object(i int) map[string]any {
	if c.Where == "errtext" {
		return nil
	}
	name := c.ObjectName(i)
	meta := map[string]any{"name": name, "namespace": Namespace}
	var o map[string]any
	switch c.kind() {
	case "ConfigMap":
		o = map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]any{"mode": "shop"}}
	case "Secret":
		o = map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "data": map[string]any{"mode": "c2hvcA=="}}
	case "Deployment":
		app := map[string]any{"app": name}
		o = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "spec": map[string]any{
			"selector": map[string]any{"matchLabels": app},
			"template": map[string]any{"metadata": map[string]any{"labels": app}, "spec": map[string]any{
				"containers": []any{map[string]any{"name": "app", "image": "ghcr.io/acme/shop:1.4.2"}}}}}}
	case "CustomResourceDefinition":
		plural := strings.TrimSuffix(name, ".acme.io")
		delete(meta, "namespace")
		o = map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "spec": map[string]any{
			"group": "acme.io", "scope": "Namespaced",
			"names": map[string]any{"kind": "Sb" + plural[2:], "plural": plural, "singular": strings.TrimSuffix(plural, "s"), "listKind": "Sb" + plural[2:] + "List"},
			"versions": []any{map[string]any{"name": "v1", "served": true, "storage": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true}}}}}}
	default:
		o = map[string]any{"apiVersion": "acme.io/v1", "kind": c.kind(), "spec": map[string]any{"size": 1}}
	}
	o["metadata"] = meta
	// checking if the name is a path from the root, if so the value goes there
	if p, ok := strings.CutPrefix(c.Name, "."); ok {
		set(o, p, c.Text)
		return o
	}
	switch c.Where {
	case "configmap", "embedded":
		if c.Binary {
			o["binaryData"] = map[string]any{c.Name: base64.StdEncoding.EncodeToString([]byte(c.Text))}
			break
		}
		o["data"].(map[string]any)[c.Name] = c.Text
	case "env":
		container(o)["env"] = []any{map[string]any{"name": c.Name, "value": c.Text}}
	case "args":
		var args []any
		for _, a := range strings.Split(c.Text, "||") {
			args = append(args, a)
		}
		container(o)["args"] = args
	case "annotation":
		meta["annotations"] = map[string]any{c.Name: c.Text}
	case "label":
		meta["labels"] = map[string]any{c.Name: c.Text}
	case "crd":
		set(o, c.Name, c.Text)
	}
	return o
}

// container gives back a Deployment's container
func container(o map[string]any) map[string]any {
	return o["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
}

// set puts v at a dotted path in o, making the maps on the way
func set(o map[string]any, path string, v string) {
	parts := strings.Split(path, ".")
	m := o
	for _, p := range parts[:len(parts)-1] {
		n, ok := m[p].(map[string]any)
		if !ok {
			n = map[string]any{}
			m[p] = n
		}
		m = n
	}
	m[parts[len(parts)-1]] = v
}

// get gives back what is at a dotted path in o
func get(o map[string]any, path string) (any, bool) {
	var v any = o
	for _, p := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[p]; !ok {
			return nil, false
		}
	}
	return v, true
}

// Field reads the case's value back out of the object an output holds, false when it isnt there
func (c Case) Field(o map[string]any) (string, bool) {
	path := ""
	switch {
	case strings.HasPrefix(c.Name, "."):
		path = c.Name[1:]
	case c.Where == "configmap" || c.Where == "embedded":
		if c.Binary {
			v, ok := get(o, "binaryData")
			m, _ := v.(map[string]any)
			s, _ := m[c.Name].(string)
			b, err := base64.StdEncoding.DecodeString(s)
			return string(b), ok && err == nil && s != ""
		}
		v, _ := get(o, "data")
		m, _ := v.(map[string]any)
		s, ok := m[c.Name].(string)
		return s, ok
	case c.Where == "env" || c.Where == "args":
		v, _ := get(o, "spec.template.spec.containers")
		cs, _ := v.([]any)
		if len(cs) == 0 {
			return "", false
		}
		ct, _ := cs[0].(map[string]any)
		if c.Where == "env" {
			env, _ := ct["env"].([]any)
			for _, e := range env {
				if e, _ := e.(map[string]any); e["name"] == c.Name {
					s, ok := e["value"].(string)
					return s, ok
				}
			}
			return "", false
		}
		args, _ := ct["args"].([]any)
		var s []string
		for _, a := range args {
			x, _ := a.(string)
			s = append(s, x)
		}
		return strings.Join(s, "||"), len(args) > 0
	case c.Where == "annotation" || c.Where == "label":
		v, _ := get(o, "metadata."+c.Where+"s")
		m, _ := v.(map[string]any)
		s, ok := m[c.Name].(string)
		return s, ok
	default:
		path = c.Name
	}
	v, ok := get(o, path)
	s, _ := v.(string)
	return s, ok
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
