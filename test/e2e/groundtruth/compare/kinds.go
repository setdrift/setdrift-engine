// reads the kinds of a manifest or overlay, so run.sh asks the cluster's discovery about each, and drops the objects of kinds a target doesnt serve

package compare

import (
	"bytes"

	"sigs.k8s.io/yaml"
)

// GVK is an object's apiVersion and kind, as its manifest writes them
type GVK struct{ APIVersion, Kind string }

// objects takes a YAML stream and gives back its objects, an empty document skipped and one with no apiVersion or kind refused
func objects(stream []byte) ([]map[string]any, error) {
	var out []map[string]any
	for i, doc := range splitDocs(stream) {
		var o map[string]any
		if err := yaml.Unmarshal(doc, &o); err != nil {
			return nil, Within(err, "decoding document %d", i+1)
		}
		if len(o) == 0 {
			continue
		}
		if gvkOf(o).APIVersion == "" || gvkOf(o).Kind == "" {
			return nil, Faultf("document %d has no apiVersion or kind", i+1)
		}
		out = append(out, o)
	}
	return out, nil
}

// gvkOf gives back an object's apiVersion and kind
func gvkOf(o map[string]any) GVK {
	v, _ := o["apiVersion"].(string)
	k, _ := o["kind"].(string)
	return GVK{v, k}
}

// Kinds takes a YAML stream and gives back the apiVersion and kind of its objects, each once, in the order they first come
func Kinds(stream []byte) ([]GVK, error) {
	objs, err := objects(stream)
	if err != nil {
		return nil, err
	}
	var out []GVK
	seen := map[GVK]bool{}
	for _, o := range objs {
		if g := gvkOf(o); !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	return out, nil
}

// DropKinds takes a YAML stream and the kinds to drop, and gives back the stream without the objects of those kinds, empty when none is left
func DropKinds(stream []byte, drop []GVK) ([]byte, error) {
	objs, err := objects(stream)
	if err != nil {
		return nil, err
	}
	gone := map[GVK]bool{}
	for _, g := range drop {
		gone[g] = true
	}
	var out bytes.Buffer
	for i, o := range objs {
		if gone[gvkOf(o)] {
			continue
		}
		b, err := yaml.Marshal(o)
		if err != nil {
			return nil, Within(err, "encoding object %d", i+1)
		}
		if out.Len() > 0 {
			out.WriteString("---\n")
		}
		out.Write(b)
	}
	return out.Bytes(), nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
