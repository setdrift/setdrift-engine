// tests the chart refuses a retired gatekeeper beside a newer collector, the pair helm upgrade --reuse-values leaves, since it keeps the old chart's defaults

package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// retiredDigest is gatekeeper-v0.1.1's, the default of chart 0.6.1, whose contract knows snapshots up to agent v0.6.1
const retiredDigest = "sha256:8dee4cffed82ae7e51441646a07e54c3d13af59e241fb6b9e02835ba01f96f16"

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

// check the chart fails on gatekeeper-v0.1.1's digest with a newer collector, and renders every other pair
func TestRetiredGatekeeper(t *testing.T) {
	retired := []string{"--set", "gatekeeper.image.digest=" + retiredDigest}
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
	} {
		t.Run(c.name, func(t *testing.T) {
			out := renderAt(t, c.appVersion, c.args...)
			if c.fails != (out != "") {
				t.Fatalf("helm template failed %v, want %v\n%s", out != "", c.fails, out)
			}
			if c.fails && (!strings.Contains(out, "retired gatekeeper") || !strings.Contains(out, "--reset-then-reuse-values") || !strings.Contains(out, "values file")) {
				t.Fatalf("the failure doesn't say how to upgrade\n%s", out)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
