// maps a Pod template's instance type selectors to the target platform's nearest types, by vCPUs, memory and architecture

package translate

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// instanceTypeLabel is the well-known label naming a node's instance type, every platform sets it and a translation writes it
const instanceTypeLabel = "node.kubernetes.io/instance-type"

// closeMemory is how far a target type's memory may be from the source's, as a ratio either way, for it to count as a match
// a quarter covers the clouds' usual steps, like GCP's n1-standard-2 at 7.5 GiB for 8, and no more, past it a workload sized for one may not fit the other
const closeMemory = 1.25

// instanceTypeKey takes a label key and tells if it names a node's instance type, the well-known label, its beta, or another platform's own, like AKS's karpenter.azure.com/sku-name
func (t *translator) instanceTypeKey(k string) bool {
	// checking if its the well-known label or its beta
	if k == instanceTypeLabel || k == "beta.kubernetes.io/instance-type" {
		return true
	}
	return t.foreign(t.m.NodeLabelOwners(k)) && slices.ContainsFunc(t.m.Platforms, func(p capability.Platform) bool { return slices.Contains(p.Translate.Nodes.InstanceTypeLabels, k) })
}

// instanceTypes takes an instance type expression's operator and values and gives back the target's nearest type for each, and the reason
// ok false with a reason means a value has no close match on the target, and the note says what to ask for instead
// ok false without one means the expression isnt mapped, like an Exists, a type no platform lists, or a target that picks its own machines, and the label's other rules apply
func (t *translator) instanceTypes(op string, values []string) ([]string, string, bool) {
	tn := t.tgt.Translate.Nodes
	// checking if the expression names types, and the target has types to name and lets a workload select them, GKE Autopilot picks the machines itself
	if (op != "In" && op != "NotIn") || len(values) == 0 || len(tn.InstanceTypes) == 0 || t.variant.NoNodePools {
		return nil, "", false
	}
	var out, mapped []string
	// going through the values, finding each one's nearest type on the target
	for _, v := range values {
		// checking if its one of the target's own types already, if so it stays
		if shapeNamed(tn.InstanceTypes, v) != nil {
			out = appendNew(out, v)
			continue
		}
		// invoking sourceShape for the shape of another platform's type, its defined below
		src := t.sourceShape(v)
		if src == nil {
			return nil, "", false
		}
		// invoking nearestShape for the target's closest type, its defined below
		near := nearestShape(*src, tn.InstanceTypes)
		if near == nil {
			return nil, fmt.Sprintf("%s is %s and no %s type has %d vCPUs, %s and memory within a quarter of it", v, shapeText(*src), t.tgt.Name, src.VCPU, src.Arch), false
		}
		out = appendNew(out, near.Names[0])
		mapped = append(mapped, fmt.Sprintf("%s (%s) becomes %s (%s)", v, shapeText(*src), near.Names[0], shapeText(*near)))
	}
	return out, strings.Join(mapped, ", "), true
}

// sourceShape takes an instance type's name and gives back its shape from the first platform other than the target that lists it, nil when none does
func (t *translator) sourceShape(name string) *capability.InstanceShape {
	// going through the platforms, skipping the target's own
	for i := range t.m.Platforms {
		p := &t.m.Platforms[i]
		if p.Distribution == t.to {
			continue
		}
		if s := shapeNamed(p.Translate.Nodes.InstanceTypes, name); s != nil {
			return s
		}
	}
	return nil
}

// shapeNamed takes shapes and an instance type's name and gives back the shape listing it, matched without regard to case, nil when none does
func shapeNamed(shapes []capability.InstanceShape, name string) *capability.InstanceShape {
	for i := range shapes {
		if slices.ContainsFunc(shapes[i].Names, func(n string) bool { return strings.EqualFold(n, name) }) {
			return &shapes[i]
		}
	}
	return nil
}

// nearestShape takes a source shape and the target's shapes and gives back the target's closest, nil when none is close
// a match has the same architecture and vCPUs and memory within closeMemory, the nearest memory wins, then the same family, then the first listed
func nearestShape(src capability.InstanceShape, shapes []capability.InstanceShape) *capability.InstanceShape {
	var best *capability.InstanceShape
	bestGap := math.Log(closeMemory) + 1e-9
	bestFamily := false
	// going through the target's shapes for the closest
	for i := range shapes {
		s := &shapes[i]
		if s.Arch != src.Arch || s.VCPU != src.VCPU || s.MemoryGi <= 0 || src.MemoryGi <= 0 {
			continue
		}
		gap := math.Abs(math.Log(s.MemoryGi / src.MemoryGi))
		family := s.Family == src.Family
		// checking if its closer, or as close and of the same family where the best isnt
		if gap < bestGap-1e-9 || (math.Abs(gap-bestGap) <= 1e-9 && family && !bestFamily) {
			best, bestGap, bestFamily = s, gap, family
		}
	}
	return best
}

// shapeText takes a shape and says it, like 2 vCPUs, 8 GiB, amd64
func shapeText(s capability.InstanceShape) string {
	return fmt.Sprintf("%d vCPUs, %s GiB, %s", s.VCPU, strconv.FormatFloat(s.MemoryGi, 'f', -1, 64), s.Arch)
}

// appendNew takes strings and one more and appends it unless its there already
func appendNew(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
