// finds the API groups the cluster serves that the agent can't list, on start and before every capture, so a group its ClusterRole doesn't name is never missed quietly
// a CRD installed after the chart, a group the chart rendered without a cluster couldn't know, or an aggregated API that isn't a CRD all show here,
// and each snapshot carries them as one UNREAD_GROUPS finding with the helm upgrade command, or the rbac.extraApiGroups line, that grants them,
// apart from the aggregated APIs, which are opt-in, each in its own optional UNREAD_AGGREGATED_GROUP finding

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

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"

	"setdrift.io/setdrift-engine/internal/discover"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// UnreadGroup is an API group the agent can't list, with the kinds it can't
type UnreadGroup = agentprotocol.UnreadGroup

// neverRead are the groups the chart never grants, so the agent not reading them is no gap; the collector skips them too (collect.NeverReadGroup)
// aks.clusterconfig.azure.com and clusterconfig.azure.com hold the protected settings and Git credentials Azure sends AKS and Arc clusters,
// and tap.linkerd.io streams live traffic, which isn't configuration
var neverRead = []string{"aks.clusterconfig.azure.com", "clusterconfig.azure.com", "tap.linkerd.io"}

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
// it reads discovery, as the capture does, then asks one SelfSubjectRulesReview, and a SelfSubjectAccessReview in every namespace for each type
// the rules don't allow, since a webhook authorizer like EKS access policies answers what RBAC's rules can't list
// a rules review in a namespace counts that namespace's RoleBindings too, so when one there names the agent, or that can't be told,
// the types the rules allow are asked about in every namespace as well; the answers are kept until the rules or the agent's ClusterRole change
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
	return unreadGroups(byGroup), grantedGroups(rules), nil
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
		if role, err := c.RBAC.ClusterRoles().Get(ctx, c.ServiceAccount, metav1.GetOptions{}); err == nil {
			key = append(key, role.ResourceVersion...)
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

// the chart's rbac modes, the RBAC_GROUPS it sets: CRD groups looked up at install, the rendered list without a cluster, no custom resources,
// or a ClusterRole you apply yourself, with rbac.create=false
const (
	RBACLookup   = "lookup"
	RBACRendered = "rendered"
	RBACOff      = "off"
	RBACManual   = "manual"
)

// unreadState is what the last self-check found for the findings: the groups it can't read, the groups other than built-in ones its rules grant,
// the groups an aggregated API serves, by the APIServices it read, and whether it could read them
type unreadState struct {
	checked     []UnreadGroup
	granted     []string
	aggregated  map[string]string
	apiServices bool
}

// unreadFinding takes the snapshot and the groups the last check found, and adds the findings naming every group the agent can't read
// with them it counts the types the capture was refused everywhere (the LIST_FAILED ones), so a type the check missed is still named,
// and leaves out the types the capture listed, so a check's kept answer that's out of date names nothing
// a group an aggregated API serves is opt-in, so it gets its own UNREAD_AGGREGATED_GROUP finding, optional, and the rest one UNREAD_GROUPS finding to fix
// a group that may be one, when neither the check nor the snapshot read the APIServices, is held back as optional too, so the fix never grants it
// it gives back the groups the findings name, for the health report
func (a *Agent) unreadFinding(s *snapshotv1alpha1.Snapshot, st unreadState) []UnreadGroup {
	checked, granted := st.checked, st.granted
	listed := listedKinds(s)
	byGroup := map[string][]string{}
	add := func(group, kind string) {
		if listed[schema.GroupKind{Group: group, Kind: kind}] {
			return
		}
		byGroup[group] = append(byGroup[group], kind)
	}
	for _, g := range checked {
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
		// that's the core group too, "", whose types the ClusterRole names one by one and rbac.extraApiGroups can't add to, so Secrets and the rest are left to LIST_FAILED
		if slices.Contains(neverRead, g) || slices.Contains(computedGroups, g) || len(validation.IsDNS1123Subdomain(g)) > 0 {
			delete(byGroup, g)
		}
	}
	crds, aggregated := crdGroups(s), aggregatedGroups(s)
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
		// an aggregated API's group is opt-in even when a CRD has it too, since the APIService takes its version and granting the group grants its subresources
		case aggregated[g.Group] != "":
			optional = append(optional, g)
		case !known && !slices.Contains(builtinGroups, g.Group):
			// it may be an aggregated API, a CRD's group too, which the chart's lookup leaves out when one serves it, so it's held back from the fix
			aggregated[g.Group] = unknownService
			optional = append(optional, g)
		default:
			fix = append(fix, g)
		}
	}
	// the groups the fix needs in rbac.extraApiGroups, every one but the CRD groups a helm upgrade looks up again
	var pending []string
	for _, g := range fix {
		if (a.RBACMode != RBACLookup && a.RBACMode != "") || !crds[g.Group] {
			pending = append(pending, g.Group)
		}
	}
	if len(fix) > 0 {
		a.unreadGroupsFinding(s, fix, a.extraGroups(granted, crds, aggregated, known, pending))
	}
	for _, g := range optional {
		a.aggregatedFinding(s, g, aggregated[g.Group], a.extraGroups(granted, crds, aggregated, known, append(slices.Clone(pending), g.Group)))
	}
	return unreadGroups(byGroup)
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

// extraGroups gives back what rbac.extraApiGroups must hold to grant add: add, and every group the rules grant now that isn't built in,
// since a list set on the command line replaces the one there; with CRD groups looked up at install, a CRD's group comes back by itself and is left out,
// unless an aggregated API serves it, or may when the APIServices weren't read, since the lookup leaves those out
// nil when add is empty, so the command needs no list
func (a *Agent) extraGroups(granted []string, crds map[string]bool, aggregated map[string]string, known bool, add []string) []string {
	if len(add) == 0 {
		return nil
	}
	out := slices.Clone(add)
	for _, g := range granted {
		// a CRD group the lookup grants again is left out, but not one an aggregated API serves, or may, which the lookup leaves out and only this list opts in
		if lookup := a.RBACMode == RBACLookup || a.RBACMode == ""; lookup && crds[g] && known && aggregated[g] == "" {
			continue
		}
		if !slices.Contains(out, g) && !slices.Contains(neverRead, g) && !slices.Contains(builtinGroups, g) && len(validation.IsDNS1123Subdomain(g)) == 0 {
			out = append(out, g)
		}
	}
	slices.Sort(out)
	return out
}

// unreadGroupsFinding adds the UNREAD_GROUPS finding, a warning naming the groups that aren't aggregated APIs and the command that grants them
// names holds every group, uncut, and extra what the command's rbac.extraApiGroups must hold, empty when a helm upgrade alone grants them
func (a *Agent) unreadGroupsFinding(s *snapshotv1alpha1.Snapshot, groups []UnreadGroup, extra []string) {
	var named, kinds, all []string
	for _, g := range groups {
		all = append(all, g.Group)
		kinds = append(kinds, g.Kinds...)
		named = append(named, groupLabel(g))
	}
	slices.Sort(kinds)
	n := len(groups)
	msg := fmt.Sprintf("the agent can't read %d API %s, so %s objects aren't in this snapshot: %s. To read %s, %s %s",
		n, text.Word(n, "group", "groups"), text.Word(n, "its", "their"), capJoin(named, maxNamedText, "more"), text.Word(n, "it", "them"),
		a.fixText(extra, all, "this finding's names"), oneAtATime)
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING,
		Code:     snapshot.UnreadGroups,
		Message:  capText(msg),
		Count:    int32(min(n, math.MaxInt32)), // #nosec G115 -- capped
		Kinds:    slices.Compact(kinds),
		Names:    all,
	})
}

// aggregatedFinding adds an UNREAD_AGGREGATED_GROUP finding for one group an aggregated API serves, a note, since reading it is opt-in:
// an aggregated API is another server behind the API server, and it can serve subresources like a VM's console, which granting its group would reach
// its command grants the groups UNREAD_GROUPS names too, so whichever is run last leaves nothing out
func (a *Agent) aggregatedFinding(s *snapshotv1alpha1.Snapshot, g UnreadGroup, service string, extra []string) {
	what := fmt.Sprintf("%s is an aggregated API, served by %s rather than the API server itself, so the agent doesn't read it", groupLabel(g), service)
	if service == unknownService {
		what = fmt.Sprintf("the agent couldn't read the cluster's APIServices, so it can't tell if %s is an aggregated API, served by another server rather than the API server itself, and doesn't read it", groupLabel(g))
	}
	msg := fmt.Sprintf("optional: %s unless you opt in. "+
		"Aggregated APIs can serve subresources that reach into workloads, like a VM's console, or that return Secret contents, like OpenShift's imagestreams/secrets in image.openshift.io, "+
		"and granting the group grants those too, so opting in can break the agent's no-Secrets boundary. "+
		"To opt in, %s The command also grants any groups the UNREAD_GROUPS finding names. %s",
		what, a.fixText(extra, []string{g.Group}, "this group"), oneAtATime)
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_INFO,
		Code:     snapshot.UnreadAggregatedGroup,
		Message:  capText(msg),
		Count:    1,
		Kinds:    g.Kinds,
		Names:    []string{g.Group},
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

// fixText says how to grant: the helm upgrade with extra as rbac.extraApiGroups, and for a chart rendered without a cluster the values line adding groups
// a command too long to show becomes the values file to edit, which keeps the groups there; which names where the groups are listed in full
func (a *Agent) fixText(extra, groups []string, which string) string {
	if a.RBACMode == RBACManual {
		// the chart made no ClusterRole, so the groups go in the one you apply, added to the list there rather than set as a whole
		rule := fmt.Sprintf("add %s to the apiGroups of the second rule of the agent's ClusterRole, the rule that grants every resource, as deploy/agent/rbac.yaml has it: %s.",
			text.Word(len(groups), "it", "them"), strings.Join(groups, ", "))
		if len(rule) > maxValuesText {
			rule = fmt.Sprintf("add the %d groups in %s to the apiGroups of the second rule of the agent's ClusterRole, the rule that grants every resource, as deploy/agent/rbac.yaml has it.", len(groups), which)
		}
		return "since the chart was installed with rbac.create=false, " + rule
	}
	values := fmt.Sprintf("add %s to rbac.extraApiGroups in your values, beside the groups listed there now: rbac.extraApiGroups: [%s].",
		text.Word(len(groups), "it", "them"), strings.Join(groups, ", "))
	if len(values) > maxValuesText {
		values = fmt.Sprintf("add the %d groups in %s to rbac.extraApiGroups in your values, beside the groups listed there now.", len(groups), which)
	}
	if a.RBACMode == RBACRendered {
		return "since the chart was rendered without a cluster, as under Argo CD, " + values
	}
	keys := ""
	if a.Collector {
		keys = " keys.json holds the cluster's ServiceAccount signing keys, from kubectl get --raw /openid/v1/jwks."
	}
	cmd := a.upgradeCommand(extra)
	if len(cmd) > maxCommandText {
		return fmt.Sprintf("%s Then run %s -f VALUES, with your values file. The list is too long to set on the command line here.%s", values, a.upgradeCommand(nil), keys)
	}
	// an older chart doesn't say how it was installed, so both, and without custom resources a helm upgrade adds only these
	if a.RBACMode == RBACOff || a.RBACMode == "" {
		return fmt.Sprintf("run %s.%s With Argo CD or helm template, %s", cmd, keys, values)
	}
	return fmt.Sprintf("run %s.%s", cmd, keys)
}

// upgradeCommand gives back the helm upgrade that sets rbac.extraApiGroups to extra, or sets nothing when extra is empty, for a helm upgrade that looks CRD groups up again
// --reset-then-reuse-values keeps your values and takes this chart's defaults, as the docs ask of every upgrade; split topology passes the ServiceAccount keys, as every upgrade must
// the release, namespace and chart are capitals to replace when the agent can't tell them
func (a *Agent) upgradeCommand(extra []string) string {
	release, ns := "RELEASE", "NAMESPACE"
	if sc := a.SelfCheck; sc != nil && sc.ServiceAccount != "" && sc.Namespace != "" &&
		len(validation.IsDNS1123Subdomain(sc.ServiceAccount)) == 0 && len(validation.IsDNS1123Label(sc.Namespace)) == 0 {
		// the chart names the agent's ServiceAccount after the release
		release, ns = sc.ServiceAccount, sc.Namespace
	}
	chart := "CHART"
	if m := semver.FindStringSubmatch(a.Version); m != nil {
		chart = "oci://ghcr.io/setdrift/charts/setdrift-agent --version " + m[1]
	}
	cmd := fmt.Sprintf("helm upgrade %s %s -n %s --reset-then-reuse-values", release, chart, ns)
	if len(extra) > 0 {
		// every group passed validation as a DNS subdomain, so its JSON has no quote to end the shell's
		list, _ := json.Marshal(extra)
		cmd += " --set-json 'rbac.extraApiGroups=" + string(list) + "'"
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
