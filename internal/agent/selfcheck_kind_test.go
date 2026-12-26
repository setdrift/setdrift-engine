// tests the agent's check of its own permissions against a real API server, the kind cluster test/e2e/selfcheck.sh makes
// it runs only when SELFCHECK_KUBECONFIG names that cluster, with the chart's RBAC applied and the ServiceAccount setdrift/setdrift-agent made

package agent

import (
	"context"
	"os"
	"testing"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// check that the chart's RBAC alone passes, and a Role granting one Secret by name or a binding to update Deployments is refused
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
	cases := []struct {
		name    string
		roleRef rbacv1.RoleRef
		make    func() error
		drop    func() error
		want    ExcessPermission
	}{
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
	}
	for _, c := range cases {
		if err := c.make(); err != nil {
			t.Fatal(err)
		}
		rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "selfcheck"}, Subjects: []rbacv1.Subject{sa}, RoleRef: c.roleRef}
		if _, err := admin.RbacV1().RoleBindings("shop").Create(ctx, rb, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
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
		if err := admin.RbacV1().RoleBindings("shop").Delete(ctx, "selfcheck", metav1.DeleteOptions{}); err != nil {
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
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
