// tests the --helm-repos file, what it refuses and the order lookups use

package helmsource

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeRepos writes a --helm-repos file with the given content in a temp dir and gives back its path
func writeRepos(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "helm-repos.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// check that bad files fail on load, naming the entry, before anything is read
func TestLoadReposRejects(t *testing.T) {
	// going over each bad file and the words its error must hold
	for content, want := range map[string]string{
		"- nginx: https://x.example.com\n":            "want a map",
		"nginx: {url: https://x.example.com}\n":       "want a map",
		"nginx: charts.example.com\n":                 "must start with",
		"nginx: ftp://charts.example.com\n":           "must start with",
		"nginx: https://user:pw@charts.example.com\n": "credentials",
		"a/b/c: https://charts.example.com\n":         "neither a chart",
		"/web: https://charts.example.com\n":          "neither a chart",
		"apps/: https://charts.example.com\n":         "neither a chart",
		"nginx: oci://\n":                             "no host",
	} {
		_, err := LoadRepos(writeRepos(t, content))
		// checking if the file is refused with the expected reason
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got error %v, want one saying %q", content, err, want)
		}
		// checking if the error repeats the password
		if err != nil && strings.Contains(err.Error(), "pw@") {
			t.Errorf("%q: error repeats the credentials", content)
		}
	}
}

// check that a release's own entry wins, then the post-renderer's annotation, then an entry for the chart, and release entries no release matched are reported
func TestReposLookup(t *testing.T) {
	r, err := LoadRepos(writeRepos(t, `
nginx: https://charts.example.com
apps/web: oci://registry.example.com/charts
apps/gone: https://charts.example.com
only-in-another-cluster: https://charts.example.com
`))
	if err != nil {
		t.Fatal(err)
	}
	// going over releases that match a release entry, an annotation, a chart entry, an unknown chart and no chart
	for _, c := range []struct {
		ns, release, chart, recorded, want string
	}{
		{"apps", "web", "nginx", "https://annotated.example.com", "oci://registry.example.com/charts"},
		{"apps", "other", "nginx", "https://annotated.example.com", "https://annotated.example.com"},
		{"apps", "third", "nginx", "", "https://charts.example.com"},
		{"apps", "fourth", "redis", "", ""},
		{"apps", "fifth", "", "", ""},
	} {
		// checking if the lookup gives back the expected repository
		if got := r.Lookup(c.ns, c.release, c.chart, c.recorded); got != c.want {
			t.Errorf("%s/%s (%s): %q, want %q", c.ns, c.release, c.chart, got, c.want)
		}
	}
	// checking that only release entries are reported, an unused chart entry is normal in a shared file
	if got := r.Unmatched(); !slices.Equal(got, []string{"apps/gone"}) {
		t.Errorf("unmatched: %v, want [apps/gone]", got)
	}

	// checking that a nil Repos gives back the recorded repository
	var none *Repos
	if got := none.Lookup("apps", "web", "nginx", "https://annotated.example.com"); got != "https://annotated.example.com" {
		t.Errorf("nil Repos: %q", got)
	}
	// checking if a nil Repos reports no unmatched entries
	if none.Unmatched() != nil {
		t.Error("nil Repos has unmatched entries")
	}
}

// check that a --helm-repos file that doesnt parse is refused without its content, since yaml's message can quote a URL with a credential
func TestLoadReposParseErrorHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	path := filepath.Join(t.TempDir(), "repos.yaml")
	if err := os.WriteFile(path, []byte("? {https://deploy:"+v+"@charts.example.com: x}\n: y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// invoking LoadRepos, its defined in repos.go
	_, err := LoadRepos(path)
	if err == nil || strings.Contains(err.Error(), v[4:12]) || !strings.Contains(err.Error(), "yaml doesn't parse") {
		t.Errorf("got %v, want the file named without its content", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
