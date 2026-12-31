// builds the syncer's rules, one per API group with its resources named, refusing each group and resource the admission policy would, one at a time

package rolesync

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// CRD is what the syncer reads of one CustomResourceDefinition, its definition only, never its custom resources
type CRD struct {
	// the CRD's spec.group and spec.names.plural
	Group, Plural string
	// true when at least one of its versions is served
	Served bool
	// why it isn't granted on its own, as CheckCRD tells, empty when it is
	Reason string
}

// Input is everything one sync builds its rules from
type Input struct {
	// the cluster's CRDs
	CRDs []CRD
	// CRDGroups is false with rbac.customResourceGroups=false, so only Extra is written
	CRDGroups bool
	// the groups an aggregated API serves, an APIService that hands the group to a Service, with that Service
	Aggregated map[string]string
	// the resources opted in one by one with rbac.extraApiResources, an aggregated API's included, never a whole group or a subresource
	Extra []Resource
}

// Resource is one resource of one API group, as rbac.extraApiResources names it
type Resource struct {
	Group    string `json:"group"`
	Resource string `json:"resource"`
}

// String names it as the syncer's --extra-api-resources flag takes it, group/resource, unambiguous since no group holds a "/"
func (r Resource) String() string { return r.Group + "/" + r.Resource }

// ParseResources takes the --extra-api-resources values, each group/resource, and gives them back, or the first that isn't one
// a resource with its own "/", a subresource, is kept for Rules to refuse and log, so a bad opt-in shows in every run
func ParseResources(items []string) ([]Resource, error) {
	out := make([]Resource, 0, len(items))
	for _, it := range items {
		g, r, ok := strings.Cut(it, "/")
		if !ok || r == "" {
			return nil, fmt.Errorf("%q isn't group/resource, like usage.acme.example.com/usages", it)
		}
		out = append(out, Resource{Group: g, Resource: r})
	}
	return out, nil
}

// Skip is one group, or one resource of a group, left out of the role, with why
type Skip struct {
	Group, Resource, Reason string
}

// String names the skip for the log
func (s Skip) String() string {
	if s.Resource == "" {
		return fmt.Sprintf("%s: %s", s.Group, s.Reason)
	}
	return fmt.Sprintf("%s/%s: %s", s.Group, s.Resource, s.Reason)
}

// readVerbs are the only verbs the syncer ever writes
var readVerbs = []string{"get", "list", "watch"}

// RefuseGroup tells why the policy would refuse a group in the syncer's role, empty when it takes it
// the core group, a wildcard, a group the agent never reads, a subdomain or other spelling of one, a built-in group, and anything that isn't a lowercase DNS subdomain
func RefuseGroup(g string) string {
	switch {
	case g == "":
		return "the core group, whose resources the chart's role names one by one"
	case g == "*":
		return "a wildcard group, which would match the core group and its subresources"
	case NeverReadGroup(g):
		return "a group the agent never reads, its objects hold secrets or live traffic"
	case Builtin(g):
		return "a group the API server serves itself, or one without a dot, which only the chart's own role reads, by name"
	case len(validation.IsDNS1123Subdomain(g)) > 0:
		return "not a lowercase DNS subdomain, so no API group has that name"
	}
	return ""
}

// NeverReadGroup tells if g is a group the agent never reads, a subdomain of one, or one in another case or with a trailing dot
func NeverReadGroup(g string) bool {
	lower := strings.TrimSuffix(strings.ToLower(g), ".")
	return slices.ContainsFunc(NeverRead, func(n string) bool { return lower == n || strings.HasSuffix(lower, "."+n) })
}

// RefuseResource tells why the policy would refuse a resource, empty when it takes it
func RefuseResource(r string) string {
	switch {
	case r == "*":
		return "a wildcard resource, which would match every subresource"
	case strings.Contains(r, "/"):
		return "a subresource"
	case strings.ToLower(r) == "secrets":
		return "named secrets, which the agent never reads in any group"
	case len(validation.IsDNS1123Label(r)) > 0:
		return "not a lowercase DNS label, so no CRD's plural has that name"
	}
	return ""
}

// Rules takes what the cluster serves and gives back the role's rules, sorted by group, and every group and resource left out
// a CRD group goes in unless an aggregated API serves it too, then only the resources rbac.extraApiResources names in it go in, as for any aggregated group,
// since the APIService takes its version and can serve resources no CRD defines
// a CRD group's resources are its CRDs' plurals, each one's only when CheckCRD passes it: a structural schema with no field named like a credential,
// so a new CRD is never granted whole on trust, and one that fails is opt-in by name with rbac.extraApiResources, like an aggregated API's
// an opted-in resource goes in by its name alone, served or not, so an aggregated API that's down for a run keeps its grant
// a group or resource the policy would refuse is skipped alone, so one bad CRD or opt-in can't stop the rest
func Rules(in Input) ([]rbacv1.PolicyRule, []Skip) {
	plurals := map[string]map[string]bool{}
	var skips []Skip
	add := func(g, r string) {
		if plurals[g] == nil {
			plurals[g] = map[string]bool{}
		}
		if r != "" {
			plurals[g][r] = true
		}
	}
	groups := map[string]bool{}
	// checking each CRD group once, in order, so the skips read the same every run
	if in.CRDGroups {
		for _, c := range in.CRDs {
			if c.Served {
				groups[c.Group] = true
			}
		}
	}
	for _, g := range sortedKeys(groups) {
		switch {
		case RefuseGroup(g) != "":
			skips = append(skips, Skip{Group: g, Reason: RefuseGroup(g)})
		case in.Aggregated[g] != "":
			skips = append(skips, Skip{Group: g, Reason: "also served by an aggregated API, " + in.Aggregated[g] + ", so each of its resources is opt-in with rbac.extraApiResources"})
		default:
			add(g, "")
		}
	}
	// naming each kept CRD group's resources, each CRD's plural that CheckCRD passed
	optedIn := map[Resource]bool{}
	for _, e := range in.Extra {
		optedIn[e] = true
	}
	for _, c := range in.CRDs {
		if _, ok := plurals[c.Group]; !ok || !c.Served {
			continue
		}
		if c.Reason != "" {
			if !optedIn[Resource{Group: c.Group, Resource: c.Plural}] {
				skips = append(skips, Skip{Group: c.Group, Resource: c.Plural, Reason: "not granted on its own, since " + DescribeReason(c.Reason) + ", so it's opt-in with rbac.extraApiResources"})
			}
			continue
		}
		add(c.Group, c.Plural)
	}
	// then each opted-in resource, by name, served or not
	for _, e := range in.Extra {
		if reason := RefuseGroup(e.Group); reason != "" {
			skips = append(skips, Skip{Group: e.Group, Resource: e.Resource, Reason: reason})
			continue
		}
		add(e.Group, e.Resource)
	}
	var rules []rbacv1.PolicyRule
	for _, g := range sortedKeys(plurals) {
		var keep []string
		for _, r := range sortedKeys(plurals[g]) {
			if reason := RefuseResource(r); reason != "" {
				skips = append(skips, Skip{Group: g, Resource: r, Reason: reason})
				continue
			}
			keep = append(keep, r)
		}
		if len(keep) == 0 {
			skips = append(skips, Skip{Group: g, Reason: "serves no resource the agent can read"})
			continue
		}
		rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{g}, Resources: keep, Verbs: slices.Clone(readVerbs)})
	}
	return rules, skips
}

// sortedKeys gives back a set's keys sorted
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
