// tests the admission policy's CEL in process, as the API server runs it, so a change to Policy that lets a forbidden rule or binding through fails make test,
// not only the kind run: each request goes through the match condition, then the variables in order, then each validation, and an error denies, as failurePolicy Fail does

package rolesync

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	celgo "github.com/google/cel-go/cel"
	"github.com/google/cel-go/ext"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"
)

// celNames are the release the in-process policy is built for
var celNames = Names{Release: "acme", Namespace: "shop"}

// admissionRequest is one write the policy sees
type admissionRequest struct {
	user, resource, namespace, operation string
	object, old                          any
	// the APIServices the policy runs once for each, apiServices when empty
	params []any
}

// apiServices stand in for a cluster's: one the API server serves, one a CRD's group has, and two aggregated APIs, KubeVirt's subresources and metrics-server
var apiServices = []any{
	map[string]any{"metadata": map[string]any{"name": "v1.apps"}, "spec": map[string]any{"group": "apps", "version": "v1"}},
	map[string]any{"metadata": map[string]any{"name": "v1.cert-manager.io"}, "spec": map[string]any{"group": "cert-manager.io", "version": "v1"}},
	map[string]any{"metadata": map[string]any{"name": "v1.subresources.kubevirt.io"}, "spec": map[string]any{"group": "subresources.kubevirt.io", "version": "v1",
		"service": map[string]any{"name": "virt-api", "namespace": "kubevirt"}}},
	map[string]any{"metadata": map[string]any{"name": "v1beta1.metrics.k8s.io"}, "spec": map[string]any{"group": "metrics.k8s.io", "version": "v1beta1",
		"service": map[string]any{"name": "metrics-server", "namespace": "kube-system"}}},
}

// celEnv is the environment the API server compiles a policy's expressions in, as far as this policy uses it
func celEnv(t *testing.T) *celgo.Env {
	t.Helper()
	env, err := celgo.NewEnv(
		celgo.Variable("object", celgo.DynType), celgo.Variable("oldObject", celgo.DynType),
		celgo.Variable("request", celgo.DynType), celgo.Variable("params", celgo.DynType), celgo.Variable("variables", celgo.MapType(celgo.StringType, celgo.DynType)),
		ext.Strings(ext.StringsVersion(2)), celgo.HomogeneousAggregateLiterals(), celgo.EagerlyValidateDeclarations(true), celgo.DefaultUTCTimeZone(true))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// asJSON turns an object into the JSON-shaped values the API server hands CEL
func asJSON(t *testing.T, v any) any {
	t.Helper()
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// admit runs the policy on req once for each APIService, as the binding's paramRef has the API server do, and gives back whether every run allows it,
// and the first refusal's message when one doesn't
func admit(t *testing.T, req admissionRequest) (bool, string) {
	t.Helper()
	params := req.params
	if len(params) == 0 {
		params = apiServices
	}
	for _, p := range params {
		if ok, msg := admitWith(t, req, p); !ok {
			return false, msg
		}
	}
	return true, ""
}

// admitWith runs the policy on req with one APIService as its parameter
func admitWith(t *testing.T, req admissionRequest, param any) (bool, string) {
	t.Helper()
	env := celEnv(t)
	p := Policy(celNames)
	op := req.operation
	if op == "" {
		op = "CREATE"
		if req.old != nil {
			op = "UPDATE"
		}
	}
	vars := map[string]any{
		"object":    asJSON(t, req.object),
		"oldObject": asJSON(t, req.old),
		"request": map[string]any{
			"userInfo":  map[string]any{"username": req.user},
			"resource":  map[string]any{"group": "rbac.authorization.k8s.io", "version": "v1", "resource": req.resource},
			"namespace": req.namespace, "operation": op,
		},
		"params": param,
	}
	eval := func(expr string) (any, error) {
		ast, iss := env.Compile(expr)
		if iss.Err() != nil {
			t.Fatalf("the policy's expression doesn't compile: %v\n%s", iss.Err(), expr)
		}
		// the API server's limit on one expression's runtime cost, in cel-go's units, which count a string function as 1 where the API server counts its length
		prg, err := env.Program(ast, celgo.CostLimit(1000000))
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := prg.Eval(vars)
		if err != nil {
			return nil, err
		}
		return out.Value(), nil
	}
	values := map[string]any{}
	vars["variables"] = values
	for _, m := range p.Spec.MatchConditions {
		v, err := eval(m.Expression)
		if err != nil {
			return false, "match condition " + m.Name + ": " + err.Error()
		}
		if v != true {
			return true, ""
		}
	}
	for _, v := range p.Spec.Variables {
		out, err := eval(v.Expression)
		if err != nil {
			// the API server fails a validation that reads a variable whose expression errs, which fails closed here as there
			return false, "variable " + v.Name + ": " + err.Error()
		}
		values[v.Name] = out
	}
	for _, v := range p.Spec.Validations {
		out, err := eval(v.Expression)
		if err != nil {
			return false, err.Error()
		}
		if out != true {
			msg := v.Message
			if v.MessageExpression != "" {
				m, err := eval(v.MessageExpression)
				if err != nil {
					t.Fatalf("the message doesn't evaluate: %v\n%s", err, v.MessageExpression)
				}
				msg, _ = m.(string)
			}
			return false, msg
		}
	}
	return true, ""
}

// typeMeta is an RBAC kind's type
func typeMeta(kind string) metav1.TypeMeta {
	return metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: kind}
}

// objectMeta names an object
func objectMeta(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name} }

// role is a ClusterRole named name with rules
func role(name string, rules ...rbacv1.PolicyRule) *rbacv1.ClusterRole {
	return &rbacv1.ClusterRole{TypeMeta: typeMeta("ClusterRole"), ObjectMeta: objectMeta(name), Rules: rules}
}

// read is a read of resources in groups
func read(groups []string, resources ...string) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{APIGroups: groups, Resources: resources, Verbs: []string{"get", "list", "watch"}}
}

// the requesters
var (
	admin  = "kubernetes-admin"
	syncer = celNames.SyncerUser()
)

// check that the syncer's role takes a read of named CRD resources, and refuses every rule past one, each alone and beside good rules, from the syncer and the admin alike
func TestCELCRDRole(t *testing.T) {
	good := read([]string{"shop.acme.example.com"}, "orders")
	if ok, msg := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: role("acme-crds", good)}); !ok {
		t.Fatalf("a read of orders was refused: %s", msg)
	}
	if ok, msg := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: role("acme-crds")}); !ok {
		t.Fatalf("a role with no rules was refused: %s", msg)
	}
	// rules null, as server-side apply leaves an empty list
	nullRules := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": map[string]any{"name": "acme-crds"}, "rules": nil}
	if ok, msg := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: nullRules}); !ok {
		t.Fatalf("a role with rules null was refused: %s", msg)
	}
	core := []string{""}
	g := func(group string) []string { return []string{group} }
	for name, r := range map[string]rbacv1.PolicyRule{
		"Secrets":                         read(core, "secrets"),
		"a core rule":                     read(core, "configmaps"),
		"a wildcard group":                read(g("*"), "deployments"),
		"a wildcard resource":             read(g("shop.acme.example.com"), "*"),
		"pods/exec":                       {APIGroups: core, Resources: []string{"pods/exec"}, Verbs: []string{"get"}},
		"a subresource":                   read(g("shop.acme.example.com"), "orders/status"),
		"a subresource wildcard":          read(g("shop.acme.example.com"), "*/scale"),
		"secrets in a CRD group":          read(g("vault.acme.example.com"), "secrets"),
		"Secrets in a CRD group":          read(g("vault.acme.example.com"), "Secrets"),
		"a write":                         {APIGroups: g("shop.acme.example.com"), Resources: []string{"orders"}, Verbs: []string{"get", "update"}},
		"a wildcard verb":                 {APIGroups: g("shop.acme.example.com"), Resources: []string{"orders"}, Verbs: []string{"*"}},
		"aks.clusterconfig.azure.com":     read(g("aks.clusterconfig.azure.com"), "extensionconfigs"),
		"clusterconfig.azure.com":         read(g("clusterconfig.azure.com"), "fluxconfigs"),
		"tap.linkerd.io":                  read(g("tap.linkerd.io"), "pods"),
		"a trailing-dot never group":      read(g("aks.clusterconfig.azure.com."), "extensionconfigs"),
		"an uppercase never group":        read(g("AKS.ClusterConfig.Azure.com"), "extensionconfigs"),
		"a subdomain of a never group":    read(g("x.clusterconfig.azure.com"), "things"),
		"a built-in group":                read(g("storage.k8s.io"), "storageclasses"),
		"a built-in group, uppercase":     read(g("Storage.K8s.io"), "storageclasses"),
		"a built-in group, trailing dot":  read(g("apps."), "deployments"),
		"a dotless group":                 read(g("acme"), "things"),
		"metrics.k8s.io":                  read(g("metrics.k8s.io"), "pods"),
		"a URL":                           {NonResourceURLs: []string{"/logs/*"}, Verbs: []string{"get"}},
		"a URL beside resources":          {APIGroups: g("shop.acme.example.com"), Resources: []string{"orders"}, NonResourceURLs: []string{"/metrics"}, Verbs: []string{"get"}},
		"no verbs":                        {APIGroups: g("shop.acme.example.com"), Resources: []string{"orders"}},
		"a second group in the same rule": read([]string{"shop.acme.example.com", "tap.linkerd.io"}, "orders"),
	} {
		for _, user := range []string{syncer, admin} {
			if ok, _ := admit(t, admissionRequest{user: user, resource: "clusterroles", object: role("acme-crds", r)}); ok {
				t.Errorf("%s by %s was let through", name, user)
			}
			if ok, _ := admit(t, admissionRequest{user: user, resource: "clusterroles", object: role("acme-crds", good, r)}); ok {
				t.Errorf("%s beside a good rule by %s was let through", name, user)
			}
		}
	}
	// the Gateway API's CRD group is under k8s.io and isn't the API server's own
	if ok, msg := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: role("acme-crds", read([]string{"gateway.networking.k8s.io"}, "gateways"))}); !ok {
		t.Errorf("the Gateway API's group was refused: %s", msg)
	}
	aggregated := role("acme-crds", good)
	aggregated.AggregationRule = &rbacv1.AggregationRule{}
	labeled := role("acme-crds", good)
	labeled.Labels = map[string]string{"rbac.authorization.k8s.io/aggregate-to-view": "true"}
	held := role("acme-crds", good)
	held.Finalizers = []string{"acme.example.com/hold"}
	owner := func(kind, name string, controller bool) *rbacv1.ClusterRole {
		r := role("acme-crds", good)
		r.OwnerReferences = []metav1.OwnerReference{{APIVersion: "rbac.authorization.k8s.io/v1", Kind: kind, Name: name, UID: "00000000-0000-0000-0000-000000000001", Controller: &controller}}
		return r
	}
	if ok, msg := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: owner("ClusterRoleBinding", "acme-crds", false)}); !ok {
		t.Errorf("the role owned by the chart's binding was refused: %s", msg)
	}
	for name, r := range map[string]*rbacv1.ClusterRole{"an aggregation rule": aggregated, "an aggregate-to-view label": labeled, "a finalizer": held,
		"another owner": owner("ConfigMap", "acme", false), "another binding as owner": owner("ClusterRoleBinding", "acme", false),
		"its binding as controller": owner("ClusterRoleBinding", "acme-crds", true)} {
		if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: r}); ok {
			t.Errorf("%s was let through", name)
		}
	}
}

// check that an update that only takes a finalizer off the syncer's role goes through, however its rules break the policy, so it can be deleted,
// and that one which changes a rule beside it doesn't
func TestCELOnlyRemoves(t *testing.T) {
	bad := role("acme-crds", read([]string{""}, "secrets"))
	bad.Finalizers = []string{"acme.example.com/hold"}
	freed := bad.DeepCopy()
	freed.Finalizers = nil
	if ok, msg := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: freed, old: bad}); !ok {
		t.Fatalf("taking the finalizer off was refused: %s", msg)
	}
	worse := freed.DeepCopy()
	worse.Rules = append(worse.Rules, read([]string{""}, "configmaps"))
	if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: worse, old: bad}); ok {
		t.Error("an update that took the finalizer off and added a rule was let through")
	}
	added := bad.DeepCopy()
	added.Finalizers = append(added.Finalizers, "acme.example.com/more")
	if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: added, old: bad}); ok {
		t.Error("an update that added a finalizer was let through")
	}
	// and a create is never one, whatever it holds
	if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: freed}); ok {
		t.Error("a create of a role with Secrets was let through")
	}
}

// readRole reads a ClusterRole from a YAML file and names it for the release the in-process policy is built for
func readRole(t *testing.T, path string) *rbacv1.ClusterRole {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r rbacv1.ClusterRole
	if err := yaml.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if r.Kind != "ClusterRole" || len(r.Rules) == 0 {
		t.Fatalf("%s holds no ClusterRole with rules", path)
	}
	r.Name = celNames.AgentRole()
	return &r
}

// check that a rollback to a chart before the role syncer still passes the policy while it's installed: helm rollback or helm upgrade applies the older chart's role,
// with its wildcard rule, over this chart's, before it deletes the policy, so wildcardOK has to admit the released roles themselves, not only one built like them
func TestCELRollbackToOlderChart(t *testing.T) {
	current := readRole(t, "../../deploy/agent/rbac.yaml")
	for _, r := range current.Rules {
		for _, x := range r.Resources {
			if x == "*" {
				t.Errorf("this chart's role grants every resource of %v, so the rollback below isn't from a wildcard-free role", r.APIGroups)
			}
		}
	}
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: current}); !ok {
		t.Errorf("this chart's role was refused: %s", msg)
	}
	for _, v := range []string{"v0.6.0", "v0.6.1"} {
		older := readRole(t, "testdata/rbac-"+v+".yaml")
		if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: older, old: current}); !ok {
			t.Errorf("a rollback to %s's role was refused: %s", v, msg)
		}
		if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: older}); !ok {
			t.Errorf("an install of %s's role with the policy in place was refused: %s", v, msg)
		}
		// and the allowance is that shape alone: the same wildcard as a third rule, or with the core group, is refused
		moved := older.DeepCopy()
		moved.Rules = append([]rbacv1.PolicyRule{moved.Rules[0], read([]string{"apps"}, "deployments")}, moved.Rules[1:]...)
		if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: moved, old: current}); ok {
			t.Errorf("%s's wildcard rule moved to the third rule was let through", v)
		}
		core := older.DeepCopy()
		core.Rules[1].APIGroups = append(core.Rules[1].APIGroups, "")
		if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: core, old: current}); ok {
			t.Errorf("%s's wildcard rule with the core group added was let through", v)
		}
	}
}

// check that the syncer may write only its own role, and the chart's role is held to the same rules, the core group allowed
func TestCELRequesterAndChartRole(t *testing.T) {
	good := read([]string{"shop.acme.example.com"}, "orders")
	if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: role("acme-not-the-syncers", good)}); ok {
		t.Error("the syncer wrote another ClusterRole")
	}
	if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterrolebindings", object: binding("acme-x", "cluster-admin")}); ok {
		t.Error("the syncer wrote a ClusterRoleBinding")
	}
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", read([]string{""}, "configmaps"), read([]string{"apps"}, "deployments"))}); !ok {
		t.Errorf("the chart's role was refused: %s", msg)
	}
	if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", read([]string{""}, "secrets"))}); ok {
		t.Error("the admin gave the chart's role Secrets")
	}
	// every resource of a group but the core one, as the charts before the syncer grant, so a rollback goes through,
	// but only as their second rule, after exactly the chart's core rule
	core := read([]string{""}, CoreResources...)
	star := read([]string{"apps", "cert-manager.io"}, "*")
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", core, star)}); !ok {
		t.Errorf("an older chart's role was refused: %s", msg)
	}
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", core, star, read([]string{"usage.acme.example.com"}, "reports"))}); !ok {
		t.Errorf("an older chart's role with a named resource after its wildcard rule was refused: %s", msg)
	}
	// v0.6.1's wildcard rule names a CRD group in clusterconfig.azure.com or tap.linkerd.io, which it didn't leave out, so a rollback to it goes through,
	// but its own never-read group, aks.clusterconfig.azure.com, stays refused, and the newer groups stay refused everywhere else
	v061 := read([]string{"apps", "clusterconfig.azure.com", "kubernetesconfiguration.clusterconfig.azure.com", "tap.linkerd.io"}, "*")
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", core, v061)}); !ok {
		t.Errorf("v0.6.1's role with a clusterconfig.azure.com CRD was refused: %s", msg)
	}
	for name, rules := range map[string][]rbacv1.PolicyRule{
		"aks.clusterconfig.azure.com in the wildcard rule":   {core, read([]string{"apps", "aks.clusterconfig.azure.com"}, "*")},
		"a subdomain of it in the wildcard rule":             {core, read([]string{"x.aks.clusterconfig.azure.com."}, "*")},
		"clusterconfig.azure.com by name":                    {core, read([]string{"clusterconfig.azure.com"}, "extensions")},
		"tap.linkerd.io by name after the wildcard":          {core, star, read([]string{"tap.linkerd.io"}, "taps")},
		"an aggregated API's group in the wildcard rule":     {core, read([]string{"apps", "subresources.kubevirt.io"}, "*")},
		"an aggregated API's group with a dot after":         {core, read([]string{"Subresources.KubeVirt.io."}, "*")},
		"a built-in aggregated group in the wildcard rule":   {core, read([]string{"metrics.k8s.io"}, "*")},
		"a built-in group v0.6.1 didn't read, as a wildcard": {core, read([]string{"events.k8s.io"}, "*")},
		"a built-in group with a dot after, as a wildcard":   {core, read([]string{"apps."}, "*")},
		"a group without a dot v0.6.1 didn't read":           {core, read([]string{"acme"}, "*")},
		"the root group": {core, read([]string{"."}, "*")},
	} {
		if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", rules...)}); ok {
			t.Errorf("the admin gave the chart's role %s", name)
		}
	}
	// a rollback to v0.6.1 with an aggregated API's group in rbac.extraApiGroups is refused with the step that gets past it
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", core, read([]string{"apps", "subresources.kubevirt.io"}, "*"))}); ok ||
		!strings.Contains(msg, "first run helm upgrade to v0.6.1 with that group taken out of rbac.extraApiGroups") ||
		!strings.Contains(msg, "if this was that second upgrade, the policy went only seconds ago, so run it again in a few seconds") {
		t.Errorf("the refused rollback's message doesn't name the step: %s", msg)
	}
	if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: role("acme-crds", read([]string{"clusterconfig.azure.com"}, "extensions"))}); ok {
		t.Error("the syncer's role took clusterconfig.azure.com")
	}
	// an aggregated API's resource named one by one is no wildcard, so an older chart's role takes an opt-in of it
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", core, star, read([]string{"metrics.k8s.io"}, "pods"))}); !ok {
		t.Errorf("an opted-in aggregated resource beside the wildcard rule was refused: %s", msg)
	}
	// with no aggregated API in the cluster, its group is a CRD's like any other
	local := []any{apiServices[0], map[string]any{"spec": map[string]any{"group": "subresources.kubevirt.io", "version": "v1"}}}
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", core, read([]string{"subresources.kubevirt.io"}, "*")), params: local}); !ok {
		t.Errorf("a CRD group no APIService hands to a Service was refused: %s", msg)
	}
	named := star
	named.ResourceNames = []string{"acme"}
	for name, rules := range map[string][]rbacv1.PolicyRule{
		"a wildcard after another core rule":                   {read([]string{""}, "configmaps"), star},
		"a wildcard as the third rule":                         {core, read([]string{"apps"}, "deployments"), star},
		"a wildcard as the first rule":                         {star, core},
		"a wildcard alone":                                     {star},
		"a wildcard with names":                                {core, named},
		"a wildcard beside a resource":                         {core, read([]string{"apps"}, "*", "deployments")},
		"a second wildcard":                                    {core, star, read([]string{"subresources.kubevirt.io"}, "*")},
		"a wildcard on the core rule's heels with a verb more": {{APIGroups: []string{""}, Resources: CoreResources, Verbs: []string{"get", "list", "watch", "create"}}, star},
	} {
		if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", rules...)}); ok {
			t.Errorf("the admin gave the chart's role %s", name)
		}
	}
	if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme-roles", core, star)}); ok {
		t.Error("the syncer's own role took the older chart's shape")
	}
	for name, r := range map[string]rbacv1.PolicyRule{
		"every core resource":             read([]string{""}, "*"),
		"every resource of core and apps": read([]string{"apps", ""}, "*"),
		"every resource of a never group": read([]string{"tap.linkerd.io"}, "*"),
		"every resource of every group":   read([]string{"*"}, "*"),
		"a subresource":                   read([]string{"apps"}, "deployments/scale"),
	} {
		if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme", r)}); ok {
			t.Errorf("the admin gave the chart's role %s", name)
		}
	}
	// and never the syncer's role
	if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: role("acme-crds", read([]string{"shop.acme.example.com"}, "*"))}); ok {
		t.Error("the syncer's role took every resource of a group")
	}
	// a role the policy isn't about is left alone
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role("acme-other", read([]string{""}, "secrets"))}); !ok {
		t.Errorf("an unrelated role was refused: %s", msg)
	}
}

// check that the syncer's own ClusterRole is pinned to the chart's rules, with no aggregation and only the chart's labels
func TestCELSyncerRole(t *testing.T) {
	r := role("acme-roles", SyncerRules(celNames)...)
	r.Labels = map[string]string{"app.kubernetes.io/name": "setdrift-agent", "helm.sh/chart": "setdrift-agent-0.7.0"}
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: r}); !ok {
		t.Fatalf("the chart's syncer role was refused: %s", msg)
	}
	for name, change := range map[string]func(*rbacv1.ClusterRole){
		"create on every ClusterRole":   func(r *rbacv1.ClusterRole) { r.Rules[3].ResourceNames = nil },
		"another role's name":           func(r *rbacv1.ClusterRole) { r.Rules[3].ResourceNames = []string{"cluster-admin"} },
		"bind":                          func(r *rbacv1.ClusterRole) { r.Rules[3].Verbs = append(r.Rules[3].Verbs, "bind") },
		"a write on the policy":         func(r *rbacv1.ClusterRole) { r.Rules[2].Verbs = []string{"get", "update"} },
		"another rule":                  func(r *rbacv1.ClusterRole) { r.Rules = append(r.Rules, read([]string{""}, "configmaps")) },
		"an aggregation rule":           func(r *rbacv1.ClusterRole) { r.AggregationRule = &rbacv1.AggregationRule{} },
		"an aggregate-to-admin label":   func(r *rbacv1.ClusterRole) { r.Labels["rbac.authorization.k8s.io/aggregate-to-admin"] = "true" },
		"a URL":                         func(r *rbacv1.ClusterRole) { r.Rules[0].NonResourceURLs = []string{"/metrics"} },
		"CRDs by every verb":            func(r *rbacv1.ClusterRole) { r.Rules[0].Verbs = []string{"*"} },
		"the policy in any name at all": func(r *rbacv1.ClusterRole) { r.Rules[2].ResourceNames = nil },
	} {
		c := r.DeepCopy()
		change(c)
		if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: c}); ok {
			t.Errorf("%s in the syncer's role was let through", name)
		}
	}
}

// binding is a ClusterRoleBinding named name to the ClusterRole roleName, with subjects
func binding(name, roleName string, subjects ...rbacv1.Subject) *rbacv1.ClusterRoleBinding {
	return &rbacv1.ClusterRoleBinding{TypeMeta: typeMeta("ClusterRoleBinding"), ObjectMeta: objectMeta(name),
		RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: roleName}, Subjects: subjects}
}

// check that only the chart's bindings may name the agent or the syncer, by any subject form, a RoleBinding's ServiceAccount without a namespace included
func TestCELBindings(t *testing.T) {
	sa := func(name, ns string) rbacv1.Subject {
		return rbacv1.Subject{Kind: "ServiceAccount", Name: name, Namespace: ns}
	}
	for _, b := range []*rbacv1.ClusterRoleBinding{
		binding("acme", "acme", sa("acme", "shop")),
		binding("acme-crds", "acme-crds", sa("acme", "shop")),
		binding("acme-roles", "acme-roles", sa("acme-roles", "shop")),
	} {
		if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterrolebindings", object: b}); !ok {
			t.Errorf("the chart's binding %s was refused: %s", b.Name, msg)
		}
	}
	forms := map[string]rbacv1.Subject{
		"the agent's ServiceAccount":  sa("acme", "shop"),
		"the syncer's ServiceAccount": sa("acme-roles", "shop"),
		"the agent's user name":       {Kind: "User", APIGroup: rbacv1.GroupName, Name: "system:serviceaccount:shop:acme"},
		"the syncer's user name":      {Kind: "User", APIGroup: rbacv1.GroupName, Name: "system:serviceaccount:shop:acme-roles"},
		"the namespace's group":       {Kind: "Group", APIGroup: rbacv1.GroupName, Name: "system:serviceaccounts:shop"},
	}
	for name, s := range forms {
		if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterrolebindings", object: binding("acme-admin", "cluster-admin", s)}); ok {
			t.Errorf("a ClusterRoleBinding to cluster-admin naming %s was let through", name)
		}
		rb := &rbacv1.RoleBinding{TypeMeta: typeMeta("RoleBinding"), ObjectMeta: objectMeta("acme-admin"),
			RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "admin"}, Subjects: []rbacv1.Subject{s}}
		rb.Namespace = "shop"
		if ok, _ := admit(t, admissionRequest{user: admin, resource: "rolebindings", namespace: "shop", object: rb}); ok {
			t.Errorf("a RoleBinding to admin naming %s was let through", name)
		}
	}
	// a ServiceAccount without a namespace, or an empty one, takes the RoleBinding's, here the release's
	for _, ns := range []string{"", "-"} {
		subject := sa("acme-roles", "")
		rb := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": map[string]any{"name": "acme-admin", "namespace": "shop"},
			"roleRef":  map[string]any{"apiGroup": rbacv1.GroupName, "kind": "ClusterRole", "name": "admin"},
			"subjects": []any{map[string]any{"kind": subject.Kind, "name": subject.Name}}}
		if ns == "" {
			rb["subjects"] = []any{map[string]any{"kind": subject.Kind, "name": subject.Name, "namespace": ""}}
		}
		if ok, _ := admit(t, admissionRequest{user: admin, resource: "rolebindings", namespace: "shop", object: rb}); ok {
			t.Errorf("a RoleBinding in shop naming the syncer's ServiceAccount without a namespace (%q) was let through", ns)
		}
		// in another namespace it's another ServiceAccount, of the same name, and is left alone
		rb["metadata"] = map[string]any{"name": "acme-admin", "namespace": "billing"}
		if ok, msg := admit(t, admissionRequest{user: admin, resource: "rolebindings", namespace: "billing", object: rb}); !ok {
			t.Errorf("a RoleBinding in billing naming its own acme-roles was refused: %s", msg)
		}
	}
	// a chart binding name taken for anything else, or a chart binding with a second subject
	if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterrolebindings", object: binding("acme-roles", "cluster-admin", sa("default", "default"))}); ok {
		t.Error("a binding named acme-roles to cluster-admin was let through")
	}
	if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterrolebindings", object: binding("acme", "acme", sa("acme", "shop"), sa("default", "default"))}); ok {
		t.Error("the chart's binding with a second subject was let through")
	}
	if ok, msg := admit(t, admissionRequest{user: admin, resource: "clusterrolebindings", object: binding("other", "view", sa("default", "default"))}); !ok {
		t.Errorf("an unrelated binding was refused: %s", msg)
	}
}

// check the clauses one mutation of the policy at a time could drop unseen: each verb past a read alone, each owner field,
// a never-read group that differs only in case, a rule with no group, and an update that keeps the rules but adds what onlyRemoves must refuse
func TestCELEachClause(t *testing.T) {
	good := read([]string{"shop.acme.example.com"}, "orders")
	for _, v := range []string{"create", "update", "patch", "delete", "deletecollection", "impersonate", "bind", "escalate", "use", "proxy", "approve", "sign"} {
		r := rbacv1.PolicyRule{APIGroups: []string{"shop.acme.example.com"}, Resources: []string{"orders"}, Verbs: []string{v}}
		for _, name := range []string{"acme-crds", "acme"} {
			if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role(name, r)}); ok {
				t.Errorf("%s alone in %s was let through", v, name)
			}
		}
	}
	for _, g := range []string{"Tap.Linkerd.io", "ClusterConfig.Azure.com", "AKS.CLUSTERCONFIG.AZURE.COM", "Tap.Linkerd.io."} {
		for _, name := range []string{"acme-crds", "acme"} {
			if ok, _ := admit(t, admissionRequest{user: admin, resource: "clusterroles", object: role(name, read([]string{g}, "things"))}); ok {
				t.Errorf("the never-read group %s in %s was let through", g, name)
			}
		}
	}
	noGroup := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": map[string]any{"name": "acme-crds"},
		"rules": []any{map[string]any{"apiGroups": []any{}, "resources": []any{"orders"}, "verbs": []any{"get"}}}}
	if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: noGroup}); ok {
		t.Error("a rule with an empty list of groups was let through")
	}
	yes, no := true, false
	ref := func(apiVersion, kind, name, uid string, block *bool) metav1.OwnerReference {
		return metav1.OwnerReference{APIVersion: apiVersion, Kind: kind, Name: name, UID: types.UID(uid), Controller: &no, BlockOwnerDeletion: block}
	}
	for name, refs := range map[string][]metav1.OwnerReference{
		"a ConfigMap of its binding's name":   {ref("v1", "ConfigMap", "acme-crds", "1", nil)},
		"a Role of its binding's name":        {ref("rbac.authorization.k8s.io/v1", "Role", "acme-crds", "1", nil)},
		"another API version":                 {ref("rbac.authorization.k8s.io/v1beta1", "ClusterRoleBinding", "acme-crds", "1", nil)},
		"blockOwnerDeletion":                  {ref("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "acme-crds", "1", &yes)},
		"two owners, both its binding's name": {ref("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "acme-crds", "1", nil), ref("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "acme-crds", "2", nil)},
	} {
		r := role("acme-crds", good)
		r.OwnerReferences = refs
		if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: r}); ok {
			t.Errorf("an owner, %s, was let through", name)
		}
	}
	ok1 := role("acme-crds", good)
	ok1.OwnerReferences = []metav1.OwnerReference{ref("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "acme-crds", "1", &no)}
	if ok, msg := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: ok1}); !ok {
		t.Errorf("its binding as owner, blockOwnerDeletion false, was refused: %s", msg)
	}
	// an update that keeps a held role's bad rules and adds anything is no removal, so it's judged whole, and refused
	old := role("acme-crds", read([]string{""}, "secrets"))
	old.Finalizers = []string{"acme.example.com/hold"}
	for name, change := range map[string]func(*rbacv1.ClusterRole){
		"an aggregation rule": func(r *rbacv1.ClusterRole) { r.AggregationRule = &rbacv1.AggregationRule{} },
		"an aggregate-to-view label": func(r *rbacv1.ClusterRole) {
			r.Labels = map[string]string{"rbac.authorization.k8s.io/aggregate-to-view": "true"}
		},
		"a changed label": func(r *rbacv1.ClusterRole) { r.Labels = map[string]string{"app.kubernetes.io/name": "other"} },
		"an owner": func(r *rbacv1.ClusterRole) {
			r.OwnerReferences = []metav1.OwnerReference{ref("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "acme-crds", "1", nil)}
		},
		"a finalizer": func(r *rbacv1.ClusterRole) { r.Finalizers = append(r.Finalizers, "acme.example.com/more") },
	} {
		o := old.DeepCopy()
		if name == "a changed label" {
			o.Labels = map[string]string{"app.kubernetes.io/name": "setdrift-agent"}
		}
		c := o.DeepCopy()
		change(c)
		if ok, _ := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: c, old: o}); ok {
			t.Errorf("an update that kept the rules and added %s was let through", name)
		}
	}
}

// check that a role of thousands of groups, each with four resources, evaluates within the cost limit the API server gives one expression,
// as the syncer writes for a cluster of that many CRD groups; the kind run checks the same against a real API server, whose costs differ
func TestCELCost(t *testing.T) {
	var rules []rbacv1.PolicyRule
	for i := range 3000 {
		rules = append(rules, read([]string{fmt.Sprintf("g%d.shop.acme.example.com", i)}, "orders", "carts", "payments", "refunds"))
	}
	if ok, msg := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: role("acme-crds", rules...)}); !ok {
		t.Fatalf("a role of 3000 groups was refused: %s", msg)
	}
}

// check that every message the policy can give evaluates and names the policy's reason, so a refusal always says why
func TestCELMessages(t *testing.T) {
	_, msg := admit(t, admissionRequest{user: syncer, resource: "clusterroles", object: role("acme-crds", read([]string{""}, "secrets"))})
	if !strings.Contains(msg, "may only get, list and watch named resources") {
		t.Errorf("the refusal says %q", msg)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
