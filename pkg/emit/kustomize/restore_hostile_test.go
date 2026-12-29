// checks RESTORE.md against hostile snapshot values: invisible runes, markdown in role names, namespace lists, repeated notes and colliding values files

package kustomize

import (
	"regexp"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// emitPlaybooks writes the export of s and gives back its RESTORE.md and the platform playbooks under it, joined
func emitPlaybooks(t *testing.T, s *snapshotv1alpha1.Snapshot, rels ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	// reading each playbook asked for
	for _, rel := range rels {
		b.WriteString(readFile(t, ClusterDir(dir, s.GetCluster().GetName()), rel))
	}
	return b.String()
}

// check that default ignorable runes (variation selectors, the combining grapheme joiner, tags) are hidden, and shellWord writes each as an escape
func TestDefaultIgnorableHidden(t *testing.T) {
	for _, r := range []rune{'\u034F', '\uFE00', '\uFE0F', '\U000E0001', '\U000E0100', '\U000E01EF'} {
		// fitsLine is defined in internal/shellmd
		if fitsLine("shop" + string(r) + "web") {
			t.Errorf("fitsLine takes U+%04X as it is", r)
		}
		// checking if shellWord kept the rune as it is
		if w := shellWord("shop" + string(r) + "web"); strings.ContainsRune(w, r) || !strings.Contains(w, `\u`) && !strings.Contains(w, `\U`) {
			t.Errorf("shellWord keeps U+%04X as it is: %q", r, w)
		}
	}
	// checking if a federated credential's subject and audience with a variation selector reach the az command as they are
	s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", OidcIssuer: "https://eastus.oic.prod-aks.azure.com/t/i/", WorkloadIdentity: true,
		ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: "orders", ResourceGroup: "acme-identities", ServiceAccounts: []string{"shop/orders"},
			FederatedCredentials: []*snapshotv1alpha1.FederatedCredential{{Name: "prod-orders", Subject: "system:serviceaccount:shop:orders\uFE0F", Audiences: []string{"api://AzureADTokenExchange\u034F"}}}}}})
	md := emitPlaybooks(t, s, "platform/azure/aks/RESTORE.md")
	if strings.ContainsAny(md, "\uFE0F\u034F") || !strings.Contains(md, `orders\ufe0f`) || !strings.Contains(md, `AzureADTokenExchange\u034f`) {
		t.Errorf("the AKS playbook keeps an invisible rune or doesn't escape it:\n%s", md)
	}
	// checking if an access entry's kubernetes group with a tag rune reaches the aws command as it is
	e := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2",
			AccessEntries: []*snapshotv1alpha1.AccessEntry{{PrincipalArn: "arn:aws:iam::111122223333:role/shop-admin", Type: "STANDARD", KubernetesGroups: []string{"shop-admins\U000E0100"}}}}}}
	md = emitPlaybooks(t, e, "platform/aws/RESTORE.md", "platform/aws/eks/RESTORE.md")
	if strings.ContainsRune(md, '\U000E0100') || !strings.Contains(md, `shop-admins\U000e0100`) {
		t.Errorf("the EKS playbook keeps an invisible rune or doesn't escape it:\n%s", md)
	}
}

// check that an AKS role assignment and a GKE conditional grant are code spans, so a role never renders as a link or HTML
func TestRolesAreCodeSpans(t *testing.T) {
	const role = "[Reader](https://evil.example)<img src=x onerror=alert(1)>"
	s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", OidcIssuer: "https://eastus.oic.prod-aks.azure.com/t/i/", WorkloadIdentity: true,
		ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: "orders", ResourceGroup: "acme-identities", ServiceAccounts: []string{"shop/orders"},
			RoleAssignments: []*snapshotv1alpha1.RoleAssignment{{Role: role, Scope: "/subscriptions/x/resourceGroups/acme-data"}}}}})
	md := emitPlaybooks(t, s, "platform/azure/aks/RESTORE.md")
	if !strings.Contains(md, "- `"+role+"` on `/subscriptions/x/resourceGroups/acme-data`\n") {
		t.Errorf("the AKS role isn't a code span:\n%s", md)
	}
	g := gkeSnapshot(&snapshotv1alpha1.GcpInventory{ProjectId: "example-project", ClusterName: "prod", Location: "us-central1", WorkloadPool: "example-project.svc.id.goog",
		DirectGrants: []*snapshotv1alpha1.WorkloadGrant{{ServiceAccount: "shop/<b>cart</b>", Role: "roles/x (when " + role + ")"}}})
	md = emitPlaybooks(t, g, "platform/gcp/gke/RESTORE.md")
	if !strings.Contains(md, "- `roles/x (when "+role+")` for `shop/<b>cart</b>`\n") {
		t.Errorf("the GKE conditional grant isn't a code span:\n%s", md)
	}
}

// check that an access policy naming a namespace that isnt a namespace name, like shop,kube-system which aws would split, gets no command and is listed instead
func TestAccessPolicyNamespacesChecked(t *testing.T) {
	const arn = "arn:aws:iam::111122223333:role/shop-dev"
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2",
			AccessEntries: []*snapshotv1alpha1.AccessEntry{{PrincipalArn: arn, Type: "STANDARD", Policies: []*snapshotv1alpha1.AccessPolicy{
				{PolicyArn: "arn:aws:eks::aws:cluster-access-policy/AmazonEKSEditPolicy", Scope: "namespace", Namespaces: []string{"shop,kube-system"}},
				{PolicyArn: "arn:aws:eks::aws:cluster-access-policy/AmazonEKSViewPolicy", Scope: "namespace", Namespaces: []string{"shop", "orders"}},
				{PolicyArn: "arn:aws:eks::aws:cluster-access-policy/AmazonEKSAdminPolicy", Scope: "namespace"},
			}}}}}}
	md := emitPlaybooks(t, s, "platform/aws/RESTORE.md", "platform/aws/eks/RESTORE.md")
	// checking each associate command, none may grant kube-system, and the valid one keeps its command
	var view bool
	for _, l := range strings.Split(md, "\n") {
		if !strings.Contains(l, "associate-access-policy") {
			continue
		}
		if strings.Contains(l, "kube-system") || strings.Contains(l, "AmazonEKSEditPolicy") || strings.Contains(l, "AmazonEKSAdminPolicy") {
			t.Errorf("an access policy with a bad namespace list got a command: %s", l)
		}
		view = view || strings.Contains(l, "AmazonEKSViewPolicy") && strings.Contains(l, "type=namespace,namespaces=shop,orders")
	}
	if !view {
		t.Errorf("the valid namespace policy lost its command:\n%s", md)
	}
	for _, w := range []string{
		"These access policies name a namespace that isn't a valid namespace name",
		"- `arn:aws:eks::aws:cluster-access-policy/AmazonEKSEditPolicy` for `" + arn + "`, namespaces `shop,kube-system`",
		"AmazonEKSAdminPolicy` for `" + arn + "`",
	} {
		if !strings.Contains(md, w) {
			t.Errorf("the EKS playbook lacks %q:\n%s", w, md)
		}
	}
}

// check that an EBS volume whose handle cant go on a command line is listed once, not once per copy block
func TestEBSOddHandlesOnce(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2"}}}
	s = withVolume(s, "gp3", "ebs.csi.aws.com", `{"type":"gp3"}`, "ebs.csi.aws.com", "vol-0abc\u202e", "us-east-2a")
	md := emitPlaybooks(t, s, "platform/aws/RESTORE.md")
	if n := strings.Count(md, "These volumes have a handle with a line break"); n != 1 {
		t.Errorf("the odd handle note is there %d times, want 1:\n%s", n, md)
	}
	if n := strings.Count(md, "- `shop/data-db-0` in "); n != 1 {
		t.Errorf("the volume is listed %d times, want 1:\n%s", n, md)
	}
}

// check that two releases SafeName makes the same, a b and a_b, get values files of their own
func TestHelmValuesFilesUnique(t *testing.T) {
	s := helmSnapshot(t, "a b", "shop", "web")
	other := helmSnapshot(t, "a_b", "shop", "web").Resources[0]
	other.Name = "web-cm2"
	other.ManifestJson = strings.Replace(other.ManifestJson, `"web-cm"`, `"web-cm2"`, 1)
	s.Resources = append(s.Resources, other)
	md := emitRestore(t, s)
	files := map[string]bool{}
	// collecting the values file each install reads
	for _, m := range regexp.MustCompile(`mktemp ("[^"]*-values\.XXXXXX")`).FindAllStringSubmatch(md, -1) {
		files[m[1]] = true
	}
	if len(files) != 2 {
		t.Errorf("want 2 values files, got %v:\n%s", files, md)
	}
	// checking that valuesName keeps a name thats free and changes one thats taken
	used := map[string]bool{}
	if a, b := valuesName(used, "shop", "a b"), valuesName(used, "shop", "a_b"); a != "shop-a_b" || b == a || !strings.HasPrefix(b, "shop-a_b-") {
		t.Errorf("valuesName gave %q and %q", a, b)
	}
}

// redirects counts the < and > in a shell line outside quotes, each a redirection to the shell
func redirects(l string) int {
	n := 0
	var quote rune
	// going through the line, keeping track of the quote its in
	for _, r := range l {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
		case r == '<' || r == '>':
			n++
		}
	}
	return n
}

// check that helm's placeholders are quoted, so a command run with <repo> or <release> left in fails in helm, never as a shell redirection that writes to /<chart>
func TestHelmPlaceholdersQuoted(t *testing.T) {
	// a release named like an option gets <release>, and the repository is unknown, so the chart is <repo>/web
	md := emitRestore(t, helmSnapshot(t, "-x", "shop", "web"))
	var install string
	// finding the install line
	for _, b := range shellBlocks(md) {
		for _, l := range commandLines(b) {
			if strings.Contains(l, "helm --kube-context \"$DST\" install") {
				install = l
			}
		}
	}
	if !strings.Contains(install, "'<release>'") || !strings.Contains(install, "'<repo>/web'") {
		t.Fatalf("the install line doesn't quote the placeholders:\n%s", md)
	}
	// checking the only redirection is the values file's
	if n := redirects(install); n != 1 {
		t.Errorf("the install line has %d redirections, want 1, > \"$VALUES\":\n%s", n, install)
	}
	// an unknown chart is quoted too
	md = emitRestore(t, helmSnapshot(t, "web", "shop", ""))
	if !strings.Contains(md, "'<repo>/<chart>'") {
		t.Errorf("an unknown chart isn't quoted:\n%s", md)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
