// checks that no RBAC SetDrift ships grants by wildcard: no "*" group, resource, verb, URL or name, and no "*" subresource,
// in any file in the repository that holds a Role or ClusterRole, and in the chart's render in each of its RBAC modes

package agent

import (
	"bytes"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// cliRoles are the roles a cluster admin binds to people who run the setdrift CLI, export reading every type and verify patching them, which can't be named ahead of time;
// they're the only wildcards, until docs/BACKLOG.md's item on them is settled
var cliRoles = []string{
	"deploy/permissions/kubernetes/setdrift-export-namespace.yaml", "deploy/permissions/kubernetes/setdrift-export.yaml",
	"deploy/permissions/kubernetes/setdrift-verify-namespace.yaml", "deploy/permissions/kubernetes/setdrift-verify.yaml",
}

// wildcards gives back each part of the Roles and ClusterRoles in a YAML stream that grants by wildcard
func wildcards(t *testing.T, stream []byte) []string {
	t.Helper()
	var out []string
	for _, doc := range bytes.Split(stream, []byte("\n---")) {
		var meta struct{ Kind string }
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			t.Fatal(err)
		}
		if meta.Kind != "ClusterRole" && meta.Kind != "Role" {
			continue
		}
		var role rbacv1.ClusterRole
		if err := yaml.Unmarshal(doc, &role); err != nil {
			t.Fatal(err)
		}
		for _, r := range role.Rules {
			for field, values := range map[string][]string{"apiGroups": r.APIGroups, "resources": r.Resources, "verbs": r.Verbs, "nonResourceURLs": r.NonResourceURLs, "resourceNames": r.ResourceNames} {
				for _, v := range values {
					if strings.Contains(v, "*") {
						out = append(out, meta.Kind+" "+role.Name+" "+field+" "+v)
					}
				}
			}
		}
	}
	return out
}

// check that every file holding a Role or ClusterRole grants none by wildcard, the CLI's roles aside
func TestNoWildcardFiles(t *testing.T) {
	out, err := exec.Command("git", "-C", "../..", "ls-files", "--", "deploy", "charts", "docs").Output()
	if err != nil {
		t.Skip("not in a git checkout")
	}
	checked := 0
	for _, f := range strings.Fields(string(out)) {
		if !strings.HasSuffix(f, ".yaml") || strings.Contains(f, "/templates/") {
			continue
		}
		path := "../../" + f
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte("kind: ClusterRole\n")) && !bytes.Contains(b, []byte("kind: Role\n")) {
			continue
		}
		checked++
		if slices.Contains(cliRoles, f) {
			continue
		}
		for _, w := range wildcards(t, b) {
			t.Errorf("%s grants by wildcard: %s", f, w)
		}
	}
	if checked == 0 {
		t.Fatal("no RBAC files found")
	}
}

// check that the chart grants nothing by wildcard in any of its RBAC modes: the role syncer, the install-time lookup, without a cluster, with no custom resources,
// and with rbac.extraApiResources
func TestNoWildcardRender(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	lookups := writeValues(t, "fakeLookup:\n  kubeSystem:\n    metadata:\n      name: kube-system\n  crds:\n    items:\n      - spec:\n          group: shop.acme.example.com\n          names:\n            plural: orders\n")
	for _, c := range []struct {
		chart, values string
		sets          []string
	}{
		{"../../charts/setdrift-agent", "", nil},
		{"../../charts/setdrift-agent", "", []string{"rbac.syncRoles=false", "rbac.renderedGroupsOnly=true"}},
		{"../../charts/setdrift-agent", "", []string{"rbac.syncRoles=false", "rbac.customResourceGroups=false"}},
		{"../../charts/setdrift-agent", "", []string{"rbac.syncRoles=false", "rbac.extraApiResources[0].group=usage.acme.example.com", "rbac.extraApiResources[0].resource=usages"}},
		{"../../charts/setdrift-agent", "", []string{"rbac.extraApiResources[0].group=usage.acme.example.com", "rbac.extraApiResources[0].resource=usages"}},
		{withLookups(t), lookups, []string{"rbac.syncRoles=false"}},
	} {
		args := []string{"template", "setdrift-agent", c.chart, "--namespace", "setdrift", "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots"}
		if c.values != "" {
			args = append(args, "-f", c.values)
		}
		for _, s := range c.sets {
			args = append(args, "--set", s)
		}
		out, err := exec.Command("helm", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("helm template with %v: %v\n%s", c.sets, err, out)
		}
		if !bytes.Contains(out, []byte("kind: ClusterRole\n")) {
			t.Fatalf("with %v the chart rendered no ClusterRole", c.sets)
		}
		for _, w := range wildcards(t, out) {
			t.Errorf("with %v the chart grants by wildcard: %s", c.sets, w)
		}
	}
}

// check that the check finds a wildcard, in each part of a rule
func TestWildcardsFound(t *testing.T) {
	stream := []byte("kind: ClusterRole\nmetadata: {name: a}\nrules:\n- {apiGroups: [apps], resources: ['*'], verbs: [get]}\n- {apiGroups: [''], resources: [pods/*], verbs: [get]}\n" +
		"- {nonResourceURLs: ['/logs/*'], verbs: [get]}\n---\nkind: Role\nmetadata: {name: b}\nrules:\n- {apiGroups: ['*'], resources: [pods], verbs: ['*']}\n")
	if got := wildcards(t, stream); len(got) != 5 {
		t.Errorf("found %v, want 5", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
