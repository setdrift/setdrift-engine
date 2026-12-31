// finds the API groups the cluster serves that the agent can't list, on start and before every capture, so a group its ClusterRole doesn't name is never missed quietly
// a CRD installed after the chart, a group the chart rendered without a cluster couldn't know, or an aggregated API that isn't a CRD all show here,
// and each snapshot carries them as one UNREAD_GROUPS finding with the helm upgrade command, or the rbac.extraApiResources line, that grants them,
// apart from the aggregated APIs, which are opt-in one resource at a time, each resource in its own optional UNREAD_AGGREGATED_RESOURCE finding

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"

	"setdrift.io/setdrift-engine/internal/discover"
	"setdrift.io/setdrift-engine/internal/rolesync"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// UnreadGroup is an API group the agent can't list, with the kinds it can't
type UnreadGroup = agentprotocol.UnreadGroup

// APIResource is one resource of one API group, as rbac.extraApiResources names it
type APIResource = rolesync.Resource

// neverRead are the groups the chart never grants, so the agent not reading them is no gap; the collector skips them too (collect.NeverReadGroup)
// aks.clusterconfig.azure.com and clusterconfig.azure.com hold the protected settings and Git credentials Azure sends AKS and Arc clusters,
// and tap.linkerd.io streams live traffic, which isn't configuration
var neverRead = []string{"aks.clusterconfig.azure.com", "clusterconfig.azure.com", "tap.linkerd.io"}

// computedGroups are aggregated APIs that compute every answer live from metrics, with nothing to capture
var computedGroups = []string{"metrics.k8s.io", "custom.metrics.k8s.io", "external.metrics.k8s.io"}

// builtinGroups are the groups the chart always grants, the rest it grants are CRD groups or rbac.extraApiResources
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
// it reads discovery, as the capture does, then asks one SelfSubjectRulesReview, and a SelfSubjectAccessReview in every namespace for each type
// the rules don't allow, since a webhook authorizer like EKS access policies answers what RBAC's rules can't list
// a rules review in a namespace counts that namespace's RoleBindings too, so when one there names the agent, or that can't be told,
// the types the rules allow are asked about in every namespace as well; the answers are kept until the rules or the agent's ClusterRole change
// it also gives back the resource name of each kind it can't list, so the fix command can name each one in rbac.extraApiResources
func (c *SelfCheck) Unread(ctx context.Context) ([]UnreadGroup, map[schema.GroupKind]string, error) {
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
	r, err := c.Authorization.SelfSubjectRulesReviews().Create(ctx, &authorizationv1.SelfSubjectRulesReview{
		Spec: authorizationv1.SelfSubjectRulesReviewSpec{Namespace: ns},
	}, metav1.CreateOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("checking which API groups it can read: %w", err)
	}
	rules := r.Status.ResourceRules
	// invoking namespaceGrants to tell if a RoleBinding in ns could be behind some of the rules, its defined below
	local := c.namespaceGrants(ctx, ns)
	key, cached := c.answers(ctx, rules)
	var ask []listable
	byGroup := map[string][]string{}
	plurals := map[schema.GroupKind]string{}
	for _, w := range want {
		p := permission{w.group, w.resource, "", []string{"list"}}
		// a rule limited to names doesn't let the capture list the type
		byRules := slices.ContainsFunc(rules, func(rule authorizationv1.ResourceRule) bool {
			return len(rule.ResourceNames) == 0 && ruleAllows(rule, p, "list")
		})
		if byRules && !local {
			continue
		}
		if allowed, ok := cached[w]; ok {
			if !allowed {
				byGroup[w.group] = append(byGroup[w.group], w.kind)
				plurals[schema.GroupKind{Group: w.group, Kind: w.kind}] = w.resource
			}
			continue
		}
		ask = append(ask, w)
	}
	// asking about each type left in every namespace, as the capture lists them
	type result struct {
		allowed bool
		err     error
	}
	results := make([]result, len(ask))
	parallel(len(ask), func(i int) {
		a, err := c.Authorization.SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
			Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{
				Verb: "list", Group: ask[i].group, Resource: ask[i].resource,
			}},
		}, metav1.CreateOptions{})
		if err != nil {
			results[i] = result{err: fmt.Errorf("checking if it can list %s: %w", schema.GroupResource{Group: ask[i].group, Resource: ask[i].resource}, err)}
			return
		}
		results[i] = result{allowed: a.Status.Allowed}
	})
	for i, res := range results {
		if res.err != nil {
			return nil, nil, res.err
		}
		if !res.allowed {
			byGroup[ask[i].group] = append(byGroup[ask[i].group], ask[i].kind)
			plurals[schema.GroupKind{Group: ask[i].group, Kind: ask[i].kind}] = ask[i].resource
		}
	}
	// keeping the answers for the next check, unless the rules changed in the meantime
	c.mu.Lock()
	if c.cacheKey == key {
		for i, res := range results {
			c.cache[ask[i]] = res.allowed
		}
	}
	c.mu.Unlock()
	return unreadGroups(byGroup), plurals, nil
}

// namespaceGrants tells if a RoleBinding in ns names the agent, so a rules review there could show a grant that holds in ns only, true when that can't be told
func (c *SelfCheck) namespaceGrants(ctx context.Context, ns string) bool {
	if c.RBAC == nil || c.ServiceAccount == "" || c.Namespace == "" {
		return true
	}
	rbs, err := c.RBAC.RoleBindings(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return true
	}
	return slices.ContainsFunc(rbs.Items, func(rb rbacv1.RoleBinding) bool { return slices.ContainsFunc(rb.Subjects, c.names) })
}

// answers gives back the key the access reviews' answers are kept under, and a copy of the answers by type, kept while the rules review and the agent's ClusterRole are the same
// the ClusterRole is named after the ServiceAccount, as the chart names both after the release, and its resourceVersion changes with each helm upgrade
func (c *SelfCheck) answers(ctx context.Context, rules []authorizationv1.ResourceRule) (string, map[listable]bool) {
	key, _ := json.Marshal(rules)
	if c.RBAC != nil && c.ServiceAccount != "" {
		// the role syncer's ClusterRole too, which changes with every CRD group it adds or removes
		for _, name := range []string{c.ServiceAccount, c.ServiceAccount + "-crds"} {
			if role, err := c.RBAC.ClusterRoles().Get(ctx, name, metav1.GetOptions{}); err == nil {
				key = append(append(key, name...), role.ResourceVersion...)
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil || c.cacheKey != string(key) {
		c.cache, c.cacheKey = map[listable]bool{}, string(key)
	}
	return c.cacheKey, maps.Clone(c.cache)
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

// maxFindingText is the longest a finding's message gets, well inside the most the gatekeeper's contract takes in a string, contract.MaxString (8 KiB),
// since a longer one locks the gatekeeper down; lists past their share are cut short with a count
const maxFindingText = 4 << 10

// the shares of maxFindingText: the groups named, each group's kinds within them, the command and the values line, which with the rest of the text
// stay inside it, so capText never cuts a real message
const (
	maxNamedText   = 1000
	maxKindsText   = 200
	maxCommandText = 1200
	maxValuesText  = 1200
)

// semver is a release's version, the chart's version is the same without the v; a dev build like v0.5.0-3-gabc names no chart
var semver = regexp.MustCompile(`^v?([0-9]+\.[0-9]+\.[0-9]+(-(alpha|beta|rc)\.[0-9]+)?)$`)

// the chart's rbac modes, the RBAC_GROUPS it sets: CRD groups the role syncer writes on install, upgrade and hourly, CRD groups looked up at install,
// the rendered list without a cluster, no custom resources, or a ClusterRole you apply yourself, with rbac.create=false
const (
	RBACSync     = "sync"
	RBACLookup   = "lookup"
	RBACRendered = "rendered"
	RBACOff      = "off"
	RBACManual   = "manual"
)

// unreadState is what the last self-check found for the findings: the groups it can't read, the resource name of each kind it can't, from discovery,
// the groups an aggregated API serves, by the APIServices it read, and whether it could read them
type unreadState struct {
	checked     []UnreadGroup
	plurals     map[schema.GroupKind]string
	aggregated  map[string]string
	apiServices bool
	// why the admission policy that bounds the role syncer isn't in force, empty when it is or there's no syncer
	policy string
	// why the role syncer isn't keeping its role, empty when it is or there's no syncer
	syncer string
	// why the tokens and exec admission policies aren't in force, empty when they are; accessOff says the chart turned them off
	access    string
	accessOff bool
}

// unreadFinding takes the snapshot and the groups the last check found, and adds the findings naming every group the agent can't read
// with them it counts the types the capture was refused everywhere (the LIST_FAILED ones), so a type the check missed is still named,
// and leaves out the types the capture listed, so a check's kept answer that's out of date names nothing
// a resource an aggregated API serves is opt-in, one at a time, so each gets its own UNREAD_AGGREGATED_RESOURCE finding, optional, and the rest one UNREAD_GROUPS finding to fix
// a group that may be one, when neither the check nor the snapshot read the APIServices, is held back as optional too, so the fix never grants it
// it gives back the groups the findings name, for the health report
func (a *Agent) unreadFinding(s *snapshotv1alpha1.Snapshot, st unreadState) []UnreadGroup {
	listed := listedKinds(s)
	byGroup := map[string][]string{}
	add := func(group, kind string) {
		if listed[schema.GroupKind{Group: group, Kind: kind}] {
			return
		}
		byGroup[group] = append(byGroup[group], kind)
	}
	for _, g := range st.checked {
		for _, k := range g.Kinds {
			add(g.Group, k)
		}
	}
	for _, u := range s.GetScope().GetUnread() {
		if u.GetReason() != snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN || u.GetNamespace() != "" || u.GetKind() == snapshot.UnreadAllKinds {
			continue
		}
		// a group whose discovery was refused has no kind, and is named alone
		if u.GetKind() == "" {
			if _, ok := byGroup[u.GetGroup()]; !ok {
				byGroup[u.GetGroup()] = nil
			}
			continue
		}
		add(u.GetGroup(), u.GetKind())
	}
	for g := range byGroup {
		// a group the chart never grants, one computed live, or a name no API group can have, which couldn't go in a command;
		// that's the core group too, "", whose types the ClusterRole names one by one and rbac.extraApiResources can't add to, so Secrets and the rest are left to LIST_FAILED
		if slices.Contains(neverRead, g) || slices.Contains(computedGroups, g) || len(validation.IsDNS1123Subdomain(g)) > 0 {
			delete(byGroup, g)
		}
	}
	crds, aggregated := crdGroups(s), aggregatedGroups(s)
	plurals := crdPlurals(s)
	for gk, p := range st.plurals {
		plurals[gk] = p
	}
	// known tells if the APIServices were read, by the check, or by the capture, which listed them or holds one, as every cluster has the built-in groups' own
	known := st.apiServices || listed[schema.GroupKind{Group: "apiregistration.k8s.io", Kind: "APIService"}] ||
		slices.ContainsFunc(s.GetResources(), func(r *snapshotv1alpha1.Resource) bool {
			return r.GetKind() == "APIService" && strings.HasPrefix(r.GetApiVersion(), "apiregistration.k8s.io/")
		})
	for g, svc := range st.aggregated {
		if aggregated[g] == "" {
			aggregated[g] = svc
		}
	}
	var fix, optional []UnreadGroup
	for _, g := range unreadGroups(byGroup) {
		switch {
		// an aggregated API's resources are opt-in even when a CRD has its group too, since the APIService takes its version and can serve resources no CRD defines
		case aggregated[g.Group] != "":
			optional = append(optional, g)
		case !known && !slices.Contains(builtinGroups, g.Group):
			// it may be an aggregated API, a CRD's group too, which the chart's lookup and the role syncer leave out when one serves it, so it's held back from the fix
			aggregated[g.Group] = unknownService
			optional = append(optional, g)
		default:
			fix = append(fix, g)
		}
	}
	// with the role syncer, a CRD its check doesn't pass, an unstructured schema or a field named like a credential, is opt-in by name, as an aggregated API's resource is,
	// so its kinds leave the fix for an UNREAD_CRD_NEEDS_OPTIN finding each, unless rbac.extraApiResources names it already and the next run grants it
	var optIns []crdOptIn
	if a.RBACMode == RBACSync {
		var builtins *rolesync.Builtins
		if a.Builtins != nil {
			builtins = a.Builtins()
		}
		reasons := crdReasons(s, builtins)
		opted := map[APIResource]bool{}
		for _, r := range a.ExtraResources {
			opted[r] = true
		}
		kept := fix[:0]
		for _, g := range fix {
			var kinds []string
			for _, k := range g.Kinds {
				c, ok := reasons[schema.GroupKind{Group: g.Group, Kind: k}]
				if ok && c.reason != "" && !opted[APIResource{Group: g.Group, Resource: c.plural}] && rolesync.RefuseResource(c.plural) == "" {
					optIns = append(optIns, crdOptIn{APIResource{Group: g.Group, Resource: c.plural}, k, c.reason})
					continue
				}
				kinds = append(kinds, k)
			}
			if len(kinds) > 0 || len(g.Kinds) == 0 {
				kept = append(kept, UnreadGroup{Group: g.Group, Kinds: kinds})
			}
		}
		fix = kept
	}
	// the resources the fix needs in rbac.extraApiResources, every one but those of the CRD groups the role syncer or a helm upgrade grants by itself
	var pending []APIResource
	var unnamed, builtin []UnreadGroup
	for _, g := range fix {
		if a.crdsGranted() && crds[g.Group] {
			continue
		}
		// a built-in group's resources are the chart's own role's, by name, which rbac.extraApiResources can't add to, so a newer chart reads one Kubernetes added
		if a.RBACMode != RBACManual && rolesync.Builtin(g.Group) {
			builtin = append(builtin, g)
			continue
		}
		res, missing := resourcesOf(g, plurals)
		pending = append(pending, res...)
		if missing.Group != "" {
			unnamed = append(unnamed, missing)
		}
	}
	if len(fix) > 0 {
		a.unreadGroupsFinding(s, fix, a.extraResources(pending), unnamed, builtin)
	}
	slices.SortFunc(optIns, func(x, y crdOptIn) int { return compareResources(x.resource, y.resource) })
	for i, o := range optIns {
		if i == maxAggregatedFindings {
			break
		}
		a.crdOptInFinding(s, o, a.extraResources(append(slices.Clone(pending), o.resource)))
	}
	n := 0
	for _, g := range optional {
		res, missing := resourcesOf(g, plurals)
		for _, r := range res {
			if n == maxAggregatedFindings {
				break
			}
			n++
			a.aggregatedFinding(s, g.Group, r, kindOf(g, r, plurals), aggregated[g.Group], a.extraResources(append(slices.Clone(pending), r)))
		}
		if missing.Group != "" && n < maxAggregatedFindings {
			n++
			a.aggregatedUnnamedFinding(s, missing, aggregated[g.Group])
		}
	}
	return unreadGroups(byGroup)
}

// crdOptIn is a CRD the role syncer doesn't grant on its own, its resource, kind and why, as rolesync.CheckCRD tells
type crdOptIn struct {
	resource APIResource
	kind     string
	reason   string
}

// crdCheck is what crdReasons gives for one CRD
type crdCheck struct {
	plural, reason string
}

// crdReasons gives back each CRD the snapshot holds, by group and kind, with its plural and why the role syncer doesn't grant it on its own, empty when it does
// the snapshot keeps each CRD's schema whole, its fields' names included, so this is the check the syncer ran on the same definition, with the same built-in types
func crdReasons(s *snapshotv1alpha1.Snapshot, builtins *rolesync.Builtins) map[schema.GroupKind]crdCheck {
	out := map[schema.GroupKind]crdCheck{}
	for _, r := range s.GetResources() {
		if r.GetKind() != "CustomResourceDefinition" || !strings.HasPrefix(r.GetApiVersion(), "apiextensions.k8s.io/") {
			continue
		}
		var crd map[string]any
		if json.Unmarshal([]byte(r.GetManifestJson()), &crd) != nil {
			continue
		}
		spec, _ := crd["spec"].(map[string]any)
		names, _ := spec["names"].(map[string]any)
		group, _ := spec["group"].(string)
		kind, _ := names["kind"].(string)
		plural, _ := names["plural"].(string)
		if kind != "" && plural != "" {
			out[schema.GroupKind{Group: group, Kind: kind}] = crdCheck{plural: plural, reason: rolesync.CheckCRD(crd, builtins)}
		}
	}
	return out
}

// crdOptInFinding adds an UNREAD_CRD_NEEDS_OPTIN finding for one CRD the role syncer doesn't grant on its own, a note, since reading it is opt-in, by name
// its command grants the resources UNREAD_GROUPS names too, so whichever is run last leaves nothing out
func (a *Agent) crdOptInFinding(s *snapshotv1alpha1.Snapshot, o crdOptIn, extra []APIResource) {
	msg := fmt.Sprintf("opt-in: %s in %s (%s) isn't read unless you opt in, since %s. "+
		"The role syncer grants a new CRD on its own only when every served version's schema is structural and names no field like a credential, "+
		"so the objects it reads are ones redaction can judge field by field. To opt in to this resource, %s The command also grants any resources the UNREAD_GROUPS finding names. %s",
		o.resource.Resource, o.resource.Group, o.kind, rolesync.DescribeReason(o.reason), a.fixText(extra, "this resource"), oneAtATime)
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_INFO,
		Code:     snapshot.UnreadCRDNeedsOptIn,
		Message:  capText(msg),
		Count:    1,
		Kinds:    []string{o.kind},
		Names:    []string{o.resource.String()},
	})
}

// optedIn records rbac.extraApiResources in the snapshot's scope when the chart set it, an empty list too, so a command made from the snapshot keeps every opt-in
// only the ones the chart, the syncer and the policy take go in, a group and resource RefuseGroup and RefuseResource pass, lowercase DNS names,
// since the SaaS builds a shell command from them and RBAC_EXTRA_RESOURCES can be edited on the Deployment
func (a *Agent) optedIn(s *snapshotv1alpha1.Snapshot) {
	if !a.ExtraResourcesKnown {
		return
	}
	if s.Scope == nil {
		s.Scope = &snapshotv1alpha1.ReadScope{}
	}
	var rs []APIResource
	for _, r := range a.ExtraResources {
		if rolesync.RefuseGroup(r.Group) == "" && rolesync.RefuseResource(r.Resource) == "" {
			rs = append(rs, r)
		}
	}
	slices.SortFunc(rs, compareResources)
	o := &snapshotv1alpha1.OptedIn{Resources: []*snapshotv1alpha1.APIResource{}}
	for _, r := range slices.Compact(rs) {
		o.Resources = append(o.Resources, &snapshotv1alpha1.APIResource{Group: r.Group, Resource: r.Resource})
	}
	s.Scope.OptedIn = o
}

// maxAggregatedFindings is the most UNREAD_AGGREGATED_RESOURCE findings one snapshot holds, the rest show once these are opted in, the health report names every group
const maxAggregatedFindings = 50

// resourcesOf gives back the resource of each kind of g whose name discovery or a CRD gave, sorted, and g with only the kinds whose name isn't known, empty when there's none
// a group whose discovery was refused has no kinds, so it's all unknown
func resourcesOf(g UnreadGroup, plurals map[schema.GroupKind]string) ([]APIResource, UnreadGroup) {
	var out []APIResource
	missing := UnreadGroup{}
	for _, k := range g.Kinds {
		p := plurals[schema.GroupKind{Group: g.Group, Kind: k}]
		// a name that couldn't go in a command, or that the chart and the policy refuse, is left to be told apart by kubectl api-resources
		if p == "" || rolesync.RefuseResource(p) != "" {
			missing.Group = g.Group
			missing.Kinds = append(missing.Kinds, k)
			continue
		}
		out = append(out, APIResource{Group: g.Group, Resource: p})
	}
	if len(g.Kinds) == 0 {
		missing.Group = g.Group
	}
	slices.SortFunc(out, compareResources)
	return slices.Compact(out), missing
}

// kindOf gives back the kind of g whose resource is r
func kindOf(g UnreadGroup, r APIResource, plurals map[schema.GroupKind]string) string {
	for _, k := range g.Kinds {
		if plurals[schema.GroupKind{Group: g.Group, Kind: k}] == r.Resource {
			return k
		}
	}
	return ""
}

// compareResources orders resources by group, then name
func compareResources(a, b APIResource) int {
	if c := strings.Compare(a.Group, b.Group); c != 0 {
		return c
	}
	return strings.Compare(a.Resource, b.Resource)
}

// the most groups the health report names, and kinds of each, the findings name them all
const (
	maxHealthGroups = 50
	maxHealthKinds  = 20
)

// healthUnread gives back the groups cut to what the health report holds
func healthUnread(groups []UnreadGroup) []UnreadGroup {
	if len(groups) == 0 {
		return nil
	}
	out := make([]UnreadGroup, 0, min(len(groups), maxHealthGroups))
	for _, g := range groups[:min(len(groups), maxHealthGroups)] {
		out = append(out, UnreadGroup{Group: g.Group, Kinds: slices.Clone(g.Kinds[:min(len(g.Kinds), maxHealthKinds)])})
	}
	return out
}

// unknownService stands for the server of a group the agent couldn't tell from an aggregated API, since it couldn't read the APIServices
const unknownService = "unknown"

// listedKinds gives back the kinds the snapshot's capture listed
func listedKinds(s *snapshotv1alpha1.Snapshot) map[schema.GroupKind]bool {
	listed := map[schema.GroupKind]bool{}
	for _, l := range s.GetScope().GetListed() {
		listed[schema.GroupKind{Group: l.GetGroup(), Kind: l.GetKind()}] = true
	}
	return listed
}

// extraResources gives back what rbac.extraApiResources must hold to grant add: add, and every resource the chart opts in now, its RBAC_EXTRA_RESOURCES,
// since a list set on the command line replaces the one there; nil when add is empty, so the command needs no list
func (a *Agent) extraResources(add []APIResource) []APIResource {
	if len(add) == 0 {
		return nil
	}
	out := slices.Clone(add)
	for _, r := range a.ExtraResources {
		// one the chart took passes these too, they only guard the command against an odd value
		if rolesync.RefuseGroup(r.Group) == "" && rolesync.RefuseResource(r.Resource) == "" {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, compareResources)
	return slices.Compact(out)
}

// unreadGroupsFinding adds the UNREAD_GROUPS finding, a warning naming the groups that aren't aggregated APIs and the command that grants them
// extra is what the command's rbac.extraApiResources must hold, empty when the role syncer or a helm upgrade alone grants them,
// and unnamed the kinds whose resource the agent couldn't tell, which kubectl api-resources names
// and builtin the built-in groups' kinds, which only a newer chart names
func (a *Agent) unreadGroupsFinding(s *snapshotv1alpha1.Snapshot, groups []UnreadGroup, extra []APIResource, unnamed, builtin []UnreadGroup) {
	var named, kinds, all []string
	for _, g := range groups {
		all = append(all, g.Group)
		kinds = append(kinds, g.Kinds...)
		named = append(named, groupLabel(g))
	}
	slices.Sort(kinds)
	n := len(groups)
	how := a.fixText(extra, "this finding's names")
	if len(extra) == 0 && len(builtin) > 0 && len(builtin) == len(groups) {
		how = fmt.Sprintf("upgrade to a newer chart, since the chart's own role names the built-in resources it reads, and %s %s new to this Kubernetes.",
			capJoin(labels(builtin), maxNamedText, "more"), text.Word(len(builtin), "is", "are"))
	} else if len(builtin) > 0 {
		how += fmt.Sprintf(" The chart's own role names the built-in resources it reads, so for %s, upgrade to a newer chart.", capJoin(labels(builtin), maxNamedText, "more"))
	}
	if len(unnamed) > 0 {
		how += " " + unnamedText(unnamed)
	}
	msg := fmt.Sprintf("the agent can't read %d API %s, so %s objects aren't in this snapshot: %s. To read %s, %s %s",
		n, text.Word(n, "group", "groups"), text.Word(n, "its", "their"), capJoin(named, maxNamedText, "more"), text.Word(n, "it", "them"),
		how, oneAtATime)
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING,
		Code:     snapshot.UnreadGroups,
		Message:  capText(msg),
		Count:    int32(min(n, math.MaxInt32)), // #nosec G115 -- capped
		Kinds:    slices.Compact(kinds),
		Names:    all,
	})
}

// unnamedText says how to find the resources of the kinds the agent couldn't name, so each can go in rbac.extraApiResources
func unnamedText(groups []UnreadGroup) string {
	var cmds []string
	for _, g := range groups {
		cmds = append(cmds, "kubectl api-resources --api-group="+g.Group+" -o name")
	}
	return fmt.Sprintf("The agent couldn't tell the resource names of %s, so they're not in the command. List them with %s and add each one you want read to rbac.extraApiResources.",
		capJoin(labels(groups), maxNamedText, "more"), capJoin(cmds, maxCommandText/2, "more"))
}

// labels names each group with its kinds
func labels(groups []UnreadGroup) []string {
	out := make([]string, 0, len(groups))
	for _, g := range groups {
		out = append(out, groupLabel(g))
	}
	return out
}

// aggregatedWarning says why an aggregated API is opt-in, one resource at a time
const aggregatedWarning = "Aggregated APIs can serve resources that reach into workloads, like a VM's console, or that return Secret contents, like OpenShift's imagestreams/secrets in image.openshift.io, " +
	"so the agent reads only the resources you name, one at a time, never a whole group or a subresource."

// aggregatedWhat says what serves group, or that the agent couldn't tell
func aggregatedWhat(label, service string) string {
	if service == unknownService {
		return fmt.Sprintf("the agent couldn't read the cluster's APIServices, so it can't tell if %s is served by an aggregated API, another server rather than the API server itself, and doesn't read it", label)
	}
	return fmt.Sprintf("%s is served by an aggregated API, %s rather than the API server itself, so the agent doesn't read it", label, service)
}

// aggregatedFinding adds an UNREAD_AGGREGATED_RESOURCE finding for one resource an aggregated API serves, a note, since reading it is opt-in, one resource at a time
// its command grants the resources UNREAD_GROUPS names too, so whichever is run last leaves nothing out
func (a *Agent) aggregatedFinding(s *snapshotv1alpha1.Snapshot, group string, r APIResource, kind, service string, extra []APIResource) {
	label := r.Resource + " in " + group
	if kind != "" {
		label += " (" + kind + ")"
	}
	msg := fmt.Sprintf("optional: %s unless you opt in. %s To opt in to this resource, %s The command also grants any resources the UNREAD_GROUPS finding names. %s",
		aggregatedWhat(label, service), aggregatedWarning, a.fixText(extra, "this resource"), oneAtATime)
	f := &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_INFO,
		Code:     snapshot.UnreadAggregatedResource,
		Message:  capText(msg),
		Count:    1,
		Names:    []string{r.String()},
	}
	if kind != "" {
		f.Kinds = []string{kind}
	}
	s.Findings = append(s.Findings, f)
}

// aggregatedUnnamedFinding adds an UNREAD_AGGREGATED_RESOURCE finding for the kinds of an aggregated group whose resource the agent couldn't tell, or the whole group
// when its discovery was refused, without a command, since each opt-in needs a resource's name
func (a *Agent) aggregatedUnnamedFinding(s *snapshotv1alpha1.Snapshot, g UnreadGroup, service string) {
	msg := fmt.Sprintf("optional: %s unless you opt in. %s The agent couldn't tell the names of its resources. "+
		"To opt in to one, list them with kubectl api-resources --api-group=%s -o name and add it to rbac.extraApiResources as {group: %s, resource: NAME}.",
		aggregatedWhat(groupLabel(g), service), aggregatedWarning, g.Group, g.Group)
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_INFO,
		Code:     snapshot.UnreadAggregatedResource,
		Message:  capText(msg),
		Count:    int32(max(1, min(len(g.Kinds), math.MaxInt32))), // #nosec G115 -- capped
		Kinds:    g.Kinds,
		Names:    []string{g.Group},
	})
}

// policyFinding adds the RBAC_POLICY_MISSING finding, an error, when the last check found the admission policy that bounds the role syncer missing or changed
// the policy is the only thing that keeps what the syncer writes to reads of named resources, so its absence is the boundary gone, not a gap in what's read
func (a *Agent) policyFinding(s *snapshotv1alpha1.Snapshot, st unreadState) {
	if st.policy == "" {
		return
	}
	release, ns := a.releaseNames()
	msg := fmt.Sprintf("%s. Without it the role syncer, the CronJob %s in %s, writes nothing, so no new CRD is read, "+
		"and the ClusterRole %s-crds it writes is bounded by nothing. Someone who can change admission policies removed or changed it. "+
		"Put it back with a helm upgrade of this release, and check who changed it in the API server's audit log.", st.policy, rolesync.Names{Release: release}.CronJob(), ns, release)
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_ERROR,
		Code:     snapshot.RBACPolicyMissing,
		Message:  capText(msg),
		Count:    1,
		Names:    []string{release + "-rbac"},
	})
}

// accessFinding adds the ACCESS_POLICY_MISSING finding when the last check found the tokens or exec admission policy missing or changed, an error,
// or turned off in the chart, a warning: without them anyone with RBAC in the agent's namespace can get its token, run a pod as it or exec into it
// the kubelet's API (nodes/proxy) and a node's own access are outside both policies either way, see docs/agent/permissions.md
func (a *Agent) accessFinding(s *snapshotv1alpha1.Snapshot, st unreadState) {
	if st.access == "" {
		return
	}
	release, ns := a.releaseNames()
	sev, msg := snapshotv1alpha1.Severity_SEVERITY_ERROR, fmt.Sprintf("%s. Someone who can change admission policies removed or changed it. "+
		"Put it back with a helm upgrade of this release, and check who changed it in the API server's audit log.", st.access)
	if st.accessOff {
		sev, msg = snapshotv1alpha1.Severity_SEVERITY_WARNING, st.access+"."
	}
	msg += fmt.Sprintf(" Without the policies, anyone who can create pods, tokens or exec in %s can act with the agent's credentials. "+
		"Holders of nodes/proxy and node access reach the kubelet whatever the policies say.", ns)
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{
		Severity: sev,
		Code:     snapshot.AccessPolicyMissing,
		Message:  capText(msg),
		Count:    1,
		Names:    AccessPolicyNames(release),
	})
}

// syncerFinding adds the RBAC_SYNC_FAILED finding, an error, when the last check found the syncer's role not only the syncer's,
// being deleted or holding a rule the policy refuses, or the syncer's last run failed twice, so what the agent reads isn't what the cluster's CRDs say
func (a *Agent) syncerFinding(s *snapshotv1alpha1.Snapshot, st unreadState) {
	if st.syncer == "" {
		return
	}
	release, _ := a.releaseNames()
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_ERROR,
		Code:     snapshot.RBACSyncFailed,
		Message:  capText(st.syncer + ". Check for an RBAC_POLICY_MISSING finding too, and who changed the role in the API server's audit log."),
		Count:    1,
		Names:    []string{release + "-crds"},
	})
}

// oneAtATime says how to run more than one of the commands: each sets the whole list from what the agent reads now, so a second from the same snapshot would drop the first's
const oneAtATime = "Each command sets the whole list from what the agent reads now, so run one, then take the next from the following snapshot's findings."

// groupLabel names a group with its kinds, cut short past their share
func groupLabel(g UnreadGroup) string {
	if len(g.Kinds) == 0 {
		return g.Group
	}
	return g.Group + " (" + capJoin(g.Kinds, maxKindsText, "more kinds") + ")"
}

// crdsGranted tells if every CRD's group comes to the agent without rbac.extraApiResources, from the role syncer or the chart's lookup at install, or an older chart's
func (a *Agent) crdsGranted() bool {
	return a.RBACMode == RBACSync || a.RBACMode == RBACLookup || a.RBACMode == ""
}

// yamlResources writes resources as rbac.extraApiResources takes them in a values file
func yamlResources(rs []APIResource) string {
	items := make([]string, 0, len(rs))
	for _, r := range rs {
		items = append(items, "{group: "+r.Group+", resource: "+r.Resource+"}")
	}
	return "[" + strings.Join(items, ", ") + "]"
}

// fixText says how to grant: the helm upgrade with extra as rbac.extraApiResources, and for a chart rendered without a cluster the values line that sets it
// a command too long to show becomes the values file to edit; which names where the resources are listed in full
func (a *Agent) fixText(extra []APIResource, which string) string {
	if a.RBACMode == RBACManual {
		// the chart made no ClusterRole, so the resources go in the one you apply, as rules of their own
		byGroup := map[string][]string{}
		for _, r := range extra {
			byGroup[r.Group] = append(byGroup[r.Group], r.Resource)
		}
		var rules []string
		for _, g := range slices.Sorted(maps.Keys(byGroup)) {
			rules = append(rules, g+": "+strings.Join(byGroup[g], ", "))
		}
		rule := fmt.Sprintf("add a rule to the agent's ClusterRole for each group, naming its resources, with the verbs get, list and watch: %s.", strings.Join(rules, "; "))
		if len(extra) == 0 {
			rule = "add a rule to the agent's ClusterRole for each group, naming its resources, with the verbs get, list and watch."
		} else if len(rule) > maxValuesText {
			rule = fmt.Sprintf("add a rule to the agent's ClusterRole for each group in %s, naming its resources, with the verbs get, list and watch.", which)
		}
		return "since the chart was installed with rbac.create=false, " + rule
	}
	if len(extra) == 0 && a.RBACMode != RBACSync && a.RBACMode != RBACLookup && a.RBACMode != "" {
		return "add their resources to rbac.extraApiResources."
	}
	values := fmt.Sprintf("set rbac.extraApiResources in your values to %s.", yamlResources(extra))
	if len(values) > maxValuesText {
		values = fmt.Sprintf("add the resources of %s to rbac.extraApiResources in your values, one {group, resource} each, beside the ones listed there now.", which)
	}
	if a.RBACMode == RBACRendered {
		return "since the chart was rendered without a cluster, as under Argo CD, " + values
	}
	if a.RBACMode == RBACSync && len(extra) == 0 {
		return a.syncerText()
	}
	keys := ""
	if a.Collector {
		keys = " keys.json holds the cluster's ServiceAccount signing keys, from kubectl get --raw /openid/v1/jwks."
	}
	cmd := a.upgradeCommand(extra)
	if len(cmd) > maxCommandText {
		return fmt.Sprintf("%s Then run %s -f VALUES, with your values file. The list is too long to set on the command line here.%s", values, a.upgradeCommand(nil), keys)
	}
	// with a list it goes in values under Argo CD too
	if len(extra) > 0 {
		return fmt.Sprintf("run %s.%s With Argo CD or helm template, %s", cmd, keys, values)
	}
	return fmt.Sprintf("run %s.%s", cmd, keys)
}

// syncerText says how a CRD gets read with the role syncer: by itself at the syncer's next run, and where to look when it isn't
func (a *Agent) syncerText() string {
	release, ns := a.releaseNames()
	when := "at its next hourly run"
	if a.SyncMinute != nil {
		next := nextSync(a.Now().UTC(), *a.SyncMinute)
		when = fmt.Sprintf("at its next run, at %s UTC, and then at minute %d of each hour", next.Format("15:04"), *a.SyncMinute)
	}
	return fmt.Sprintf("wait for the role syncer, the CronJob %s in %s, which grants a new CRD %s, or at once when the release is upgraded. "+
		"If it stays unread after that, see why with kubectl -n %s get jobs -l app.kubernetes.io/name=setdrift-role-syncer and kubectl -n %s logs on the last one, "+
		"and check for an RBAC_POLICY_MISSING finding, since the syncer writes nothing without its admission policy.", rolesync.Names{Release: release}.CronJob(), ns, when, ns, ns)
}

// nextSync gives back the next time after now at minute past the hour, the role syncer's next run
func nextSync(now time.Time, minute int) time.Time {
	at := now.Truncate(time.Hour).Add(time.Duration(minute) * time.Minute)
	if !at.After(now) {
		at = at.Add(time.Hour)
	}
	return at
}

// releaseNames gives back the release and namespace, taken from the agent's ServiceAccount, which the chart names after the release, or capitals to replace
func (a *Agent) releaseNames() (string, string) {
	if sc := a.SelfCheck; sc != nil && sc.ServiceAccount != "" && sc.Namespace != "" &&
		len(validation.IsDNS1123Subdomain(sc.ServiceAccount)) == 0 && len(validation.IsDNS1123Label(sc.Namespace)) == 0 {
		return sc.ServiceAccount, sc.Namespace
	}
	return "RELEASE", "NAMESPACE"
}

// upgradeCommand gives back the helm upgrade that sets rbac.extraApiResources to extra, or sets nothing when extra is empty, for a helm upgrade that looks CRD groups up again
// --reset-then-reuse-values keeps your values and takes this chart's defaults, as the docs ask of every upgrade; split topology passes the ServiceAccount keys, as every upgrade must
// the release, namespace and chart are capitals to replace when the agent can't tell them
func (a *Agent) upgradeCommand(extra []APIResource) string {
	// invoking releaseNames for the release and namespace, its defined above
	release, ns := a.releaseNames()
	chart := "CHART"
	if m := semver.FindStringSubmatch(a.Version); m != nil {
		chart = "oci://ghcr.io/setdrift/charts/setdrift-agent --version " + m[1]
	}
	cmd := fmt.Sprintf("helm upgrade %s %s -n %s --reset-then-reuse-values", release, chart, ns)
	if len(extra) > 0 {
		// every group and resource passed the policy's checks, a DNS subdomain and label, so its JSON has no quote to end the shell's
		list, _ := json.Marshal(extra)
		cmd += " --set-json 'rbac.extraApiResources=" + string(list) + "'"
	}
	if a.Collector {
		cmd += " --set-file gatekeeper.serviceAccountKeys=keys.json"
	}
	return cmd
}

// capJoin joins items with commas until the next would pass budget, then counts the rest as "and n more"
func capJoin(items []string, budget int, more string) string {
	var b strings.Builder
	for i, it := range items {
		if i > 0 && b.Len()+len(it)+2 > budget {
			return b.String() + fmt.Sprintf(", and %d %s", len(items)-i, more)
		}
		if i > 0 {
			b.WriteString(", ")
		}
		// one item longer than the budget is cut, a group name is at most 253 bytes and a kind 63, so only an odd one is
		if len(it) > budget {
			it = it[:budget] + "..."
		}
		b.WriteString(it)
	}
	return b.String()
}

// capText keeps a message inside maxFindingText, the shares above keep a real one well inside it, this only guards the sum
func capText(msg string) string {
	if len(msg) <= maxFindingText {
		return msg
	}
	return strings.ToValidUTF8(msg[:maxFindingText-3], "") + "..."
}

// aggregatedGroups gives back each group an APIService in the snapshot hands to a service, an aggregated API, with the service as namespace/name
// an APIService without a service is the API server's own, a built-in group or a CRD's
func aggregatedGroups(s *snapshotv1alpha1.Snapshot) map[string]string {
	out := map[string]string{}
	for _, r := range s.GetResources() {
		if r.GetKind() != "APIService" || !strings.HasPrefix(r.GetApiVersion(), "apiregistration.k8s.io/") {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(r.GetManifestJson()), &obj) != nil {
			continue
		}
		if g, svc, ok := apiServiceGroup(obj); ok {
			out[g] = svc
		}
	}
	return out
}

// apiServiceGroup takes an APIService and gives back its group and the Service it hands it to, ok only when it hands it to one, an aggregated API
// the Service is named only when its namespace and name are ones Kubernetes allows
func apiServiceGroup(obj map[string]any) (group, service string, ok bool) {
	group, _, _ = unstructured.NestedString(obj, "spec", "group")
	svc, found, _ := unstructured.NestedMap(obj, "spec", "service")
	if group == "" || !found || svc == nil {
		return "", "", false
	}
	ns, _ := svc["namespace"].(string)
	name, _ := svc["name"].(string)
	if len(validation.IsDNS1123Label(ns)) == 0 && len(validation.IsDNS1123Label(name)) == 0 {
		return group, "the Service " + ns + "/" + name, true
	}
	return group, "a Service", true
}

// apiServicesGVR is the APIServices' resource, which the chart grants the agent with apiregistration.k8s.io
var apiServicesGVR = schema.GroupVersionResource{Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices"}

// Aggregated gives back each group an aggregated API serves, by the cluster's APIServices, with the Service that serves it, and false when they can't be read
func (c *SelfCheck) Aggregated(ctx context.Context) (map[string]string, bool) {
	if c.Dynamic == nil {
		return nil, false
	}
	list, err := c.Dynamic.Resource(apiServicesGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, false
	}
	out := map[string]string{}
	for _, item := range list.Items {
		if g, svc, ok := apiServiceGroup(item.Object); ok {
			out[g] = svc
		}
	}
	return out, true
}

// crdPlurals gives back the resource name of each CustomResourceDefinition's kind the snapshot holds
func crdPlurals(s *snapshotv1alpha1.Snapshot) map[schema.GroupKind]string {
	out := map[schema.GroupKind]string{}
	for _, r := range s.GetResources() {
		if r.GetKind() != "CustomResourceDefinition" || !strings.HasPrefix(r.GetApiVersion(), "apiextensions.k8s.io/") {
			continue
		}
		var crd struct {
			Spec struct {
				Group string `json:"group"`
				Names struct {
					Kind   string `json:"kind"`
					Plural string `json:"plural"`
				} `json:"names"`
			} `json:"spec"`
		}
		if json.Unmarshal([]byte(r.GetManifestJson()), &crd) == nil && crd.Spec.Names.Kind != "" && crd.Spec.Names.Plural != "" {
			out[schema.GroupKind{Group: crd.Spec.Group, Kind: crd.Spec.Names.Kind}] = crd.Spec.Names.Plural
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
