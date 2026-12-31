// Package rolesync keeps the agent's ClusterRole for custom resources in step with the cluster's CRDs, inside the admission policy that bounds it
// the chart runs it, setdrift-agent sync-roles, as a hook Job on install, upgrade and rollback, then as an hourly CronJob, and the agent checks the same policy before every snapshot
package rolesync

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// NeverRead are the groups no role of the agent may grant, the same as the collector's (collect.NeverReadGroup)
// aks.clusterconfig.azure.com and clusterconfig.azure.com hold the protected settings and Git credentials Azure sends AKS and Arc clusters,
// and tap.linkerd.io streams live traffic, which isn't configuration
var NeverRead = []string{"aks.clusterconfig.azure.com", "clusterconfig.azure.com", "tap.linkerd.io"}

// NeverReadV061 is the v0.6.1 chart's never-read list, the one group it left out of its wildcard rule, so the policy holds that rule to it
// a rollback or downgrade to v0.6.1 updates the chart's role before Helm deletes this policy, and its rule names any CRD group in clusterconfig.azure.com or tap.linkerd.io
var NeverReadV061 = []string{"aks.clusterconfig.azure.com"}

// RollbackStep is how to roll back to v0.6.1 a release that read an aggregated API's group with rbac.extraApiGroups, whose wildcard rule the policy refuses;
// helm rollback replays that release's values, so the step is an upgrade to v0.6.1 without the group, which also removes the policy, then one that adds it back
const RollbackStep = "to roll back to v0.6.1 with an aggregated API group in rbac.extraApiGroups, first run helm upgrade to v0.6.1 with that group taken out of rbac.extraApiGroups, " +
	"then add it back with another helm upgrade once the policy is gone; if this was that second upgrade, the policy went only seconds ago, so run it again in a few seconds"

// GroupsV061 are the built-in groups the v0.6.1 chart grants every resource of, the only built-in groups the wildcard rule may hold;
// any other group there has a dot and no APIService that hands it to a Service, so a wildcard never reaches an aggregated API's subresources, like a VM's console
var GroupsV061 = []string{"admissionregistration.k8s.io", "apiextensions.k8s.io", "apiregistration.k8s.io", "apps", "autoscaling", "batch",
	"certificates.k8s.io", "discovery.k8s.io", "flowcontrol.apiserver.k8s.io", "internal.apiserver.k8s.io", "networking.k8s.io", "node.k8s.io", "policy",
	"rbac.authorization.k8s.io", "resource.k8s.io", "scheduling.k8s.io", "storage.k8s.io", "storagemigration.k8s.io"}

// BuiltinGroups are the API groups the API server serves itself, and the metrics groups computed live, which only the chart's own role reads, by name;
// a CRD or an APIService can claim one, like a CRD in storage.k8s.io, so the syncer's role never holds one, and no CRD's group lacks a dot, so neither does one of those
var BuiltinGroups = []string{"admissionregistration.k8s.io", "apiextensions.k8s.io", "apiregistration.k8s.io", "apps", "authentication.k8s.io", "authorization.k8s.io",
	"autoscaling", "batch", "certificates.k8s.io", "coordination.k8s.io", "custom.metrics.k8s.io", "discovery.k8s.io", "events.k8s.io", "extensions",
	"external.metrics.k8s.io", "flowcontrol.apiserver.k8s.io", "internal.apiserver.k8s.io", "metrics.k8s.io", "networking.k8s.io", "node.k8s.io", "policy",
	"rbac.authorization.k8s.io", "resource.k8s.io", "scheduling.k8s.io", "storage.k8s.io", "storagemigration.k8s.io"}

// Builtin tells if g, in any case and with or without a trailing dot, is a group the API server serves itself, or has no dot, as no CRD's group does
func Builtin(g string) bool {
	lower := strings.TrimSuffix(strings.ToLower(g), ".")
	return slices.Contains(BuiltinGroups, lower) || !strings.Contains(lower, ".")
}

// CoreResources are the core group's resources the chart's role reads, named one by one, its first rule in every chart since Secrets left it
var CoreResources = []string{"configmaps", "endpoints", "limitranges", "namespaces", "nodes", "persistentvolumeclaims",
	"persistentvolumes", "pods", "podtemplates", "replicationcontrollers", "resourcequotas", "serviceaccounts", "services"}

// FieldManager is the field manager the syncer applies the role under, so Helm, Argo CD and the syncer never own the same fields
const FieldManager = "setdrift-role-syncer"

// Names are the names of one release's objects, all taken from the release's name, as the chart names them
type Names struct {
	// the release's name, which the agent's ServiceAccount and ClusterRole take
	Release string
	// the release's namespace
	Namespace string
}

// AgentRole is the ClusterRole the chart renders, the core resources and the built-in groups
func (n Names) AgentRole() string { return n.Release }

// CRDRole is the ClusterRole the syncer owns, one rule per CRD group, the chart binds it but never renders it
func (n Names) CRDRole() string { return n.Release + "-crds" }

// Syncer is the syncer's ServiceAccount, its ClusterRole, their binding and its NetworkPolicy
func (n Names) Syncer() string { return n.Release + "-roles" }

// runBaseMax is the longest release name the syncer's CronJob and Jobs take whole: Kubernetes keeps a CronJob's name to 52 characters,
// so the names of the Jobs it makes, with their 11-character suffix, fit in 63, and -roles-remove is the longest Job suffix the chart adds
const runBaseMax = 46

// runBase is what the syncer's CronJob and Jobs are named from: the release's name, or for a longer one its first 37 characters and the first 8 hex digits
// of its SHA-256, so two long release names that start the same still get names of their own; the chart's setdrift-agent.runBase works it out the same
func (n Names) runBase() string {
	if len(n.Release) <= runBaseMax {
		return n.Release
	}
	sum := sha256.Sum256([]byte(n.Release))
	return strings.TrimSuffix(n.Release[:runBaseMax-9], "-") + "-" + hex.EncodeToString(sum[:])[:8]
}

// CronJob is the syncer's CronJob, which runs it hourly
func (n Names) CronJob() string { return n.runBase() + "-roles" }

// ManualJob is the name of a run of the CronJob made by hand, as the syncer's and agent's messages say how
func (n Names) ManualJob() string { return n.runBase() + "-roles-manual" }

// Policy is the ValidatingAdmissionPolicy and its binding that bound both roles
func (n Names) Policy() string { return n.Release + "-rbac" }

// AgentUser is the user name the agent's ServiceAccount authenticates as
func (n Names) AgentUser() string { return "system:serviceaccount:" + n.Namespace + ":" + n.Release }

// SyncerUser is the user name the syncer's ServiceAccount authenticates as
func (n Names) SyncerUser() string { return "system:serviceaccount:" + n.Namespace + ":" + n.Syncer() }

// NamespaceGroup is the group every ServiceAccount in the release's namespace is in
func (n Names) NamespaceGroup() string { return "system:serviceaccounts:" + n.Namespace }

// Validate refuses names Kubernetes wouldn't take, which also keeps them out of a quoted CEL string,
// and a release name ending in -roles or -crds, whose own names could then be another release's syncer or role, like acme-crds-crds beside acme-crds
// a Helm release name is at most 53 characters, so each name with its suffix fits in 63, the longest being <release>-crds and <release>-rbac at 58;
// the CronJob and the chart's Jobs, which a 53-character name would take past their limits, are named from runBase instead
func (n Names) Validate() error {
	if len(validation.IsDNS1123Label(n.Namespace)) > 0 {
		return fmt.Errorf("namespace %q isn't a Kubernetes namespace name", n.Namespace)
	}
	if len(n.Release) > 53 || len(validation.IsDNS1123Label(n.Release)) > 0 {
		return fmt.Errorf("release %q isn't a Helm release name", n.Release)
	}
	if strings.HasSuffix(n.Release, "-roles") || strings.HasSuffix(n.Release, "-crds") {
		return fmt.Errorf("release %q ends in -roles or -crds, the suffixes of the role syncer's names, so another release's names could be its own", n.Release)
	}
	return nil
}

// cel quotes a name as a CEL string, the names are DNS labels or the chart's template actions, neither holds a quote
func cel(s string) string { return "'" + s + "'" }

// celList quotes names as a CEL list
func celList(items ...string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = cel(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// subjectIs gives back the CEL that tells if subject s is the ServiceAccount sa in the release's namespace, by any of the three ways a binding can name it
// a RoleBinding's ServiceAccount without a namespace, or with an empty one, takes the binding's own, so in the release's namespace that's sa too
func subjectIs(n Names, sa string) string {
	return fmt.Sprintf("(s.kind == 'ServiceAccount' && s.name == %s && ((has(s.namespace) && s.namespace == %s) || "+
		"((!has(s.namespace) || s.namespace == '') && request.resource.resource == 'rolebindings' && request.namespace == %s))) || "+
		"(s.kind == 'User' && s.name == %s) || (s.kind == 'Group' && s.name == %s)",
		cel(sa), cel(n.Namespace), cel(n.Namespace), cel("system:serviceaccount:"+n.Namespace+":"+sa), cel(n.NamespaceGroup()))
}

// syncerRule gives back the CEL that tells if rule r is one of the five rules the chart gives the syncer's own ClusterRole, exactly
func syncerRule(n Names) string {
	exact := func(groups, resources, names, verbs []string) string {
		names_ := "(!has(r.resourceNames) || size(r.resourceNames) == 0)"
		if len(names) > 0 {
			names_ = "(has(r.resourceNames) && r.resourceNames == " + celList(names...) + ")"
		}
		return fmt.Sprintf("(r.apiGroups == %s && r.resources == %s && %s && r.verbs == %s)", celList(groups...), celList(resources...), names_, celList(verbs...))
	}
	return "(!has(r.nonResourceURLs) || size(r.nonResourceURLs) == 0) && has(r.apiGroups) && has(r.resources) && has(r.verbs) && (" + strings.Join([]string{
		exact([]string{"apiextensions.k8s.io"}, []string{"customresourcedefinitions"}, nil, []string{"get", "list"}),
		exact([]string{"apiregistration.k8s.io"}, []string{"apiservices"}, nil, []string{"get", "list"}),
		exact([]string{"admissionregistration.k8s.io"}, []string{"validatingadmissionpolicies", "validatingadmissionpolicybindings"}, []string{n.Policy()}, []string{"get"}),
		exact([]string{"rbac.authorization.k8s.io"}, []string{"clusterroles"}, []string{n.CRDRole()}, []string{"get", "create", "update", "patch", "escalate", "delete"}),
		exact([]string{"rbac.authorization.k8s.io"}, []string{"clusterrolebindings"}, []string{n.CRDRole()}, []string{"get"}),
	}, " || ") + ")"
}

// SyncerRules are the syncer's own ClusterRole's rules, as the chart renders them and the policy pins them
func SyncerRules(n Names) []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, Verbs: []string{"get", "list"}},
		{APIGroups: []string{"apiregistration.k8s.io"}, Resources: []string{"apiservices"}, Verbs: []string{"get", "list"}},
		{APIGroups: []string{"admissionregistration.k8s.io"}, Resources: []string{"validatingadmissionpolicies", "validatingadmissionpolicybindings"},
			ResourceNames: []string{n.Policy()}, Verbs: []string{"get"}},
		{APIGroups: []string{"rbac.authorization.k8s.io"}, Resources: []string{"clusterroles"}, ResourceNames: []string{n.CRDRole()},
			Verbs: []string{"get", "create", "update", "patch", "escalate", "delete"}},
		{APIGroups: []string{"rbac.authorization.k8s.io"}, Resources: []string{"clusterrolebindings"}, ResourceNames: []string{n.CRDRole()}, Verbs: []string{"get"}},
	}
}

// Policy gives back the admission policy that bounds the agent's two ClusterRoles, the bindings that name the agent or the syncer, and what the syncer writes
// matchConditions keep it to the chart's roles and bindings, the syncer's requests, and bindings in any namespace that name the agent or the syncer,
// by ServiceAccount, user name, or system:serviceaccounts:<namespace>, the group of every ServiceAccount in the release's namespace;
// so the release needs a namespace of its own, as the chart enforces, or bindings to that group for other workloads there would be refused too
// every default the API server would add is set, so the policy the server gives back is the one built here, field for field
func Policy(n Names) *admissionregistrationv1.ValidatingAdmissionPolicy {
	fail := admissionregistrationv1.Fail
	equivalent := admissionregistrationv1.Equivalent
	all := admissionregistrationv1.AllScopes
	role, crds, syncer := n.AgentRole(), n.CRDRole(), n.Syncer()
	// each group is lowercased once and matched against literal lists, the names with and without a trailing dot and the suffixes of a subdomain,
	// so a role of thousands of groups stays inside the API server's CEL cost limit, see TestCELCost
	neverNames, neverSuffixes, builtinNames := celList(withDots(NeverRead)...), celList(suffixes(NeverRead)...), celList(withDots(BuiltinGroups)...)
	oldNames, oldSuffixes := celList(withDots(NeverReadV061)...), celList(suffixes(NeverReadV061)...)
	resource := "request.resource.resource"
	return &admissionregistrationv1.ValidatingAdmissionPolicy{
		TypeMeta:   metav1.TypeMeta{APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingAdmissionPolicy"},
		ObjectMeta: metav1.ObjectMeta{Name: n.Policy()},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{
			FailurePolicy: &fail,
			// each APIService is a parameter, so the policy knows the groups aggregated APIs serve, see the aggregated variable
			ParamKind: &admissionregistrationv1.ParamKind{APIVersion: "apiregistration.k8s.io/v1", Kind: "APIService"},
			MatchConstraints: &admissionregistrationv1.MatchResources{
				NamespaceSelector: &metav1.LabelSelector{},
				ObjectSelector:    &metav1.LabelSelector{},
				MatchPolicy:       &equivalent,
				ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{RuleWithOperations: admissionregistrationv1.RuleWithOperations{
					Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update},
					Rule: admissionregistrationv1.Rule{APIGroups: []string{"rbac.authorization.k8s.io"}, APIVersions: []string{"*"},
						Resources: []string{"clusterroles", "clusterrolebindings", "roles", "rolebindings"}, Scope: &all},
				}}},
			},
			MatchConditions: []admissionregistrationv1.MatchCondition{{
				Name: "setdrift-agent",
				Expression: fmt.Sprintf("request.userInfo.username == %s || "+
					"(%s == 'clusterroles' && object.metadata.name in %s) || "+
					"(%s == 'clusterrolebindings' && object.metadata.name in %s) || "+
					"(%s in ['clusterrolebindings', 'rolebindings'] && has(object.subjects) && object.subjects.exists(s, %s || %s))",
					cel(n.SyncerUser()), resource, celList(role, crds, syncer), resource, celList(role, crds, syncer),
					resource, subjectIs(n, role), subjectIs(n, syncer)),
			}},
			Variables: []admissionregistrationv1.Variable{
				{Name: "role", Expression: fmt.Sprintf("%s == 'clusterroles' ? object.metadata.name : ''", resource)},
				{Name: "binding", Expression: fmt.Sprintf("%s == 'clusterrolebindings' ? object.metadata.name : ''", resource)},
				{Name: "agent", Expression: fmt.Sprintf("%s in ['clusterrolebindings', 'rolebindings'] && has(object.subjects) ? object.subjects.filter(s, %s) : []",
					resource, subjectIs(n, role))},
				{Name: "syncer", Expression: fmt.Sprintf("%s in ['clusterrolebindings', 'rolebindings'] && has(object.subjects) ? object.subjects.filter(s, %s) : []",
					resource, subjectIs(n, syncer))},
				// the chart's three bindings, each to its own ClusterRole and one ServiceAccount
				{Name: "chartBinding", Expression: fmt.Sprintf("variables.binding != '' && object.roleRef.kind == 'ClusterRole' && "+
					"((variables.binding == %s && object.roleRef.name == %s) || (variables.binding == %s && object.roleRef.name == %s) || "+
					"(variables.binding == %s && object.roleRef.name == %s)) && "+
					"has(object.subjects) && size(object.subjects) == 1 && object.subjects[0].kind == 'ServiceAccount' && "+
					"has(object.subjects[0].namespace) && object.subjects[0].namespace == %s && "+
					"object.subjects[0].name == (variables.binding == %s ? %s : %s)",
					cel(role), cel(role), cel(crds), cel(crds), cel(syncer), cel(syncer), cel(n.Namespace), cel(syncer), cel(syncer), cel(role))},
				// the one shape in which the chart's role may grant every resource of a group, the role of the charts before the syncer, so a rollback to one goes through
				// with the policy still there (this chart's role names every resource, rbac.syncRoles=false's too): its first rule is exactly the chart's core rule,
				// and its second grants every resource of its groups, with no names; no other rule, in that role or any other, may hold a wildcard resource,
				// since it also reaches subresources, like a get of virtualmachineinstances/console
				{Name: "wildcardOK", Expression: fmt.Sprintf("variables.role == %s && has(object.rules) && type(object.rules) != null_type && size(object.rules) >= 2 && "+
					"has(object.rules[0].apiGroups) && object.rules[0].apiGroups == [''] && has(object.rules[0].resources) && object.rules[0].resources == %s && "+
					"has(object.rules[0].verbs) && object.rules[0].verbs == ['get', 'list', 'watch'] && "+
					"(!has(object.rules[0].resourceNames) || size(object.rules[0].resourceNames) == 0) && "+
					"has(object.rules[1].resources) && object.rules[1].resources == ['*'] && "+
					"(!has(object.rules[1].resourceNames) || size(object.rules[1].resourceNames) == 0)", cel(role), celList(CoreResources...))},
				// every rule of a role is a read of named resources: get, list and watch only, no URL, no wildcard group or resource, no subresource,
				// no resource named secrets in any group or case, and none of the groups the agent never reads, nor a subdomain or trailing-dot spelling of one
				// the core group is allowed in the chart's role, which names its resources one by one, and never in the syncer's
				// a wildcard resource only in the shape wildcardOK allows, its second rule, and never with the core group
				// a role with no rules, as the syncer writes when there's no CRD, holds rules null, and anything else null fails the policy closed
				{Name: "rulesOK", Expression: fmt.Sprintf("!has(object.rules) || type(object.rules) == null_type || object.rules.all(r, "+
					"(!has(r.nonResourceURLs) || size(r.nonResourceURLs) == 0) && "+
					"has(r.verbs) && r.verbs.all(v, v in ['get', 'list', 'watch']) && "+
					"has(r.apiGroups) && size(r.apiGroups) > 0 && r.apiGroups.map(g, g.lowerAscii()).all(g, g != '*' && (g != '' || variables.role == %s) && "+
					"(variables.wildcardOK && r == object.rules[1] ? !(g in %s) && !%s.exists(x, g.endsWith(x)) : !(g in %s) && !%s.exists(x, g.endsWith(x))) && "+
					"(variables.role != %s || (g.contains('.') && g != '.' && !(g in %s)))) && "+
					"has(r.resources) && size(r.resources) > 0 && r.resources.all(x, (x != '*' || (variables.wildcardOK && r == object.rules[1] && !('' in r.apiGroups))) && "+
					"!x.contains('/') && x.lowerAscii() != 'secrets'))",
					cel(role), oldNames, oldSuffixes, neverNames, neverSuffixes, cel(crds), builtinNames)},
				// the group the APIService this evaluation is for hands to a Service, an aggregated API's, empty for one the API server serves itself or a CRD's;
				// the binding runs the policy once for each APIService in the cluster, and a write must pass every run
				{Name: "aggregated", Expression: "params != null && has(params.spec) && has(params.spec.service) && has(params.spec.group) ? params.spec.group.lowerAscii() : ''"},
				// the wildcard rule holds only the groups v0.6.1's chart gave every resource of: its built-in groups, and groups with a dot that are no other built-in group
				// and that no APIService hands to a Service, a CRD's, so a wildcard never reaches an aggregated API's subresources, like subresources.kubevirt.io's VM console
				{Name: "wildcardGroupsOK", Expression: fmt.Sprintf("!variables.wildcardOK || (has(object.rules[1].apiGroups) && object.rules[1].apiGroups.map(g, g.lowerAscii()).all(g, "+
					"g in %s || (g.contains('.') && g != '.' && !(g in %s) && (variables.aggregated == '' || (g != variables.aggregated && g != variables.aggregated + '.')))))",
					celList(GroupsV061...), builtinNames)},
				// the syncer's role carries only the labels it sets, so no aggregating ClusterRole, like view or edit, picks its rules up by label,
				// no finalizer, so it can't be held from deletion, and no owner but the chart's binding to it, so it goes with the binding when Helm or Argo CD removes it,
				// on uninstall, a rollback to a chart without the syncer, or rbac.syncRoles=false
				{Name: "labelsOK", Expression: fmt.Sprintf("variables.role != %s || ((!has(object.metadata.labels) || "+
					"object.metadata.labels.all(k, k.startsWith('app.kubernetes.io/'))) && "+
					"(!has(object.metadata.finalizers) || size(object.metadata.finalizers) == 0) && "+
					"(!has(object.metadata.ownerReferences) || size(object.metadata.ownerReferences) == 0 || "+
					"(size(object.metadata.ownerReferences) == 1 && object.metadata.ownerReferences[0].apiVersion == 'rbac.authorization.k8s.io/v1' && "+
					"object.metadata.ownerReferences[0].kind == 'ClusterRoleBinding' && object.metadata.ownerReferences[0].name == %s && "+
					"(!has(object.metadata.ownerReferences[0].controller) || !object.metadata.ownerReferences[0].controller) && "+
					"(!has(object.metadata.ownerReferences[0].blockOwnerDeletion) || !object.metadata.ownerReferences[0].blockOwnerDeletion))))", cel(crds), cel(crds))},
				// the chart's two roles carry only the chart's labels, so no aggregating ClusterRole picks their rules up by label either
				{Name: "chartLabelsOK", Expression: fmt.Sprintf("!(variables.role in %s) || !has(object.metadata.labels) || "+
					"object.metadata.labels.all(k, k.startsWith('app.kubernetes.io/') || k.startsWith('helm.sh/'))", celList(role, syncer))},
				// an update that only takes metadata away, like the finalizer that holds the syncer's role while it's deleted, keeping its rules as they are,
				// so a role written while the policy was missing can still be let go, and deleted, however its rules break the policy
				{Name: "onlyRemoves", Expression: "request.operation == 'UPDATE' && oldObject != null && " +
					"has(object.rules) == has(oldObject.rules) && (!has(object.rules) || object.rules == oldObject.rules) && " +
					"has(object.aggregationRule) == has(oldObject.aggregationRule) && (!has(object.aggregationRule) || object.aggregationRule == oldObject.aggregationRule) && " +
					"(!has(object.metadata.labels) || object.metadata.labels.all(k, has(oldObject.metadata.labels) && k in oldObject.metadata.labels && object.metadata.labels[k] == oldObject.metadata.labels[k])) && " +
					"(!has(object.metadata.finalizers) || object.metadata.finalizers.all(f, has(oldObject.metadata.finalizers) && f in oldObject.metadata.finalizers)) && " +
					"(!has(object.metadata.ownerReferences) || object.metadata.ownerReferences.all(o, has(oldObject.metadata.ownerReferences) && o in oldObject.metadata.ownerReferences))"},
			},
			Validations: []admissionregistrationv1.Validation{
				{
					Expression: fmt.Sprintf("request.userInfo.username != %s || (%s == 'clusterroles' && object.metadata.name == %s)", cel(n.SyncerUser()), resource, cel(crds)),
					Reason:     ptr(metav1.StatusReasonForbidden),
					Message:    fmt.Sprintf("the SetDrift role syncer may write only the ClusterRole %s", crds),
				},
				{
					Expression: fmt.Sprintf("variables.role != %s || (!has(object.aggregationRule) && variables.chartLabelsOK && has(object.rules) && "+
						"type(object.rules) != null_type && object.rules.all(r, %s))", cel(syncer), syncerRule(n)),
					Reason:  ptr(metav1.StatusReasonForbidden),
					Message: fmt.Sprintf("the ClusterRole %s holds exactly the role syncer's rules the chart gives it, without aggregation or labels outside the chart's", syncer),
				},
				{
					Expression: fmt.Sprintf("!(variables.role in %s) || (variables.role == %s && variables.onlyRemoves) || "+
						"(!has(object.aggregationRule) && variables.rulesOK && variables.wildcardGroupsOK && variables.labelsOK && variables.chartLabelsOK)", celList(role, crds), cel(crds)),
					Reason: ptr(metav1.StatusReasonForbidden),
					MessageExpression: fmt.Sprintf("'the ClusterRole ' + variables.role + ' may only get, list and watch named resources, never Secrets, a wildcard, a subresource, "+
						"a URL, %s or the core group outside %s, or a built-in group in %s, a wildcard only on the groups v0.6.1 read and none an aggregated API serves, and may not aggregate other roles; the role of the role syncer carries no labels outside app.kubernetes.io/, no finalizer and no owner but its binding; "+
						"%s'", strings.Join(NeverRead, ", "), role, crds, RollbackStep),
				},
				{
					Expression: "variables.chartBinding || (size(variables.agent) == 0 && size(variables.syncer) == 0 && !(variables.binding in " + celList(role, crds, syncer) + "))",
					Reason:     ptr(metav1.StatusReasonForbidden),
					MessageExpression: fmt.Sprintf("%s + ' ' + object.metadata.name + ' names the SetDrift agent or its role syncer, or takes a chart binding name; "+
						"only the chart bindings %s, %s and %s may, each to its own ClusterRole and ServiceAccount'", resource, role, crds, syncer),
				},
			},
		},
	}
}

// PolicyBinding gives back the binding that puts the policy in force, denying what it refuses, everywhere
func PolicyBinding(n Names) *admissionregistrationv1.ValidatingAdmissionPolicyBinding {
	return &admissionregistrationv1.ValidatingAdmissionPolicyBinding{
		TypeMeta:   metav1.TypeMeta{APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingAdmissionPolicyBinding"},
		ObjectMeta: metav1.ObjectMeta{Name: n.Policy()},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName:        n.Policy(),
			ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny},
			// every APIService, the API server's own among them, so there's always one; none found denies, so a missing parameter fails closed
			ParamRef: &admissionregistrationv1.ParamRef{Selector: &metav1.LabelSelector{}, ParameterNotFoundAction: ptr(admissionregistrationv1.DenyAction)},
		},
	}
}

// ErrPolicy is what CheckPolicy wraps when the policy or its binding is missing or not the one the chart installs
var ErrPolicy = errors.New("the admission policy that bounds the agent's roles isn't in force")

// CheckPolicy takes the policy and binding the cluster holds, nil when missing, and tells if they're the ones Policy and PolicyBinding build
// anything else is refused: a missing object, a changed expression, a binding that warns or audits instead of denying, or one narrowed by a selector or parameters
func CheckPolicy(n Names, p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) error {
	want, wantB := Policy(n), PolicyBinding(n)
	switch {
	case p == nil:
		return fmt.Errorf("%w: the ValidatingAdmissionPolicy %s is missing", ErrPolicy, n.Policy())
	case b == nil:
		return fmt.Errorf("%w: the ValidatingAdmissionPolicyBinding %s is missing", ErrPolicy, n.Policy())
	case p.DeletionTimestamp != nil || b.DeletionTimestamp != nil:
		return fmt.Errorf("%w: the policy %s or its binding is being deleted", ErrPolicy, n.Policy())
	case !equality.Semantic.DeepEqual(p.Spec, want.Spec):
		return fmt.Errorf("%w: the ValidatingAdmissionPolicy %s isn't the one the chart installs", ErrPolicy, n.Policy())
	case b.Spec.PolicyName != wantB.Spec.PolicyName || !slices.Equal(b.Spec.ValidationActions, wantB.Spec.ValidationActions):
		return fmt.Errorf("%w: the binding %s doesn't deny with the policy %s", ErrPolicy, n.Policy(), n.Policy())
	case !equality.Semantic.DeepEqual(b.Spec.ParamRef, wantB.Spec.ParamRef) || !matchesAll(b.Spec.MatchResources):
		return fmt.Errorf("%w: the binding %s is narrowed by parameters or a selector", ErrPolicy, n.Policy())
	}
	return nil
}

// matchesAll tells if a binding's matchResources leaves the policy's own match as it is: none, or the defaults the API server fills in
func matchesAll(m *admissionregistrationv1.MatchResources) bool {
	if m == nil {
		return true
	}
	empty := func(s *metav1.LabelSelector) bool {
		return s == nil || (len(s.MatchLabels) == 0 && len(s.MatchExpressions) == 0)
	}
	return empty(m.NamespaceSelector) && empty(m.ObjectSelector) && len(m.ResourceRules) == 0 && len(m.ExcludeResourceRules) == 0 &&
		(m.MatchPolicy == nil || *m.MatchPolicy == admissionregistrationv1.Equivalent)
}

// withDots gives back each name, then each with a trailing dot, the spelling DNS allows and RBAC matches apart
func withDots(names []string) []string {
	out := slices.Clone(names)
	for _, n := range names {
		out = append(out, n+".")
	}
	return out
}

// suffixes gives back what a subdomain of each name ends with, with and without a trailing dot
func suffixes(names []string) []string {
	out := make([]string, 0, 2*len(names))
	for _, n := range names {
		out = append(out, "."+n, "."+n+".")
	}
	return out
}

// ptr gives back a pointer to v
func ptr[T any](v T) *T { return &v }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
