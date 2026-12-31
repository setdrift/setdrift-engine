// tests the syncer's rules, each group and resource the policy refuses skipped alone, and the check of the policy the cluster holds

package rolesync

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// ruleFor gives back the rule for group g, nil when there's none
func ruleFor(rules []rbacv1.PolicyRule, g string) *rbacv1.PolicyRule {
	for i, r := range rules {
		if slices.Equal(r.APIGroups, []string{g}) {
			return &rules[i]
		}
	}
	return nil
}

// skipped tells if a skip names the group, and the resource when one is given
func skipped(skips []Skip, g, r string) bool {
	return slices.ContainsFunc(skips, func(s Skip) bool { return s.Group == g && s.Resource == r })
}

// check that each CRD group gets one rule naming its CRDs' plurals, reads only, and no subresource
func TestRulesNamePlurals(t *testing.T) {
	rules, skips := Rules(Input{
		CRDGroups: true,
		CRDs: []CRD{
			{Group: "cert-manager.io", Plural: "certificates", Served: true},
			{Group: "cert-manager.io", Plural: "issuers", Served: true},
			{Group: "cert-manager.io", Plural: "clusterissuers", Served: true},
			// a CRD just made, not in discovery yet, is still named
			{Group: "shop.acme.example.com", Plural: "orders", Served: true},
			// a CRD with no served version serves nothing
			{Group: "old.acme.example.com", Plural: "carts", Served: false},
		},
	})
	if len(skips) != 0 {
		t.Errorf("skipped %v", skips)
	}
	if len(rules) != 2 {
		t.Fatalf("want 2 rules, got %+v", rules)
	}
	cm := ruleFor(rules, "cert-manager.io")
	if cm == nil || !slices.Equal(cm.Resources, []string{"certificates", "clusterissuers", "issuers"}) {
		t.Errorf("cert-manager.io's rule is %+v", cm)
	}
	for _, r := range rules {
		if !slices.Equal(r.Verbs, []string{"get", "list", "watch"}) || len(r.APIGroups) != 1 || len(r.ResourceNames) > 0 || len(r.NonResourceURLs) > 0 {
			t.Errorf("rule %+v isn't a read of one group's named resources", r)
		}
		for _, res := range r.Resources {
			if res == "*" || strings.Contains(res, "/") {
				t.Errorf("rule %+v grants %s", r, res)
			}
		}
	}
	if ruleFor(rules, "old.acme.example.com") != nil {
		t.Error("a CRD with no served version got a rule")
	}
}

// check that every group and resource the policy refuses is skipped alone, and the rest still sync
func TestRulesSkipRefused(t *testing.T) {
	crds := []CRD{{Group: "shop.acme.example.com", Plural: "orders", Served: true}}
	for _, g := range []string{"aks.clusterconfig.azure.com", "clusterconfig.azure.com", "tap.linkerd.io",
		// a subdomain or another spelling of a group the agent never reads, which RBAC wouldn't match but the policy refuses anyway
		"extensions.aks.clusterconfig.azure.com", "AKS.clusterconfig.azure.com", "aks.clusterconfig.azure.com.", "Tap.Linkerd.io"} {
		crds = append(crds, CRD{Group: g, Plural: "things", Served: true})
	}
	// a group that's not a DNS subdomain, and one CRD whose plural is secrets
	crds = append(crds, CRD{Group: "Shop_Acme", Plural: "orders", Served: true}, CRD{Group: "vault.acme.example.com", Plural: "secrets", Served: true},
		CRD{Group: "vault.acme.example.com", Plural: "policies", Served: true}, CRD{Group: "vault.acme.example.com", Plural: "Secrets", Served: true},
		CRD{Group: "vault.acme.example.com", Plural: "*", Served: true}, CRD{Group: "vault.acme.example.com", Plural: "policies/status", Served: true})
	rules, skips := Rules(Input{CRDGroups: true, CRDs: crds})
	for _, c := range crds {
		switch c.Group {
		case "shop.acme.example.com", "vault.acme.example.com":
			continue
		}
		if ruleFor(rules, c.Group) != nil || !skipped(skips, c.Group, "") {
			t.Errorf("group %q wasn't skipped: rules %+v skips %v", c.Group, rules, skips)
		}
	}
	if ruleFor(rules, "shop.acme.example.com") == nil {
		t.Error("one refused group stopped the rest")
	}
	vault := ruleFor(rules, "vault.acme.example.com")
	if vault == nil || !slices.Equal(vault.Resources, []string{"policies"}) {
		t.Errorf("vault's rule is %+v, want policies alone", vault)
	}
	for _, r := range []string{"secrets", "Secrets", "*", "policies/status"} {
		if !skipped(skips, "vault.acme.example.com", r) {
			t.Errorf("the resource %s wasn't skipped: %v", r, skips)
		}
	}
}

// check that a CRD group an aggregated API also serves stays out, and an opt-in grants the one resource it names, never the rest of its group
func TestRulesAggregated(t *testing.T) {
	in := Input{
		CRDGroups:  true,
		CRDs:       []CRD{{Group: "usage.acme.example.com", Plural: "reports", Served: true}, {Group: "shop.acme.example.com", Plural: "orders", Served: true}},
		Aggregated: map[string]string{"usage.acme.example.com": "the Service acme/usage-api", "metrics.acme.example.com": "the Service acme/metrics"},
	}
	rules, skips := Rules(in)
	if ruleFor(rules, "usage.acme.example.com") != nil || !skipped(skips, "usage.acme.example.com", "") {
		t.Errorf("a CRD group an aggregated API serves was written: %+v", rules)
	}
	if ruleFor(rules, "metrics.acme.example.com") != nil {
		t.Error("an aggregated group that isn't opted in was written")
	}
	in.Extra = []Resource{{"usage.acme.example.com", "usages"}, {"metrics.acme.example.com", "samples"}, {"apps", "newthings"}}
	rules, _ = Rules(in)
	if r := ruleFor(rules, "usage.acme.example.com"); r == nil || !slices.Equal(r.Resources, []string{"usages"}) {
		t.Errorf("the opted-in resource's rule is %+v, want usages alone, not the CRD's reports", r)
	}
	if r := ruleFor(rules, "metrics.acme.example.com"); r == nil || !slices.Equal(r.Resources, []string{"samples"}) {
		t.Errorf("the opted-in aggregated resource's rule is %+v", r)
	}
	// a built-in group is the chart's own role's, by name, never the syncer's
	if ruleFor(rules, "apps") != nil {
		t.Errorf("an opt-in in a built-in group was written: %+v", ruleFor(rules, "apps"))
	}
	// an opt-in the policy would refuse is skipped alone: a whole group, a subresource, Secrets in any group, the core group, a group the agent never reads
	in.Extra = []Resource{{"metrics.acme.example.com", "*"}, {"metrics.acme.example.com", "samples/proxy"}, {"metrics.acme.example.com", "secrets"},
		{"metrics.acme.example.com", "Secrets"}, {"", "configmaps"}, {"*", "pods"}, {"tap.linkerd.io", "taps"}, {"x.clusterconfig.azure.com", "things"},
		{"metrics.k8s.io", "pods"}, {"apps", "deployments"}, {"Storage.K8s.io.", "csidrivers"}, {"acme", "things"}, {"metrics.acme.example.com", "samples"}}
	rules, skips = Rules(in)
	if r := ruleFor(rules, "metrics.acme.example.com"); r == nil || !slices.Equal(r.Resources, []string{"samples"}) {
		t.Errorf("with refused opt-ins beside it the rule is %+v", r)
	}
	for _, e := range in.Extra[:len(in.Extra)-1] {
		if !skipped(skips, e.Group, e.Resource) && !skipped(skips, e.Group, "") {
			t.Errorf("the opt-in %s wasn't refused: %v", e, skips)
		}
		if e.Group != "metrics.acme.example.com" && (ruleFor(rules, e.Group) != nil || ruleFor(rules, strings.ToLower(strings.TrimSuffix(e.Group, "."))) != nil) {
			t.Errorf("the opt-in %s got a rule", e)
		}
	}
	// an opt-in is granted by name, served or not, so an aggregated API that's down keeps its grant
	rules, _ = Rules(Input{Extra: []Resource{{"usage.acme.example.com", "usages"}}})
	if r := ruleFor(rules, "usage.acme.example.com"); r == nil || !slices.Equal(r.Resources, []string{"usages"}) {
		t.Errorf("an opt-in discovery didn't list gave %+v", rules)
	}
}

// check that a CRD in a built-in group, which can claim one, never pulls the group's built-in resources into the syncer's role
func TestRulesBuiltinCRD(t *testing.T) {
	rules, skips := Rules(Input{CRDGroups: true,
		CRDs: []CRD{{Group: "storage.k8s.io", Plural: "widgets", Served: true}, {Group: "gateway.networking.k8s.io", Plural: "gateways", Served: true}}})
	if ruleFor(rules, "storage.k8s.io") != nil || !skipped(skips, "storage.k8s.io", "") {
		t.Errorf("a CRD in storage.k8s.io was written: %+v", rules)
	}
	// a CRD group under k8s.io that the API server doesn't serve, like the Gateway API's, is read as any other
	if ruleFor(rules, "gateway.networking.k8s.io") == nil {
		t.Error("the Gateway API's CRD group was refused")
	}
}

// check that a CRD CheckCRD doesn't pass stays out alone, beside its group's other CRDs, until rbac.extraApiResources names it
func TestRulesCRDNeedsOptIn(t *testing.T) {
	in := Input{CRDGroups: true, CRDs: []CRD{
		{Group: "shop.acme.example.com", Plural: "orders", Served: true},
		{Group: "shop.acme.example.com", Plural: "payments", Served: true, Reason: ReasonCredential + " spec.auth.password in v1"},
		{Group: "flux.acme.example.com", Plural: "releases", Served: true, Reason: ReasonUnstructured + ", it keeps unknown fields at spec.values in v1"},
	}}
	rules, skips := Rules(in)
	if r := ruleFor(rules, "shop.acme.example.com"); r == nil || !slices.Equal(r.Resources, []string{"orders"}) {
		t.Errorf("the shop rule is %+v, want orders alone", r)
	}
	if ruleFor(rules, "flux.acme.example.com") != nil || !skipped(skips, "flux.acme.example.com", "releases") || !skipped(skips, "shop.acme.example.com", "payments") {
		t.Errorf("a CRD that needs an opt-in was granted: %+v %v", rules, skips)
	}
	in.Extra = []Resource{{"shop.acme.example.com", "payments"}, {"flux.acme.example.com", "releases"}}
	rules, skips = Rules(in)
	if r := ruleFor(rules, "shop.acme.example.com"); r == nil || !slices.Equal(r.Resources, []string{"orders", "payments"}) {
		t.Errorf("the opted-in CRD isn't granted: %+v", r)
	}
	if r := ruleFor(rules, "flux.acme.example.com"); r == nil || !slices.Equal(r.Resources, []string{"releases"}) || skipped(skips, "flux.acme.example.com", "releases") {
		t.Errorf("the opted-in CRD isn't granted: %+v %v", r, skips)
	}
}

// check that the flag's group/resource values parse, and that one without a "/" is refused
func TestParseResources(t *testing.T) {
	got, err := ParseResources([]string{"metrics.k8s.io/pods", "usage.acme.example.com/usages/console"})
	if err != nil || len(got) != 2 || got[0] != (Resource{"metrics.k8s.io", "pods"}) || got[1] != (Resource{"usage.acme.example.com", "usages/console"}) {
		t.Errorf("got %v, %v", got, err)
	}
	for _, bad := range []string{"metrics.k8s.io", "metrics.k8s.io/", ""} {
		if _, err := ParseResources([]string{bad}); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

// check that rbac.customResourceGroups=false writes only the opt-ins
func TestRulesNoCRDGroups(t *testing.T) {
	rules, _ := Rules(Input{CRDs: []CRD{{Group: "shop.acme.example.com", Plural: "orders", Served: true}},
		Extra: []Resource{{"usage.acme.example.com", "usages"}}})
	if len(rules) != 1 || ruleFor(rules, "usage.acme.example.com") == nil || !slices.Equal(rules[0].Resources, []string{"usages"}) {
		t.Errorf("with CRD groups off the rules are %+v", rules)
	}
}

// check that the groups no role may grant are the collector's
func TestNeverReadIsCollectors(t *testing.T) {
	for _, g := range NeverRead {
		if !collect.NeverReadGroup(g) {
			t.Errorf("%s isn't a group the collector never reads", g)
		}
	}
}

// check that the policy the chart installs passes, and every change, a missing object or a weaker binding is refused
func TestCheckPolicy(t *testing.T) {
	n := Names{Release: "acme", Namespace: "shop"}
	if err := CheckPolicy(n, Policy(n), PolicyBinding(n)); err != nil {
		t.Fatalf("the chart's own policy was refused: %v", err)
	}
	warn := admissionregistrationv1.Warn
	ignore := admissionregistrationv1.Ignore
	cases := map[string]func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding){
		"no policy": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			return nil, b
		},
		"no binding": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			return p, nil
		},
		"a validation dropped": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			p.Spec.Validations = p.Spec.Validations[1:]
			return p, b
		},
		"an expression changed": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			p.Spec.Variables[len(p.Spec.Variables)-2].Expression = "true"
			return p, b
		},
		"a narrower match condition": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			p.Spec.MatchConditions[0].Expression = "false"
			return p, b
		},
		"failurePolicy Ignore": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			p.Spec.FailurePolicy = &ignore
			return p, b
		},
		"an object selector on the policy": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			p.Spec.MatchConstraints.ObjectSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"never": "true"}}
			return p, b
		},
		"a binding that warns": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			b.Spec.ValidationActions = []admissionregistrationv1.ValidationAction{warn}
			return p, b
		},
		"a binding to another policy": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			b.Spec.PolicyName = "acme-other"
			return p, b
		},
		"a binding without its APIServices": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			b.Spec.ParamRef = nil
			return p, b
		},
		"a binding that allows with no APIService": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			b.Spec.ParamRef.ParameterNotFoundAction = ptr(admissionregistrationv1.AllowAction)
			return p, b
		},
		"a binding to some APIServices": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			b.Spec.ParamRef.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"acme": "shop"}}
			return p, b
		},
		"a policy without its APIServices": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			p.Spec.ParamKind = nil
			return p, b
		},
		"a binding narrowed by a selector": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			b.Spec.MatchResources = &admissionregistrationv1.MatchResources{ObjectSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"never": "true"}}}
			return p, b
		},
		"a policy being deleted": func(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			now := metav1.Now()
			p.DeletionTimestamp = &now
			return p, b
		},
		"another release's policy": func(_ *admissionregistrationv1.ValidatingAdmissionPolicy, _ *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
			other := Names{Release: "acme", Namespace: "other"}
			return Policy(other), PolicyBinding(n)
		},
	}
	for name, change := range cases {
		p, b := change(Policy(n), PolicyBinding(n))
		if err := CheckPolicy(n, p, b); err == nil {
			t.Errorf("%s passed the check", name)
		}
	}
	// a policy or binding being deleted is refused for that, each on its own
	now := metav1.Now()
	p, b := Policy(n), PolicyBinding(n)
	p.DeletionTimestamp = &now
	if err := CheckPolicy(n, p, b); err == nil || !strings.Contains(err.Error(), "being deleted") {
		t.Errorf("a policy being deleted gave %v", err)
	}
	p, b = Policy(n), PolicyBinding(n)
	b.DeletionTimestamp = &now
	if err := CheckPolicy(n, p, b); err == nil || !strings.Contains(err.Error(), "being deleted") {
		t.Errorf("a binding being deleted gave %v", err)
	}
	// the defaults the API server fills in on a binding pass
	equivalent := admissionregistrationv1.Equivalent
	b = PolicyBinding(n)
	b.Spec.MatchResources = &admissionregistrationv1.MatchResources{NamespaceSelector: &metav1.LabelSelector{}, ObjectSelector: &metav1.LabelSelector{}, MatchPolicy: &equivalent}
	if err := CheckPolicy(n, Policy(n), b); err != nil {
		t.Errorf("a binding with the server's defaults was refused: %v", err)
	}
}

// check that names Kubernetes wouldn't take, or that would end a quoted CEL string, are refused
func TestNamesValidate(t *testing.T) {
	for _, n := range []Names{{"acme", "shop'"}, {"acme' || true || '", "shop"}, {"", "shop"}, {strings.Repeat("a", 54), "shop"}, {"Acme", "shop"},
		{"acme-crds", "shop"}, {"acme-roles", "shop"}} {
		if n.Validate() == nil {
			t.Errorf("%+v passed", n)
		}
	}
	if err := (Names{Release: strings.Repeat("a", 53), Namespace: "shop"}).Validate(); err != nil {
		t.Errorf("the longest release name was refused: %v", err)
	}
	for _, r := range []string{"acme-crd", "acme-rolesync", "crds-acme", "roles"} {
		if err := (Names{Release: r, Namespace: "shop"}).Validate(); err != nil {
			t.Errorf("the release name %s was refused: %v", r, err)
		}
	}
}

// a stray quote in a message, like an apostrophe, breaks the CEL and the API server refuses the whole policy
func TestPolicyMessages(t *testing.T) {
	outside := regexp.MustCompile(`^\s*(\+\s*)?([A-Za-z_][\w.]*\s*)?(\+\s*)?$`)
	for _, v := range Policy(Names{Release: "acme", Namespace: "shop"}).Spec.Validations {
		if v.MessageExpression == "" {
			continue
		}
		parts := strings.Split(v.MessageExpression, "'")
		if len(parts)%2 == 0 {
			t.Errorf("unbalanced quotes in %q", v.MessageExpression)
		}
		for i := 0; i < len(parts); i += 2 {
			if !outside.MatchString(parts[i]) {
				t.Errorf("%q falls outside a string literal in %q", parts[i], v.MessageExpression)
			}
		}
	}
}

// check what makes the syncer's role not only the syncer's, so the syncer makes it again and the agent reports it
func TestForeign(t *testing.T) {
	ok := &rbacv1.ClusterRole{Rules: []rbacv1.PolicyRule{{APIGroups: []string{"shop.acme.example.com"}, Resources: []string{"orders"}, Verbs: []string{"get", "list", "watch"}}},
		ObjectMeta: metav1.ObjectMeta{ManagedFields: []metav1.ManagedFieldsEntry{{Manager: FieldManager}}}}
	if why := Foreign(celNames, ok); why != "" || Foreign(celNames, nil) != "" {
		t.Fatalf("the syncer's own role is foreign: %s", why)
	}
	owned := ok.DeepCopy()
	owned.OwnerReferences = []metav1.OwnerReference{{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding", Name: "acme-crds"}}
	if why := Foreign(celNames, owned); why != "" {
		t.Fatalf("the role owned by the chart's binding is foreign: %s", why)
	}
	labeled := ok.DeepCopy()
	labeled.Labels = map[string]string{"app.kubernetes.io/name": "setdrift-agent", "app.kubernetes.io/managed-by": FieldManager}
	if why := Foreign(celNames, labeled); why != "" {
		t.Fatalf("the role with the syncer's labels is foreign: %s", why)
	}
	now := metav1.Now()
	for name, change := range map[string]func(*rbacv1.ClusterRole){
		"being deleted":  func(r *rbacv1.ClusterRole) { r.DeletionTimestamp = &now },
		"an aggregation": func(r *rbacv1.ClusterRole) { r.AggregationRule = &rbacv1.AggregationRule{} },
		"a finalizer":    func(r *rbacv1.ClusterRole) { r.Finalizers = []string{"acme.example.com/hold"} },
		"an owner":       func(r *rbacv1.ClusterRole) { r.OwnerReferences = []metav1.OwnerReference{{Name: "acme"}} },
		"another manager": func(r *rbacv1.ClusterRole) {
			r.ManagedFields = append(r.ManagedFields, metav1.ManagedFieldsEntry{Manager: "kubectl-edit"})
		},
		"Secrets":            func(r *rbacv1.ClusterRole) { r.Rules[0].Resources = []string{"secrets"} },
		"a write":            func(r *rbacv1.ClusterRole) { r.Rules[0].Verbs = []string{"delete"} },
		"a built-in group":   func(r *rbacv1.ClusterRole) { r.Rules[0].APIGroups = []string{"apps"} },
		"a URL":              func(r *rbacv1.ClusterRole) { r.Rules[0].NonResourceURLs = []string{"/metrics"} },
		"resource names":     func(r *rbacv1.ClusterRole) { r.Rules[0].ResourceNames = []string{"a"} },
		"the core group":     func(r *rbacv1.ClusterRole) { r.Rules[0].APIGroups = []string{""} },
		"a never-read group": func(r *rbacv1.ClusterRole) { r.Rules[0].APIGroups = []string{"tap.linkerd.io"} },
		"an aggregation label": func(r *rbacv1.ClusterRole) {
			r.Labels = map[string]string{"app.kubernetes.io/name": "setdrift-agent", "rbac.authorization.k8s.io/aggregate-to-view": "true"}
		},
		"an annotation": func(r *rbacv1.ClusterRole) {
			r.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "{}"}
		},
	} {
		r := ok.DeepCopy()
		change(r)
		if Foreign(celNames, r) == "" {
			t.Errorf("a role with %s isn't foreign", name)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
