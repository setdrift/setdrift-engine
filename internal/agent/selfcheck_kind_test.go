// tests the agent's check of its own permissions against a real API server, the kind cluster test/e2e/selfcheck.sh makes
// it runs only when SELFCHECK_KUBECONFIG names that cluster, with the chart's RBAC and the role syncer's applied and the ServiceAccounts setdrift/setdrift-agent and setdrift/setdrift-agent-roles made

package agent

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// check that the chart's RBAC alone passes, and that each way past it is refused on its own: one Secret by name, listing Secrets, updating Deployments,
// exec, attach and port-forward into a pod, and the kubelet's API through nodes/proxy; then that neither SetDrift ServiceAccount holds a verb on Secrets
// or a write past its own, as the API server's rules review lists them
func TestSelfCheckKind(t *testing.T) {
	path := os.Getenv("SELFCHECK_KUBECONFIG")
	if path == "" {
		t.Skip("SELFCHECK_KUBECONFIG is unset, test/e2e/selfcheck.sh sets it")
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		t.Fatal(err)
	}
	admin := kubernetes.NewForConfigOrDie(cfg)
	// the agent's identity, as its pod would have it, impersonated by the cluster's admin
	asAgent := rest.CopyConfig(cfg)
	asAgent.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:setdrift:setdrift-agent"}
	// the agent's own rate, as cmd/agent sets it
	asAgent.QPS, asAgent.Burst = 20, 40
	agent := kubernetes.NewForConfigOrDie(asAgent)
	check := &SelfCheck{Authorization: agent.AuthorizationV1(), RBAC: agent.RbacV1(), Namespaces: agent.CoreV1().Namespaces(),
		Namespace: "setdrift", ServiceAccount: "setdrift-agent"}
	ctx := context.Background()

	excess, err := check.Check(ctx)
	if err != nil || len(excess) != 0 {
		t.Fatalf("the chart's RBAC alone gave %+v, %v", excess, err)
	}

	sa := rbacv1.Subject{Kind: "ServiceAccount", Name: "setdrift-agent", Namespace: "setdrift"}
	// role makes the Role or ClusterRole name in shop granting rule, and dropRole deletes it
	role := func(kind, name string, rule rbacv1.PolicyRule) (rbacv1.RoleRef, func() error, func() error) {
		ref := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: kind, Name: name}
		if kind == "Role" {
			return ref, func() error {
					_, err := admin.RbacV1().Roles("shop").Create(ctx, &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: name}, Rules: []rbacv1.PolicyRule{rule}}, metav1.CreateOptions{})
					return err
				},
				func() error { return admin.RbacV1().Roles("shop").Delete(ctx, name, metav1.DeleteOptions{}) }
		}
		return ref, func() error {
				_, err := admin.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}, Rules: []rbacv1.PolicyRule{rule}}, metav1.CreateOptions{})
				return err
			},
			func() error { return admin.RbacV1().ClusterRoles().Delete(ctx, name, metav1.DeleteOptions{}) }
	}
	type selfCase struct {
		name    string
		roleRef rbacv1.RoleRef
		make    func() error
		drop    func() error
		// cluster binds it with a ClusterRoleBinding, for a cluster-scoped resource like nodes; otherwise a RoleBinding in shop
		cluster bool
		want    ExcessPermission
	}
	podCase := func(sub string) selfCase {
		ref, mk, drop := role("Role", "selfcheck-"+sub, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"pods/" + sub}, Verbs: []string{"create"}})
		return selfCase{name: "a Role granting pods/" + sub, roleRef: ref, make: mk, drop: drop,
			want: ExcessPermission{Verb: "create", Resource: "pods/" + sub, Namespace: "shop", GrantedBy: `RoleBinding "selfcheck/shop" of Role "selfcheck-` + sub + `"`}}
	}
	listRef, listMake, listDrop := role("Role", "selfcheck-list", rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"list"}})
	nodeRef, nodeMake, nodeDrop := role("ClusterRole", "selfcheck-nodes", rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"nodes/proxy"}, Verbs: []string{"get"}})
	cases := []selfCase{
		{
			name:    "a Role granting the Secret db by name",
			roleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: "selfcheck-db"},
			make: func() error {
				_, err := admin.RbacV1().Roles("shop").Create(ctx, &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: "selfcheck-db"},
					Rules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}, ResourceNames: []string{"db"}}}}, metav1.CreateOptions{})
				return err
			},
			drop: func() error { return admin.RbacV1().Roles("shop").Delete(ctx, "selfcheck-db", metav1.DeleteOptions{}) },
			want: ExcessPermission{Verb: "get", Resource: "secrets", Namespace: "shop", GrantedBy: `RoleBinding "selfcheck/shop" of Role "selfcheck-db"`},
		},
		{
			name:    "a ClusterRole granting update on Deployments",
			roleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "selfcheck-deployer"},
			make: func() error {
				_, err := admin.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "selfcheck-deployer"},
					Rules: []rbacv1.PolicyRule{{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, Verbs: []string{"update"}}}}, metav1.CreateOptions{})
				return err
			},
			drop: func() error {
				return admin.RbacV1().ClusterRoles().Delete(ctx, "selfcheck-deployer", metav1.DeleteOptions{})
			},
			want: ExcessPermission{Verb: "update", Group: "apps", Resource: "deployments", Namespace: "shop", GrantedBy: `RoleBinding "selfcheck/shop" of ClusterRole "selfcheck-deployer"`},
		},
		{name: "a Role granting list on Secrets", roleRef: listRef, make: listMake, drop: listDrop,
			want: ExcessPermission{Verb: "list", Resource: "secrets", Namespace: "shop", GrantedBy: `RoleBinding "selfcheck/shop" of Role "selfcheck-list"`}},
		podCase("exec"), podCase("attach"), podCase("portforward"),
		{name: "a ClusterRoleBinding granting nodes/proxy", roleRef: nodeRef, make: nodeMake, drop: nodeDrop, cluster: true,
			want: ExcessPermission{Verb: "get", Resource: "nodes/proxy", GrantedBy: `ClusterRoleBinding "selfcheck" of ClusterRole "selfcheck-nodes"`}},
	}
	for _, c := range cases {
		if err := c.make(); err != nil {
			t.Fatal(err)
		}
		// unbind deletes the case's binding
		unbind := func() error {
			return admin.RbacV1().RoleBindings("shop").Delete(ctx, "selfcheck", metav1.DeleteOptions{})
		}
		if c.cluster {
			crb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "selfcheck"}, Subjects: []rbacv1.Subject{sa}, RoleRef: c.roleRef}
			if _, err := admin.RbacV1().ClusterRoleBindings().Create(ctx, crb, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			unbind = func() error {
				return admin.RbacV1().ClusterRoleBindings().Delete(ctx, "selfcheck", metav1.DeleteOptions{})
			}
		} else {
			rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "selfcheck"}, Subjects: []rbacv1.Subject{sa}, RoleRef: c.roleRef}
			if _, err := admin.RbacV1().RoleBindings("shop").Create(ctx, rb, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		// RBAC sees a new binding within moments, so the check is asked again for up to 30 seconds
		var got []ExcessPermission
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
			if got, err = check.Check(ctx); err != nil {
				t.Fatal(err)
			}
			if len(got) > 0 {
				break
			}
		}
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("%s gave %+v, want %+v", c.name, got, c.want)
		}
		if err := unbind(); err != nil {
			t.Fatal(err)
		}
		if err := c.drop(); err != nil {
			t.Fatal(err)
		}
		// waiting until the check passes again, so the next case starts clean
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Second) {
			if got, err = check.Check(ctx); err == nil && len(got) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("after removing %s the check still gave %+v, %v", c.name, got, err)
			}
		}
	}

	// the rules each SetDrift ServiceAccount holds in shop, as the API server's rules review lists them: no verb on Secrets,
	// and no write but the agent's own access and rules reviews, and for the role syncer its one ClusterRole, setdrift-agent-crds, by name
	for _, who := range []struct {
		sa    string
		write func(rbacv1.PolicyRule) bool
	}{
		{"setdrift-agent", func(rbacv1.PolicyRule) bool { return false }},
		{"setdrift-agent-roles", func(r rbacv1.PolicyRule) bool {
			return slices.Equal(r.APIGroups, []string{rbacv1.GroupName}) && slices.Equal(r.Resources, []string{"clusterroles"}) && slices.Equal(r.ResourceNames, []string{"setdrift-agent-crds"})
		}},
	} {
		as := rest.CopyConfig(cfg)
		as.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:setdrift:" + who.sa}
		rr, err := kubernetes.NewForConfigOrDie(as).AuthorizationV1().SelfSubjectRulesReviews().Create(ctx,
			&authorizationv1.SelfSubjectRulesReview{Spec: authorizationv1.SelfSubjectRulesReviewSpec{Namespace: "shop"}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rr.Status.Incomplete || len(rr.Status.ResourceRules) == 0 {
			t.Fatalf("%s's rules review is incomplete or empty: %+v", who.sa, rr.Status)
		}
		for _, r := range rr.Status.ResourceRules {
			pr := rbacv1.PolicyRule{Verbs: r.Verbs, APIGroups: r.APIGroups, Resources: r.Resources, ResourceNames: r.ResourceNames}
			if slices.Contains(r.Resources, "secrets") || slices.Contains(r.Resources, "*") {
				t.Errorf("%s holds %v on %v", who.sa, r.Verbs, r.Resources)
			}
			// the reviews every authenticated user may ask, system:basic-user's
			if slices.Equal(r.Verbs, []string{"create"}) && (slices.Equal(r.APIGroups, []string{"authorization.k8s.io"}) || slices.Equal(r.APIGroups, []string{"authentication.k8s.io"})) {
				continue
			}
			for _, v := range r.Verbs {
				if v != "get" && v != "list" && v != "watch" && !who.write(pr) {
					t.Errorf("%s holds %s on %v %v %v", who.sa, v, r.APIGroups, r.Resources, r.ResourceNames)
				}
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
