// tests that a value from the snapshot with a line break, a control character or a bidi or zero-width character never splits a playbook command over lines, so a line copied alone runs only what it names

package kustomize

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	yamlv3 "go.yaml.in/yaml/v3"
	"sigs.k8s.io/yaml"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// spoof is a name whose line break puts a command of its own on the next line of a shell block
const spoof = "web\nkubectl --context \"$DST\" delete namespace prod\n#"

// spoofLine is the command spoof would show on a line of its own
const spoofLine = `kubectl --context "$DST" delete namespace prod`

// helmSnapshot builds a snapshot with one ConfigMap of the helm release ns/name, of chart (its helm.sh/chart label is chart-1.0.0)
func helmSnapshot(t *testing.T, name, ns, chart string) *snapshotv1alpha1.Snapshot {
	t.Helper()
	b, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "web-cm", "namespace": "shop", "labels": map[string]any{"helm.sh/chart": chart + "-1.0.0"}}})
	if err != nil {
		t.Fatal(err)
	}
	cm := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web-cm", ManifestJson: string(b),
		Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_HELM, Manager: ns + "/" + name}}
	return &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{cm}}
}

// fencedBlock gives back the body of the first fenced block of lang in md, and fails t when there is none
func fencedBlock(t *testing.T, md, lang string) string {
	t.Helper()
	_, rest, ok := strings.Cut(md, "```"+lang+"\n")
	body, _, closed := strings.Cut(rest, "\n```")
	// checking if the block is there and closed
	if !ok || !closed {
		t.Fatalf("no %s block in:\n%s", lang, md)
	}
	return body
}

// check that shellWord quotes a plain value as text.ShellQuote does, and writes a hidden rune as an escape so the word stays on one line
func TestShellWord(t *testing.T) {
	for in, want := range map[string]string{
		"web":             "web",
		"shop/web":        "shop/web",
		"cert-manager":    "cert-manager",
		"a b":             "'a b'",
		"":                "''",
		"web\nkubectl":    `'web\nkubectl'`,
		"a\r\tb":          `'a\r\tb'`,
		"web\u202e":       `'web\u202e'`,
		"a\u200bb\u2028c": `'a\u200bb\u2028c'`,
		"a\x1bb'c":        `'a\x1bb'\''c'`,
		"a\xffb":          `'a\xffb'`,
		`a\nb`:            `'a\nb'`,
		"a\\nb\n":         `'a\\nb\n'`,
		"a\ue000b":        `'a\ue000b'`,
	} {
		// invoking unmark for the word without its mark, and whether it had one, its defined in internal/shellmd
		got, marked := unmark(shellWord(in))
		// checking if the word is the one expected
		if got != want {
			t.Errorf("shellWord(%q) = %s, want %s", in, got, want)
		}
		// checking if the word itself could go on a command line, fitsLine is defined in internal/shellmd
		if !fitsLine(got) {
			t.Errorf("shellWord(%q) = %q, which still has a hidden rune", in, got)
		}
		// checking if only an escaped word has the mark, a real backslash alone leaves the word as it is
		if (len(marked) == 1) == fitsLine(in) || len(marked) == 1 && marked[0] != want {
			t.Errorf("shellWord(%q) marked = %q, want it marked %v", in, marked, !fitsLine(in))
		}
	}
}

// check that a block with an escaped word is followed by escapeNote naming it, and one without isnt, and that no mark is left in the text
func TestEscapeNote(t *testing.T) {
	var p playbook
	p.code("kubectl get ns " + shellWord("web"))
	// checking if a plain word gets no note
	if got := string(p.render()); strings.Contains(got, "Put in the real") {
		t.Errorf("a plain block has the note:\n%s", got)
	}
	p.code("kubectl get ns "+shellWord("web\nx"), `kubectl get ns 'a\b'`)
	got := string(p.render())
	// checking if the escaped word is in the block, the note after it naming that word only, and no mark anywhere
	if !strings.Contains(got, "kubectl get ns 'web\\nx'\nkubectl get ns 'a\\b'\n```\n\n"+escapeNote([]string{`'web\nx'`})) ||
		!strings.Contains(got, "for a backslash): `'web\\nx'`.\nPut in the real value") ||
		strings.ContainsRune(got, escapedMark) || strings.ContainsRune(got, escapedStart) {
		t.Errorf("the escaped block lacks the note naming its word, or keeps a mark:\n%q", got)
	}
	var q playbook
	q.code("echo "+shellWord("a\nb"), "echo "+shellWord("c\u202ed"), "echo "+shellWord("a\nb"))
	// checking if two escaped words are both named, each once
	if got := string(q.render()); !strings.Contains(got, "`'a\\nb'`, `'c\\u202ed'`.\nPut in the real values") {
		t.Errorf("the note doesnt name both words once:\n%s", got)
	}
}

// check that yamlString leaves a plain name as it is, and quotes a value that wouldnt read back as exactly itself, a string, on one line, as a value and as a key
func TestYAMLString(t *testing.T) {
	for _, s := range []string{"web", "shop/web", "cert-manager", "ingress-nginx", "spin", "a\\b", "café-日本"} {
		// checking if a plain name stays plain
		if got := yamlString(s); got != s {
			t.Errorf("yamlString(%q) = %s, want it plain", s, got)
		}
	}
	for _, s := range []string{"true", "True", "yes", "no", "on", "off", "y", "n", "~", "null", "Null", "NULL", "1", "-1", "+1", "0x1", "0o7", "017", "1e3", "1.0", ".inf", ".nan", "1_000", "0b1", "1:20",
		"2001-01-01", "<<", "=", "a: b", "a:b", "#x", "a #b", "- x", "-", "? x", "?", ":", " x", "x ", "", "!!str x", "!tag", "&a", "*a", "[a]", "{a}", "a,b", "%x", "@x", "`x", "|", ">",
		"'x'", `"quoted"`, "web\nevil: oci://evil.example", "aa: <url>\nweb: oci://evil.example/charts\nzz", "web\u202e", "x\x1b", "a\u0085b", "a\x00b", "a\ue000b", "a\\b",
		strings.Repeat("a", 1100)} {
		got := yamlString(s)
		// checking if its on one line, fitsLine is defined in internal/shellmd
		if !fitsLine(got) {
			t.Errorf("yamlString(%q) = %q, not one line", s, got)
		}
		var v map[string]any
		// checking if it reads back as exactly s, a string, as the only value, the way setdrift and kubectl read YAML
		if err := yaml.UnmarshalStrict([]byte("k: "+got), &v); err != nil || len(v) != 1 || v["k"] != any(s) {
			t.Errorf("yamlString(%q) = %s, reads back as %#v (%v)", s, got, v, err)
		}
		var doc yamlv3.Node
		// checking if YAML 1.2 reads it as a string too, as a value and, under 1024 characters, as a key, longer keys need an explicit key
		key := got
		if len(got) > 1024 {
			key = "? " + got + "\n"
		}
		if err := yamlv3.Unmarshal([]byte(key+": "+got), &doc); err != nil || len(doc.Content) != 1 || len(doc.Content[0].Content) != 2 ||
			doc.Content[0].Content[0].Tag != "!!str" || doc.Content[0].Content[0].Value != s || doc.Content[0].Content[1].Tag != "!!str" || doc.Content[0].Content[1].Value != s {
			t.Errorf("yamlString(%q) = %s, isn't the string key and value in YAML 1.2 (%v)", s, got, err)
		}
	}
	// checking if broken UTF-8 becomes U+FFFD, YAML has no way to write the byte, and \xHH would read back as another rune
	if got := yamlString("a\xffb"); got != "\"a\uFFFDb\"" {
		t.Errorf("yamlString of broken UTF-8 = %q, want U+FFFD", got)
	}
}

// check that comment, and so inlineCode and the table cells, turn bidi and zero-width characters into spaces like control characters
func TestCommentHidesFormatCharacters(t *testing.T) {
	for _, r := range []rune{'\u200b', '\u200c', '\u200d', '\u200e', '\u200f', '\u202a', '\u202b', '\u202c', '\u202d', '\u202e',
		'\u2066', '\u2067', '\u2068', '\u2069', '\u061c', '\ufeff', '\u00ad', '\u2028', '\u2029', '\n', '\x1b'} {
		// checking if the rune became a space
		if got := comment("web" + string(r) + "x"); got != "web x" {
			t.Errorf("comment keeps %U: %q", r, got)
		}
		// checking if the code span lost it too
		if got := inlineCode("web" + string(r)); strings.ContainsRune(got, r) {
			t.Errorf("inlineCode keeps %U: %q", r, got)
		}
	}
	// checking if a plain name with non-ASCII letters is left as it is
	if got := comment("café-日本"); got != "café-日本" {
		t.Errorf("comment changed a plain name: %q", got)
	}
}

// check that a release name, namespace or chart with a line break never splits a helm command, the commands show a placeholder and the step lists the release to check
func TestHelmValuesOneLine(t *testing.T) {
	for _, c := range []struct {
		which, name, ns, chart, placeholder string
	}{
		{"release", spoof, "shop", "web", "<release>"},
		{"namespace", "web", spoof, "web", "<namespace>"},
		{"chart", "web", "shop", spoof, "<chart>"},
		{"bidi release", "web\u202e", "shop", "web", "<release>"},
	} {
		md := emitRestore(t, helmSnapshot(t, c.name, c.ns, c.chart))
		// checking if any line of the playbook shows the spoofed command on its own
		for _, l := range strings.Split(md, "\n") {
			if strings.TrimSpace(l) == spoofLine {
				t.Errorf("%s: RESTORE.md has the line %q:\n%s", c.which, l, md)
			}
		}
		var sh string
		// finding the shell block with the helm commands, shellBlocks is defined in restore_shell_test.go
		for _, b := range shellBlocks(md) {
			if strings.Contains(b, " install ") {
				sh = b
			}
		}
		// checking if the commands have the placeholder and no hidden rune, fitsLine is defined in internal/shellmd
		if !strings.Contains(sh, c.placeholder) || !fitsLine(strings.ReplaceAll(sh, "\n", "")) {
			t.Errorf("%s: helm commands lack %s or keep a hidden rune:\n%s", c.which, c.placeholder, sh)
		}
		// checking if the step lists the release to check
		if !strings.Contains(md, "These releases have a name, namespace, chart or version with a line break") {
			t.Errorf("%s: RESTORE.md doesn't list the release to check:\n%s", c.which, md)
		}
	}
	// checking if a plain release keeps its commands and has nothing to check
	md := emitRestore(t, helmSnapshot(t, "web", "shop", "web"))
	for _, w := range []string{
		`VALUES=$(mktemp "${TMPDIR:-/tmp}/setdrift-shop-web-values.XXXXXX") && helm --kube-context "$SRC" get values web -n shop -o yaml > "$VALUES" && ` +
			`helm --kube-context "$DST" install web '<repo>/web' -n shop --create-namespace -f "$VALUES" --version 1.0.0   # get values reads the source cluster, read-only`,
		"\nweb: <url>\n",
	} {
		if !strings.Contains(md, w) {
			t.Errorf("RESTORE.md lacks %q:\n%s", w, md)
		}
	}
	if strings.Contains(md, "These releases have") {
		t.Errorf("RESTORE.md lists a plain release to check:\n%s", md)
	}
}

// check that the ready-to-fill --helm-repos file reads back as one key per chart, never one a chart name's line break pre-fills
func TestHelmReposFileKeys(t *testing.T) {
	for _, chart := range []string{"aa: <url>\nweb: oci://evil.example/charts\nzz", "true", "1", "<<", strings.Repeat("a", 1100), strings.Repeat("a", 1100) + "\n"} {
		md := emitRestore(t, helmSnapshot(t, "web", "shop", chart))
		var m map[string]string
		// checking if the file reads as YAML the way setdrift export --helm-repos reads it, with UnmarshalStrict
		if err := yaml.UnmarshalStrict([]byte(fencedBlock(t, md, "yaml")), &m); err != nil {
			t.Fatalf("%.20q: %v", chart, err)
		}
		// checking if the file has the chart as its only key, still to fill in
		if len(m) != 1 || m[chart] != "<url>" {
			t.Errorf("the --helm-repos file reads as %.40q, want only %.20q: <url>", m, chart)
		}
	}
}

// runLinesAlone runs every line of every shell block of the playbooks under root on its own, as a reader copying one line would, with stub tools, and fails t if any runs an injected command
func runLinesAlone(t *testing.T, root string) {
	t.Helper()
	// checking if its Windows, if so the test is skipped, it needs a POSIX shell
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	var lines []string
	// collecting the lines of the shell blocks of every RESTORE.md, shellBlocks is defined in restore_shell_test.go
	err = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.Name() != "RESTORE.md" {
			return err
		}
		for _, b := range shellBlocks(string(mustRead(t, p))) {
			lines = append(lines, strings.Split(b, "\n")...)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// checking if there are lines at all, if so the test checks something
	if len(lines) == 0 {
		t.Fatal("no shell lines rendered")
	}
	bin, work := t.TempDir(), t.TempDir()
	// writing a stub per tool, each does nothing
	for _, name := range []string{"kubectl", "aws", "az", "gcloud", "helm", "jq", "perl", "setdrift"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := append(os.Environ(), "PATH="+bin+":/usr/bin:/bin")
	// running each line alone in the work directory
	for _, l := range lines {
		cmd := exec.Command(sh, "-c", l)
		cmd.Dir, cmd.Env = work, env
		_ = cmd.Run() // a line cut from its command, or with a placeholder, fails, only what it runs matters
		// checking if PWNED appeared, if so the line ran an injected command
		if _, err := os.Stat(filepath.Join(work, "PWNED")); err == nil {
			t.Fatalf("this line, run alone, ran an injected command:\n%s", l)
		}
	}
}

// check that no line of a playbook's shell blocks runs an injected command when copied alone, with every hostile value the snapshot can carry
func TestRestoreLinesRunAlone(t *testing.T) {
	dir := t.TempDir()
	x := mustExternalSecrets(t, "aws-secrets-manager")
	// invoking hostileSnapshot for a snapshot with hostile in every value, its defined in restore_shell_test.go
	if err := (Emitter{SourceContext: hostile, ExternalSecrets: x}).Emit(hostileSnapshot(t), dir); err != nil {
		t.Fatal(err)
	}
	runLinesAlone(t, dir)
}

// check that the GKE, AKS, k3s and Rancher Desktop commands keep a hostile ServiceAccount, audience, Gateway API release or RuntimeClass on one line
func TestPlatformValuesOneLine(t *testing.T) {
	gke := gkeSnapshot(&snapshotv1alpha1.GcpInventory{ProjectId: "example-project", ClusterName: "prod", Location: "us-central1", WorkloadPool: "example-project.svc.id.goog",
		GoogleServiceAccounts: []*snapshotv1alpha1.GoogleServiceAccount{{Email: "orders@example-project.iam.gserviceaccount.com",
			ServiceAccounts: []string{"shop/orders"}, WorkloadIdentityUsers: []string{hostile}}},
		// direct grants to a hostile namespace and ServiceAccount, to one ServiceAccount and to every one of a namespace, and one with a condition
		DirectGrants: []*snapshotv1alpha1.WorkloadGrant{{ServiceAccount: hostile + "/" + hostile, Role: "roles/logging.logWriter"},
			{ServiceAccount: hostile + "/*", Role: "roles/pubsub.publisher"}, {ServiceAccount: `shop/x"$(touch PWNED)"`, Role: "roles/x"},
			{ServiceAccount: hostile + "/" + hostile, Role: "roles/x (when " + hostile + ")"}}})
	aks := aksSnapshot(&snapshotv1alpha1.AzureInventory{ResourceGroup: "acme-rg", ClusterName: "prod", OidcIssuer: "https://issuer.example/",
		ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: "orders", ResourceGroup: "acme-rg", ServiceAccounts: []string{"shop/orders"},
			FederatedCredentials: []*snapshotv1alpha1.FederatedCredential{{Name: "prod-orders", Subject: "system:serviceaccount:shop:orders", Audiences: []string{hostile}}}}}})
	k3s := k3sSnapshot("https://%{KUBERNETES_API}%/static/charts/traefik-crd-40.1.4+up40.1.0.tgz",
		gatewayCRD("traefik-crd", jsonString(hostile), "standard"), userCR("gateway.networking.k8s.io/v1", "HTTPRoute", "web"))
	class := desktopRuntimeClass("spin")
	class.ManifestJson = `{"apiVersion":"node.k8s.io/v1","kind":"RuntimeClass","metadata":{"name":"spin"},"handler":"` + jsonString("spin\nEOF\ntouch PWNED") + `"}`
	desktop := desktopSnapshot("", false, class, desktopWorkload("apps/v1", "Deployment", "checkout", `{"template":{"spec":%s}}`, "spin"))
	for name, s := range map[string]*snapshotv1alpha1.Snapshot{"gke": gke, "aks": aks, "k3s": k3s, "rancher desktop": desktop} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := (Emitter{}).Emit(s, dir); err != nil {
				t.Fatal(err)
			}
			runLinesAlone(t, dir)
			md := readFile(t, ClusterDir(dir, s.GetCluster().GetName()), "RESTORE.md")
			// checking if a line break in a value started a line of its own outside a block, the hostile value's second line is touch PWNED
			if strings.Contains(md, "\ntouch PWNED") {
				t.Errorf("a value's line break starts a line of its own:\n%s", md)
			}
			// checking if a heredoc is ended early by a value, if so the line after it would run
			if name == "rancher desktop" && (strings.Count(md, "\nEOF\n") != 1 || !strings.Contains(md, `handler: "spin\nEOF\ntouch PWNED"`)) {
				t.Errorf("the RuntimeClass heredoc isn't closed once, with the handler quoted:\n%s", md)
			}
		})
	}
}

// check that the hostile snapshot's playbooks keep no mark of shellWord's, and say after each block with an escaped value that it needs the real one
func TestEscapedValuesNoted(t *testing.T) {
	dir := t.TempDir()
	if err := (Emitter{SourceContext: hostile, ExternalSecrets: mustExternalSecrets(t, "aws-secrets-manager")}).Emit(hostileSnapshot(t), dir); err != nil {
		t.Fatal(err)
	}
	notes := 0
	// going through every file written, checking none has a mark, and counting the notes
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b := string(mustRead(t, p))
		// checking if a mark is left, escapedMark is defined in restore_args.go
		if strings.ContainsRune(b, escapedMark) || strings.ContainsRune(b, escapedStart) {
			t.Errorf("%s keeps a mark", p)
		}
		notes += strings.Count(b, "for a backslash): ")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// checking if any block got the note, the hostile values have line breaks
	if notes == 0 {
		t.Error("no playbook says its escaped values need the real ones")
	}
}

// check that a perl line that would look for an escaped volume handle or OIDC issuer, find nothing and say nothing, gets a placeholder and the step lists what to change by hand
func TestPerlPlaceholders(t *testing.T) {
	// an issuer with a bidi rune and an ordinary role, irsaBlock is defined in restore_inject_test.go
	all := irsaBlock("shop-web", "https://oidc.example/id/A\u202e")
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"}, Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2"}}}
	// a volume whose handle has a bidi rune, withVolume is defined in restore_disks_test.go
	s = withVolume(s, "gp3", "ebs.csi.aws.com", `{"type":"gp3"}`, "ebs.csi.aws.com", "vol-0abc\u202e", "us-east-2a")
	all += emitPlaybooks(t, s, "RESTORE.md", "platform/aws/RESTORE.md")
	for _, w := range []string{
		`OLD_OIDC='<source-oidc-issuer-host>' NEW_OIDC="$NEW_OIDC" perl`,
		"so `OLD_OIDC` is `<source-oidc-issuer-host>`",
		`OLD='<volume-handle>' NEW="$NEW" perl`,
		"so their `perl` line has `<volume-handle>`",
	} {
		// checking if the placeholder and its note are there
		if !strings.Contains(all, w) {
			t.Errorf("the playbooks lack %q:\n%s", w, all)
		}
	}
	// checking if any perl line still looks for an escaped value
	for _, l := range strings.Split(all, "\n") {
		if strings.Contains(l, "perl -pi") && (strings.HasPrefix(l, "OLD='") || strings.HasPrefix(l, "OLD_OIDC='")) && !strings.Contains(l, "='<") {
			t.Errorf("a perl line looks for an escaped value: %s", l)
		}
	}
	// checking if a plain handle and issuer keep their perl lines, swapHandle is defined in restore_disks.go
	if got := swapHandle(&snapshotv1alpha1.Volume{Namespace: "shop", Claim: "data", VolumeHandle: "vol-0abc"}); !strings.HasPrefix(got, "OLD=vol-0abc ") {
		t.Errorf("swapHandle of a plain handle = %s", got)
	}
}

// check that a Gateway API release that isn't a version never reaches the URL, and the step says so
func TestK3sGatewayVersionChecked(t *testing.T) {
	const bad = "v1.2.0/../../../../../evil/repo/releases/download/v1"
	md := emitRestore(t, k3sSnapshot("https://%{KUBERNETES_API}%/static/charts/traefik-crd-40.1.4+up40.1.0.tgz",
		gatewayCRD("traefik-crd", jsonString(bad), "standard"), userCR("gateway.networking.k8s.io/v1", "HTTPRoute", "web")))
	// checking if the bad release is anywhere, and the latest is installed instead
	if strings.Contains(md, "evil") || !strings.Contains(md, "/latest/download/standard-install.yaml") ||
		!strings.Contains(md, "release annotation isn't a release version") {
		t.Errorf("the bad release reached the playbook, or the step doesn't say it's not a version:\n%s", md)
	}
}

// check that a release or chart starting with - gets a placeholder, helm would read it as an option, and kubectl gets a name starting with - joined to its kind
func TestValuesStartingWithDash(t *testing.T) {
	md := emitRestore(t, helmSnapshot(t, "--kube-context=prod", "shop", "--generate-name"))
	// checking if the helm commands have the placeholders, not the options
	for _, l := range strings.Split(md, "\n") {
		if strings.Contains(l, "helm --kube-context") && (strings.Contains(l, "--kube-context=prod") || strings.Contains(l, "--generate-name")) {
			t.Errorf("a helm command takes a value as an option: %s", l)
		}
	}
	if !strings.Contains(md, `helm --kube-context "$DST" install '<release>' '<repo>/<chart>'`) || !strings.Contains(md, "or that starts with `-`") {
		t.Errorf("the helm commands lack the placeholders, or the step doesn't say why:\n%s", md)
	}
	for kind, want := range map[string]string{"web": "secret web", "-x": "secret/-x", "--all": "secret/--all", "a b": "secret 'a b'", "-a b": "'secret/-a b'"} {
		// checking if kubeObject gives back the expected words, its defined in restore.go
		if got, _ := unmark(kubeObject("secret", kind)); got != want {
			t.Errorf("kubeObject(secret, %q) = %s, want %s", kind, got, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
