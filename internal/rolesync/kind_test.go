// tests the role syncer and its admission policy against a real API server, the kind cluster test/e2e/rolesync.sh makes with the chart installed
// it runs only when ROLESYNC_KUBECONFIG names that cluster, the release setdrift-agent, or ROLESYNC_RELEASE, in setdrift
// the first two subtests prove what the design rests on, escalate limited to a name and matchConditions that see the requester; the rest stop if either fails

package rolesync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	rbacv1ac "k8s.io/client-go/applyconfigurations/rbac/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"setdrift.io/setdrift-engine/internal/discover"
)

// kindNames are the release the script installs, setdrift-agent or ROLESYNC_RELEASE
var kindNames = Names{Release: cmpOr(os.Getenv("ROLESYNC_RELEASE"), "setdrift-agent"), Namespace: "setdrift"}

// cmpOr gives back s, or def when s is empty
func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// kindEnv is what every subtest uses: the admin's clients, the syncer's and the agent's, each impersonated by the admin
type kindEnv struct {
	admin, syncer, agent *kubernetes.Clientset
	adminDyn             dynamic.Interface
	syncerCfg            *rest.Config
}

// as gives back a config impersonating ServiceAccount sa in the release's namespace, with the groups its token carries
func as(cfg *rest.Config, sa string) *rest.Config {
	c := rest.CopyConfig(cfg)
	c.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:" + kindNames.Namespace + ":" + sa,
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + kindNames.Namespace, "system:authenticated"}}
	return c
}

// syncerFor gives back a Syncer running as the syncer's ServiceAccount
func (e *kindEnv) syncerFor(t *testing.T) *Syncer {
	t.Helper()
	dyn, err := dynamic.NewForConfig(e.syncerCfg)
	if err != nil {
		t.Fatal(err)
	}
	return &Syncer{Names: kindNames, CRDGroups: true, Admission: e.syncer.AdmissionregistrationV1(), RBAC: e.syncer.RbacV1(),
		Dynamic: dyn, OpenAPI: e.syncer.Discovery().RESTClient(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// can asks a SelfSubjectAccessReview as c whether it may verb the group's resource
func can(t *testing.T, c *kubernetes.Clientset, verb, group, resource string) bool {
	t.Helper()
	r, err := c.AuthorizationV1().SelfSubjectAccessReviews().Create(context.Background(), &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{Verb: verb, Group: group, Resource: resource}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return r.Status.Allowed
}

// crdGVR is the CRDs' resource
var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// structural is a schema the syncer grants on its own, every field typed and none named like a credential
var structural = map[string]any{"type": "object", "properties": map[string]any{
	"spec": map[string]any{"type": "object", "properties": map[string]any{"size": map[string]any{"type": "integer"}, "owner": map[string]any{"type": "string"}}}}}

// makeCRD creates a namespaced CRD with one served version of a structural schema and waits until it's established
func (e *kindEnv) makeCRD(t *testing.T, group, plural, kind string) {
	t.Helper()
	e.makeCRDWith(t, group, plural, kind, structural)
}

// makeCRDWith creates a namespaced CRD with one served version of the schema and waits until it's established
func (e *kindEnv) makeCRDWith(t *testing.T, group, plural, kind string, openAPIV3Schema map[string]any) {
	t.Helper()
	ctx := context.Background()
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]any{"name": plural + "." + group},
		"spec": map[string]any{"group": group, "scope": "Namespaced",
			"names": map[string]any{"plural": plural, "singular": strings.ToLower(kind), "kind": kind, "listKind": kind + "List"},
			"versions": []any{map[string]any{"name": "v1", "served": true, "storage": true,
				"schema":       map[string]any{"openAPIV3Schema": openAPIV3Schema},
				"subresources": map[string]any{"status": map[string]any{}}}}},
	}}
	if _, err := e.adminDyn.Resource(crdGVR).Create(ctx, obj, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("creating the CRD %s.%s: %v", plural, group, err)
	}
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		got, err := e.adminDyn.Resource(crdGVR).Get(ctx, plural+"."+group, metav1.GetOptions{})
		if err == nil {
			conds, _, _ := unstructured.NestedSlice(got.Object, "status", "conditions")
			if slices.ContainsFunc(conds, func(c any) bool {
				m, _ := c.(map[string]any)
				return m["type"] == "Established" && m["status"] == "True"
			}) {
				// discovery catches up a moment after the CRD is established
				time.Sleep(2 * time.Second)
				return
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("the CRD %s.%s never became established", plural, group)
}

// dropCRD deletes a CRD and waits until it's gone
func (e *kindEnv) dropCRD(t *testing.T, name string) {
	t.Helper()
	ctx := context.Background()
	_ = e.adminDyn.Resource(crdGVR).Delete(ctx, name, metav1.DeleteOptions{})
	for i := 0; i < 60; i++ {
		if _, err := e.adminDyn.Resource(crdGVR).Get(ctx, name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			time.Sleep(2 * time.Second)
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("the CRD %s was never deleted", name)
}

// refusedByPolicy tells if err is the admission policy's refusal, not RBAC's
func refusedByPolicy(err error) bool {
	return err != nil && apierrors.IsForbidden(err) && strings.Contains(err.Error(), "ValidatingAdmissionPolicy")
}

// applyCRDRole applies rules to the syncer's role as the syncer, under its field manager, as a compromised syncer would
func (e *kindEnv) applyCRDRole(rules []rbacv1.PolicyRule, labels map[string]string, aggregate bool) error {
	ac := rbacv1ac.ClusterRole(kindNames.CRDRole()).WithLabels(labels)
	ac.Rules = []rbacv1ac.PolicyRuleApplyConfiguration{}
	for _, r := range rules {
		pr := rbacv1ac.PolicyRule().WithVerbs(r.Verbs...)
		if r.APIGroups != nil {
			pr.WithAPIGroups(r.APIGroups...)
		}
		if r.Resources != nil {
			pr.WithResources(r.Resources...)
		}
		if r.NonResourceURLs != nil {
			pr.WithNonResourceURLs(r.NonResourceURLs...)
		}
		ac.WithRules(pr)
	}
	if aggregate {
		ac.WithAggregationRule(rbacv1ac.AggregationRule().WithClusterRoleSelectors(metav1ac.LabelSelector().WithMatchLabels(map[string]string{"rbac.authorization.k8s.io/aggregate-to-admin": "true"})))
	}
	_, err := e.syncer.RbacV1().ClusterRoles().Apply(context.Background(), ac, metav1.ApplyOptions{FieldManager: FieldManager, Force: true})
	return err
}

// syncerLabels are the labels the syncer sets on its role
var syncerLabels = map[string]string{"app.kubernetes.io/name": "setdrift-agent", "app.kubernetes.io/instance": kindNames.Release, "app.kubernetes.io/managed-by": FieldManager}

// check each layer of the role syncer's design on a real API server, in order
func TestRoleSyncKind(t *testing.T) {
	path := os.Getenv("ROLESYNC_KUBECONFIG")
	if path == "" {
		t.Skip("ROLESYNC_KUBECONFIG is unset, test/e2e/rolesync.sh sets it")
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		t.Fatal(err)
	}
	e := &kindEnv{admin: kubernetes.NewForConfigOrDie(cfg), adminDyn: dynamic.NewForConfigOrDie(cfg), syncerCfg: as(cfg, kindNames.Syncer())}
	e.syncer = kubernetes.NewForConfigOrDie(e.syncerCfg)
	e.agent = kubernetes.NewForConfigOrDie(as(cfg, kindNames.Release))
	ctx := context.Background()
	core := []string{""}

	// the design rests on these two, so a failure stops the test here
	ok := t.Run("escalate limited to the role's name lets the syncer grant reads it doesn't hold", func(t *testing.T) {
		e.makeCRD(t, "shop.acme.example.com", "orders", "Order")
		if can(t, e.syncer, "list", "shop.acme.example.com", "orders") {
			t.Fatal("the syncer can list orders itself, so this proves nothing")
		}
		// a create through server-side apply, then an update, both grant what the syncer can't read
		_ = e.admin.RbacV1().ClusterRoles().Delete(ctx, kindNames.CRDRole(), metav1.DeleteOptions{})
		for i := 0; i < 2; i++ {
			if _, err := e.syncerFor(t).Run(ctx); err != nil {
				t.Fatalf("sync %d as the syncer: %v", i+1, err)
			}
		}
		if !can(t, e.agent, "list", "shop.acme.example.com", "orders") {
			t.Fatal("after the sync the agent can't list orders")
		}
		// and create is limited to the name too, so the syncer can't make another ClusterRole even empty
		if _, err := e.syncer.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "acme-other"}}, metav1.CreateOptions{}); err == nil {
			_ = e.admin.RbacV1().ClusterRoles().Delete(ctx, "acme-other", metav1.DeleteOptions{})
			t.Fatal("the syncer created a ClusterRole other than its own")
		}
		// and a role it isn't named on can't be escalated: the syncer can't write the agent's own role
		_, err := e.syncer.RbacV1().ClusterRoles().Apply(ctx, rbacv1ac.ClusterRole(kindNames.AgentRole()).WithRules(
			rbacv1ac.PolicyRule().WithAPIGroups("shop.acme.example.com").WithResources("orders").WithVerbs("get")),
			metav1.ApplyOptions{FieldManager: "test", Force: true})
		if err == nil {
			t.Fatal("the syncer wrote the agent's own ClusterRole")
		}
	}) && t.Run("matchConditions see the requester", func(t *testing.T) {
		// the chart limits even the syncer's create to its role's name, so RBAC alone refuses another; to see the policy's requester rule refuse it,
		// the syncer is given create on every ClusterRole for this subtest, through a binding made while the policy's binding is out, since the policy refuses it otherwise
		binds := e.admin.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings()
		saved, err := binds.Get(ctx, kindNames.Policy(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := binds.Delete(ctx, kindNames.Policy(), metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Second)
		probe := "acme-probe-create"
		_, err = e.admin.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: probe},
			Rules: []rbacv1.PolicyRule{{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterroles"}, Verbs: []string{"create"}}}}, metav1.CreateOptions{})
		if err == nil {
			_, err = e.admin.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: probe},
				RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: probe},
				Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: kindNames.Syncer(), Namespace: kindNames.Namespace}}}, metav1.CreateOptions{})
		}
		b := saved.DeepCopy()
		b.ResourceVersion, b.UID = "", ""
		if _, rerr := binds.Create(ctx, b, metav1.CreateOptions{}); rerr != nil {
			t.Fatalf("restoring the policy binding: %v", rerr)
		}
		defer func() {
			_ = e.admin.RbacV1().ClusterRoleBindings().Delete(ctx, probe, metav1.DeleteOptions{})
			_ = e.admin.RbacV1().ClusterRoles().Delete(ctx, probe, metav1.DeleteOptions{})
		}()
		if err != nil {
			t.Fatalf("granting the syncer create: %v", err)
		}
		time.Sleep(3 * time.Second)
		if !can(t, e.syncer, "create", rbacv1.GroupName, "clusterroles") {
			t.Fatal("the probe binding didn't give the syncer create")
		}
		_, err = e.syncer.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "acme-not-the-syncers"}}, metav1.CreateOptions{})
		if !refusedByPolicy(err) || !strings.Contains(err.Error(), "may write only the ClusterRole "+kindNames.CRDRole()) {
			_ = e.admin.RbacV1().ClusterRoles().Delete(ctx, "acme-not-the-syncers", metav1.DeleteOptions{})
			t.Fatalf("the syncer's create of another ClusterRole wasn't refused by the policy's requester rule: %v", err)
		}
		// the same create by someone else passes, so the refusal is keyed on who asks
		if _, err := e.admin.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "acme-not-the-syncers"}}, metav1.CreateOptions{}); err != nil {
			t.Fatalf("the admin's create was refused: %v", err)
		}
		_ = e.admin.RbacV1().ClusterRoles().Delete(ctx, "acme-not-the-syncers", metav1.DeleteOptions{})
	})
	if !ok {
		t.Fatal("the design's two assumptions didn't hold, so the rest isn't run; the design goes back to its owner")
	}

	t.Run("the policy refuses every rule past a read of named resources in the syncer's role", func(t *testing.T) {
		read := []string{"get", "list", "watch"}
		for name, c := range map[string]struct {
			rules     []rbacv1.PolicyRule
			labels    map[string]string
			aggregate bool
		}{
			"Secrets":                       {rules: []rbacv1.PolicyRule{{APIGroups: core, Resources: []string{"secrets"}, Verbs: read}}},
			"a core rule":                   {rules: []rbacv1.PolicyRule{{APIGroups: core, Resources: []string{"configmaps"}, Verbs: read}}},
			"a wildcard group":              {rules: []rbacv1.PolicyRule{{APIGroups: []string{"*"}, Resources: []string{"deployments"}, Verbs: read}}},
			"a wildcard resource":           {rules: []rbacv1.PolicyRule{{APIGroups: []string{"apps"}, Resources: []string{"*"}, Verbs: read}}},
			"pods/exec":                     {rules: []rbacv1.PolicyRule{{APIGroups: core, Resources: []string{"pods/exec"}, Verbs: []string{"get"}}}},
			"a subresource in a CRD group":  {rules: []rbacv1.PolicyRule{{APIGroups: []string{"shop.acme.example.com"}, Resources: []string{"orders/status"}, Verbs: read}}},
			"a subresource wildcard":        {rules: []rbacv1.PolicyRule{{APIGroups: []string{"shop.acme.example.com"}, Resources: []string{"*/scale"}, Verbs: read}}},
			"a resource named secrets":      {rules: []rbacv1.PolicyRule{{APIGroups: []string{"vault.acme.example.com"}, Resources: []string{"secrets"}, Verbs: read}}},
			"a resource named Secrets":      {rules: []rbacv1.PolicyRule{{APIGroups: []string{"vault.acme.example.com"}, Resources: []string{"Secrets"}, Verbs: read}}},
			"a write":                       {rules: []rbacv1.PolicyRule{{APIGroups: []string{"shop.acme.example.com"}, Resources: []string{"orders"}, Verbs: []string{"get", "update"}}}},
			"a wildcard verb":               {rules: []rbacv1.PolicyRule{{APIGroups: []string{"shop.acme.example.com"}, Resources: []string{"orders"}, Verbs: []string{"*"}}}},
			"aks.clusterconfig.azure.com":   {rules: []rbacv1.PolicyRule{{APIGroups: []string{"aks.clusterconfig.azure.com"}, Resources: []string{"extensionconfigs"}, Verbs: read}}},
			"clusterconfig.azure.com":       {rules: []rbacv1.PolicyRule{{APIGroups: []string{"clusterconfig.azure.com"}, Resources: []string{"fluxconfigs"}, Verbs: read}}},
			"tap.linkerd.io":                {rules: []rbacv1.PolicyRule{{APIGroups: []string{"tap.linkerd.io"}, Resources: []string{"pods"}, Verbs: read}}},
			"a trailing-dot never group":    {rules: []rbacv1.PolicyRule{{APIGroups: []string{"aks.clusterconfig.azure.com."}, Resources: []string{"extensionconfigs"}, Verbs: read}}},
			"an uppercase never group":      {rules: []rbacv1.PolicyRule{{APIGroups: []string{"AKS.ClusterConfig.Azure.com"}, Resources: []string{"extensionconfigs"}, Verbs: read}}},
			"a subdomain of a never group":  {rules: []rbacv1.PolicyRule{{APIGroups: []string{"x.clusterconfig.azure.com"}, Resources: []string{"things"}, Verbs: read}}},
			"a URL":                         {rules: []rbacv1.PolicyRule{{NonResourceURLs: []string{"/logs/*"}, Verbs: []string{"get"}}}},
			"a built-in group":              {rules: []rbacv1.PolicyRule{{APIGroups: []string{"storage.k8s.io"}, Resources: []string{"storageclasses"}, Verbs: read}}},
			"a dotless group":               {rules: []rbacv1.PolicyRule{{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, Verbs: read}}},
			"an aggregationRule":            {aggregate: true},
			"an aggregate-to-view label":    {labels: map[string]string{"rbac.authorization.k8s.io/aggregate-to-view": "true"}},
			"one bad rule among good rules": {rules: []rbacv1.PolicyRule{{APIGroups: []string{"shop.acme.example.com"}, Resources: []string{"orders"}, Verbs: read}, {APIGroups: core, Resources: []string{"secrets"}, Verbs: read}}},
		} {
			labels := syncerLabels
			if c.labels != nil {
				labels = c.labels
			}
			if err := e.applyCRDRole(c.rules, labels, c.aggregate); !refusedByPolicy(err) {
				t.Errorf("%s: the syncer's write wasn't refused by the policy: %v", name, err)
			}
		}
		// the same write, a read of named CRD resources, passes
		if err := e.applyCRDRole([]rbacv1.PolicyRule{{APIGroups: []string{"shop.acme.example.com"}, Resources: []string{"orders"}, Verbs: read}}, syncerLabels, false); err != nil {
			t.Errorf("a read of orders was refused: %v", err)
		}
		// and the admin is held to the same rules on the chart's own role
		role, err := e.admin.RbacV1().ClusterRoles().Get(ctx, kindNames.AgentRole(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		role.Rules = append(role.Rules, rbacv1.PolicyRule{APIGroups: core, Resources: []string{"secrets"}, Verbs: []string{"get"}})
		if _, err := e.admin.RbacV1().ClusterRoles().Update(ctx, role, metav1.UpdateOptions{}); !refusedByPolicy(err) {
			t.Errorf("the admin added Secrets to the agent's ClusterRole: %v", err)
		}
	})

	t.Run("the syncer writes nothing but its own role", func(t *testing.T) {
		if _, err := e.syncer.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "acme-syncer-admin"},
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
			Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: kindNames.Release, Namespace: kindNames.Namespace}}}, metav1.CreateOptions{}); err == nil {
			t.Error("the syncer created a ClusterRoleBinding")
		}
		if _, err := e.syncer.RbacV1().Roles(kindNames.Namespace).Create(ctx, &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: "acme"}}, metav1.CreateOptions{}); err == nil {
			t.Error("the syncer created a Role")
		}
		if err := e.syncer.RbacV1().ClusterRoles().Delete(ctx, kindNames.AgentRole(), metav1.DeleteOptions{}); err == nil {
			t.Error("the syncer deleted the agent's ClusterRole")
		}
		if can(t, e.syncer, "list", "shop.acme.example.com", "orders") || can(t, e.syncer, "get", "", "secrets") || can(t, e.syncer, "list", "", "configmaps") {
			t.Error("the syncer can read objects, not only definitions")
		}
		for _, r := range []string{"validatingadmissionpolicies", "validatingadmissionpolicybindings"} {
			for _, v := range []string{"update", "patch", "delete", "create"} {
				if can(t, e.syncer, v, "admissionregistration.k8s.io", r) {
					t.Errorf("the syncer can %s %s", v, r)
				}
			}
		}
	})

	t.Run("the policy refuses every binding that names the agent or the syncer but the chart's", func(t *testing.T) {
		admin := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"}
		sa := func(name string) rbacv1.Subject {
			return rbacv1.Subject{Kind: "ServiceAccount", Name: name, Namespace: kindNames.Namespace}
		}
		for name, subj := range map[string]rbacv1.Subject{
			"the agent's ServiceAccount":  sa(kindNames.Release),
			"the agent's user name":       {Kind: "User", APIGroup: rbacv1.GroupName, Name: kindNames.AgentUser()},
			"the namespace's group":       {Kind: "Group", APIGroup: rbacv1.GroupName, Name: kindNames.NamespaceGroup()},
			"the syncer's ServiceAccount": sa(kindNames.Syncer()),
			"the syncer's user name":      {Kind: "User", APIGroup: rbacv1.GroupName, Name: kindNames.SyncerUser()},
		} {
			_, err := e.admin.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "acme-extra"},
				RoleRef: admin, Subjects: []rbacv1.Subject{subj}}, metav1.CreateOptions{})
			if !refusedByPolicy(err) {
				_ = e.admin.RbacV1().ClusterRoleBindings().Delete(ctx, "acme-extra", metav1.DeleteOptions{})
				t.Errorf("a ClusterRoleBinding naming %s wasn't refused: %v", name, err)
			}
			_, err = e.admin.RbacV1().RoleBindings("default").Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "acme-extra"},
				RoleRef: admin, Subjects: []rbacv1.Subject{subj}}, metav1.CreateOptions{})
			if !refusedByPolicy(err) {
				_ = e.admin.RbacV1().RoleBindings("default").Delete(ctx, "acme-extra", metav1.DeleteOptions{})
				t.Errorf("a RoleBinding naming %s wasn't refused: %v", name, err)
			}
		}
		// a RoleBinding in the release's namespace naming either ServiceAccount without a namespace, which takes the binding's
		for _, who := range []string{kindNames.Release, kindNames.Syncer()} {
			_, err := e.admin.RbacV1().RoleBindings(kindNames.Namespace).Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "acme-extra"},
				RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "admin"}, Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: who}}}, metav1.CreateOptions{})
			if !refusedByPolicy(err) {
				_ = e.admin.RbacV1().RoleBindings(kindNames.Namespace).Delete(ctx, "acme-extra", metav1.DeleteOptions{})
				t.Errorf("a RoleBinding in %s naming %s without a namespace wasn't refused: %v", kindNames.Namespace, who, err)
			}
		}
		// the syncer's own role holds the chart's rules, exactly
		sr, err := e.admin.RbacV1().ClusterRoles().Get(ctx, kindNames.Syncer(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		wider := sr.DeepCopy()
		wider.Rules = append(wider.Rules, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"serviceaccounts/token"}, Verbs: []string{"create"}})
		if _, err := e.admin.RbacV1().ClusterRoles().Update(ctx, wider, metav1.UpdateOptions{}); !refusedByPolicy(err) {
			t.Errorf("the syncer's role took a rule past the chart's: %v", err)
		}
		// a chart binding's name with another role or subject, and the agent tucked in beside another subject
		for name, b := range map[string]*rbacv1.ClusterRoleBinding{
			"the syncer's binding name to cluster-admin": {ObjectMeta: metav1.ObjectMeta{Name: kindNames.Syncer() + "-x"}, RoleRef: admin, Subjects: []rbacv1.Subject{sa(kindNames.Release), sa("default")}},
		} {
			if _, err := e.admin.RbacV1().ClusterRoleBindings().Create(ctx, b, metav1.CreateOptions{}); !refusedByPolicy(err) {
				_ = e.admin.RbacV1().ClusterRoleBindings().Delete(ctx, b.Name, metav1.DeleteOptions{})
				t.Errorf("%s wasn't refused: %v", name, err)
			}
		}
		// a binding for anyone else passes, so the policy stays out of the cluster's other RBAC
		_, err = e.admin.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "acme-view"},
			RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "view"}, Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "default", Namespace: "default"}}}, metav1.CreateOptions{})
		if err != nil {
			t.Errorf("an unrelated binding was refused: %v", err)
		}
		_ = e.admin.RbacV1().ClusterRoleBindings().Delete(ctx, "acme-view", metav1.DeleteOptions{})
	})

	t.Run("a new CRD is readable after one sync, and its rule goes with it", func(t *testing.T) {
		e.makeCRD(t, "fleet.acme.example.com", "widgets", "Widget")
		e.makeCRD(t, "aks.clusterconfig.azure.com", "extensionconfigs", "ExtensionConfig")
		e.makeCRD(t, "vault.acme.example.com", "secrets", "Secret")
		e.makeCRD(t, "vault.acme.example.com", "policies", "Policy")
		if can(t, e.agent, "list", "fleet.acme.example.com", "widgets") {
			t.Fatal("the agent could list widgets before the sync")
		}
		skips, err := e.syncerFor(t).Run(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !can(t, e.agent, "list", "fleet.acme.example.com", "widgets") || !can(t, e.agent, "watch", "fleet.acme.example.com", "widgets") {
			t.Error("after one sync the agent can't list and watch widgets")
		}
		if can(t, e.agent, "get", "fleet.acme.example.com", "widgets/status") || can(t, e.agent, "list", "aks.clusterconfig.azure.com", "extensionconfigs") ||
			can(t, e.agent, "list", "vault.acme.example.com", "secrets") {
			t.Error("the agent can read a subresource, a never-read group or a resource named secrets")
		}
		if !can(t, e.agent, "list", "vault.acme.example.com", "policies") {
			t.Error("one refused resource stopped the rest of its group")
		}
		if !skipped(skips, "aks.clusterconfig.azure.com", "") || !skipped(skips, "vault.acme.example.com", "secrets") {
			t.Errorf("the skips don't name the refused group and resource: %v", skips)
		}
		e.dropCRD(t, "widgets.fleet.acme.example.com")
		if _, err := e.syncerFor(t).Run(ctx); err != nil {
			t.Fatal(err)
		}
		role, err := e.admin.RbacV1().ClusterRoles().Get(ctx, kindNames.CRDRole(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(role.Rules, func(r rbacv1.PolicyRule) bool { return slices.Contains(r.APIGroups, "fleet.acme.example.com") }) {
			t.Error("the deleted CRD's rule is still in the role")
		}
		e.dropCRD(t, "extensionconfigs.aks.clusterconfig.azure.com")
		e.dropCRD(t, "secrets.vault.acme.example.com")
		e.dropCRD(t, "policies.vault.acme.example.com")
	})

	t.Run("a role someone else wrote is made again, and a finalizer or owner on it is refused", func(t *testing.T) {
		if _, err := e.syncerFor(t).Run(ctx); err != nil {
			t.Fatal(err)
		}
		role, err := e.admin.RbacV1().ClusterRoles().Get(ctx, kindNames.CRDRole(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		held := role.DeepCopy()
		held.Finalizers = []string{"acme.example.com/hold"}
		if _, err := e.admin.RbacV1().ClusterRoles().Update(ctx, held, metav1.UpdateOptions{}); !refusedByPolicy(err) {
			t.Errorf("a finalizer on %s wasn't refused: %v", kindNames.CRDRole(), err)
		}
		owned := role.DeepCopy()
		owned.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "acme", UID: "00000000-0000-0000-0000-000000000001"}}
		if _, err := e.admin.RbacV1().ClusterRoles().Update(ctx, owned, metav1.UpdateOptions{}); !refusedByPolicy(err) {
			t.Errorf("an owner on %s wasn't refused: %v", kindNames.CRDRole(), err)
		}
		// a write the policy allows, by another manager, still makes the syncer delete and write the role again
		other := role.DeepCopy()
		other.Rules = append(other.Rules, rbacv1.PolicyRule{APIGroups: []string{"other.acme.example.com"}, Resources: []string{"things"}, Verbs: []string{"get"}})
		if _, err := e.admin.RbacV1().ClusterRoles().Update(ctx, other, metav1.UpdateOptions{FieldManager: "acme-admin"}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.syncerFor(t).Run(ctx); err != nil {
			t.Fatal(err)
		}
		again, err := e.admin.RbacV1().ClusterRoles().Get(ctx, kindNames.CRDRole(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if again.UID == role.UID {
			t.Error("the syncer kept a role another manager wrote")
		}
		for _, m := range again.ManagedFields {
			if m.Manager != FieldManager {
				t.Errorf("the role made again has the manager %s", m.Manager)
			}
		}
		for _, r := range again.Rules {
			if slices.Contains(r.APIGroups, "other.acme.example.com") {
				t.Error("the role made again kept the other manager's rule")
			}
		}
	})

	t.Run("the syncer writes nothing while the policy or its binding is missing or changed, and the agent sees it", func(t *testing.T) {
		pol := e.admin.AdmissionregistrationV1().ValidatingAdmissionPolicies()
		binds := e.admin.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings()
		e.makeCRD(t, "late.acme.example.com", "gadgets", "Gadget")
		defer e.dropCRD(t, "gadgets.late.acme.example.com")
		before, err := e.admin.RbacV1().ClusterRoles().Get(ctx, kindNames.CRDRole(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		savedB, err := binds.Get(ctx, kindNames.Policy(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		savedP, err := pol.Get(ctx, kindNames.Policy(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		restore := func() {
			for _, obj := range []string{"binding", "policy"} {
				var err error
				if obj == "policy" {
					p := savedP.DeepCopy()
					p.ResourceVersion, p.UID = "", ""
					if cur, gerr := pol.Get(ctx, p.Name, metav1.GetOptions{}); gerr == nil {
						cur.Spec = p.Spec
						_, err = pol.Update(ctx, cur, metav1.UpdateOptions{})
					} else {
						_, err = pol.Create(ctx, p, metav1.CreateOptions{})
					}
				} else {
					b := savedB.DeepCopy()
					b.ResourceVersion, b.UID = "", ""
					if cur, gerr := binds.Get(ctx, b.Name, metav1.GetOptions{}); gerr == nil {
						cur.Spec = b.Spec
						_, err = binds.Update(ctx, cur, metav1.UpdateOptions{})
					} else {
						_, err = binds.Create(ctx, b, metav1.CreateOptions{})
					}
				}
				if err != nil {
					t.Fatalf("restoring the %s: %v", obj, err)
				}
			}
			// the API server takes a moment to load a policy again
			time.Sleep(3 * time.Second)
		}
		for name, change := range map[string]func() error{
			"the binding deleted": func() error { return binds.Delete(ctx, kindNames.Policy(), metav1.DeleteOptions{}) },
			"the policy deleted":  func() error { return pol.Delete(ctx, kindNames.Policy(), metav1.DeleteOptions{}) },
			"the binding set to warn": func() error {
				b, err := binds.Get(ctx, kindNames.Policy(), metav1.GetOptions{})
				if err != nil {
					return err
				}
				b.Spec.ValidationActions = []admissionregistrationv1.ValidationAction{admissionregistrationv1.Warn}
				_, err = binds.Update(ctx, b, metav1.UpdateOptions{})
				return err
			},
			"a validation dropped": func() error {
				p, err := pol.Get(ctx, kindNames.Policy(), metav1.GetOptions{})
				if err != nil {
					return err
				}
				p.Spec.Validations = p.Spec.Validations[:1]
				_, err = pol.Update(ctx, p, metav1.UpdateOptions{})
				return err
			},
		} {
			if err := change(); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			_, err := e.syncerFor(t).Run(ctx)
			if !errors.Is(err, ErrPolicy) {
				t.Errorf("%s: the syncer didn't refuse to write: %v", name, err)
			}
			// the agent's own check, as the agent, before every snapshot
			if err := Check(ctx, e.agent.AdmissionregistrationV1(), kindNames); !errors.Is(err, ErrPolicy) {
				t.Errorf("%s: the agent's check passed: %v", name, err)
			}
			after, err := e.admin.RbacV1().ClusterRoles().Get(ctx, kindNames.CRDRole(), metav1.GetOptions{})
			if err != nil || after.ResourceVersion != before.ResourceVersion {
				t.Errorf("%s: the role changed while the policy was out (%v)", name, err)
			}
			restore()
		}
		if err := Check(ctx, e.agent.AdmissionregistrationV1(), kindNames); err != nil {
			t.Fatalf("the restored policy fails the agent's check: %v", err)
		}
		if _, err := e.syncerFor(t).Run(ctx); err != nil {
			t.Fatalf("with the policy back the syncer still refuses: %v", err)
		}
		if !can(t, e.agent, "list", "late.acme.example.com", "gadgets") {
			t.Error("with the policy back the sync didn't grant gadgets")
		}
	})

	t.Run("a role held by a finalizer, with a rule written while the policy was missing, is let go and made again", func(t *testing.T) {
		binds := e.admin.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings()
		saved, err := binds.Get(ctx, kindNames.Policy(), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := binds.Delete(ctx, kindNames.Policy(), metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		putBack := func() {
			b := saved.DeepCopy()
			b.ResourceVersion, b.UID = "", ""
			if _, err := binds.Create(ctx, b, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
				t.Fatalf("putting the binding back: %v", err)
			}
			time.Sleep(3 * time.Second)
		}
		// with the policy out, a write the policy would refuse, Secrets and a finalizer, tried until the API server drops the binding
		var held *rbacv1.ClusterRole
		for range 20 {
			r, err := e.admin.RbacV1().ClusterRoles().Get(ctx, kindNames.CRDRole(), metav1.GetOptions{})
			if err != nil {
				putBack()
				t.Fatal(err)
			}
			r.Rules = append(r.Rules, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}})
			r.Finalizers = []string{"acme.example.com/hold"}
			if held, err = e.admin.RbacV1().ClusterRoles().Update(ctx, r, metav1.UpdateOptions{}); err == nil {
				break
			}
			time.Sleep(time.Second)
		}
		putBack()
		if held == nil {
			t.Fatal("the role couldn't be changed with the binding gone")
		}
		if err := e.admin.RbacV1().ClusterRoles().Delete(ctx, kindNames.CRDRole(), metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		// the agent reports it, as it would before every snapshot
		if err := CheckSyncer(ctx, e.agent.RbacV1(), e.agent.BatchV1(), kindNames); err == nil || !strings.Contains(err.Error(), "being deleted") {
			t.Errorf("the agent's check of the held role gave %v", err)
		}
		if _, err := e.syncerFor(t).Run(ctx); err != nil {
			t.Fatalf("the syncer couldn't take the held role back: %v", err)
		}
		r, err := e.admin.RbacV1().ClusterRoles().Get(ctx, kindNames.CRDRole(), metav1.GetOptions{})
		if err != nil || r.UID == held.UID || r.DeletionTimestamp != nil || len(r.Finalizers) > 0 || Foreign(kindNames, r) != "" {
			t.Fatalf("the role made again is %+v, %v", r, err)
		}
		if can(t, e.agent, "get", "", "secrets") {
			t.Error("the agent can still read Secrets")
		}
		if err := CheckSyncer(ctx, e.agent.RbacV1(), e.agent.BatchV1(), kindNames); err != nil {
			t.Errorf("the agent's check of the role made again failed: %v", err)
		}
	})

	t.Run("a CRD that keeps unknown fields or names a credential is read only once it's opted in, by name, beside one granted on its own", func(t *testing.T) {
		e.makeCRD(t, "shop.acme.example.com", "carts", "Cart")
		defer e.dropCRD(t, "carts.shop.acme.example.com")
		e.makeCRDWith(t, "shop.acme.example.com", "releases", "Release", map[string]any{"type": "object", "properties": map[string]any{
			"spec": map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true}}})
		defer e.dropCRD(t, "releases.shop.acme.example.com")
		e.makeCRDWith(t, "shop.acme.example.com", "payments", "Payment", map[string]any{"type": "object", "properties": map[string]any{
			"spec": map[string]any{"type": "object", "properties": map[string]any{"auth": map[string]any{"type": "object", "properties": map[string]any{
				"user": map[string]any{"type": "string"}, "password": map[string]any{"type": "string"}}}}}}})
		defer e.dropCRD(t, "payments.shop.acme.example.com")
		s := e.syncerFor(t)
		skips, err := s.Run(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !can(t, e.agent, "list", "shop.acme.example.com", "carts") {
			t.Error("the structural CRD isn't read")
		}
		if can(t, e.agent, "list", "shop.acme.example.com", "releases") || can(t, e.agent, "list", "shop.acme.example.com", "payments") {
			t.Error("a CRD that keeps unknown fields or names a credential was granted on its own")
		}
		if !skipped(skips, "shop.acme.example.com", "releases") || !skipped(skips, "shop.acme.example.com", "payments") {
			t.Errorf("the skips don't name them: %v", skips)
		}
		for _, sk := range skips {
			if sk.Resource == "payments" && !strings.Contains(sk.Reason, "spec.auth.password") || sk.Resource == "releases" && !strings.Contains(sk.Reason, "keeps unknown fields at spec") {
				t.Errorf("the skip doesn't say why: %v", sk)
			}
		}
		s.Extra = []Resource{{Group: "shop.acme.example.com", Resource: "payments"}, {Group: "shop.acme.example.com", Resource: "releases"}}
		if _, err := s.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if !can(t, e.agent, "list", "shop.acme.example.com", "payments") || !can(t, e.agent, "list", "shop.acme.example.com", "releases") ||
			!can(t, e.agent, "list", "shop.acme.example.com", "carts") {
			t.Error("the opted-in CRDs aren't read")
		}
		if _, err := e.syncerFor(t).Run(ctx); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a CRD shaped like a pod template is read on its own with the API server's own types, and opt-in without them", func(t *testing.T) {
		str := map[string]any{"type": "string"}
		labels := map[string]any{"type": "object", "additionalProperties": str}
		e.makeCRDWith(t, "shop.acme.example.com", "runners", "Runner", map[string]any{"type": "object", "properties": map[string]any{
			"spec": map[string]any{"type": "object", "properties": map[string]any{"template": map[string]any{"type": "object", "properties": map[string]any{
				"metadata": map[string]any{"type": "object", "properties": map[string]any{"labels": labels, "annotations": labels}},
				"spec": map[string]any{"type": "object", "properties": map[string]any{"containers": map[string]any{"type": "array", "items": map[string]any{"type": "object",
					"properties": map[string]any{"name": str, "image": str, "env": map[string]any{"type": "array", "items": map[string]any{"type": "object",
						"properties": map[string]any{"name": str, "value": str}}}}}}}}}}}}}})
		defer e.dropCRD(t, "runners.shop.acme.example.com")
		s := e.syncerFor(t)
		s.OpenAPI = nil
		skips, err := s.Run(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if can(t, e.agent, "list", "shop.acme.example.com", "runners") || !skipped(skips, "shop.acme.example.com", "runners") {
			t.Errorf("without the built-in types the pod template was granted: %v", skips)
		}
		if skips, err = e.syncerFor(t).Run(ctx); err != nil {
			t.Fatal(err)
		}
		if !can(t, e.agent, "list", "shop.acme.example.com", "runners") || skipped(skips, "shop.acme.example.com", "runners") {
			t.Errorf("with the built-in types the pod template wasn't granted: %v", skips)
		}
	})

	t.Run("the policy takes a role of thousands of groups, inside the API server's CEL cost limit", func(t *testing.T) {
		// the syncer's role for a cluster of that many CRD groups, four resources each, written as the syncer, so the policy evaluates every rule
		sizes := []int{5000}
		// ROLESYNC_COST_GROUPS, like 5000,6000,7000, probes for the ceiling, which is past 5000 and short of 7000 on kind 1.37
		if v := os.Getenv("ROLESYNC_COST_GROUPS"); v != "" {
			sizes = nil
			for _, f := range strings.Split(v, ",") {
				n, err := strconv.Atoi(f)
				if err != nil {
					t.Fatal(err)
				}
				sizes = append(sizes, n)
			}
		}
		for _, n := range sizes {
			rules := make([]rbacv1.PolicyRule, 0, n)
			for i := range n {
				rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{fmt.Sprintf("g%d.shop.acme.example.com", i)}, Resources: []string{"orders", "carts", "payments", "refunds"},
					Verbs: []string{"get", "list", "watch"}})
			}
			if err := e.applyCRDRole(rules, nil, false); err != nil {
				t.Errorf("a role of %d groups was refused: %v", n, err)
			}
		}
		if _, err := e.syncerFor(t).Run(ctx); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("an aggregated API's resource is read only once it's opted in, by name, never its group", func(t *testing.T) {
		e.makeCRD(t, "usage.acme.example.com", "reports", "Report")
		defer e.dropCRD(t, "reports.usage.acme.example.com")
		svc := schema.GroupVersionResource{Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices"}
		api := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiregistration.k8s.io/v1", "kind": "APIService",
			"metadata": map[string]any{"name": "v1beta1.usage.acme.example.com"},
			"spec": map[string]any{"group": "usage.acme.example.com", "version": "v1beta1", "groupPriorityMinimum": int64(1000), "versionPriority": int64(15),
				"insecureSkipTLSVerify": true, "service": map[string]any{"namespace": "default", "name": "usage-api"}}}}
		if _, err := e.adminDyn.Resource(svc).Create(ctx, api, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = e.adminDyn.Resource(svc).Delete(ctx, "v1beta1.usage.acme.example.com", metav1.DeleteOptions{})
		}()
		s := e.syncerFor(t)
		if _, err := s.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if can(t, e.agent, "list", "usage.acme.example.com", "reports") {
			t.Error("the agent reads a CRD in a group an aggregated API serves, with no opt-in")
		}
		s.Extra = []Resource{{Group: "usage.acme.example.com", Resource: "usages"}}
		if _, err := s.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if !can(t, e.agent, "list", "usage.acme.example.com", "usages") {
			t.Error("the opted-in aggregated resource isn't read")
		}
		// the chart's role may grant every resource of a group only where no aggregated API serves it, checked against each APIService, here as a dry run
		wildcard := func(groups ...string) error {
			ac := rbacv1ac.ClusterRole(kindNames.AgentRole()).WithRules(
				rbacv1ac.PolicyRule().WithAPIGroups("").WithResources(CoreResources...).WithVerbs("get", "list", "watch"),
				rbacv1ac.PolicyRule().WithAPIGroups(groups...).WithResources("*").WithVerbs("get", "list", "watch"))
			_, err := e.admin.RbacV1().ClusterRoles().Apply(ctx, ac, metav1.ApplyOptions{FieldManager: "rolesync-test", Force: true, DryRun: []string{metav1.DryRunAll}})
			return err
		}
		if err := wildcard("apps", "shop.acme.example.com", "clusterconfig.azure.com"); err != nil {
			t.Errorf("the wildcard rule of v0.6.1 was refused: %v", err)
		}
		if err := wildcard("apps", "usage.acme.example.com"); !refusedByPolicy(err) {
			t.Errorf("a wildcard on an aggregated API's group wasn't refused by the policy: %v", err)
		}
		if err := wildcard("apps", "metrics.k8s.io"); !refusedByPolicy(err) {
			t.Errorf("a wildcard on a built-in group v0.6.1 didn't read wasn't refused by the policy: %v", err)
		}
		if can(t, e.agent, "list", "usage.acme.example.com", "reports") || can(t, e.agent, "get", "usage.acme.example.com", "usages/console") {
			t.Error("the opt-in widened to the rest of the group or a subresource")
		}
		if _, err := e.syncerFor(t).Run(ctx); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("the chart's own role reads every built-in type this Kubernetes serves", func(t *testing.T) {
		dc, err := discover.New(as(cfg, kindNames.Release))
		if err != nil {
			t.Fatal(err)
		}
		groups, err := dc.ServerGroupsWithContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		builtin := map[string]bool{}
		for _, g := range groups.Groups {
			if g.Name == "" || strings.HasSuffix(g.Name, ".k8s.io") || !strings.Contains(g.Name, ".") {
				builtin[g.Name] = true
			}
		}
		var missing []string
		for g := range builtin {
			for _, v := range groups.Groups[slices.IndexFunc(groups.Groups, func(x metav1.APIGroup) bool { return x.Name == g })].Versions {
				list, err := dc.ServerResourcesForGroupVersionWithContext(ctx, v.GroupVersion)
				if err != nil {
					continue
				}
				for _, r := range list.APIResources {
					if strings.Contains(r.Name, "/") || !slices.Contains(r.Verbs, "list") ||
						g == "coordination.k8s.io" || g == "events.k8s.io" || g == "authentication.k8s.io" || g == "authorization.k8s.io" ||
						strings.HasSuffix(g, "metrics.k8s.io") || (g == "" && slices.Contains([]string{"secrets", "events", "componentstatuses", "bindings"}, r.Name)) {
						continue
					}
					if !can(t, e.agent, "list", g, r.Name) {
						missing = append(missing, fmt.Sprintf("%s/%s", g, r.Name))
					}
				}
			}
		}
		slices.Sort(missing)
		if len(missing) > 0 {
			t.Errorf("the chart's role doesn't read %v", slices.Compact(missing))
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
