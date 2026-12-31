// tests the agent's guardrail files: rbac.yaml is the chart's rendered RBAC, a golden file that changes only with the chart,
// and admission-policy.yaml parses and denies, the kind run in docs/agent/install.md shows each policy refusing

package agent

import (
	"bytes"
	"flag"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// update rewrites rbac.yaml from the chart instead of comparing against it, make golden sets it
var update = flag.Bool("update", false, "rewrite deploy/agent/rbac.yaml from the chart")

// rbacHeader opens rbac.yaml, saying what it is and how to apply it
const rbacHeader = `# the SetDrift agent's ClusterRole and ClusterRoleBinding, as its chart renders them for a release named setdrift-agent in the namespace setdrift
# apply it yourself and install the chart with rbac.create=false, so the agent's permissions come from a file you read and keep
# it grants get, list and watch only, and none on Secrets; the chart's tests fail when the chart and this file differ
# applying it looks like this
#
#   kubectl apply -f rbac.yaml
#
# every rule names its resources, none grants a whole group; its custom resources are those of the chart's rbac.renderedGroups
# add a rule like theirs for each of your own CRDs' groups, naming its resources, from kubectl api-resources --api-group=GROUP -o name
`

// rbacFooter closes rbac.yaml
const rbacFooter = `
# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
`

// renderRBAC renders the chart's RBAC with helm for the release setdrift-agent in setdrift, skipping the test without helm
// with rbac.syncRoles=false, the static role a file you apply yourself holds, since rbac.create=false runs no role syncer
func renderRBAC(t *testing.T) (*rbacv1.ClusterRole, *rbacv1.ClusterRoleBinding) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	out, err := exec.Command("helm", "template", "setdrift-agent", "../../charts/setdrift-agent", "--namespace", "setdrift",
		"--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots", "--set", "rbac.renderedGroupsOnly=true", "--set", "rbac.syncRoles=false",
		"--show-only", "templates/rbac.yaml").Output()
	if err != nil {
		t.Fatalf("helm template: %v", err)
	}
	var role *rbacv1.ClusterRole
	var binding *rbacv1.ClusterRoleBinding
	// reading each document by its kind
	for _, doc := range bytes.Split(out, []byte("\n---")) {
		var meta struct{ Kind string }
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			t.Fatal(err)
		}
		switch meta.Kind {
		case "ClusterRole":
			role = &rbacv1.ClusterRole{}
			err = yaml.Unmarshal(doc, role)
		case "ClusterRoleBinding":
			binding = &rbacv1.ClusterRoleBinding{}
			err = yaml.Unmarshal(doc, binding)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if role == nil || binding == nil {
		t.Fatalf("the chart rendered no ClusterRole or ClusterRoleBinding:\n%s", out)
	}
	return role, binding
}

// rbacFile takes the rendered objects and gives back rbac.yaml, without the release's labels, which change with each version
func rbacFile(t *testing.T, role *rbacv1.ClusterRole, binding *rbacv1.ClusterRoleBinding) []byte {
	t.Helper()
	labels := map[string]any{"app.kubernetes.io/name": "setdrift-agent"}
	rules := make([]any, 0, len(role.Rules))
	for _, r := range role.Rules {
		rules = append(rules, map[string]any{"apiGroups": r.APIGroups, "resources": r.Resources, "verbs": r.Verbs})
	}
	subjects := make([]any, 0, len(binding.Subjects))
	for _, s := range binding.Subjects {
		subjects = append(subjects, map[string]any{"kind": s.Kind, "name": s.Name, "namespace": s.Namespace})
	}
	docs := []map[string]any{
		{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": map[string]any{"name": role.Name, "labels": labels}, "rules": rules},
		{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": map[string]any{"name": binding.Name, "labels": labels},
			"roleRef": map[string]any{"apiGroup": binding.RoleRef.APIGroup, "kind": binding.RoleRef.Kind, "name": binding.RoleRef.Name}, "subjects": subjects},
	}
	var b bytes.Buffer
	b.WriteString(rbacHeader)
	for i, d := range docs {
		y, err := yaml.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			b.WriteString("---\n")
		}
		b.Write(y)
	}
	b.WriteString(rbacFooter)
	return b.Bytes()
}

// check that rbac.yaml is what the chart renders, run make golden after an intended change, and that it grants only reads and none on Secrets
func TestRBACFile(t *testing.T) {
	role, binding := renderRBAC(t)
	want := rbacFile(t, role, binding)
	// checking if -update was given, if so the file is written from the chart
	if *update {
		if err := os.WriteFile("rbac.yaml", want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile("rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("deploy/agent/rbac.yaml isn't what the chart renders; run make golden and review the diff\ngot:\n%s\nwant:\n%s", got, want)
	}
	for _, r := range role.Rules {
		for _, v := range r.Verbs {
			if !slices.Contains([]string{"get", "list", "watch"}, v) {
				t.Errorf("the ClusterRole grants %s", v)
			}
		}
		core := slices.ContainsFunc(r.APIGroups, func(g string) bool { return g == "" || g == "*" })
		for _, res := range r.Resources {
			if res == "secrets" || (core && (res == "*" || strings.Contains(res, "/"))) {
				t.Errorf("the ClusterRole reaches %s in the core group", res)
			}
		}
	}
	if len(binding.Subjects) != 1 || binding.Subjects[0].Name != "setdrift-agent" || binding.Subjects[0].Namespace != "setdrift" {
		t.Errorf("the binding names %v, want the ServiceAccount setdrift/setdrift-agent", binding.Subjects)
	}
}

// check that the chart refuses to grant a group whose objects hold secrets, like AKS's extension configs with their protected parameters
func TestRBACRefusesSecretGroups(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	// naming the group in each list the chart reads groups from
	for _, set := range [][]string{
		{"rbac.extraApiResources[0].group=aks.clusterconfig.azure.com", "rbac.extraApiResources[0].resource=extensionconfigs"},
		{"rbac.renderedGroups={argoproj.io,aks.clusterconfig.azure.com}", "rbac.renderedGroupsOnly=true", "rbac.syncRoles=false"},
	} {
		args := []string{"template", "setdrift-agent", "../../charts/setdrift-agent", "--namespace", "setdrift",
			"--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots", "--show-only", "templates/rbac.yaml"}
		for _, s := range set {
			args = append(args, "--set", s)
		}
		out, err := exec.Command("helm", args...).CombinedOutput()
		if err == nil {
			t.Fatalf("with %v the chart granted aks.clusterconfig.azure.com:\n%s", set, out)
		}
		if !strings.Contains(string(out), "can't hold aks.clusterconfig.azure.com") && !strings.Contains(string(out), "can't name aks.clusterconfig.azure.com") {
			t.Fatalf("with %v the chart failed for another reason:\n%s", set, out)
		}
	}
}

// check that the gatekeeper's sample is the agent's image policy with the gatekeeper's digest beside the agent's, so the two never drift
func TestGatekeeperAdmissionPolicy(t *testing.T) {
	b, err := os.ReadFile("admission-policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// the image policy and its binding are the file's first two documents, after its header
	docs := strings.SplitN(string(b), "\n---\n", 3)
	_, policy, ok := strings.Cut(docs[0], "\napiVersion:")
	if len(docs) != 3 || !ok {
		t.Fatal("admission-policy.yaml doesn't start with the image policy and its binding")
	}
	one := "          'ghcr.io/setdrift/agent@sha256:" + strings.Repeat("0", 64) + "'\n"
	// the gatekeeper's digest is the released one the chart runs by default, so the sample names a contract that exists
	vb, err := os.ReadFile("../../charts/setdrift-agent/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Gatekeeper struct {
			Image struct {
				Digest string `json:"digest"`
			} `json:"image"`
		} `json:"gatekeeper"`
	}
	if err := yaml.Unmarshal(vb, &values); err != nil {
		t.Fatal(err)
	}
	digest := values.Gatekeeper.Image.Digest
	if len(digest) != len("sha256:")+64 || !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("the chart's gatekeeper.image.digest is %q, not a released digest", digest)
	}
	both := strings.TrimSuffix(one, "\n") + ",\n          'ghcr.io/setdrift/gatekeeper@" + digest + "'\n"
	if !strings.Contains(policy, one) {
		t.Fatal("the agent's approved list isn't the one zero digest this test replaces")
	}
	want := gatekeeperHeader + "apiVersion:" + strings.Replace(policy, one, both, 1) + "\n---\n" + docs[1] + "\n\n# Copyright The SetDrift Authors\n# SPDX-License-Identifier: Apache-2.0\n"
	const path = "../gatekeeper/admission-policy.yaml"
	if *update {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatal("deploy/gatekeeper/admission-policy.yaml isn't the agent's image policy with both digests, run make golden")
	}
}

// gatekeeperHeader is the comment at the top of the gatekeeper's sample
const gatekeeperHeader = `# a sample admission policy for the guarded install from the SetDrift app (topology=split), where a collector and a gatekeeper run in place of the single agent
# it's the image policy of deploy/agent/admission-policy.yaml with both images in its approved list, each by digest:
# the collector runs the agent's image, released with the engine, and the gatekeeper its own, released apart from it and far less often
# the gatekeeper's digest is the contract every snapshot is checked against, so a digest you didn't approve is a contract you didn't read
# apply it in place of the image policy in that file, it has the same name; that file's setdrift-agent-rbac policy still applies as it is
# it needs Kubernetes 1.30 or later; applying it looks like this
#
#   kubectl apply -f admission-policy.yaml
#
# the two images upgrade apart: before either one changes, add its new digest to approved below, and remove the old one after
# the gatekeeper's digest below is the one the chart runs by default; put your agent release's digest in place of the zeros
`

// check that the sample admission policies parse, each has a binding that denies, and the image policy lists only digests
func TestAdmissionPolicy(t *testing.T) {
	b, err := os.ReadFile("admission-policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	policies := map[string]*admissionregistrationv1.ValidatingAdmissionPolicy{}
	bindings := map[string]*admissionregistrationv1.ValidatingAdmissionPolicyBinding{}
	for _, doc := range bytes.Split(b, []byte("\n---")) {
		var meta struct{ Kind string }
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			t.Fatal(err)
		}
		switch meta.Kind {
		case "ValidatingAdmissionPolicy":
			p := &admissionregistrationv1.ValidatingAdmissionPolicy{}
			if err := yaml.UnmarshalStrict(doc, p); err != nil {
				t.Fatal(err)
			}
			policies[p.Name] = p
		case "ValidatingAdmissionPolicyBinding":
			p := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{}
			if err := yaml.UnmarshalStrict(doc, p); err != nil {
				t.Fatal(err)
			}
			bindings[p.Spec.PolicyName] = p
		}
	}
	for _, name := range []string{"setdrift-agent-images", "setdrift-agent-rbac"} {
		p := policies[name]
		if p == nil || p.Spec.FailurePolicy == nil || *p.Spec.FailurePolicy != admissionregistrationv1.Fail {
			t.Errorf("policy %s is missing or doesn't fail closed", name)
		}
		if bind := bindings[name]; bind == nil || !slices.Equal(bind.Spec.ValidationActions, []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny}) {
			t.Errorf("policy %s has no binding that denies", name)
		}
	}
	// the approved list holds only repository@sha256 images, a tag can move
	for _, v := range policies["setdrift-agent-images"].Spec.Variables {
		if v.Name != "approved" {
			continue
		}
		for _, line := range strings.Split(v.Expression, "\n") {
			line = strings.Trim(strings.TrimSpace(line), "[],'")
			if line != "" && !strings.Contains(line, "@sha256:") {
				t.Errorf("the approved list holds %q, not an image by digest", line)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
