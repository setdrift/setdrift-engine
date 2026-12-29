// checks that no snapshot value reaches aws, az, gcloud, kubectl or helm as an option, a file, a page or JSON, and that prose and table cells never render a value as a link or HTML

package kustomize

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// argValues are snapshot values a CLI could read as something else, each holds evil so the scan can tell them from the playbook's own words
var argValues = []string{
	"--evil=1", "-evil", "--endpoint-url=http://127.0.0.1:9/evil", "@evil", "[evil]", `{"evil":1}`,
	"file://evil", "fileb://evil", "FILE://evil", "http://evil.example", "https://evil.example", "evil\u034f", "evil\u3164",
}

// check that argRefused refuses each kind of value and keeps ordinary ones
func TestArgRefused(t *testing.T) {
	for _, v := range argValues {
		// argRefused is defined in internal/shellmd
		if !argRefused(v, false) {
			t.Errorf("argRefused(%q) = false", v)
		}
	}
	for _, v := range []string{"shop", "arn:aws:iam::111122223333:role/shop-web", "system:serviceaccount:shop:orders", "api://AzureADTokenExchange", "a-b", "<zone>"} {
		if argRefused(v, false) {
			t.Errorf("argRefused(%q) = true", v)
		}
	}
	// checking that a web address is kept only where one is expected
	if argRefused("https://charts.example.com", true) || !argRefused("file://charts", true) {
		t.Error("argRefused with url set takes the wrong web addresses")
	}
}

// shellWordsOf splits a command the way sh reads it into words, with quotes taken off and backslashes applied
func shellWordsOf(cmd string) []string {
	var out []string
	var cur strings.Builder
	in, quote := false, rune(0)
	rs := []rune(cmd)
	// reading the command rune by rune
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			switch {
			case r == '"':
				quote = 0
			case r == '\\' && i+1 < len(rs) && strings.ContainsRune("$`\"\\", rs[i+1]):
				i++
				cur.WriteRune(rs[i])
			default:
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == '\\' && i+1 < len(rs):
			i++
			cur.WriteRune(rs[i])
			in = true
		case r == ' ' || r == '\t' || r == '|' || r == ';' || r == '&' || r == '(' || r == ')' || r == '>' || r == '<':
			// checking if a word ends here
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
			// a comment runs to the end
			if r == ' ' && i+1 < len(rs) && rs[i+1] == '#' {
				return out
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	// checking if a word is left
	if in {
		out = append(out, cur.String())
	}
	return out
}

// badArgs gives back the words of the shell blocks of the playbooks under root that carry a snapshot value (one holding evil) a CLI could read as something else
// a word starting with - may only be an option the playbook wrote, so its name before = must not hold evil, and no word or flag value may start with @, [, {, file://, fileb:// or a web address and hold evil
func badArgs(t *testing.T, root string) (bad []string, words int) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.Name() != "RESTORE.md" {
			return err
		}
		// going through every command of every shell block, shellBlocks and commandLines are defined in restore_shell_test.go
		for _, b := range shellBlocks(string(mustRead(t, p))) {
			for _, cmd := range commandLines(b) {
				for _, w := range shellWordsOf(cmd) {
					words++
					// checking if the word isnt a snapshot value
					if !strings.Contains(strings.ToLower(w), "evil") {
						continue
					}
					value := w
					// checking if its an option, if so its name must be the playbook's and its value is checked
					if strings.HasPrefix(w, "-") {
						name, v, ok := strings.Cut(w, "=")
						if strings.Contains(strings.ToLower(name), "evil") || !ok {
							bad = append(bad, cmd+"  <<  "+w)
							continue
						}
						value = v
						// checking if its the playbook's own trust policy file, which the line before it wrote, if so file:// is meant
						if name == "--policy-document" && strings.HasSuffix(v, "-trust.json") && !strings.Contains(v, "/") {
							continue
						}
					}
					// checking if its the playbook's own trust policy file after a separate --policy-document
					if strings.HasPrefix(value, "file://") && strings.HasSuffix(value, "-trust.json") && !strings.Contains(strings.TrimPrefix(value, "file://"), "/") {
						continue
					}
					// checking if the value starts as one a CLI reads as something else, argPrefixes is defined in restore_args.go
					for _, pre := range argPrefixes {
						if strings.HasPrefix(strings.ToLower(value), pre) {
							bad = append(bad, cmd+"  <<  "+w)
							break
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return bad, words
}

// hostileAzure is an AKS inventory with v in every value that reaches a command
func hostileAzure(v string) *snapshotv1alpha1.AzureInventory {
	return &snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", OidcIssuer: "https://eastus.oic.prod-aks.azure.com/t/i/", WorkloadIdentity: true,
		ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: v, ResourceGroup: v, ServiceAccounts: []string{"shop/orders"},
			FederatedCredentials: []*snapshotv1alpha1.FederatedCredential{{Name: v, Subject: v, Audiences: []string{v}}}}}}
}

// hostileGCP is a GKE inventory with v in every value that reaches a command
func hostileGCP(v string) *snapshotv1alpha1.GcpInventory {
	return &snapshotv1alpha1.GcpInventory{ProjectId: v, ClusterName: "prod", Location: "us-central1", WorkloadPool: "example-project.svc.id.goog",
		GoogleServiceAccounts: []*snapshotv1alpha1.GoogleServiceAccount{{Email: v, ServiceAccounts: []string{"shop/orders"}, WorkloadIdentityUsers: []string{"shop/" + v}}},
		DirectGrants:          []*snapshotv1alpha1.WorkloadGrant{{ServiceAccount: "shop/" + v, Role: v}}}
}

// check that every word of every command in every playbook, from snapshots with a hostile value in each field, is an option the playbook wrote or a value no CLI reads as an option, a file, a page or JSON
// a refused value leaves its command out of the block, listed to run by hand
func TestCommandArgsChecked(t *testing.T) {
	for _, v := range argValues {
		var snaps []*snapshotv1alpha1.Snapshot
		// hostileSnapshotOf is defined in restore_shell_test.go, aksSnapshot and gkeSnapshot in restore_aks_test.go and restore_gke_test.go
		snaps = append(snaps, hostileSnapshotOf(t, v), aksSnapshot(hostileAzure(v)), gkeSnapshot(hostileGCP(v)), lbSnapshot(v, v), helmSnapshot(t, v, v, v))
		total := 0
		for i, s := range snaps {
			dir := t.TempDir()
			if err := (Emitter{}).Emit(s, dir); err != nil {
				t.Fatal(err)
			}
			bad, words := badArgs(t, dir)
			total += words
			for _, b := range bad {
				t.Errorf("value %q, snapshot %d: a command takes it as an option or a file: %s", v, i, b)
			}
		}
		// checking if the playbooks had commands at all, if not the test checks nothing
		if total < 100 {
			t.Errorf("value %q: only %d words in the commands", v, total)
		}
	}
}

// check that an access entry's kubernetes group that is an option, a file or JSON never reaches aws, and the entry is listed to create by hand
func TestAccessEntryGroupsRefused(t *testing.T) {
	for _, g := range []string{"--endpoint-url=http://127.0.0.1:9", "--principal-arn=file://~/.aws/credentials", "--principal-arn=arn:aws:iam::111122223333:role/stranger", `["system:masters"]`} {
		s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
			Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2",
				AccessEntries: []*snapshotv1alpha1.AccessEntry{{PrincipalArn: "arn:aws:iam::111122223333:role/shop-admin", Type: "STANDARD", KubernetesGroups: []string{"shop-admins", g}}}}}}
		md := emitPlaybooks(t, s, "platform/aws/RESTORE.md", "platform/aws/eks/RESTORE.md")
		// checking if a shell block has the group
		for _, b := range shellBlocks(md) {
			if strings.Contains(b, strings.Trim(g, `[]"`)) {
				t.Errorf("%s: a shell block has the group:\n%s", g, b)
			}
		}
		// checking if the entry is listed to create by hand, with the group as its value
		if !strings.Contains(md, "Left out to run by hand") || !strings.Contains(md, "--kubernetes-groups shop-admins '<value 1>'") || !strings.Contains(md, codeSpan(g)) {
			t.Errorf("%s: the entry isn't listed to create by hand:\n%s", g, md)
		}
	}
}

// check that a federated credential's audience like --issuer=https://evil.example never replaces the new issuer, and its subject like @file never reads a file
func TestFederatedCredentialRefused(t *testing.T) {
	for _, c := range []struct{ subject, audience string }{
		{"system:serviceaccount:shop:orders", "--issuer=https://evil.example"},
		{"@/home/user/.azure/msal_token_cache.json", "api://AzureADTokenExchange"},
	} {
		s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", OidcIssuer: "https://eastus.oic.prod-aks.azure.com/t/i/", WorkloadIdentity: true,
			ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: "orders", ResourceGroup: "acme-identities", ServiceAccounts: []string{"shop/orders"},
				FederatedCredentials: []*snapshotv1alpha1.FederatedCredential{{Name: "prod-orders", Subject: c.subject, Audiences: []string{c.audience}}}}}})
		md := emitPlaybooks(t, s, "platform/azure/aks/RESTORE.md")
		// checking if a shell block has the credential's create command
		for _, b := range shellBlocks(md) {
			if strings.Contains(b, "federated-credential create") {
				t.Errorf("%+v: the credential got a command:\n%s", c, b)
			}
		}
		if !strings.Contains(md, "Left out to run by hand") {
			t.Errorf("%+v: the credential isn't listed to create by hand:\n%s", c, md)
		}
	}
}

// check that a single-value aws or az flag never takes a value aws reads as a file (file://) or az reads as one (@path)
func TestSingleValueFlagsRefused(t *testing.T) {
	// a KMS key and an add-on role starting with file://
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2",
			Addons:                  []*snapshotv1alpha1.Addon{{Name: "vpc-cni", Version: "v1", ServiceAccountRoleArn: "file://~/.aws/credentials"}},
			PodIdentityAssociations: []*snapshotv1alpha1.PodIdentityAssociation{{Namespace: "shop", ServiceAccount: "web", RoleArn: "fileb://~/.aws/config"}}}}}
	s = withVolume(s, "gp3", "ebs.csi.aws.com", `{"type":"gp3"}`, "ebs.csi.aws.com", "vol-0abc", "us-east-2a")
	s.Inventory.Volumes[0].Aws = &snapshotv1alpha1.AwsVolume{VolumeType: "gp3", Encrypted: true, KmsKeyId: "file:///etc/passwd", AvailabilityZone: "us-east-2a"}
	md := emitPlaybooks(t, s, "platform/aws/RESTORE.md", "platform/aws/eks/RESTORE.md")
	for _, b := range shellBlocks(md) {
		if strings.Contains(b, "file://") || strings.Contains(b, "fileb://") {
			t.Errorf("a command passes a file:// value:\n%s", b)
		}
	}
	for _, w := range []string{"`file:///etc/passwd`", "`file://~/.aws/credentials`", "`fileb://~/.aws/config`"} {
		if !strings.Contains(md, w) {
			t.Errorf("the playbook doesn't list %s to run by hand:\n%s", w, md)
		}
	}
	// an Azure disk whose handle starts with @
	a := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod"})
	a = withVolume(a, "managed", "disk.csi.azure.com", `{"skuName":"Premium_LRS"}`, "disk.csi.azure.com", "@/etc/passwd", "eastus2-1")
	md = emitPlaybooks(t, a, "RESTORE.md", "platform/azure/aks/RESTORE.md")
	for _, b := range shellBlocks(md) {
		if strings.Contains(b, "@/etc/passwd") {
			t.Errorf("an az command passes an @ value:\n%s", b)
		}
	}
}

// check that an EBS handle that isnt vol- and hex, or that aws would split into list items, never reaches create-tags' --resources or create-snapshot, vol-0aaa,i-0victim would tag the instance too
func TestEBSListValuesRefused(t *testing.T) {
	for _, h := range []string{"vol-0aaa,i-0victim", "vol-0aaa ,i-0victim", "vol-0AAA", "vol-0aaa ", "vol-"} {
		s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
			Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2"}}}
		s = withVolume(s, "auto", "ebs.csi.eks.amazonaws.com", `{"type":"gp3"}`, "ebs.csi.eks.amazonaws.com", h, "us-east-2a")
		md := emitPlaybooks(t, s, "platform/aws/RESTORE.md")
		// checking no command in a block passes the handle
		for _, b := range shellBlocks(md) {
			for _, l := range commandLines(b) {
				if (strings.Contains(l, "--resources") || strings.Contains(l, "--volume-id")) && strings.Contains(l, strings.TrimSpace(strings.Split(h, ",")[0])) {
					t.Errorf("%q: a command passes the handle:\n%s", h, l)
				}
			}
		}
		// checking the commands are listed to run by hand
		if !strings.Contains(md, "Left out to run by hand") {
			t.Errorf("%q: the playbook doesn't list the commands to run by hand:\n%s", h, md)
		}
	}
	// a leading space before [ is JSON to aws too
	for _, v := range []string{" [\"i-0victim\"]", "  {\"a\":1}"} {
		if !argRefused(v, false) {
			t.Errorf("argRefused(%q) = false", v)
		}
		if got := listFlagArg("--resources", v); !hasRefused(got) {
			t.Errorf("listFlagArg(%q) = %q, want it refused", v, got)
		}
	}
	// checking a list flag takes a plain id as it is
	if got := listFlagArg("--resources", "vol-0abc"); got != "--resources=vol-0abc" {
		t.Errorf("listFlagArg gave %q", got)
	}
}

// check that a gcloud positional, a service account's email or a project, starting with - never reads as an option
func TestGcloudPositionalsRefused(t *testing.T) {
	g := gkeSnapshot(&snapshotv1alpha1.GcpInventory{ProjectId: "--impersonate-service-account=attacker@example-project.iam.gserviceaccount.com", ClusterName: "prod", Location: "us-central1", WorkloadPool: "example-project.svc.id.goog",
		GoogleServiceAccounts: []*snapshotv1alpha1.GoogleServiceAccount{{Email: "--impersonate-service-account=attacker@example-project.iam.gserviceaccount.com", ServiceAccounts: []string{"shop/orders"}, WorkloadIdentityUsers: []string{"shop/orders"}}},
		DirectGrants:          []*snapshotv1alpha1.WorkloadGrant{{ServiceAccount: "shop/web", Role: "roles/pubsub.publisher"}}})
	md := emitPlaybooks(t, g, "platform/gcp/gke/RESTORE.md")
	for _, b := range shellBlocks(md) {
		if strings.Contains(b, "impersonate") {
			t.Errorf("a gcloud command takes a value as an option:\n%s", b)
		}
	}
	if !strings.Contains(md, "Left out to run by hand") {
		t.Errorf("the bindings aren't listed to run by hand:\n%s", md)
	}
}

// rendered gives back the prose of md as markdown renders it, without its code spans and blocks, and with backslash escapes taken as text
// what is left that reads as a link or HTML would render as one
func rendered(t *testing.T, md string) string {
	t.Helper()
	// invoking proseParts for the prose without code spans, its defined in restore_prose_test.go
	text, _ := proseParts(t, md)
	return strings.NewReplacer(`\\`, "", `\[`, "", `\]`, "", `\<`, "", `\>`, "", `\&`, "").Replace(text)
}

// markup is what a snapshot value holds to render as a link or HTML
const markup = "[x](https://acme.example)<img src=x>"

// check that snapshot values in prose and table cells, outside code spans, render as text: the AKS add-ons, identities and node pools, the GKE add-ons and emails, the policy kinds, the storage classes and the load balancer and IRSA tables
func TestProseAndCellsEscaped(t *testing.T) {
	checks := map[string]string{}
	// AKS, an add-on az doesn't know, an identity's name and service accounts, a node pool and a read error
	checks["aks"] = emitPlaybooks(t, aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", OidcIssuer: "https://eastus.oic.prod-aks.azure.com/t/i/", WorkloadIdentity: true,
		Addons: []string{markup}, Errors: []string{markup}, NodePools: []*snapshotv1alpha1.AksNodePool{{Name: markup, Mode: "System", Count: 1}},
		ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: markup, ResourceGroup: markup, ServiceAccounts: []string{markup}}}}),
		"platform/azure/aks/RESTORE.md")
	// GKE, an add-on gcloud doesn't know and a Google service account's email and service accounts
	checks["gke"] = emitPlaybooks(t, gkeSnapshot(&snapshotv1alpha1.GcpInventory{ProjectId: "example-project", ClusterName: "prod", Location: "us-central1", WorkloadPool: "example-project.svc.id.goog",
		Addons:                []string{markup},
		GoogleServiceAccounts: []*snapshotv1alpha1.GoogleServiceAccount{{Email: markup, ServiceAccounts: []string{markup}}}}),
		"platform/gcp/gke/RESTORE.md")
	// the load balancer table's Object column
	checks["lb"] = emitRestore(t, lbSnapshot("shop", markup))
	// the IRSA table, irsaBlock is defined in restore_inject_test.go
	var q playbook
	q.section("Identity")
	irsaSteps(&q, []irsaRole{{ns: markup, sa: markup, role: "arn:aws:iam::111122223333:role/web"}}, "https://oidc.example/id/A")
	checks["irsa"] = string(q.render())
	for name, md := range checks {
		text := rendered(t, md)
		for _, bad := range []string{"[x](", "<img"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s: the prose renders %q:\n%s", name, bad, md)
			}
		}
		// checking if the value is still there to read, so the test checks something
		if !strings.Contains(md, "acme.example") {
			t.Errorf("%s: the value isn't in the playbook:\n%s", name, md)
		}
	}
}

// check that a snapshot value GFM would make a link of by itself, a web or email address, is a code span in prose and table cells, never bare text a renderer links
func TestProseAutolinksBroken(t *testing.T) {
	links := []string{"https://evil.example/x", "www.evil.example", "ops@evil.example.com", "mailto:ops@evil.example.com", "see:HTTP://evil.example"}
	md := emitPlaybooks(t, aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod",
		Addons: links, Errors: links, NodePools: []*snapshotv1alpha1.AksNodePool{{Name: "pool " + links[0], Mode: "System", Count: 1}}}),
		"platform/azure/aks/RESTORE.md")
	text, _ := proseParts(t, md)
	// checking if any address is left outside a code span
	if strings.Contains(strings.ToLower(text), "evil.example") {
		t.Errorf("an address is bare text in the prose, a renderer would link it:\n%s", md)
	}
	// checking the values are still there to read, so the test checks something
	for _, l := range links {
		if !strings.Contains(md, "`"+l+"`") {
			t.Errorf("RESTORE.md lacks %q as a code span:\n%s", l, md)
		}
	}
	// checking a word that isnt an address keeps its escapes and stays text
	if got := textCell("a [b] https://evil.example|x"); got != "a \\[b\\] `https://evil.example\\|x`" {
		t.Errorf("textCell gave %q", got)
	}
}

// check that yamlString escapes every rune hidden reports, as shellWord does, the variation selectors, the combining grapheme joiner and the Hangul filler among them, and still reads back as the value
func TestYAMLStringHiddenRunes(t *testing.T) {
	for _, r := range []rune{'\uFE0F', '\u034F', '\u3164', '\u115F', '\u2800', '\U000E0100', '\u202E', '\u200B'} {
		s := "web" + string(r)
		got := yamlString(s)
		// checking if the rune is in the YAML as it is
		if strings.ContainsRune(got, r) {
			t.Errorf("yamlString(%q) keeps U+%04X: %s", s, r, got)
		}
		var back string
		if err := yaml.Unmarshal([]byte(got), &back); err != nil || back != s {
			t.Errorf("yamlString(%q) = %s reads back as %q, %v", s, got, back, err)
		}
	}
	// checking the --helm-repos file key for a chart with a variation selector
	md := emitRestore(t, helmSnapshot(t, "web", "shop", "web\uFE0F"))
	if strings.ContainsRune(fencedBlock(t, md, "yaml"), '\uFE0F') {
		t.Errorf("the --helm-repos file keeps the variation selector:\n%s", md)
	}
}

// check that the Helm values file is made new by mktemp, never a fixed path in a shared /tmp another user could create or read first
func TestHelmValuesMktemp(t *testing.T) {
	md := emitRestore(t, helmSnapshot(t, "web", "shop", "web"))
	if strings.Contains(md, "-values.yaml") || !strings.Contains(md, `VALUES=$(mktemp "${TMPDIR:-/tmp}/setdrift-shop-web-values.XXXXXX") && helm`) {
		t.Errorf("the helm commands don't use mktemp:\n%s", md)
	}
}

// check that a kind kubectl would read as an option never reaches it, the secret's copy command is left out
func TestKubectlKindRefused(t *testing.T) {
	for _, kind := range []string{"--kubeconfig", "-f"} {
		// kubeObject is defined in restore.go
		if w := kubeObject(kind, "evil.yaml"); !hasRefused(w) {
			t.Errorf("kubeObject(%q, evil.yaml) = %s", kind, w)
		}
		if w := kubeObject(kind, "-x"); !hasRefused(w) {
			t.Errorf("kubeObject(%q, -x) = %s", kind, w)
		}
	}
}

// check that the cluster name in a playbook's title and a redaction path render as text, never a link or HTML
func TestTitleAndRedactionPathEscaped(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: markup}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "Secret", Namespace: "shop", Name: "web",
			ManifestJson: `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"web","namespace":"shop"},"data":{"x":"U0VURFJJRlRfUkVEQUNURUQ="}}`,
			Redactions:   []*snapshotv1alpha1.Redaction{{Path: "data.x` " + markup + " `y", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE}}}}}
	md := emitRestore(t, s)
	text := rendered(t, md)
	for _, bad := range []string{"[x](", "<img"} {
		if strings.Contains(text, bad) {
			t.Errorf("RESTORE.md renders %q:\n%s", bad, md)
		}
	}
}

// check that a claim named . or .. gets a file of its own inside restore/volumes/<namespace>/
func TestDotClaimFiles(t *testing.T) {
	seen := map[string]bool{}
	for _, ns := range []string{"shop", "billing"} {
		for _, claim := range []string{".", ".."} {
			// volumeFile is defined in restore_disks.go
			f := volumeFile(&snapshotv1alpha1.Volume{Namespace: ns, Claim: claim})
			if !strings.HasPrefix(f, "restore/volumes/"+ns+"/") || seen[f] {
				t.Errorf("claim %q in %s gets %s", claim, ns, f)
			}
			seen[f] = true
		}
	}
}

// check that a by-hand command quotes its placeholders, pasted unfilled -n <value 1> get svc would truncate a file named get
func TestByHandPlaceholderQuoted(t *testing.T) {
	h := takeRefused("kubectl -n " + string(refusedStart) + "shop" + string(refusedMark) + " get svc")
	if want := "kubectl -n '<value 1>' get svc"; len(h.Commands) != 1 || h.Commands[0] != want {
		t.Fatalf("commands = %q, want %q", h.Commands, want)
	}
	// invoking shellWordsOf on the command, the placeholder must stay one word
	if got := shellWordsOf(h.Commands[0]); strings.Join(got, "|") != "kubectl|-n|<value 1>|get|svc" {
		t.Errorf("words = %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
