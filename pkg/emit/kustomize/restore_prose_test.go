// tests that values from a crafted or --from-dir snapshot reach RESTORE.md's prose only as text, never as a link, HTML or a code fence

package kustomize

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// evil is a value with a line break and a code fence, backticks, a link, HTML, a path out and an ESC byte
const evil = "x\n```\n``y`[x](https://acme.example)<img src=x>../\x1b"

// evilURL is evil as far as a repository URL can take it, url.Parse refuses line breaks and control characters
const evilURL = "https://acme.example/```<img src=x>[x](https://acme.example)`../"

// jsonInner gives back s escaped for the inside of a JSON string
func jsonInner(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b[1 : len(b)-1])
}

// fenceLine is a line that opens or closes a fenced code block
var fenceLine = regexp.MustCompile("^ {0,3}(```+|~~~+)")

// ourFence is a fence line RESTORE.md opens a block with, backticks and a language at most
var ourFence = regexp.MustCompile("^(```+)[a-z]*$")

// proseParts gives back md without its fenced code blocks and code spans, the text markdown renders as markdown, then md without only the blocks, and fails t when a fence or span is left open
func proseParts(t *testing.T, md string) (string, string) {
	t.Helper()
	var out, raw, para []string
	open := ""
	// flush takes the code spans out of the paragraph so far, a span can run over a line break
	flush := func() {
		raw = append(raw, para...)
		out = append(out, stripSpans(t, strings.Join(para, "\n")))
		para = nil
	}
	// going through the lines, skipping fenced blocks
	for _, l := range strings.Split(md, "\n") {
		// checking if its inside a block, if so only its own fence ends it
		if open != "" {
			if l == open {
				open = ""
			}
			continue
		}
		// checking if a block opens, it has to be one of ours
		if fenceLine.MatchString(l) {
			flush()
			m := ourFence.FindStringSubmatch(l)
			if m == nil {
				t.Errorf("unexpected fence line %q", l)
				continue
			}
			open = m[1]
			continue
		}
		// checking if the line is blank, if so the paragraph ends
		if strings.TrimSpace(l) == "" {
			flush()
		}
		para = append(para, l)
	}
	flush()
	// checking if a block was left open
	if open != "" {
		t.Errorf("a code block is left open")
	}
	return strings.Join(out, "\n"), strings.Join(raw, "\n")
}

// stripSpans takes the code spans out of a line, a run of backticks up to the next run of the same length, as CommonMark reads them
func stripSpans(t *testing.T, l string) string {
	t.Helper()
	var b strings.Builder
	for i := 0; i < len(l); {
		// checking if its not a backtick, if so its kept
		if l[i] != '`' {
			b.WriteByte(l[i])
			i++
			continue
		}
		n := 0
		for i+n < len(l) && l[i+n] == '`' {
			n++
		}
		// finding the closing run of exactly n backticks
		j := i + n
		closed := -1
		for j < len(l) {
			if l[j] != '`' {
				j++
				continue
			}
			m := 0
			for j+m < len(l) && l[j+m] == '`' {
				m++
			}
			if m == n {
				closed = j + m
				break
			}
			j += m
		}
		// checking if the run has no match, CommonMark shows it as text, which here means a span was broken
		if closed < 0 {
			t.Errorf("unmatched backticks in %q", l)
			return b.String()
		}
		b.WriteString("CODE")
		i = closed
	}
	return b.String()
}

// checkSafe checks RESTORE.md has no ESC byte, and its prose no link, no HTML and no fence of the snapshot's
func checkSafe(t *testing.T, name, md string) {
	t.Helper()
	text, spans := proseParts(t, md)
	// checking if the ESC byte got into the prose or a code span, a command keeps a name as it is
	if strings.Contains(spans, "\x1b") {
		t.Errorf("%s: RESTORE.md's prose has an ESC byte", name)
	}
	for _, bad := range []string{"acme.example", "<img", "[x](", "```"} {
		// checking if the bad text is in what markdown renders
		if strings.Contains(text, bad) {
			t.Errorf("%s: RESTORE.md's prose has %q:\n%s", name, bad, md)
		}
	}
}

// emitRestore writes the export of s and gives back its RESTORE.md
func emitRestore(t *testing.T, s *snapshotv1alpha1.Snapshot) string {
	t.Helper()
	dir := t.TempDir()
	// invoking Emit to write the export, its defined in kustomize.go
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	return string(mustRead(t, filepath.Join(ClusterDir(dir, s.GetCluster().GetName()), "RESTORE.md")))
}

// check that a cert-manager or spin-operator version label that isnt a version reaches neither the prose, the download URL nor the commands, which install the latest
func TestRancherDesktopBadVersions(t *testing.T) {
	spin := &snapshotv1alpha1.Resource{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "spin-operator", Name: "spin-operator",
		Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "rancher-desktop",
			Evidence: map[string]string{"helmChart": "kube-system/spin-operator"}},
		ManifestJson: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"spin-operator","namespace":"spin-operator","labels":{"helm.sh/chart":"spin-operator-` + jsonInner(t, evil) + `"}}}`}
	s := desktopSnapshot(jsonInner(t, evil), false, spin,
		userCR("cert-manager.io/v1", "Issuer", "shop-ca"), userCR("core.spinkube.dev/v1alpha1", "SpinApp", "checkout"))
	md := emitRestore(t, s)
	checkSafe(t, "rancher desktop", md)
	for _, w := range []string{
		"The snapshot's cert-manager version isn't a version number, so this\ninstalls the latest.",
		"--set crds.enabled=true\n",
		"The snapshot's version isn't\na version number, so these install the latest.",
		`kubectl --context "$DST" apply -f https://github.com/spinframework/spin-operator/releases/latest/download/spin-operator.crds.yaml`,
	} {
		// checking if a line is missing
		if !strings.Contains(md, w) {
			t.Errorf("RESTORE.md lacks %q:\n%s", w, md)
		}
	}
	// checking if the bad value got into a command or the prose at all
	for _, bad := range []string{"--version", "acme.example", "<img", "../"} {
		if strings.Contains(md, bad) {
			t.Errorf("RESTORE.md has %q:\n%s", bad, md)
		}
	}
}

// check that the versions desktopVersion takes are release versions, and that it tells a bad one from none
func TestDesktopVersion(t *testing.T) {
	for _, v := range []string{"v1.22.0", "0.6.1", "1.2.3-rc.1", "v1.36.4+k3s1", "1.2.3-rc.1+build.5"} {
		// checking if a release version comes back as it is
		if got, bad := desktopVersion(v); got != v || bad {
			t.Errorf("desktopVersion(%q) = %q, %v", v, got, bad)
		}
	}
	// checking if no version is no version, not a bad one
	if got, bad := desktopVersion(""); got != "" || bad {
		t.Errorf("desktopVersion(\"\") = %q, %v", got, bad)
	}
	for _, v := range []string{evil, "1.2", "v1.2.3 ", "1.2.3/../x", "1.2.3-", "latest", "1.2.3\n"} {
		// checking if anything else is bad
		if got, bad := desktopVersion(v); got != "" || !bad {
			t.Errorf("desktopVersion(%q) = %q, %v", v, got, bad)
		}
	}
}

// check that inlineCode leaves a plain value as one ordinary code span, and fences one with backticks so nothing ends it
func TestInlineCode(t *testing.T) {
	for in, want := range map[string]string{
		"":            "",
		"shop/web":    "`shop/web`",
		"a`b":         "``a`b``",
		"`a":          "`` `a ``",
		"a``b`":       "``` a``b` ```",
		"a\nb\x1bc":   "`a b c`",
		" padded ":    "`  padded  `",
		"   ":         "`   `",
		"[x](https:)": "`[x](https:)`",
	} {
		// checking if the span is the one expected
		if got := inlineCode(in); got != want {
			t.Errorf("inlineCode(%q) = %q, want %q", in, got, want)
		}
	}
}

// check that a release name and a chart's home page and sources reach the list of repositories to find only as code spans
func TestReposToFindSafe(t *testing.T) {
	p := &playbook{}
	p.section("Helm")
	reposToFind(p, []*helmInstall{{ns: "shop", name: evil, chart: "web",
		meta: &snapshotv1alpha1.HelmRelease{Home: evil, Sources: []string{evil, "https://github.com/acme/shop"}}}})
	md := string(p.render())
	checkSafe(t, "repos to find", md)
	// checking if a plain source stays one code span
	if !strings.Contains(md, "source `https://github.com/acme/shop`") {
		t.Errorf("RESTORE.md lacks the plain source:\n%s", md)
	}
}

// check that a release name and a repository borrowed from Argo CD reach RESTORE.md only as code spans, and the names in the Secrets and cloud-resources steps too
func TestSnapshotNamesSafe(t *testing.T) {
	cm := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web-cm",
		ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web-cm","namespace":"shop","labels":{"helm.sh/chart":"web-1.0.0"}}}`,
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_HELM, Manager: "shop/" + evil}}
	app := &snapshotv1alpha1.Resource{ApiVersion: "argoproj.io/v1alpha1", Kind: "Application", Namespace: "argocd", Name: "shop",
		ManifestJson: `{"apiVersion":"argoproj.io/v1alpha1","kind":"Application","metadata":{"name":"shop","namespace":"argocd"},"spec":{"source":{"repoURL":"` + jsonInner(t, evilURL) + `","chart":"web"}}}`,
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED}}
	// secret builds a Secret named evil with a generated value, and a value a person wrote when written is set
	secret := func(ns string, written bool) *snapshotv1alpha1.Resource {
		r := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "Secret", Namespace: ns, Name: evil,
			ManifestJson: `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"` + jsonInner(t, evil) + `","namespace":"` + ns + `"},"type":"Opaque"}`,
			Redactions:   []*snapshotv1alpha1.Redaction{{Path: "data.auth", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_GENERATED_VALUE, Controller: "argocd-server"}}}
		// checking if it gets a value a person wrote, so its listed to fill in
		if written {
			r.Redactions = append(r.Redactions, &snapshotv1alpha1.Redaction{Path: "data.token", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE})
		}
		return r
	}
	adopted := typed("services.k8s.aws/v1alpha1", "AdoptedResource", "shop", jsonInner(t, evil),
		`,"spec":{"kubernetes":{"group":"s3.services.k8s.aws","kind":"`+jsonInner(t, evil)+`","metadata":{"name":"`+jsonInner(t, evil)+`"}}}`)
	adopted.Name = evil
	bucket := typed("s3.services.k8s.aws/v1alpha1", "Bucket", "shop", jsonInner(t, evil), `,"spec":{"name":"acme-shop-logs"}`)
	bucket.Name = evil
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "prod"},
		Producer:  &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{cm, app, secret("argocd", false), secret("shop", true), adopted, bucket},
	}
	md := emitRestore(t, s)
	checkSafe(t, "snapshot names", md)
	for _, w := range []string{
		"as Argo CD Application `argocd/shop` installs it",
		"- Secret " + inlineCode("argocd/"+evil) + ", by `argocd-server`",
		"(Secret " + inlineCode("shop/"+evil) + ", merge: `argocd-server` writes the other keys)",
		"Don't apply AdoptedResource " + inlineCode("shop/"+evil) + " (",
	} {
		// checking if a line is missing
		if !strings.Contains(md, w) {
			t.Errorf("RESTORE.md lacks %q:\n%s", w, md)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
