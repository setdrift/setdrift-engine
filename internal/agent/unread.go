// finds the API groups the cluster serves that the agent can't list, on start and before every capture, so a group its ClusterRole doesn't name is never missed quietly
// a CRD installed after the chart, a group the chart rendered without a cluster couldn't know, or an aggregated API that isn't a CRD all show here,
// and each snapshot carries them as one UNREAD_GROUPS finding with the helm upgrade command, or the rbac.extraApiGroups line, that grants them,
// apart from the aggregated APIs, which are opt-in, each in its own optional UNREAD_AGGREGATED_GROUP finding

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"setdrift.io/setdrift-engine/internal/discover"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// UnreadGroup is an API group the agent can't list, with the kinds it can't
type UnreadGroup = agentprotocol.UnreadGroup

// neverRead are the groups the chart never grants, whose objects hold secrets, so the agent not reading them is no gap
// aks.clusterconfig.azure.com holds the protected parameters of AKS extensions, written from Azure
var neverRead = []string{"aks.clusterconfig.azure.com"}

// computedGroups are aggregated APIs that compute every answer live from metrics, with nothing to capture
var computedGroups = []string{"metrics.k8s.io", "custom.metrics.k8s.io", "external.metrics.k8s.io"}

// builtinGroups are the groups the chart always grants, the rest it grants are CRD groups or rbac.extraApiGroups
var builtinGroups = []string{"", "admissionregistration.k8s.io", "apiextensions.k8s.io", "apiregistration.k8s.io", "apps", "autoscaling", "batch",
	"certificates.k8s.io", "discovery.k8s.io", "flowcontrol.apiserver.k8s.io", "internal.apiserver.k8s.io", "networking.k8s.io", "node.k8s.io",
	"policy", "rbac.authorization.k8s.io", "resource.k8s.io", "scheduling.k8s.io", "storage.k8s.io", "storagemigration.k8s.io"}

// secretsKind is the one core type the agent never reads
var secretsKind = schema.GroupKind{Kind: "Secret"}

// listable is one type discovery serves that the agent should list
type listable struct {
	group, resource, kind string
}

// expectedUnread tells if the agent not listing a type is by design: Secrets, a group it never reads, a computed group,
// a type the collector skips as runtime state, or one the capture's limits leave out
func (c *SelfCheck) expectedUnread(group, resource, kind string) bool {
	gk := schema.GroupKind{Group: group, Kind: kind}
	switch {
	case gk == secretsKind, slices.Contains(neverRead, group), slices.Contains(computedGroups, group):
		return true
	case collect.DefaultSkip(schema.GroupResource{Group: group, Resource: resource}):
		return true
	}
	return c.Limits.SkipKind(gk)
}

// Unread gives back every API group the cluster serves with a type the agent should list and can't, sorted by group, nil without discovery
// it reads discovery, as the capture does, then asks one SelfSubjectRulesReview, and a SelfSubjectAccessReview in every namespace for each type the rules don't allow,
// since a webhook authorizer like EKS access policies answers what RBAC's rules can't list
// it also gives back the groups other than the built-in ones its rules grant, for the fix command
func (c *SelfCheck) Unread(ctx context.Context) ([]UnreadGroup, []string, error) {
	if c.Discovery == nil {
		return nil, nil, nil
	}
	// invoking discover.PreferredResources as the capture does, a group that failed discovery is left for the capture to record, its types aren't known
	lists, err := discover.PreferredResources(ctx, c.Discovery)
	if err != nil && (!discover.IsPartial(err) || len(lists) == 0) {
		return nil, nil, fmt.Errorf("discovering the API groups to check it can read: %w", err)
	}
	var want []listable
	for _, l := range lists {
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil {
			continue
		}
		for _, r := range l.APIResources {
			// the types the capture lists: no subresource, and both list and get
			if strings.Contains(r.Name, "/") || !slices.Contains(r.Verbs, "list") || !slices.Contains(r.Verbs, "get") {
				continue
			}
			if c.expectedUnread(gv.Group, r.Name, r.Kind) {
				continue
			}
			want = append(want, listable{gv.Group, r.Name, r.Kind})
		}
	}
	ns := c.Namespace
	if ns == "" {
		ns = metav1.NamespaceDefault
	}
	// a ClusterRoleBinding's rules show in a rules review in any namespace
	r, err := c.Authorization.SelfSubjectRulesReviews().Create(ctx, &authorizationv1.SelfSubjectRulesReview{
		Spec: authorizationv1.SelfSubjectRulesReviewSpec{Namespace: ns},
	}, metav1.CreateOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("checking which API groups it can read: %w", err)
	}
	rules := r.Status.ResourceRules
	var maybe []listable
	for _, w := range want {
		p := permission{w.group, w.resource, "", []string{"list"}}
		if !slices.ContainsFunc(rules, func(rule authorizationv1.ResourceRule) bool {
			return len(rule.ResourceNames) == 0 && ruleAllows(rule, p, "list")
		}) {
			maybe = append(maybe, w)
		}
	}
	// asking about each type the rules don't allow in every namespace, as the capture lists them
	type result struct {
		allowed bool
		err     error
	}
	results := make([]result, len(maybe))
	parallel(len(maybe), func(i int) {
		a, err := c.Authorization.SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
			Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{
				Verb: "list", Group: maybe[i].group, Resource: maybe[i].resource,
			}},
		}, metav1.CreateOptions{})
		if err != nil {
			results[i] = result{err: fmt.Errorf("checking if it can list %s: %w", schema.GroupResource{Group: maybe[i].group, Resource: maybe[i].resource}, err)}
			return
		}
		results[i] = result{allowed: a.Status.Allowed}
	})
	byGroup := map[string][]string{}
	for i, res := range results {
		if res.err != nil {
			return nil, nil, res.err
		}
		if !res.allowed {
			byGroup[maybe[i].group] = append(byGroup[maybe[i].group], maybe[i].kind)
		}
	}
	return unreadGroups(byGroup), grantedGroups(rules), nil
}

// unreadGroups takes kinds by group and gives back the groups sorted, each with its kinds sorted once
func unreadGroups(byGroup map[string][]string) []UnreadGroup {
	out := make([]UnreadGroup, 0, len(byGroup))
	for g, kinds := range byGroup {
		kinds = slices.Clone(kinds)
		slices.Sort(kinds)
		out = append(out, UnreadGroup{Group: g, Kinds: slices.Compact(kinds)})
	}
	slices.SortFunc(out, func(a, b UnreadGroup) int { return strings.Compare(a.Group, b.Group) })
	if len(out) == 0 {
		return nil
	}
	return out
}

// grantedGroups gives back the groups other than the built-in ones that rules let the agent list every resource of, sorted
func grantedGroups(rules []authorizationv1.ResourceRule) []string {
	var out []string
	for _, rule := range rules {
		if len(rule.ResourceNames) > 0 || !slices.Contains(rule.Resources, "*") || !(slices.Contains(rule.Verbs, "list") || slices.Contains(rule.Verbs, "*")) {
			continue
		}
		for _, g := range rule.APIGroups {
			if g != "*" && !slices.Contains(builtinGroups, g) && !slices.Contains(out, g) {
				out = append(out, g)
			}
		}
	}
	slices.Sort(out)
	return out
}

// maxUnreadNamed is the most groups the finding's message names, the rest are counted, so it stays well inside a finding's size
const maxUnreadNamed = 30

// semver is a release's version, the chart's version is the same without the v; a dev build like v0.5.0-3-gabc names no chart
var semver = regexp.MustCompile(`^v?([0-9]+\.[0-9]+\.[0-9]+(-(alpha|beta|rc)\.[0-9]+)?)$`)

// unreadFinding takes the snapshot and the groups the last check found, and adds the findings naming every group the agent can't read
// with them it counts the types the capture was refused everywhere (the LIST_FAILED ones), so a type the check missed is still named
// a group an aggregated API serves is opt-in, so it gets its own UNREAD_AGGREGATED_GROUP finding, optional, and the rest one UNREAD_GROUPS finding to fix
func (a *Agent) unreadFinding(s *snapshotv1alpha1.Snapshot, checked []UnreadGroup, granted []string) {
	byGroup := map[string][]string{}
	for _, g := range checked {
		byGroup[g.Group] = append(byGroup[g.Group], g.Kinds...)
	}
	for _, u := range s.GetScope().GetUnread() {
		if u.GetReason() != snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN || u.GetNamespace() != "" || u.GetKind() == snapshot.UnreadAllKinds {
			continue
		}
		// a group whose discovery was refused has no kind, and is named alone
		if _, ok := byGroup[u.GetGroup()]; !ok {
			byGroup[u.GetGroup()] = nil
		}
		if u.GetKind() != "" {
			byGroup[u.GetGroup()] = append(byGroup[u.GetGroup()], u.GetKind())
		}
	}
	// Secrets and the groups never read are expected, even when a capture records them
	delete(byGroup, "")
	for _, g := range append(slices.Clone(neverRead), computedGroups...) {
		delete(byGroup, g)
	}
	crds, aggregated := crdGroups(s), aggregatedGroups(s)
	var fix, optional []UnreadGroup
	for _, g := range unreadGroups(byGroup) {
		if aggregated[g.Group] != "" && !crds[g.Group] {
			optional = append(optional, g)
		} else {
			fix = append(fix, g)
		}
	}
	if len(fix) > 0 {
		a.unreadGroupsFinding(s, fix, granted, crds)
	}
	for _, g := range optional {
		a.aggregatedFinding(s, g, aggregated[g.Group], granted, crds)
	}
}

// unreadGroupsFinding adds the UNREAD_GROUPS finding, a warning naming the groups that aren't aggregated APIs and the command that grants them
// a group that has a CRD in the snapshot gets the plain helm upgrade, which grants every CRD's group; any other group needs rbac.extraApiGroups
func (a *Agent) unreadGroupsFinding(s *snapshotv1alpha1.Snapshot, groups []UnreadGroup, granted []string, crds map[string]bool) {
	var names, kinds, extra, all []string
	for i, g := range groups {
		all = append(all, g.Group)
		if !crds[g.Group] {
			extra = append(extra, g.Group)
		}
		kinds = append(kinds, g.Kinds...)
		if i < maxUnreadNamed {
			n := g.Group
			if len(g.Kinds) > 0 {
				n += " (" + strings.Join(g.Kinds, ", ") + ")"
			}
			names = append(names, n)
		}
	}
	if len(groups) > maxUnreadNamed {
		names = append(names, fmt.Sprintf("and %d more", len(groups)-maxUnreadNamed))
	}
	slices.Sort(kinds)
	n := len(groups)
	msg := fmt.Sprintf("the agent can't read %d API %s, so %s objects aren't in this snapshot: %s. To read %s, run %s. %s",
		n, text.Word(n, "group", "groups"), text.Word(n, "its", "their"), strings.Join(names, ", "), text.Word(n, "it", "them"),
		a.upgradeCommand(extra, granted, crds), valuesLine(all))
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING,
		Code:     snapshot.UnreadGroups,
		Message:  msg,
		Count:    int32(len(groups)), // #nosec G115 -- bounded by the cluster's groups
		Kinds:    slices.Compact(kinds),
		Names:    all,
	})
}

// aggregatedFinding adds an UNREAD_AGGREGATED_GROUP finding for one group an aggregated API serves, a note, since reading it is opt-in:
// an aggregated API is another server behind the API server, and it can serve subresources like a VM's console, which granting its group would reach
func (a *Agent) aggregatedFinding(s *snapshotv1alpha1.Snapshot, g UnreadGroup, service string, granted []string, crds map[string]bool) {
	what := g.Group
	if len(g.Kinds) > 0 {
		what += " (" + strings.Join(g.Kinds, ", ") + ")"
	}
	msg := fmt.Sprintf("optional: %s is an aggregated API, served by %s rather than the API server itself, so the agent doesn't read it unless you opt in. "+
		"Aggregated APIs can serve subresources that reach into workloads, like a VM's console, and granting the group grants those too. "+
		"To opt in, run %s. %s",
		what, service, a.upgradeCommand([]string{g.Group}, granted, crds), valuesLine([]string{g.Group}))
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_INFO,
		Code:     snapshot.UnreadAggregatedGroup,
		Message:  msg,
		Count:    1,
		Kinds:    g.Kinds,
		Names:    []string{g.Group},
	})
}

// valuesLine is the rbac.extraApiGroups line for a chart rendered without a cluster, as under Argo CD
func valuesLine(groups []string) string {
	return fmt.Sprintf("With Argo CD or helm template, add %s to your values beside the groups listed there now: rbac.extraApiGroups: [%s]",
		text.Word(len(groups), "it", "them"), strings.Join(groups, ", "))
}

// upgradeCommand gives back the helm upgrade that grants the groups in extra, which aren't CRD groups, and every CRD's group
// helm upgrade looks every CRD's group up again, so CRD groups need nothing more; any other group goes in rbac.extraApiGroups,
// with the groups other than CRD ones the ClusterRole grants now, since a list set with --reuse-values replaces the one there
func (a *Agent) upgradeCommand(extra, granted []string, crds map[string]bool) string {
	release, ns := "<release>", "<namespace>"
	if a.SelfCheck != nil && a.SelfCheck.ServiceAccount != "" && a.SelfCheck.Namespace != "" {
		// the chart names the agent's ServiceAccount after the release
		release, ns = a.SelfCheck.ServiceAccount, a.SelfCheck.Namespace
	}
	chart := "<chart>"
	if m := semver.FindStringSubmatch(a.Version); m != nil {
		chart = "oci://ghcr.io/setdrift/charts/setdrift-agent --version " + m[1]
	}
	cmd := fmt.Sprintf("helm upgrade %s %s -n %s --reuse-values", release, chart, ns)
	if len(extra) == 0 {
		return cmd
	}
	keep := slices.Clone(extra)
	for _, g := range granted {
		if !crds[g] && !slices.Contains(keep, g) && !slices.Contains(neverRead, g) {
			keep = append(keep, g)
		}
	}
	slices.Sort(keep)
	return cmd + fmt.Sprintf(" --set-json 'rbac.extraApiGroups=[\"%s\"]'", strings.Join(keep, `","`))
}

// aggregatedGroups gives back each group an APIService in the snapshot hands to a service, an aggregated API, with the service as namespace/name
// an APIService without a service is the API server's own, a built-in group or a CRD's
func aggregatedGroups(s *snapshotv1alpha1.Snapshot) map[string]string {
	out := map[string]string{}
	for _, r := range s.GetResources() {
		if r.GetKind() != "APIService" || !strings.HasPrefix(r.GetApiVersion(), "apiregistration.k8s.io/") {
			continue
		}
		var svc struct {
			Spec struct {
				Group   string `json:"group"`
				Service *struct {
					Namespace string `json:"namespace"`
					Name      string `json:"name"`
				} `json:"service"`
			} `json:"spec"`
		}
		if json.Unmarshal([]byte(r.GetManifestJson()), &svc) == nil && svc.Spec.Service != nil && svc.Spec.Group != "" {
			out[svc.Spec.Group] = "the Service " + svc.Spec.Service.Namespace + "/" + svc.Spec.Service.Name
		}
	}
	return out
}

// crdGroups gives back the group of each CustomResourceDefinition the snapshot holds
func crdGroups(s *snapshotv1alpha1.Snapshot) map[string]bool {
	out := map[string]bool{}
	for _, r := range s.GetResources() {
		if r.GetKind() != "CustomResourceDefinition" || !strings.HasPrefix(r.GetApiVersion(), "apiextensions.k8s.io/") {
			continue
		}
		var crd struct {
			Spec struct {
				Group string `json:"group"`
			} `json:"spec"`
		}
		if json.Unmarshal([]byte(r.GetManifestJson()), &crd) == nil && crd.Spec.Group != "" {
			out[crd.Spec.Group] = true
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
