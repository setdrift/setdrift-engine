// says which Cilium policies need AKS's Advanced Container Networking Services, FQDN rules need it on and L7 rules need its L7 policies too
// AKS blocks those policies on a cluster without it, and the target profile doesn't say whether the new cluster has it, so each is noted
// https://learn.microsoft.com/azure/aks/how-to-apply-fqdn-filtering-policies and https://learn.microsoft.com/azure/aks/how-to-apply-l7-policies

package translate

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// ciliumKinds are the Cilium policy kinds whose rules can name domains or L7 traffic
var ciliumKinds = []string{"CiliumNetworkPolicy", "CiliumClusterwideNetworkPolicy"}

// acnsRules takes the export's objects and, on a translation to AKS, notes the Cilium policies kept whose rules need Advanced Container Networking Services
// a kind left out of the translation is skipped, its objects don't reach the target
func (t *translator) acnsRules(objs []*unstructured.Unstructured) {
	// checking if the target is AKS, if not ACNS doesnt apply
	if t.to != platform.AKS {
		return
	}
	var fqdn, l7 []string
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		// checking if its a Cilium policy kept in the translation, if not its skipped
		if gvk.Group != "cilium.io" || !slices.Contains(ciliumKinds, gvk.Kind) || t.leftOut(gvk.Kind+"."+gvk.Group) {
			continue
		}
		// invoking ciliumRules to read what the policy's rules need, its defined below
		f, l := ciliumRules(o.Object)
		ref := gvk.Kind + " " + o.GetName()
		// checking if its namespaced, if so the namespace goes before the name
		if o.GetNamespace() != "" {
			ref = gvk.Kind + " " + o.GetNamespace() + "/" + o.GetName()
		}
		// checking each, an L7 policy counts once, under L7, since L7 turns FQDN on too
		switch {
		case l:
			l7 = append(l7, ref)
		case f:
			fqdn = append(fqdn, ref)
		}
	}
	// checking if there are FQDN rules, if so the note says ACNS has to be on
	if len(fqdn) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s FQDN or DNS rules (%s), which AKS blocks unless Advanced Container Networking Services is on, with `--enable-acns`, on the Cilium dataplane and Kubernetes 1.29 or later. The target profile doesn't say whether it is, so make sure the new cluster has it",
			text.Plural(len(fqdn), "Cilium policy has", "Cilium policies have"), strings.Join(fqdn, ", ")))
	}
	// checking if there are L7 rules, if so the note says ACNS's L7 policies have to be on
	if len(l7) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s L7 rules (%s), which AKS blocks unless Advanced Container Networking Services is on with L7 policies, with `--enable-acns --acns-advanced-networkpolicies L7`, on the Cilium dataplane and Kubernetes 1.29 or later. The target profile doesn't say whether it is, so make sure the new cluster has it",
			text.Plural(len(l7), "Cilium policy has", "Cilium policies have"), strings.Join(l7, ", ")))
	}
}

// leftOut tells if the policy kind's objects are left out of the translation, as decided
func (t *translator) leftOut(key string) bool {
	return slices.ContainsFunc(t.r.PolicyKinds, func(k PolicyKindUse) bool { return k.Key == key && k.Choice == LeaveOut })
}

// ciliumRules takes a Cilium policy and tells if its rules name domains, toFQDNs or DNS rules, and if they look at L7 traffic, HTTP or Kafka rules
// a policy is its spec, its specs or both, each with ingress and egress rules whose ports can carry L7 rules
func ciliumRules(obj map[string]any) (fqdn, l7 bool) {
	var specs []any
	// checking if it has a spec, if so its read
	if s, ok := obj["spec"].(map[string]any); ok {
		specs = append(specs, s)
	}
	// checking if it has specs, if so each is read
	if ss, ok := obj["specs"].([]any); ok {
		specs = append(specs, ss...)
	}
	for _, s := range specs {
		spec, _ := s.(map[string]any)
		for _, dir := range []string{"ingress", "egress"} {
			rules, _ := spec[dir].([]any)
			for _, r := range rules {
				rule, _ := r.(map[string]any)
				// checking if the rule allows domains, if so its an FQDN rule
				if fs, _ := rule["toFQDNs"].([]any); len(fs) > 0 {
					fqdn = true
				}
				ports, _ := rule["toPorts"].([]any)
				for _, p := range ports {
					port, _ := p.(map[string]any)
					l7Rules, _ := port["rules"].(map[string]any)
					// checking if the port has DNS rules, if so they go through the DNS proxy FQDN rules use
					if ds, _ := l7Rules["dns"].([]any); len(ds) > 0 {
						fqdn = true
					}
					// checking if the port has HTTP or Kafka rules, if so its L7
					for _, k := range []string{"http", "kafka"} {
						if hs, _ := l7Rules[k].([]any); len(hs) > 0 {
							l7 = true
						}
					}
				}
			}
		}
	}
	return fqdn, l7
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
