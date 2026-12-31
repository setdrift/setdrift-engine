// tests the chart refuses a retired gatekeeper beside a newer collector, the pair helm upgrade --reuse-values leaves, since it keeps the old chart's defaults, or an agent moved by image.tag alone
// and a gatekeeper beside a collector older than its contract needs, the pair an agent pinned by tag leaves when the chart's gatekeeper moves on

package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// retiredDigest is gatekeeper-v0.1.1's, the default of chart 0.6.1, whose contract knows snapshots up to agent v0.6.1
const retiredDigest = "sha256:8dee4cffed82ae7e51441646a07e54c3d13af59e241fb6b9e02835ba01f96f16"

// v021Digest is gatekeeper-v0.2.1's, the default of chart 0.5.0, whose contract knows snapshots up to agent v0.7.0
const v021Digest = "sha256:dfeb89985713c2708d936ba59012a1eab5124b2feb69b3a0550be197ffa58196"

// renderAt renders a copy of the chart with its appVersion set, in topology split, and gives back the error helm printed
func renderAt(t *testing.T, appVersion string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	dir := filepath.Join(t.TempDir(), "setdrift-agent")
	if err := os.CopyFS(dir, os.DirFS("../../charts/setdrift-agent")); err != nil {
		t.Fatal(err)
	}
	chart := filepath.Join(dir, "Chart.yaml")
	b, err := os.ReadFile(chart)
	if err != nil {
		t.Fatal(err)
	}
	b = regexp.MustCompile(`(?m)^appVersion: .*$`).ReplaceAll(b, []byte("appVersion: "+appVersion))
	if err := os.WriteFile(chart, b, 0o644); err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, []byte(`{"keys":[{"kty":"RSA","kid":"acme","n":"AQAB","e":"AQAB"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"template", "setdrift-agent", dir, "--namespace", "setdrift", "--set", "topology=split",
		"--set", "destination.type=ingest", "--set", "ingest.url=https://ingest.example.com", "--set", "rbac.renderedGroupsOnly=true",
		"--set", "networkPolicy.enabled=true", "--set", "networkPolicy.apiServer.cidrs={10.0.0.1/32}", "--set-file", "gatekeeper.serviceAccountKeys=" + keys}
	out, err := exec.Command("helm", append(base, args...)...).CombinedOutput()
	if err != nil {
		return string(out)
	}
	return ""
}

// check the chart fails on gatekeeper-v0.1.1's digest with a newer collector, on gatekeeper v0.2.1 or older beside agent v0.7.1, by digest, by tag or by the tag beside a digest it doesnt list,
// with the chart's own agent or one you pin by image.tag, and renders every other pair
func TestRetiredGatekeeper(t *testing.T) {
	retired := []string{"--set", "gatekeeper.image.digest=" + retiredDigest}
	v021 := []string{"--set", "gatekeeper.image.digest=" + v021Digest, "--set", "gatekeeper.image.tag=v0.2.1"}
	gk := func(tag string) []string {
		return []string{"--set", "gatekeeper.image.digest=", "--set", "gatekeeper.image.tag=" + tag}
	}
	agent := func(tag string, args []string) []string {
		return append([]string{"--set", "image.tag=" + tag}, args...)
	}
	for _, c := range []struct {
		name, appVersion string
		args             []string
		fails            bool
	}{
		{"reused 0.6.1 defaults on a newer chart", "v0.7.0", retired, true},
		{"reused 0.6.1 defaults on a newer prerelease", "v0.7.0-rc.1", retired, true},
		{"the gatekeeper's own agent", "v0.6.1", retired, false},
		{"an agent tag you set", "v0.7.0", append([]string{"--set", "image.tag=v0.6.1"}, retired...), false},
		{"a newer gatekeeper", "v0.7.0", []string{"--set", "gatekeeper.image.digest=sha256:" + strings.Repeat("a", 64)}, false},
		{"the retired gatekeeper by tag", "v0.7.0", []string{"--set", "gatekeeper.image.digest=", "--set", "gatekeeper.image.tag=v0.1.1"}, true},
		{"a newer gatekeeper by tag", "v0.7.0", []string{"--set", "gatekeeper.image.digest=", "--set", "gatekeeper.image.tag=v0.2.0"}, false},
		{"a collector you pin by digest", "v0.7.0", append([]string{"--set", "image.digest=sha256:" + strings.Repeat("b", 64)}, retired...), false},
		{"reused 0.5.0 defaults beside agent v0.7.1", "v0.7.1", v021, true},
		{"gatekeeper v0.2.1 by tag beside agent v0.7.1", "v0.7.1", gk("v0.2.1"), true},
		{"gatekeeper v0.2.1 by tag without the v", "v0.7.1", gk("0.2.1"), true},
		{"gatekeeper v0.2.1 by a digest the chart doesnt list", "v0.7.1", []string{"--set", "gatekeeper.image.digest=sha256:" + strings.Repeat("c", 64), "--set", "gatekeeper.image.tag=v0.2.1"}, true},
		{"an older gatekeeper by tag beside agent v0.7.1", "v0.7.1", gk("v0.2.0"), true},
		{"a gatekeeper prerelease of v0.2.1", "v0.7.1", gk("v0.2.1-rc.1"), true},
		{"gatekeeper v0.2.1 beside an agent v0.7.1 you pin", "v0.7.0", agent("v0.7.1", v021), true},
		{"gatekeeper v0.2.1 beside an agent v0.7.1 prerelease", "v0.7.1-rc.1", v021, true},
		{"gatekeeper v0.2.1 beside its own agent", "v0.7.0", v021, false},
		{"gatekeeper v0.2.1 beside an agent v0.7.0 you pin", "v0.7.1", agent("v0.7.0", v021), false},
		{"gatekeeper v0.2.1 beside an agent you pin by digest", "v0.7.1", append([]string{"--set", "image.digest=sha256:" + strings.Repeat("b", 64)}, v021...), false},
		{"a retired gatekeeper beside an agent tag that isnt a version", "v0.7.1", agent("latest", retired), false},
		{"gatekeeper v0.2.2 beside agent v0.7.1", "v0.7.1", gk("v0.2.2"), false},
		{"the chart's own gatekeeper beside agent v0.7.1", "v0.7.1", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := renderAt(t, c.appVersion, c.args...)
			if c.fails != (out != "") {
				t.Fatalf("helm template failed %v, want %v\n%s", out != "", c.fails, out)
			}
			if c.fails && (!strings.Contains(out, "is retired") || !strings.Contains(out, "together in one helm upgrade") || !strings.Contains(out, "--reset-then-reuse-values") || !strings.Contains(out, "values file")) {
				t.Fatalf("the failure doesn't say how to upgrade\n%s", out)
			}
		})
	}
}

// check the chart fails on gatekeeper v0.2.1 or newer beside a collector older than v0.7.0, whose snapshots it would lock down on, comparing by semver with or without the v, and renders every other pair
// a gatekeeper pinned by a digest the chart doesnt list is told by the tag beside it, as the default install pins both, and passes when that tag isnt a version, and a tag that isnt a version alone gets a plain message
func TestGatekeeperNeedsNewerAgent(t *testing.T) {
	gk := func(tag string) []string {
		return []string{"--set", "gatekeeper.image.digest=", "--set", "gatekeeper.image.tag=" + tag}
	}
	needs := gk("v0.2.1")
	// v0.2.2 needs what v0.2.1 does, and agent v0.7.1 on retires v0.2.1
	current := gk("v0.2.2")
	agent := func(tag string, args []string) []string {
		return append([]string{"--set", "image.tag=" + tag}, args...)
	}
	const tooOld, odd = "needs agent v0.7.0 or newer", "isn't a version"
	for _, c := range []struct {
		name, appVersion string
		args             []string
		want             string
	}{
		{"an older agent tag you set", "v0.7.0", agent("v0.6.2", needs), tooOld},
		{"an older chart's own agent", "v0.6.1", needs, tooOld},
		{"an older agent tag without the v", "v0.7.0", agent("0.6.2", needs), tooOld},
		{"the gatekeeper tag without the v", "v0.6.1", gk("0.2.1"), tooOld},
		{"a newer gatekeeper", "v0.6.1", gk("v0.3.0"), tooOld},
		{"a gatekeeper prerelease", "v0.6.1", gk("v0.2.1-rc.1"), tooOld},
		{"an older agent's prerelease", "v0.6.1-rc.2", needs, tooOld},
		{"the first agent it fits", "v0.7.0", needs, ""},
		{"the agent before it", "v0.6.2", needs, tooOld},
		{"the first agent's prerelease", "v0.7.0-rc.1", needs, ""},
		{"the first agent without the v", "v0.7.1", agent("0.7.0", needs), ""},
		{"a newer gatekeeper beside an older agent", "v0.7.1", agent("v0.6.2", current), tooOld},
		{"a newer agent", "v0.7.1", current, ""},
		{"a newer prerelease", "v0.8.0-rc.1", current, ""},
		{"a collector you pin by digest", "v0.6.1", append([]string{"--set", "image.digest=sha256:" + strings.Repeat("b", 64)}, needs...), ""},
		{"an older gatekeeper", "v0.6.1", gk("v0.2.0"), ""},
		{"a digest the chart doesnt list told by its tag", "v0.6.1", []string{"--set", "gatekeeper.image.digest=sha256:" + strings.Repeat("c", 64), "--set", "gatekeeper.image.tag=v0.2.1"}, tooOld},
		{"a digest the chart doesnt list with an older tag", "v0.6.1", []string{"--set", "gatekeeper.image.digest=sha256:" + strings.Repeat("c", 64), "--set", "gatekeeper.image.tag=v0.2.0"}, ""},
		{"a digest the chart doesnt list with no tag", "v0.6.1", []string{"--set", "gatekeeper.image.digest=sha256:" + strings.Repeat("c", 64), "--set", "gatekeeper.image.tag="}, ""},
		{"a digest the chart doesnt list with a tag that isnt a version", "v0.6.1", []string{"--set", "gatekeeper.image.digest=sha256:" + strings.Repeat("c", 64), "--set", "gatekeeper.image.tag=latest"}, ""},
		{"a gatekeeper tag that isnt a version", "v0.6.1", gk("latest"), odd},
		{"an agent tag that isnt a version", "v0.7.0", agent("latest", needs), odd},
		{"an appVersion that isnt a version", "main", current, odd},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := renderAt(t, c.appVersion, c.args...)
			if (c.want != "") != (out != "") {
				t.Fatalf("helm template failed %v, want %v\n%s", out != "", c.want != "", out)
			}
			if c.want != "" && (!strings.Contains(out, c.want) || strings.Contains(out, "Invalid Semantic Version") || !strings.Contains(out, "gatekeeper.image.digest")) {
				t.Fatalf("the failure doesn't say %q and how to fix it\n%s", c.want, out)
			}
			if c.want == tooOld && !strings.Contains(out, "image.tag") {
				t.Fatalf("the failure doesn't name image.tag\n%s", out)
			}
		})
	}
}

// check the chart's default gatekeeper, once its tag is at or past a version in $needs, has its digest in $digests, so the guard knows the default install's gatekeeper by its digest
// the guard falls back to the tag beside a digest it doesnt list, this keeps the two from drifting apart on a release
func TestDefaultGatekeeperDigestListed(t *testing.T) {
	values, err := os.ReadFile("../../charts/setdrift-agent/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	helpers, err := os.ReadFile("../../charts/setdrift-agent/templates/_helpers.tpl")
	if err != nil {
		t.Fatal(err)
	}
	gk := regexp.MustCompile(`(?s)\ngatekeeper:\n  image:\n.*?\n    tag: (\S+)\n.*?\n    digest: (\S+)\n`).FindSubmatch(values)
	if gk == nil {
		t.Fatal("values.yaml has no gatekeeper.image.tag and digest")
	}
	tag, digest := string(gk[1]), string(gk[2])
	define := regexp.MustCompile(`(?s)define "setdrift-agent.gatekeeperNeeds".*?\$digests := dict(.*?)\}\}`).FindSubmatch(helpers)
	needs := regexp.MustCompile(`(?s)define "setdrift-agent.gatekeeperNeeds".*?\$needs := list (.*?)\}\}`).FindSubmatch(helpers)
	if define == nil || needs == nil {
		t.Fatal("_helpers.tpl has no $needs or $digests in gatekeeperNeeds")
	}
	core := func(v string) [3]int {
		m := regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`).FindStringSubmatch(v)
		if m == nil {
			t.Fatalf("%q isn't a version", v)
		}
		var out [3]int
		for i := range out {
			out[i], _ = strconv.Atoi(m[i+1])
		}
		return out
	}
	atOrPast := func(a, b [3]int) bool {
		for i := range a {
			if a[i] != b[i] {
				return a[i] > b[i]
			}
		}
		return true
	}
	for _, m := range regexp.MustCompile(`list "([^"]+)" "([^"]+)"`).FindAllStringSubmatch(string(needs[1]), -1) {
		if atOrPast(core(tag), core(m[1])) && !strings.Contains(string(define[1]), `"`+digest+`"`) {
			t.Errorf("the default gatekeeper %s is at or past %s in $needs, but its digest %s isn't in $digests", tag, m[1], digest)
		}
	}
}

// check an appVersion that isn't a semantic version gets a plain message, not a template error
func TestRetiredGatekeeperOddVersion(t *testing.T) {
	out := renderAt(t, "main", "--set", "gatekeeper.image.digest="+retiredDigest)
	if !strings.Contains(out, "isn't a semantic version") || strings.Contains(out, "Invalid Semantic Version") {
		t.Fatalf("helm template said\n%s", out)
	}
}

// check the chart's own defaults render in topology split at the version being released, so no release ships a retired default gatekeeper
// on a release, CI runs on the version tag and this fails until the gatekeeper is released and gatekeeper.image.digest moves to it, see docs/contributing/releasing.md
// on any other run it renders the next minor version after the newest tag and says so when that release would fail, without failing
func TestDefaultGatekeeperFitsRelease(t *testing.T) {
	version, release := strings.CutPrefix(os.Getenv("GITHUB_REF"), "refs/tags/")
	if !release || !strings.HasPrefix(version, "v") {
		release = false
		version = nextMinor(t)
	}
	out := renderAt(t, version)
	switch {
	case out == "":
	case release:
		t.Fatalf("the chart's defaults don't render at %s, release the gatekeeper and move gatekeeper.image.digest first\n%s", version, out)
	default:
		t.Skipf("release %s would fail here: release the gatekeeper and move gatekeeper.image.digest before tagging it\n%s", version, out)
	}
}

// nextMinor gives one minor version above the newest v* tag, v0.7.0 after v0.6.1, skipping the test without tags
func nextMinor(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "tag", "--list", "v*").Output()
	if err != nil {
		t.Skipf("git tag: %v", err)
	}
	major, minor := -1, -1
	for _, tag := range strings.Fields(string(out)) {
		m := regexp.MustCompile(`^v([0-9]+)\.([0-9]+)\.[0-9]+$`).FindStringSubmatch(tag)
		if m == nil {
			continue
		}
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		if a > major || (a == major && b > minor) {
			major, minor = a, b
		}
	}
	if major < 0 {
		t.Skip("no version tags, as in a shallow clone")
	}
	return fmt.Sprintf("v%d.%d.0", major, minor+1)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
