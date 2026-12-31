// tests the API groups the chart's ClusterRole grants, rendered without a cluster and, with its lookups answered from values, as helm install does with one
// and that it never grants "", "*" or aks.clusterconfig.azure.com, whatever it's given

package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// helmRBAC renders the chart's RBAC from chart with the values file and the sets given, giving back the ClusterRole, or helm's output when it fails
func helmRBAC(t *testing.T, chart, values string, sets ...string) (*rbacv1.ClusterRole, string) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	// these tests are of the install-time lookup, the fallback with rbac.syncRoles=false; rolesync_test.go tests the role syncer's
	args := []string{"template", "setdrift-agent", chart, "--namespace", "setdrift", "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots",
		"--set", "rbac.syncRoles=false", "--show-only", "templates/rbac.yaml"}
	if values != "" {
		args = append(args, "-f", values)
	}
	for _, s := range sets {
		args = append(args, "--set", s)
	}
	out, err := exec.Command("helm", args...).CombinedOutput()
	if err != nil {
		return nil, string(out)
	}
	doc, _, _ := strings.Cut(string(out), "\n---")
	role := &rbacv1.ClusterRole{}
	if err := yaml.Unmarshal([]byte(doc), role); err != nil {
		t.Fatal(err)
	}
	return role, ""
}

// groupsOf gives back the groups of the role's rule that names groups other than the core one
func groupsOf(role *rbacv1.ClusterRole) []string {
	var out []string
	for _, r := range role.Rules {
		if !slices.Contains(r.APIGroups, "") {
			out = append(out, r.APIGroups...)
		}
	}
	return out
}

// writeValues writes a values file into the test's directory and gives back its path
func writeValues(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// withLookups copies the chart and answers its kube-system and CRD lookups from values, as a cluster would at helm install
func withLookups(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "setdrift-agent")
	if err := os.CopyFS(dir, os.DirFS("../../charts/setdrift-agent")); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "templates", "_helpers.tpl")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for from, to := range map[string]string{
		`lookup "v1" "Namespace" "" "kube-system"`:                          `.Values.fakeLookup.kubeSystem`,
		`lookup "apiextensions.k8s.io/v1" "CustomResourceDefinition" "" ""`: `.Values.fakeLookup.crds`,
		`lookup "apiregistration.k8s.io/v1" "APIService" "" ""`:             `.Values.fakeLookup.apiServices`,
	} {
		if !strings.Contains(s, from) {
			t.Fatalf("the chart no longer looks up %s", from)
		}
		s = strings.ReplaceAll(s, from, to)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// check that rendered without a cluster the chart grants the cloud groups it names, and never aks.clusterconfig.azure.com
func TestRBACRenderedGroups(t *testing.T) {
	role, out := helmRBAC(t, "../../charts/setdrift-agent", "", "rbac.renderedGroupsOnly=true")
	if role == nil {
		t.Fatalf("helm template failed:\n%s", out)
	}
	groups := groupsOf(role)
	for _, g := range []string{"approuting.kubernetes.azure.com", "elbv2.k8s.aws", "eks.amazonaws.com", "cert-manager.io", "apps"} {
		if !slices.Contains(groups, g) {
			t.Errorf("rendered without a cluster the ClusterRole doesn't grant %s: %v", g, groups)
		}
	}
	if slices.Contains(groups, "aks.clusterconfig.azure.com") {
		t.Error("the ClusterRole grants aks.clusterconfig.azure.com")
	}
}

// check that with a cluster the chart names the resources of each CRD's group, but not aks.clusterconfig.azure.com, not a group an aggregated API serves unless it's opted in,
// and not rbac.renderedGroups, which stand in only without one
func TestRBACLookupGroups(t *testing.T) {
	values := writeValues(t, `fakeLookup:
  kubeSystem:
    metadata:
      name: kube-system
  crds:
    items:
      - spec:
          group: shop.acme.example.com
          names:
            plural: orders
      - spec:
          group: cilium.io
          names:
            plural: ciliumnetworkpolicies
      - spec:
          group: aks.clusterconfig.azure.com
          names:
            plural: extensionconfigs
      - spec:
          group: clusterconfig.azure.com
          names:
            plural: fluxconfigs
      - spec:
          group: usage.acme.example.com
          names:
            plural: usages
      - spec:
          group: console.acme.example.com
          names:
            plural: consoles
  apiServices:
    items:
      - spec:
          group: shop.acme.example.com
      - spec:
          group: usage.acme.example.com
          service:
            namespace: acme
            name: usage-api
      - spec:
          group: console.acme.example.com
          service:
            namespace: acme
            name: console-api
rbac:
  extraApiResources:
    - group: console.acme.example.com
      resource: consoles
`)
	role, out := helmRBAC(t, withLookups(t), values)
	if role == nil {
		t.Fatalf("helm template failed:\n%s", out)
	}
	groups := groupsOf(role)
	for _, g := range []string{"shop.acme.example.com", "cilium.io", "apps"} {
		if !slices.Contains(groups, g) {
			t.Errorf("with a cluster the ClusterRole doesn't grant the CRD group %s: %v", g, groups)
		}
	}
	// console.acme.example.com is aggregated too, and its one resource opted in with rbac.extraApiResources is named alone, never "*"
	for _, r := range role.Rules {
		if slices.Contains(r.APIGroups, "console.acme.example.com") && (len(r.APIGroups) != 1 || !slices.Equal(r.Resources, []string{"consoles"})) {
			t.Errorf("the aggregated resource opted in is granted as %+v", r)
		}
	}
	if !slices.Contains(groups, "console.acme.example.com") {
		t.Errorf("the ClusterRole doesn't grant the aggregated resource opted in: %v", groups)
	}
	// usage.acme.example.com has a CRD, but an APIService hands it to a Service, so it's opt-in
	for _, g := range []string{"aks.clusterconfig.azure.com", "clusterconfig.azure.com", "eks.amazonaws.com", "usage.acme.example.com"} {
		if slices.Contains(groups, g) {
			t.Errorf("with a cluster the ClusterRole grants %s, which no CRD there has, which it never grants, or which an aggregated API serves", g)
		}
	}
}

// check that "" and "*" are refused in each list of groups, since either would reach pod and node subresources like nodes/proxy, and so is each group the agent never reads
func TestRBACRefusesWildcards(t *testing.T) {
	for _, c := range []struct{ values, want string }{
		{"rbac:\n  renderedGroupsOnly: true\n  renderedGroups: [\"\"]\n", `can't hold "" or "*"`},
		{"rbac:\n  renderedGroupsOnly: true\n  renderedGroups: [\"*\"]\n", `can't hold "" or "*"`},
		{"rbac:\n  renderedGroupsOnly: true\n  renderedGroups: [aks.clusterconfig.azure.com]\n", "can't hold aks.clusterconfig.azure.com"},
		{"rbac:\n  renderedGroupsOnly: true\n  renderedGroups: [clusterconfig.azure.com]\n", "can't hold clusterconfig.azure.com"},
		{"rbac:\n  renderedGroupsOnly: true\n  renderedGroups: [tap.linkerd.io]\n", "can't hold tap.linkerd.io"},
		// a group whose resources the chart doesn't know is never granted whole
		{"rbac:\n  renderedGroupsOnly: true\n  renderedGroups: [shop.acme.example.com]\n", "doesn't know the resources of shop.acme.example.com"},
	} {
		role, out := helmRBAC(t, "../../charts/setdrift-agent", writeValues(t, c.values))
		if role != nil {
			t.Errorf("with %q the chart rendered a ClusterRole granting %v", c.values, groupsOf(role))
			continue
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("with %q the chart failed for another reason:\n%s", c.values, out)
		}
	}
}

// check that the chart tells the agent how its ClusterRole got its custom resource groups, so the agent's command for a group it can't read grants it
func TestRBACGroupsEnv(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	lookups := writeValues(t, "fakeLookup:\n  kubeSystem:\n    metadata:\n      name: kube-system\n  crds:\n    items: []\n")
	for _, c := range []struct {
		chart, values string
		sets          []string
		want          string
	}{
		{"../../charts/setdrift-agent", "", nil, "sync"},
		{"../../charts/setdrift-agent", "", []string{"rbac.customResourceGroups=false"}, "off"},
		{"../../charts/setdrift-agent", "", []string{"rbac.syncRoles=false", "rbac.renderedGroupsOnly=true"}, "rendered"},
		{"../../charts/setdrift-agent", "", []string{"rbac.syncRoles=false", "rbac.customResourceGroups=false"}, "off"},
		{withLookups(t), lookups, []string{"rbac.syncRoles=false"}, "lookup"},
		{"../../charts/setdrift-agent", "", []string{"rbac.create=false"}, "manual"},
	} {
		args := []string{"template", "setdrift-agent", c.chart, "--namespace", "setdrift", "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots",
			"--show-only", "templates/deployment.yaml"}
		if c.values != "" {
			args = append(args, "-f", c.values)
		}
		for _, s := range c.sets {
			args = append(args, "--set", s)
		}
		out, err := exec.Command("helm", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("helm template: %v\n%s", err, out)
		}
		if want := "- name: RBAC_GROUPS\n              value: \"" + c.want + "\""; !strings.Contains(string(out), want) {
			t.Errorf("with %v the agent isn't told %s:\n%s", c.sets, c.want, out)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
