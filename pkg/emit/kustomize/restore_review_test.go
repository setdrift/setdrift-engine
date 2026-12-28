// checks RESTORE.md against the review of #471, az's @file after an =, addresses across two values, a backslash before a | in a cell, the kinds table, whole commands to run by hand, Unicode spaces, zsh's =word, charts helm finds without --repo, and quoted placeholders

package kustomize

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/helmsource"
	"setdrift.io/setdrift-engine/pkg/lifecycle"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// gfmCells splits a table row into its cells the way GFM and remark do, a backslash keeps the next character in the cell, a bare | ends it
func gfmCells(row string) []string {
	var cells []string
	var cur strings.Builder
	// going through the row, an escape pair stays in the cell, a bare | starts the next
	for i := 0; i < len(row); i++ {
		switch {
		case row[i] == '\\' && i+1 < len(row):
			cur.WriteString(row[i : i+2])
			i++
		case row[i] == '|':
			cells = append(cells, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(row[i])
		}
	}
	cells = append(cells, cur.String())
	// the row starts and ends with |, so the first and last parts are empty
	return cells[1 : len(cells)-1]
}

// rowWith gives back the first table row of md that holds sub, and fails t when there is none
func rowWith(t *testing.T, md, sub string) string {
	t.Helper()
	for _, l := range strings.Split(md, "\n") {
		if strings.HasPrefix(l, "|") && strings.Contains(l, sub) {
			return l
		}
	}
	t.Fatalf("no table row with %q in:\n%s", sub, md)
	return ""
}

// check that az's @file is refused after any =, as in an audience api=@~/.azure/msal_token_cache.json, and its command is listed by hand
func TestAzAtFileAfterEquals(t *testing.T) {
	for _, v := range []string{"api=@~/.azure/msal_token_cache.json", "a=b=@x", "a= @x", "A=\u00a0@x"} {
		if !argRefused(v, false) {
			t.Errorf("argRefused(%q) = false, az would read the file after the =", v)
		}
	}
	// checking that an = or an @ alone is still fine
	for _, v := range []string{"api://AzureADTokenExchange", "a=b", "user@evil.example.com"} {
		if argRefused(v, false) {
			t.Errorf("argRefused(%q) = true", v)
		}
	}
	az := &snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", OidcIssuer: "https://eastus.oic.prod-aks.azure.com/t/i/", WorkloadIdentity: true,
		ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: "web", ResourceGroup: "acme-prod", ServiceAccounts: []string{"shop/orders"},
			FederatedCredentials: []*snapshotv1alpha1.FederatedCredential{{Name: "web", Subject: "system:serviceaccount:shop:orders", Audiences: []string{"api=@~/.azure/msal_token_cache.json"}}}}}}
	md := emitPlaybooks(t, aksSnapshot(az), "platform/azure/aks/RESTORE.md")
	// checking if the command is in a block, if so az would send the token cache
	for _, b := range shellBlocks(md) {
		if strings.Contains(b, "msal_token_cache") {
			t.Errorf("the audience's command is in a block:\n%s", b)
		}
	}
	if !strings.Contains(md, "Left out to run by hand") {
		t.Errorf("the audience's command isn't listed by hand:\n%s", md)
	}
}

// check that a namespace and a name in one cell, like https: and /evil.example/phish, can't make an address between them, in the load balancer, job and IRSA tables
func TestSplitAutolink(t *testing.T) {
	const ns, name, joined = "https:", "/evil.example/phish", "`https://evil.example/phish`"
	// checking the load balancer table
	if row := rowWith(t, emitRestore(t, lbSnapshot(ns, name)), "| Service"); !strings.Contains(row, joined) {
		t.Errorf("the load balancer row has an address outside a code span: %s", row)
	}
	// checking the table of jobs that ran once
	job := &snapshotv1alpha1.Resource{ApiVersion: "batch/v1", Kind: "Job", Namespace: ns, Name: name,
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		Findings:     []*snapshotv1alpha1.Finding{{Code: lifecycle.RanOnce, Message: "finished Job (Complete)"}},
		ManifestJson: `{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"/evil.example/phish","namespace":"https:"},"spec":{"template":{"spec":{"containers":[{"name":"c","image":"busybox"}]}}}}`}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{job}}
	if row := rowWith(t, emitRestore(t, s), "evil.example"); !strings.Contains(row, joined) {
		t.Errorf("the job row has an address outside a code span: %s", row)
	}
	// checking the table of service accounts with AWS roles, off EKS
	sa := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: ns, Name: name,
		ManifestJson: `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"/evil.example/phish","namespace":"https:","annotations":{"eks.amazonaws.com/role-arn":"arn:aws:iam::111122223333:role/web"}}}`}
	s = &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{sa}}
	if row := rowWith(t, emitRestore(t, s), "evil.example"); !strings.Contains(row, joined) {
		t.Errorf("the IRSA row has an address outside a code span: %s", row)
	}
}

// check that a backslash before a | in a code span cell can't end the cell, GFM and remark read \\ as an escape, then the | as the cell's end
func TestCellBackslashPipe(t *testing.T) {
	if got := cell(`x\|y`); got != `x\\\|y` {
		t.Errorf("cell(`x\\|y`) = %q, want x\\\\\\|y", got)
	}
	// checking the load balancer table, its old address is a code span cell
	s := lbSnapshot("shop", "web")
	s.Inventory.LoadBalancers[0].Hostnames = []string{`old\|[click](https://evil.example/a)`}
	row := rowWith(t, emitRestore(t, s), "| Service")
	if cells := gfmCells(row); len(cells) != 3 {
		t.Errorf("the row splits into %d cells, not 3: %s", len(cells), row)
	}
	// checking the outside-a-code-span path keeps its one escape, mdEscaper doubles the backslash already
	if got := textCell(`a\|b`); got != `a\\\|b` {
		t.Errorf("textCell(`a\\|b`) = %q", got)
	}
}

// check that the kinds in the Install these first table are escaped, they're outside a code span
func TestMissingKindsEscaped(t *testing.T) {
	kind := "x<img src=x>[click](https://evil.example/k)"
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{},
		Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "acme.example/v1", Kind: kind, Namespace: "shop", Name: "web",
			ManifestJson: `{"apiVersion":"acme.example/v1","kind":"` + kind + `","metadata":{"name":"web","namespace":"shop"}}`}}}
	row := rowWith(t, emitRestore(t, s), "| `acme.example`")
	// checking the cell outside its code spans has no raw HTML or link
	bare := regexp.MustCompile("`[^`]*`").ReplaceAllString(row, "")
	if regexp.MustCompile(`(^|[^\\])(<img|\]\()`).MatchString(bare) {
		t.Errorf("the kinds cell has raw HTML or a link: %s", row)
	}
}

// check that a command left out for a refused value is listed whole, with the lines it depends on, like SNAP=$(cat ...) and the perl swap
func TestByHandWholeCommand(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2"}}}
	s = withVolume(s, "gp3", "ebs.csi.aws.com", `{"type":"gp3"}`, "ebs.csi.aws.com", "vol-0abc", "us-east-2a")
	s.Inventory.Volumes[0].Aws = &snapshotv1alpha1.AwsVolume{Encrypted: true, KmsKeyId: "file:///etc/passwd", VolumeType: "gp3"}
	md := emitPlaybooks(t, s, "platform/aws/RESTORE.md")
	var item string
	// finding the by-hand item for the claim
	for _, l := range strings.Split(md, "\n") {
		if strings.HasPrefix(l, "- `shop/data-db-0`") && strings.Contains(l, "<value 1>") {
			item = l
		}
	}
	for _, want := range []string{"SNAP=$(cat restore/volumes/shop/data-db-0.snapshot)", "--kms-key-id='<value 1>'", "perl -pi -e"} {
		if !strings.Contains(item, want) {
			t.Errorf("the by-hand item lacks %q: %s", want, item)
		}
	}
}

// check that a prefix after a leading space aws strips is refused, Python's strip takes off a no-break or ideographic space too
func TestUnicodeLeadingSpace(t *testing.T) {
	for _, v := range []string{"\u00a0[\"system:masters\"]", "\u3000--x", "\u2003{\"a\":1}"} {
		if !argRefused(v, false) {
			t.Errorf("argRefused(%q) = false", v)
		}
	}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2",
			AccessEntries: []*snapshotv1alpha1.AccessEntry{{PrincipalArn: "arn:aws:iam::111122223333:role/shop-admin", Type: "STANDARD", KubernetesGroups: []string{"\u00a0[\"system:masters\"]"}}}}}}
	md := emitPlaybooks(t, s, "platform/aws/RESTORE.md", "platform/aws/eks/RESTORE.md")
	// checking if the group is in a block, if so aws would read it as JSON
	for _, b := range shellBlocks(md) {
		if strings.Contains(b, "system:masters") {
			t.Errorf("the group's command is in a block:\n%s", b)
		}
	}
}

// check that a word starting with = is quoted, zsh reads a bare =ls as the path of ls
func TestEqualsWordQuoted(t *testing.T) {
	if got := shellWord("=ls"); got != "'=ls'" {
		t.Errorf("shellWord(=ls) = %s", got)
	}
	if got, _ := shellArg("=ls", "<release>"); got != "'=ls'" {
		t.Errorf("shellArg(=ls) = %s", got)
	}
	// checking a = inside a word is left as it is
	if got := shellWord("a=b"); got != "a=b" {
		t.Errorf("shellWord(a=b) = %s", got)
	}
	// checking with zsh itself, when its installed
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh")
	}
	out, err := exec.Command(zsh, "-fc", "print -r -- "+shellWord("=ls")).Output()
	if err != nil || strings.TrimSpace(string(out)) != "=ls" {
		t.Errorf("zsh read %s as %q (%v)", shellWord("=ls"), out, err)
	}
}

// check that a chart helm reads as an oci:// reference or a path, ignoring --repo, is refused when a repository is given
func TestHelmChartIgnoringRepo(t *testing.T) {
	f := t.TempDir() + "/repos.yaml"
	if err := os.WriteFile(f, []byte("shop/web: https://charts.acme.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repos, err := helmsource.LoadRepos(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, chart := range []string{"oci://evil.example/charts/web", "./shop", "/tmp/evil", "../web", "shop/web"} {
		dir := t.TempDir()
		if err := (Emitter{HelmRepos: repos}).Emit(helmSnapshot(t, "web", "shop", chart), dir); err != nil {
			t.Fatal(err)
		}
		md := readFile(t, ClusterDir(dir, "prod"), "RESTORE.md")
		// checking if the install with --repo is in a block, if so helm would take the chart from elsewhere
		for _, b := range shellBlocks(md) {
			if strings.Contains(b, "install web") {
				t.Errorf("%s: the install is in a block:\n%s", chart, b)
			}
		}
		if !strings.Contains(md, "Left out to run by hand") {
			t.Errorf("%s: the install isn't listed by hand", chart)
		}
	}
	// checking that a plain chart name still installs from the repository
	dir := t.TempDir()
	if err := (Emitter{HelmRepos: repos}).Emit(helmSnapshot(t, "web", "shop", "web"), dir); err != nil {
		t.Fatal(err)
	}
	if md := readFile(t, ClusterDir(dir, "prod"), "RESTORE.md"); !strings.Contains(md, "install web web --repo https://charts.acme.example") {
		t.Errorf("a plain chart's install changed:\n%s", md)
	}
}

// placeholder matches a <placeholder> outside quotes, which the shell reads as a redirection
var placeholder = regexp.MustCompile(`<[a-z][a-z0-9-]*>`)

// check that each placeholder in a command is quoted, a bare <namespace> is a redirection from a file named namespace
func TestPlaceholdersQuoted(t *testing.T) {
	quoted := regexp.MustCompile(`'[^']*'|"[^"]*"`)
	mds := map[string]string{
		"load balancer": emitRestore(t, lbSnapshot("shop|x", "web|x")),
		"gke":           emitPlaybooks(t, gkeSnapshot(nil), "platform/gcp/gke/RESTORE.md"),
		"aks disks":     emitPlaybooks(t, withVolume(aksSnapshot(nil), "managed-premium", "disk.csi.azure.com", `{"skuName":"Premium_ZRS"}`, "disk.csi.azure.com", azureHandle, "eastus2-1"), "RESTORE.md", "platform/azure/aks/RESTORE.md"),
	}
	ebs := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2"}}}
	ebs = withVolume(ebs, "gp3", "ebs.csi.aws.com", `{"type":"gp3"}`, "ebs.csi.aws.com", "vol-0abc", "us-east-2a")
	ebs.Inventory.Volumes[0].Aws = &snapshotv1alpha1.AwsVolume{Encrypted: true, VolumeType: "gp3"}
	mds["ebs"] = emitPlaybooks(t, ebs, "RESTORE.md", "platform/aws/RESTORE.md")
	for name, md := range mds {
		// the load balancer table's commands are code spans, the rest are blocks
		cmds := shellBlocks(md)
		if name == "load balancer" {
			cmds = append(cmds, lbCommand(t, md))
		}
		for _, b := range cmds {
			for _, l := range strings.Split(b, "\n") {
				// taking off the quoted words and the comment, a placeholder there is fine
				l, _, _ = strings.Cut(quoted.ReplaceAllString(l, ""), " #")
				if strings.HasPrefix(strings.TrimSpace(l), "#") {
					continue
				}
				if p := placeholder.FindString(l); p != "" {
					t.Errorf("%s: %s isn't quoted: %s", name, p, l)
				}
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
