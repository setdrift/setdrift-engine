// says when the load balancer class a translation writes is served by only one variant of the target, and no target profile named it
// on EKS that's Auto Mode's eks.amazonaws.com/nlb, which nothing on a standard cluster serves, so the Service would stay Pending with no error

package translate

import (
	"fmt"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// variantClassNote says once, for the Services given the target's class, that only the assumed variant serves it and how to name another
// with a profile naming the variant, the class is the one asked for and there's nothing to say
func (t *translator) variantClassNote() {
	tgt := t.m.For(t.to)
	if len(t.classWritten) == 0 || tgt == nil || t.variant == nil || (t.profile != nil && t.profile.Target.Variant != "") {
		return
	}
	want := t.tgt.Translate.LoadBalancer.Class
	var others []string
	// going through the target's other variants for the ones writing another class
	for _, v := range tgt.Variants {
		if v.Name == t.variant.Name {
			continue
		}
		cls := v.LoadBalancerClass
		if cls == "" {
			cls = tgt.Translate.LoadBalancer.Class
		}
		if cls != want {
			others = append(others, fmt.Sprintf("target.variant: %s writes %s", v.Name, cls))
		}
	}
	if len(others) == 0 {
		return
	}
	label := "Service "
	if len(t.classWritten) > 1 {
		label = "Services "
	}
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s%s: written with load balancer class %s, which only %s's %s clusters serve. On any other %s cluster nothing serves it, and the Service stays Pending with no error. For another kind of cluster, translate with a target profile naming its variant (%s)",
		label, strings.Join(t.classWritten, ", "), want, t.tgt.Name, variantTitle(t.variant), t.tgt.Name, strings.Join(others, "; ")))
}

// variantTitle gives back how people read a variant, its title, its name without one
func variantTitle(v *capability.Variant) string {
	if v.Title != "" {
		return v.Title
	}
	return v.Name
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
