// tests the Helm post-renderer, the annotation it adds, the URLs it refuses and its read limit

package helmsource

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// check that every object gets the chart repository annotation, even with null annotations, the rest of each object stays as it was, and an empty repository is refused
func TestAnnotate(t *testing.T) {
	in := `---
# Source: chart/templates/sa.yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: web
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  annotations:
    team: a
spec:
  template:
    metadata:
      labels: {app: web}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: cfg
  annotations: null
`
	var out bytes.Buffer
	if err := Annotate(strings.NewReader(in), &out, "https://charts.example.com"); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	// checking if every object, the ConfigMap with null annotations included, got the annotation
	if n := strings.Count(got, "setdrift.io/chart-repo: https://charts.example.com"); n != 3 {
		t.Errorf("%d annotations:\n%s", n, got)
	}
	// checking if the existing annotation stayed and the pod template got none
	if !strings.Contains(got, "team: a") || strings.Contains(got, "template:\n      metadata:\n        annotations") {
		t.Errorf("changed more than metadata.annotations:\n%s", got)
	}
	// checking if an empty repository is refused
	if err := Annotate(strings.NewReader(in), &out, ""); err == nil {
		t.Error("no repo accepted")
	}
}

// check that a repository URL with credentials is refused and the output stays empty, in both URL forms Helm takes
func TestAnnotateRefusesCredentials(t *testing.T) {
	// going over a credentialed https URL and a credentialed oci URL
	for _, repo := range []string{"https://user:token@charts.example.com", "oci://user@registry.example.com/charts"} {
		var out bytes.Buffer
		err := Annotate(strings.NewReader("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n"), &out, repo)
		// checking if the error names credentials as the reason
		if err == nil || !strings.Contains(err.Error(), "credentials") {
			t.Errorf("%s: got error %v, want one about credentials", repo, err)
		}
		// checking if the error repeats the token or any output was written
		if err != nil && strings.Contains(err.Error(), "token") || out.Len() > 0 {
			t.Errorf("%s: error repeats the credentials or output was written", repo)
		}
	}
}

// check that a refused repository URL is named without a token in its query
func TestCheckRepoURLHidesQueryToken(t *testing.T) {
	// invoking CheckRepoURL on URLs refused for their scheme and their host, its defined in helmsource.go
	for _, repo := range []string{"ftp://charts.example.com/acme?sig=q-tok3n-value", "https:///acme?sig=q-tok3n-value"} {
		if err := CheckRepoURL(repo); err == nil || strings.Contains(err.Error(), "q-tok3n-value") {
			t.Errorf("%s: got %v, want an error without the token", repo, err)
		}
	}
}

// check that the capped reader Annotate uses reads input up to its limit and fails past it
func TestCappedReader(t *testing.T) {
	// checking if input under the limit reads in full
	if b, err := io.ReadAll(&cappedReader{r: strings.NewReader("abcd"), n: 5}); err != nil || string(b) != "abcd" {
		t.Errorf("under the limit: %q, %v", b, err)
	}
	// checking if input over the limit fails with errTooLarge
	if _, err := io.ReadAll(&cappedReader{r: strings.NewReader("abcdef"), n: 5}); !errors.Is(err, errTooLarge) {
		t.Errorf("over the limit: %v", err)
	}
}

// check that rendered manifests that dont parse are refused without their content, since a rendered Secret holds values
func TestAnnotateParseErrorHidesValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	in := "kind: Secret\nstringData:\n  token: [\"" + v + "\n"
	// invoking Annotate, its defined in helmsource.go
	err := Annotate(strings.NewReader(in), io.Discard, "https://charts.example.com/acme")
	if err == nil || strings.Contains(err.Error(), v[4:12]) || !strings.Contains(err.Error(), "yaml doesn't parse at line") {
		t.Errorf("got %v, want the line without the content", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
