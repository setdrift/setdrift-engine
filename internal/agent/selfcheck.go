// checks the agent's own permissions on start and before every capture, so a binding that lets it read Secrets, or reach them another way, stops it
// the agent needs only reads and no permission on Secrets, so any of the permissions below means its ServiceAccount was given more than its chart grants

package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	authorizationv1client "k8s.io/client-go/kubernetes/typed/authorization/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	rbacv1client "k8s.io/client-go/kubernetes/typed/rbac/v1"

	"setdrift.io/setdrift-engine/internal/discover"
	"setdrift.io/setdrift-engine/internal/rolesync"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// ExcessPermission is one permission the agent holds and never needs
type ExcessPermission = agentprotocol.ExcessPermission

// Permissions is the outcome of a check, sent with the agent's health
type Permissions = agentprotocol.Permissions

// permission is one thing the agent must not be able to do, each verb checked on its own
type permission struct {
	group, resource, subresource string
	verbs                        []string
}

// excessPermissions are what the agent must never hold: Secrets themselves, and each way to reach a Secret without reading it
// a new pod, or a workload whose controller makes one, can mount any Secret in its namespace, and so can a changed one, or a pod given an ephemeral container;
// exec, attach, port-forward and the pod and service proxies reach a running pod's; a token for another ServiceAccount, impersonation, bind and escalate
// become someone who can; nodes/proxy reaches the kubelet
var excessPermissions = []permission{
	{"", "secrets", "", []string{"get", "list", "watch"}},
	{"", "pods", "", []string{"create", "update", "patch"}},
	{"", "pods", "ephemeralcontainers", []string{"update", "patch"}},
	{"", "pods", "exec", []string{"create", "get"}},
	{"", "pods", "attach", []string{"create", "get"}},
	{"", "pods", "portforward", []string{"create", "get"}},
	{"", "pods", "proxy", []string{"create", "get"}},
	{"", "services", "proxy", []string{"create", "get"}},
	{"", "replicationcontrollers", "", workloadVerbs},
	{"apps", "deployments", "", workloadVerbs},
	{"apps", "daemonsets", "", workloadVerbs},
	{"apps", "statefulsets", "", workloadVerbs},
	{"apps", "replicasets", "", workloadVerbs},
	{"batch", "jobs", "", workloadVerbs},
	{"batch", "cronjobs", "", workloadVerbs},
	{"", "serviceaccounts", "token", []string{"create"}},
	{"", "users", "", []string{"impersonate"}},
	{"", "groups", "", []string{"impersonate"}},
	{"", "serviceaccounts", "", []string{"impersonate"}},
	{"rbac.authorization.k8s.io", "clusterroles", "", []string{"bind", "escalate"}},
	{"rbac.authorization.k8s.io", "roles", "", []string{"bind", "escalate"}},
	{"", "nodes", "proxy", []string{"get", "create"}},
}

// workloadVerbs are the verbs on a workload that make or change its pods
var workloadVerbs = []string{"create", "update", "patch"}

// maxNames is the most resource names of one rule asked about one by one, the first allowed is enough
const maxNames = 20

// SelfCheck asks the API server what the agent's own credentials allow
type SelfCheck struct {
	// asks SelfSubjectAccessReviews and SelfSubjectRulesReviews, which every authenticated user may
	Authorization authorizationv1client.AuthorizationV1Interface
	// lists RoleBindings, to find the namespaces where one names the agent
	RBAC rbacv1client.RbacV1Interface
	// lists namespaces, when the RoleBindings can't be listed or the agent's identity isn't known
	Namespaces corev1client.NamespaceInterface
	// the agent's namespace and ServiceAccount, empty outside a pod
	Namespace, ServiceAccount string
	// reads the groups the cluster serves, to find the ones the agent can't read, nil skips that check
	Discovery discover.Interface
	// what the capture leaves out by its settings, which the agent not reading is no gap
	Limits collect.Limits
	// lists the APIServices, to tell an aggregated API's group from the rest, nil leaves that to the snapshot
	Dynamic dynamic.Interface
	// Policy checks the admission policy that bounds the role syncer is in force, nil when the chart has no syncer
	// an error is an RBAC_POLICY_MISSING finding on every snapshot until the policy is back
	Policy func(ctx context.Context) error
	// Syncer checks the role syncer keeps its role, only the syncer's and its runs not failing, nil without the syncer
	Syncer func(ctx context.Context) error
	// Access checks the chart's tokens and exec admission policies are in force, nil outside the chart; ErrAccessPoliciesOff when the chart made none
	// an error is an ACCESS_POLICY_MISSING finding on every snapshot until they're back
	Access func(ctx context.Context) error

	// guards the access reviews' answers kept between checks, by type, and the rules and ClusterRole they hold for
	mu       sync.Mutex
	cache    map[listable]bool
	cacheKey string
}

// selfCheckConcurrency is how many reviews are asked at once, the agent shares the API server with everything else
const selfCheckConcurrency = 8

// Check gives back every excess permission the agent holds, empty when it holds none
// first in every namespace at once, with a SelfSubjectAccessReview per permission and verb,
// then in each namespace a RoleBinding could grant it something in, with a SelfSubjectRulesReview, and a SelfSubjectAccessReview there for each hit to name its binding
func (c *SelfCheck) Check(ctx context.Context) ([]ExcessPermission, error) {
	// invoking reviewAll for each permission and verb in every namespace, its defined below
	found, err := c.reviewAll(ctx, "", allVerbs())
	if err != nil {
		return nil, err
	}
	// invoking namespaces for the namespaces whose RoleBindings could reach the agent, its defined below
	nss, err := c.namespaces(ctx)
	if err != nil {
		return nil, err
	}
	// the permissions held in every namespace show again in each, so theyre left out of the namespace hits
	cluster := map[string]bool{}
	for _, e := range found {
		cluster[key(e)] = true
	}
	type nsHits struct {
		ns   string
		hits []hit
		err  error
	}
	results := make([]nsHits, len(nss))
	perNs := make([][]granted, len(nss))
	parallel(len(nss), func(i int) {
		hits, w, err := c.rules(ctx, nss[i])
		results[i] = nsHits{ns: nss[i], hits: hits, err: err}
		perNs[i] = w
	})
	for i, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		var todo []hit
		for _, h := range r.hits {
			if !cluster[key(ExcessPermission{Group: h.group, Resource: resourceName(h.permission), Verb: h.verbs[0]})] {
				todo = append(todo, h)
			}
		}
		// asking about each hit in its namespace, which names the binding that grants it
		more, err := c.confirmAll(ctx, r.ns, todo)
		if err != nil {
			return nil, err
		}
		for _, e := range more {
			// a ClusterRole limited to names is found in a namespace but held in every one, and shows once
			if e.Namespace == "" {
				if cluster[key(e)] {
					continue
				}
				cluster[key(e)] = true
			}
			found = append(found, e)
		}
		// then any other write the rules allow, or a URL past discovery, which the reviews above may not ask about, like delete, held through a group every ServiceAccount is in
		// one held the same way in the same place as one found above, with its binding, isn't named again
		var writes []granted
		for _, w := range perNs[i] {
			if len(found)+len(writes) < maxWrites && !held(found, cluster, w.ExcessPermission) && !slices.ContainsFunc(writes, func(t granted) bool { return t.ExcessPermission == w.ExcessPermission }) {
				writes = append(writes, w)
			}
		}
		// invoking nameAll to ask about each in its namespace, which names the binding that grants it, its defined below
		named, err := c.nameAll(ctx, writes)
		if err != nil {
			return nil, err
		}
		for _, e := range named {
			if held(found, cluster, e) {
				continue
			}
			if e.Namespace == "" {
				cluster[key(e)] = true
			}
			found = append(found, e)
		}
	}
	return found, nil
}

// hit is an excess permission a rules review found, with one verb, and the names its rules limit it to, none when a rule doesn't limit it
type hit struct {
	permission
	names []string
}

// confirmAll asks about each hit in ns, as confirm does, and gives back the excess permissions in the order of the hits
func (c *SelfCheck) confirmAll(ctx context.Context, ns string, hits []hit) ([]ExcessPermission, error) {
	type result struct {
		e   *ExcessPermission
		err error
	}
	results := make([]result, len(hits))
	parallel(len(hits), func(i int) {
		e, err := c.confirm(ctx, ns, hits[i])
		results[i] = result{e, err}
	})
	var out []ExcessPermission
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		if r.e != nil {
			out = append(out, *r.e)
		}
	}
	return out, nil
}

// confirm asks a SelfSubjectAccessReview in ns for a hit, which names the binding that grants it
// RBAC denies a review without a name for a rule limited to names, so each name is asked, in every namespace and then in ns,
// and a hit no review allows is kept: the rules review says the agent holds it, and a Secret it can read by name is still one it reads
func (c *SelfCheck) confirm(ctx context.Context, ns string, h hit) (*ExcessPermission, error) {
	e, err := c.review(ctx, ns, h.permission, "")
	if err != nil || e != nil || len(h.names) == 0 {
		return e, err
	}
	for _, name := range h.names[:min(len(h.names), maxNames)] {
		for _, where := range []string{"", ns} {
			e, err := c.review(ctx, where, h.permission, name)
			if err != nil || e != nil {
				return e, err
			}
		}
	}
	return &ExcessPermission{Verb: h.verbs[0], Group: h.group, Resource: resourceName(h.permission), Namespace: ns,
		GrantedBy: "a rule limited to the names " + strings.Join(rbacNames(h.names), ", ")}, nil
}

// held tells if e is already found: held in every namespace, or with the same verb, group and resource in the same namespace
func held(found []ExcessPermission, cluster map[string]bool, e ExcessPermission) bool {
	return cluster[key(e)] || slices.ContainsFunc(found, func(f ExcessPermission) bool { return key(f) == key(e) && f.Namespace == e.Namespace })
}

// granted is a permission past a read a rules review lists, with the names its rule limits it to, and if its a URL
type granted struct {
	ExcessPermission
	names []string
	url   bool
}

// nameAll asks an access review for each write, in the order given, as name does
func (c *SelfCheck) nameAll(ctx context.Context, writes []granted) ([]ExcessPermission, error) {
	out := make([]ExcessPermission, len(writes))
	errs := make([]error, len(writes))
	parallel(len(writes), func(i int) { out[i], errs[i] = c.name(ctx, writes[i]) })
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// name asks a SelfSubjectAccessReview for one write in its namespace, or of one of the names its rule is limited to, so the refusal names the binding that grants it
// one granted by a ClusterRoleBinding, or a URL, is held in every namespace; a write no review allows keeps the rules review's words
func (c *SelfCheck) name(ctx context.Context, w granted) (ExcessPermission, error) {
	spec := authorizationv1.SelfSubjectAccessReviewSpec{NonResourceAttributes: &authorizationv1.NonResourceAttributes{Path: w.Resource, Verb: w.Verb}}
	names := []string{""}
	if !w.url {
		res, sub, _ := strings.Cut(w.Resource, "/")
		spec = authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{Namespace: w.Namespace, Verb: w.Verb, Group: w.Group, Resource: res, Subresource: sub}}
		if len(w.names) > 0 {
			names = w.names[:min(len(w.names), maxNames)]
		}
	}
	for _, n := range names {
		if spec.ResourceAttributes != nil {
			spec.ResourceAttributes.Name = n
		}
		r, err := c.Authorization.SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{Spec: spec}, metav1.CreateOptions{})
		if err != nil {
			return ExcessPermission{}, fmt.Errorf("checking what lets it %s %s: %w", w.Verb, w.Resource, err)
		}
		if !r.Status.Allowed {
			continue
		}
		e := w.ExcessPermission
		e.GrantedBy = grantedBy(r.Status.Reason)
		if w.url || strings.HasPrefix(e.GrantedBy, "ClusterRoleBinding ") {
			e.Namespace = ""
		}
		return e, nil
	}
	e := w.ExcessPermission
	if w.url {
		e.Namespace = ""
	}
	return e, nil
}

// allVerbs gives back each excess permission once per verb
func allVerbs() []permission {
	var out []permission
	for _, p := range excessPermissions {
		for _, v := range p.verbs {
			out = append(out, permission{p.group, p.resource, p.subresource, []string{v}})
		}
	}
	return out
}

// reviewAll asks a SelfSubjectAccessReview in ns, every namespace when empty, for each permission, each with one verb
func (c *SelfCheck) reviewAll(ctx context.Context, ns string, perms []permission) ([]ExcessPermission, error) {
	type result struct {
		e   *ExcessPermission
		err error
	}
	results := make([]result, len(perms))
	parallel(len(perms), func(i int) {
		e, err := c.review(ctx, ns, perms[i], "")
		results[i] = result{e, err}
	})
	var out []ExcessPermission
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		if r.e != nil {
			out = append(out, *r.e)
		}
	}
	return out, nil
}

// review asks one SelfSubjectAccessReview for p's one verb in ns, of the object name when one is given, giving back the excess permission when its allowed
func (c *SelfCheck) review(ctx context.Context, ns string, p permission, name string) (*ExcessPermission, error) {
	r, err := c.Authorization.SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{
			Namespace: ns, Verb: p.verbs[0], Group: p.group, Resource: p.resource, Subresource: p.subresource, Name: name,
		}},
	}, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("checking if it can %s %s: %w", p.verbs[0], resourceName(p), err)
	}
	if !r.Status.Allowed {
		return nil, nil
	}
	return &ExcessPermission{Verb: p.verbs[0], Group: p.group, Resource: resourceName(p), Namespace: ns, GrantedBy: grantedBy(r.Status.Reason)}, nil
}

// rules asks a SelfSubjectRulesReview in ns and gives back each excess permission, one verb each, its rules allow, with the names they limit it to,
// and every permission past a read its rules allow, as readOnly finds them
// a review the API server marks incomplete, as with a webhook authorizer, still lists what RBAC allows, and the access reviews ask the rest
func (c *SelfCheck) rules(ctx context.Context, ns string) ([]hit, []granted, error) {
	r, err := c.Authorization.SelfSubjectRulesReviews().Create(ctx, &authorizationv1.SelfSubjectRulesReview{
		Spec: authorizationv1.SelfSubjectRulesReviewSpec{Namespace: ns},
	}, metav1.CreateOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("checking its rules in namespace %s: %w", ns, err)
	}
	var out []hit
	for _, p := range excessPermissions {
		for _, v := range p.verbs {
			one := permission{p.group, p.resource, p.subresource, []string{v}}
			// checking each rule that allows this verb on this resource, one without names allows every name
			matched, limited := false, true
			var names []string
			for _, rule := range r.Status.ResourceRules {
				if !ruleAllows(rule, one, v) {
					continue
				}
				matched = true
				if len(rule.ResourceNames) == 0 {
					limited = false
				}
				for _, n := range rule.ResourceNames {
					if !slices.Contains(names, n) {
						names = append(names, n)
					}
				}
			}
			if !matched {
				continue
			}
			if !limited {
				names = nil
			}
			out = append(out, hit{one, names})
		}
	}
	return out, readOnly(r.Status, ns), nil
}

// maxWrites is the most permissions past a read the check names, one is enough to stop the agent
const maxWrites = 50

// selfReviews are the only writes every user holds and the agent may: asking the API server what it may do, which system:basic-user grants
var selfReviews = map[string][]string{
	"authorization.k8s.io":  {"selfsubjectaccessreviews", "selfsubjectrulesreviews"},
	"authentication.k8s.io": {"selfsubjectreviews"},
}

// discoveryURLs are the URLs every user may get, from system:discovery, system:public-info-viewer and system:service-account-issuer-discovery
var discoveryURLs = []string{"/api", "/api/*", "/apis", "/apis/*", "/healthz", "/livez", "/readyz", "/version", "/version/", "/openapi", "/openapi/*",
	"/.well-known/openid-configuration", "/.well-known/openid-configuration/", "/openid/v1/jwks", "/openid/v1/jwks/"}

// readOnly gives back each permission past a read a rules review lists: any verb but get, list and watch, the self-reviews aside, and any URL but discovery's, or a verb on one but get
// the agent only reads, so one of these means a binding gave it more than its chart does, like a ClusterRoleBinding to system:authenticated or system:serviceaccounts
func readOnly(st authorizationv1.SubjectRulesReviewStatus, ns string) []granted {
	var out []granted
	add := func(w granted) {
		if len(out) < maxWrites && !slices.ContainsFunc(out, func(o granted) bool { return o.ExcessPermission == w.ExcessPermission }) {
			out = append(out, w)
		}
	}
	for _, rule := range st.ResourceRules {
		// a read of a group the agent never reads, or of every group, which takes them in, is past what the chart grants too, like one through system:authenticated
		for _, g := range rule.APIGroups {
			if g != "*" && !rolesync.NeverReadGroup(g) {
				continue
			}
			for _, v := range rule.Verbs {
				if v != "get" && v != "list" && v != "watch" && v != "*" {
					continue
				}
				for _, r := range rule.Resources {
					add(granted{ExcessPermission{Verb: v, Group: g, Resource: r, Namespace: ns, GrantedBy: "a rule its rules review in " + ns + " lists, which reads a group the agent never reads, whose objects hold secrets or live traffic"}, rule.ResourceNames, false})
				}
			}
		}
		for _, v := range rule.Verbs {
			if v == "get" || v == "list" || v == "watch" {
				continue
			}
			for _, g := range rule.APIGroups {
				for _, r := range rule.Resources {
					if v == "create" && slices.Contains(selfReviews[g], r) {
						continue
					}
					add(granted{ExcessPermission{Verb: v, Group: g, Resource: r, Namespace: ns, GrantedBy: "a rule its rules review in " + ns + " lists, which allows more than reads"}, rule.ResourceNames, false})
				}
			}
		}
	}
	for _, rule := range st.NonResourceRules {
		for _, u := range rule.NonResourceURLs {
			for _, v := range rule.Verbs {
				if v == "get" && slices.Contains(discoveryURLs, u) {
					continue
				}
				add(granted{ExcessPermission{Verb: v, Resource: u, Namespace: ns, GrantedBy: "a rule its rules review in " + ns + " lists, which reaches a URL past discovery"}, nil, true})
			}
		}
	}
	return out
}

// ruleAllows tells if an RBAC rule allows verb on p, as Kubernetes matches them: * for any group, resource or verb,
// resource/* for any of its subresources and */sub for that subresource of any resource
// a rule limited to resource names still counts, the agent must hold no Secret at all
func ruleAllows(rule authorizationv1.ResourceRule, p permission, verb string) bool {
	if !slices.Contains(rule.Verbs, verb) && !slices.Contains(rule.Verbs, rbacv1.VerbAll) {
		return false
	}
	if !slices.Contains(rule.APIGroups, p.group) && !slices.Contains(rule.APIGroups, rbacv1.APIGroupAll) {
		return false
	}
	want := resourceName(p)
	return slices.ContainsFunc(rule.Resources, func(r string) bool {
		switch {
		case r == rbacv1.ResourceAll || r == want:
			return true
		case p.subresource != "" && (r == p.resource+"/*" || r == "*/"+p.subresource):
			return true
		}
		return false
	})
}

// namespaces gives back the namespaces to ask a rules review in: the agent's own, and each with a RoleBinding naming the agent's ServiceAccount, its groups or every authenticated user
// when the RoleBindings can't be listed, or the agent doesn't know its identity, every namespace
func (c *SelfCheck) namespaces(ctx context.Context) ([]string, error) {
	if c.ServiceAccount != "" && c.Namespace != "" {
		rbs, err := c.RBAC.RoleBindings(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
		if err == nil {
			set := map[string]bool{c.Namespace: true}
			for _, rb := range rbs.Items {
				if slices.ContainsFunc(rb.Subjects, func(s rbacv1.Subject) bool { return c.names(s) || c.namesHere(s, rb.Namespace) }) {
					set[rb.Namespace] = true
				}
			}
			return sortedKeys(set), nil
		}
	}
	list, err := c.Namespaces.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing namespaces to check its rules in: %w", err)
	}
	set := map[string]bool{}
	for _, n := range list.Items {
		set[n.Name] = true
	}
	return sortedKeys(set), nil
}

// names tells if a binding's subject could be the agent: its ServiceAccount, its user name, or a group every ServiceAccount there is in
func (c *SelfCheck) names(s rbacv1.Subject) bool {
	user := "system:serviceaccount:" + c.Namespace + ":" + c.ServiceAccount
	switch s.Kind {
	case rbacv1.ServiceAccountKind:
		return s.Name == c.ServiceAccount && s.Namespace == c.Namespace
	case rbacv1.UserKind:
		return s.Name == user
	case rbacv1.GroupKind:
		return s.Name == "system:serviceaccounts" || s.Name == "system:serviceaccounts:"+c.Namespace || s.Name == "system:authenticated"
	}
	return false
}

// namesHere tells if a RoleBinding's subject in ns is the agent's ServiceAccount named without a namespace, which takes the binding's own
func (c *SelfCheck) namesHere(s rbacv1.Subject, ns string) bool {
	return s.Kind == rbacv1.ServiceAccountKind && s.Name == c.ServiceAccount && s.Namespace == "" && ns == c.Namespace
}

// resourceName gives back p's resource with its subresource, like pods/exec
func resourceName(p permission) string {
	if p.subresource == "" {
		return p.resource
	}
	return p.resource + "/" + p.subresource
}

// key names an excess permission without its namespace, to tell one held everywhere from one held in a namespace
func key(e ExcessPermission) string { return e.Verb + " " + e.Group + "/" + e.Resource }

// grantedBy takes an access review's reason and gives back what grants the permission, without RBAC's prefix or the subject, which is the agent
func grantedBy(reason string) string {
	g := strings.TrimSpace(strings.TrimPrefix(reason, "RBAC: allowed by "))
	m := grantRef.FindStringSubmatch(g)
	// checking if its an RBAC binding, if so its kind, its name and its role are kept, each name by redact.RBACName, and its subject goes
	// any other reason is an authorizer's free text, so its left out, and remedy says something other than a binding grants it
	if m == nil {
		return ""
	}
	// a RoleBinding is written name/namespace, each part its own name, so one left out never takes the other with it
	name := redact.RBACName(m[2])
	if n, ns, ok := strings.Cut(m[2], "/"); ok && m[1] == "RoleBinding" {
		name = redact.RBACName(n) + "/" + redact.RBACName(ns)
	}
	out := m[1] + ` "` + name + `"`
	if m[3] != "" {
		out += " of " + m[3] + ` "` + redact.RBACName(m[4]) + `"`
	}
	return out
}

// grantRef is RBAC's reason for an allow, the binding, its name and the role it binds, like ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin"
var grantRef = regexp.MustCompile(`^(ClusterRoleBinding|RoleBinding) "([^"]+)"(?: of (ClusterRole|Role) "([^"]+)")?`)

// rbacNames gives each name through redact.RBACName
func rbacNames(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = redact.RBACName(n)
	}
	return out
}

// bindingRef finds the binding in what grantedBy gave back, like ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin"
// a RoleBinding is written name/namespace
var bindingRef = regexp.MustCompile(`^(ClusterRoleBinding|RoleBinding) "([^"]+)"`)

// ExcessPermissionError is the agent refusing to run, its message names each binding to remove
type ExcessPermissionError struct {
	// the agent's namespace and ServiceAccount, empty outside a pod
	Namespace, ServiceAccount string
	Excess                    []ExcessPermission
}

// maxMessage is the most of the message kept, Kubernetes keeps 4096 bytes of a termination message
const maxMessage = 4000

// OwnText says the error's text is SetDrift's own words, the permissions the review gave back, by name, and how to take each away, so errclass.Replace keeps it
func (e *ExcessPermissionError) OwnText() {}

// Error says what the agent can do that it never needs, grouped by what grants it, and how to take each away
func (e *ExcessPermissionError) Error() string {
	who := "the agent's credentials"
	if e.ServiceAccount != "" {
		who = "ServiceAccount " + e.Namespace + "/" + e.ServiceAccount
	}
	var b strings.Builder
	fmt.Fprintf(&b, "refusing to run: %s can do more than read, and the agent never reads Secrets or reaches them another way.", who)
	// grouping the permissions by what grants them, then where, then resource, each in the order found
	type scope struct {
		where     string
		resources []string
		verbs     map[string][]string
	}
	var order []string
	by := map[string][]*scope{}
	for _, x := range e.Excess {
		g := x.GrantedBy
		if _, ok := by[g]; !ok {
			order = append(order, g)
		}
		where := "in every namespace"
		// invoking redact.RBACName on each name the review gave, a role's author picked them, its defined in pkg/redact/errtext.go
		if x.Namespace != "" {
			where = "in namespace " + redact.RBACName(x.Namespace)
		}
		i := slices.IndexFunc(by[g], func(s *scope) bool { return s.where == where })
		if i < 0 {
			by[g] = append(by[g], &scope{where: where, verbs: map[string][]string{}})
			i = len(by[g]) - 1
		}
		sc := by[g][i]
		res := strings.TrimPrefix(redact.RBACName(x.Group)+"/"+redact.RBACName(x.Resource), "/")
		if _, ok := sc.verbs[res]; !ok {
			sc.resources = append(sc.resources, res)
		}
		if verb := redact.RBACName(x.Verb); !slices.Contains(sc.verbs[res], verb) {
			sc.verbs[res] = append(sc.verbs[res], verb)
		}
	}
	// where each remedy starts and ends, so cutting the message never cuts a command short, which could name another object
	var remedies [][2]int
	for _, g := range order {
		b.WriteString(" ")
		// invoking remedy to say how to take the grant away, its defined below
		start := b.Len()
		b.WriteString(remedy(g, who, e.Namespace, e.ServiceAccount))
		remedies = append(remedies, [2]int{start, b.Len()})
		b.WriteString(" It grants")
		for i, sc := range by[g] {
			if i > 0 {
				b.WriteString(", and")
			}
			b.WriteString(" " + sc.where + ": ")
			parts := make([]string, 0, len(sc.resources))
			for _, r := range sc.resources {
				parts = append(parts, strings.Join(sc.verbs[r], " ")+" "+r)
			}
			b.WriteString(strings.Join(parts, "; "))
		}
		b.WriteString(".")
	}
	b.WriteString(" The agent checks again when it restarts.")
	msg := b.String()
	if len(msg) > maxMessage {
		cut := maxMessage - 3
		for _, r := range remedies {
			if cut > r[0] && cut < r[1] {
				cut = r[0]
			}
		}
		msg = msg[:cut] + "..."
	}
	return msg
}

// remedy takes what grants a permission, who holds it and the agent's namespace and ServiceAccount, and says how to remove it, always with a command someone can run
// each command is safe to paste, it names exactly the binding it means, a RoleBinding with its namespace, every word quoted for the shell, else it finds the binding first
// one whose name was left out, as it looked like a credential, is found by the ServiceAccount it binds, with kubectl's wide listing, which names each binding's ServiceAccounts
func remedy(grantedBy, who, namespace, serviceAccount string) string {
	m := bindingRef.FindStringSubmatch(grantedBy)
	switch {
	case m == nil && grantedBy == "":
		return "Something other than an RBAC binding grants it, like the cluster's webhook authorizer; remove " + who + " from it."
	case m == nil:
		return "Remove " + who + " from what grants it: " + grantedBy + "."
	}
	kind, name, ns := "clusterrolebinding", m[2], ""
	if m[1] == "RoleBinding" {
		kind = "rolebinding"
		name, ns, _ = strings.Cut(m[2], "/")
		// checking if the namespace is one Kubernetes can have, if not, or it was left out, no command names it
		if !namespaceName.MatchString(ns) {
			ns = ""
		}
	}
	if name == redact.NameLeftOut {
		name = ""
	}
	kubectl := "kubectl"
	if ns != "" {
		kubectl += " -n " + text.ShellQuote(ns)
	}
	// checking if the binding can be removed by name, its namespace known when it has one, and the words' redactor leaving the command as it is
	if name != "" && (kind == "clusterrolebinding" || ns != "") {
		if cmd := kubectl + " delete " + kind + " " + text.ShellQuote(name); unchanged(cmd + ", if") {
			return fmt.Sprintf("Remove %s from %s (%s, if nothing else needs it).", who, grantedBy, cmd)
		}
		name = ""
	}
	find := kubectl + " get " + kind + "s -o wide"
	// checking if a RoleBinding's namespace was left out, if so every namespace is listed, and the delete says which
	del := " delete " + kind + " <name>"
	if kind == "rolebinding" && ns == "" {
		find += " -A"
		del += " -n <namespace>"
	}
	why := "its name is left out here as it looks like a credential"
	switch {
	// checking if the name is known, if so its what the listing is searched for
	case name != "" && unchanged("grep -w -F -- "+text.ShellQuote(name)+", then run kubectl delete "+kind+" "+text.ShellQuote(name)+" -n <namespace>, if"):
		why, del = "its namespace is left out here", " delete "+kind+" "+text.ShellQuote(name)+" -n <namespace>"
		find += " | grep -w -F -- " + text.ShellQuote(name)
	case serviceAccount != "":
		find += " | grep -w " + text.ShellQuote(namespace+"/"+serviceAccount)
	}
	return fmt.Sprintf("Remove %s from %s; %s, so find it with %s, then run %s%s, if nothing else needs it.", who, grantedBy, why, find, kubectl, del)
}

// unchanged tells if the words' redactor prints s as it is, a command it would change isnt printed
func unchanged(s string) bool { return redact.Message(s) == s }

// namespaceName is the shape of a namespace's name, a DNS label
var namespaceName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// CheckPermissions runs the self-check and records its outcome for the health report
// it gives back an *ExcessPermissionError when the agent holds more than it needs, and the check's own error when it couldn't run
func (a *Agent) CheckPermissions(ctx context.Context) error {
	if a.SelfCheck == nil {
		return nil
	}
	if a.Now == nil {
		a.Now = time.Now
	}
	excess, err := a.SelfCheck.Check(ctx)
	if err != nil {
		return err
	}
	p := &Permissions{Status: agentprotocol.PermissionsOK, CheckedAt: a.Now().UTC().Format(time.RFC3339)}
	if len(excess) > 0 {
		p.Status, p.Excess = agentprotocol.PermissionsRefused, excess
	}
	a.mu.Lock()
	first := a.permissions == nil
	before, st := unreadOf(a.permissions), a.unread
	lastPolicy, lastSyncer, lastAccess := a.unread.policy, a.unread.syncer, a.unread.access
	a.mu.Unlock()
	if len(excess) == 0 {
		// invoking Unread for the groups the agent can't read, its defined in unread.go; a check that fails keeps the last answer, the capture still records what it was refused
		unread, plurals, err := a.SelfCheck.Unread(ctx)
		if err != nil {
			a.Log.Warn("couldn't check which API groups it can read", "error", errorText(err))
			unread = before
		} else {
			st.plurals = plurals
		}
		// invoking Aggregated for the groups aggregated APIs serve, its defined in unread.go; a list that fails keeps the last answer
		if agg, ok := a.SelfCheck.Aggregated(ctx); ok {
			st.aggregated, st.apiServices = agg, true
		}
		p.Unread = unread
		// invoking Policy for the admission policy the role syncer is bounded by, its defined in internal/rolesync/sync.go
		if a.SelfCheck.Policy != nil {
			st.policy = ""
			if err := a.SelfCheck.Policy(ctx); err != nil {
				st.policy = errorText(err)
			}
			// logging it when it changes, every capture runs a check
			if st.policy != lastPolicy && st.policy != "" {
				a.Log.Error("the admission policy that bounds the agent's roles isn't in force", "error", st.policy)
			}
		}
		// invoking Syncer for the role syncer's role and runs, its defined in internal/rolesync/sync.go
		if a.SelfCheck.Syncer != nil {
			st.syncer = ""
			if err := a.SelfCheck.Syncer(ctx); err != nil {
				st.syncer = errorText(err)
			}
			if st.syncer != lastSyncer && st.syncer != "" {
				a.Log.Error("the role syncer isn't keeping the agent's role", "error", st.syncer)
			}
		}
		// invoking Access for the tokens and exec admission policies, its defined in access.go
		if a.SelfCheck.Access != nil {
			st.access, st.accessOff = "", false
			if err := a.SelfCheck.Access(ctx); err != nil {
				st.access, st.accessOff = errorText(err), errors.Is(err, ErrAccessPoliciesOff)
			}
			if st.access != lastAccess && st.access != "" && !st.accessOff {
				a.Log.Error("the admission policies that keep SetDrift's tokens and pods to SetDrift aren't in force", "error", st.access)
			}
		}
		// logging the groups when they change, every capture runs a check
		if (first || !slices.EqualFunc(unread, before, sameUnread)) && len(unread) > 0 {
			a.Log.Warn("API groups not read, each snapshot names them and how to grant them", "groups", unreadNames(unread))
		}
	}
	a.mu.Lock()
	a.permissions, a.unread = p, st
	a.mu.Unlock()
	if len(excess) == 0 {
		// logging the first check only, every capture runs one
		if first {
			a.Log.Info("permissions checked", "status", p.Status)
		}
		return nil
	}
	refusal := &ExcessPermissionError{Namespace: a.SelfCheck.Namespace, ServiceAccount: a.SelfCheck.ServiceAccount, Excess: excess}
	a.Log.Error("refused", "error", errorText(refusal))
	// telling ingest before stopping, so the app can show it, a report that fails changes nothing
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	a.reportHealth(rctx)
	return refusal
}

// parallel runs fn for each index from 0 to n, selfCheckConcurrency at a time, and waits for them all
func parallel(n int, fn func(i int)) {
	sem := make(chan struct{}, selfCheckConcurrency)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			fn(i)
		}()
	}
	wg.Wait()
}

// sortedKeys gives back a set's members, sorted
func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// unreadOf gives back the groups a check found the agent can't read, none before the first
func unreadOf(p *Permissions) []UnreadGroup {
	if p == nil {
		return nil
	}
	return p.Unread
}

// sameUnread tells if two unread groups are the same group with the same kinds
func sameUnread(a, b UnreadGroup) bool { return a.Group == b.Group && slices.Equal(a.Kinds, b.Kinds) }

// unreadNames gives back the groups' names, for the log
func unreadNames(groups []UnreadGroup) string {
	names := make([]string, 0, len(groups))
	for _, g := range groups {
		names = append(names, g.Group)
	}
	return strings.Join(names, ", ")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
