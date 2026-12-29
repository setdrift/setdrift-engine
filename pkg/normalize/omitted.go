// tells which defaults an exported object leaves out, so verify can check the live object has those defaults too
// an export drops a field set to its default, a server-side apply then keeps whatever the cluster has there, so a live value that isnt the default would pass unseen

package normalize

import (
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// Default is a field an object leaves out, which the API server then sets to one of Values
type Default struct {
	// Path is the field's path from the object's root, through maps only
	Path []string
	// Values are the forms the default takes, a field like a StatefulSet's update strategy has one per Kubernetes version, so a live value matching any of them is the default
	Values []any
}

// omitProbe is what dropIf tells of each default it checks while OmittedDefaults runs, nil the rest of the time
var omitProbe atomic.Pointer[omitted]

// omitMu lets one OmittedDefaults run at a time, as the probe is one for the package
var omitMu sync.Mutex

// omitted gathers the defaults an object leaves out, from the maps of the copy the rules run on
type omitted struct {
	mu sync.Mutex
	// paths is each map in the copy, by its address, with its path from the root, the maps in lists are left out
	paths map[uintptr][]string
	out   []Default
}

// saw takes a map, a default and a path in the map, from dropIf, and keeps the default when the map is the copy's and the field isnt there
// a map that isnt the copy's is another object, normalized at the same time, and is skipped
func (p *omitted) saw(m map[string]any, def any, path []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	base, ok := p.paths[reflect.ValueOf(m).Pointer()]
	// checking if the map is the copy's, if not its skipped
	if !ok {
		return
	}
	// checking if the field is there, if so the object sets it, and the default isnt left out
	if _, found, _ := unstructured.NestedFieldNoCopy(m, path...); found {
		return
	}
	full := append(slices.Clone(base), path...)
	// checking if another form of this default was seen, if so its added to that one, the field is one field however many forms its default has
	for i := range p.out {
		if slices.Equal(p.out[i].Path, full) {
			p.out[i].Values = append(p.out[i].Values, def)
			return
		}
	}
	p.out = append(p.out, Default{Path: full, Values: []any{def}})
}

// index adds each map under m, by its address, with its path from the root, without going into lists
func (p *omitted) index(m map[string]any, path []string) {
	p.paths[reflect.ValueOf(m).Pointer()] = path
	// going through each key holding a map
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			p.index(sub, append(slices.Clone(path), k))
		}
	}
}

// OmittedDefaults takes an exported object and gives back each field it leaves out that the defaults rules drop when its set to its default
// so a live object with another value there differs from what the export would make on a new cluster, though applying the export leaves it as it is
// it runs the kind's rules and the pod spec defaults on a copy, the object itself isnt changed, a field in a list item, like a container's, isnt given back
func OmittedDefaults(u *unstructured.Unstructured) []Default {
	omitMu.Lock()
	defer omitMu.Unlock()
	c := resource.New(u.DeepCopy())
	p := &omitted{paths: map[uintptr][]string{}}
	// invoking index to note where each map of the copy is, its defined above
	p.index(c.Object, nil)
	omitProbe.Store(p)
	defer omitProbe.Store(nil)
	// running each rule for the kind, the table is in normalize.go
	for _, r := range rules[c.GroupVersionKind().GroupKind()] {
		r(c)
	}
	// invoking podSpecDefaults for the defaults in the pod spec, its defined in defaults.go
	podSpecDefaults(c)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out
}

// Equal tells if two unstructured values are the same, treating every integer type the same at any depth, as the defaults rules compare them
func Equal(a, b any) bool { return equal(a, b) }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
