// the false-positive gate, popular charts rendered with their default values, scripts/redact-gate.sh renders them when it runs and they arent kept in the repository
// a chart's defaults hold no credential outside its Secrets, so any redaction outside a Secret is a false positive, unless testdata/chart-exceptions.txt names it with a reason

package redact_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// check that no object outside a Secret in the rendered charts gets a redaction, other than the reviewed exceptions
// it runs only when SETDRIFT_CHARTS names the directory of rendered charts, a YAML file each, and names the object and path of each, never a value
func TestChartGate(t *testing.T) {
	dir := os.Getenv("SETDRIFT_CHARTS")
	// checking if a directory was given, if not the test is skipped, scripts/redact-gate.sh gives one
	if dir == "" {
		t.Skip("SETDRIFT_CHARTS not set, run scripts/redact-gate.sh")
	}
	// invoking chartExceptions to read the reviewed exceptions, its defined below
	exceptions := chartExceptions(t)
	var objects, charts int
	var hits []string
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		// checking if the entry couldnt be read, or isnt a YAML file
		if err != nil {
			return err
		}
		if e.IsDir() || (filepath.Ext(p) != ".yaml" && filepath.Ext(p) != ".yml") {
			return nil
		}
		charts++
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		chart := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		// going through the documents in the file
		for _, doc := range bytes.Split(b, []byte("\n---")) {
			u := &unstructured.Unstructured{}
			// checking if the document is an object, a comment or an empty one is skipped
			if yaml.Unmarshal(doc, &u.Object) != nil || u.Object == nil || u.GetKind() == "" {
				continue
			}
			// checking if its a Secret, its values are redacted as they should be
			if u.GetAPIVersion() == "v1" && u.GetKind() == "Secret" {
				continue
			}
			objects++
			o := resource.New(u)
			// invoking Process to run the redactor on the object, its defined in redact.go
			if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
				return err
			}
			// listing each redaction
			for _, r := range o.Redactions {
				hit := fmt.Sprintf("%s %s/%s %s", chart, u.GetKind(), u.GetName(), r.GetPath())
				// checking if its a reviewed exception
				if !exceptions[hit] {
					hits = append(hits, hit)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// checking if any chart was found, an empty directory means the render failed
	if charts == 0 {
		t.Fatal("no rendered charts in " + dir)
	}
	t.Logf("chart gate: %d charts, %d objects outside Secrets, %d redacted that arent exceptions", charts, objects, len(hits))
	// failing on each redaction that isnt an exception, by chart, object and path
	for _, h := range slices.Sorted(slices.Values(hits)) {
		t.Errorf("false positive: %s", h)
	}
}

// chartExceptions reads testdata/chart-exceptions.txt, a line each of chart, kind/name and path, then a tab and why, # starts a comment
func chartExceptions(t *testing.T) map[string]bool {
	t.Helper()
	f, err := os.Open("testdata/chart-exceptions.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]bool{}
	sc := bufio.NewScanner(f)
	// reading each line, keeping what comes before the tab
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		// checking if its a comment or blank
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		hit, _, _ := strings.Cut(line, "\t")
		out[hit] = true
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
