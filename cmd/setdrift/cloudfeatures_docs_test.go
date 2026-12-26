// tests that docs/cli/cloud-features keeps in step with the feature table, pkg/capability/features.yaml
// every feature a page names is a row of the table, each cloud a page's table names matches the row's platform and targets, and the index lists every page

package main

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// featuresDir is where the cloud features pages live, from this package's folder
var featuresDir = filepath.Join("..", "..", "docs", "cli", "cloud-features")

// notInTable are the index's categories the feature table has no rows for, with why, their pages are checked for links only
// the test fails once the table gets a row of one, so the entry is taken out and the page checked like the others
var notInTable = map[string]string{
	"node-autoscaling": "Karpenter and each cloud's node provisioning are translate's node-provisioner decision, not rows of features.yaml",
}

// notInIndex are rows the index's features covered doesn't name yet, by category, shown in the test's output
// the test fails once the index names one, so the entry is taken out
var notInIndex = map[string][]string{}

// notIndexed are features.yaml's categories the index's features covered has no row for yet, with why, shown in the test's output
// the test fails once the index lists one, so the entry is taken out
var notIndexed = map[string]string{
	"gitops":   "no page yet, its outline needs the owner's review",
	"backup":   "no page yet, its outline needs the owner's review",
	"storage":  "no page yet, its outline needs the owner's review",
	"policy":   "no page yet, its outline needs the owner's review",
	"security": "no page yet, its outline needs the owner's review",
	"identity": "no page yet, its outline needs the owner's review",
}

// shortNames are the shorter names the pages use for a row, as featureWords gives them, where the row's title isn't a prefix of them
var shortNames = map[string]string{
	"aks's istio add-on": "aks-istio-addon",
	"cloud service mesh": "gke-cloud-service-mesh",
}

// mdLink matches a markdown link's target
var mdLink = regexp.MustCompile(`\]\(([^)#]+)(?:#[^)]*)?\)`)

// nonWord matches what normalizing drops between words
var nonWord = regexp.MustCompile(`[,()]+|\s+`)

// featureWords lowercases a name, drops a leading "the", commas and parentheses, so a cell and a title compare as words
func featureWords(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, "’", "'"))
	s = strings.Join(strings.Fields(nonWord.ReplaceAllString(s, " ")), " ")
	return strings.TrimPrefix(s, "the ")
}

// resolve gives back the row a cell names, the one whose title is the longest word prefix of it, or a short name's, nil when none
func resolve(m *capability.Map, cell string) *capability.Feature {
	c := featureWords(cell)
	var best *capability.Feature
	bestLen := 0
	// going through the rows, keeping the longest title the cell starts with, or that starts with the cell
	for i := range m.Features {
		f := &m.Features[i]
		t := featureWords(f.Title)
		if (c == t || strings.HasPrefix(c, t+" ") || strings.HasPrefix(t, c+" ")) && len(t) > bestLen {
			best, bestLen = f, len(t)
		}
	}
	// going through the short names for one the cell starts with
	for short, name := range shortNames {
		if (c == short || strings.HasPrefix(c, short+" ")) && len(short) > bestLen {
			best, bestLen = m.Feature(name), len(short)
		}
	}
	return best
}

// mdTable is one table of a page, its header cells and rows, under its section's heading
type mdTable struct {
	section string
	header  []string
	rows    [][]string
}

// readTables gives back the page's tables
func readTables(t *testing.T, path string) []mdTable {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []mdTable
	var cur *mdTable
	section := ""
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		// checking if its a heading, a table ends there
		if strings.HasPrefix(line, "#") {
			section, cur = strings.TrimSpace(strings.TrimLeft(line, "#")), nil
			continue
		}
		// checking if its a table line, else the table ends
		if !strings.HasPrefix(line, "|") {
			cur = nil
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		switch {
		case cur == nil:
			out = append(out, mdTable{section: section, header: cells})
			cur = &out[len(out)-1]
		case strings.Trim(strings.Join(cells, ""), "-: ") == "":
			// the line under the header
		default:
			cur.rows = append(cur.rows, cells)
		}
	}
	return out
}

// cloudColumns are the target columns of a page's table of what each feature becomes, by distribution
var cloudColumns = map[string]platform.Distribution{"On EKS": "eks", "On AKS": "aks", "On GKE": "gke"}

// check that the cloud features pages and the index agree with features.yaml
//
//revive:disable-next-line:cognitive-complexity one check per kind of table, clearest in one place
func TestCloudFeaturesPages(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	byCategory := map[string][]*capability.Feature{}
	for i := range m.Features {
		f := &m.Features[i]
		byCategory[f.Category] = append(byCategory[f.Category], f)
	}

	// the index's table of the features covered, its category, the features it names and its page here
	pageCategory := map[string]string{}
	listed := map[string]bool{}
	for _, tb := range readTables(t, filepath.Join(featuresDir, "index.md")) {
		if tb.section != "The features covered" {
			continue
		}
		for _, r := range tb.rows {
			if len(r) < 3 {
				t.Errorf("index.md: a row of the features covered has %d cells, want 3", len(r))
				continue
			}
			category := strings.ReplaceAll(strings.ToLower(r[0]), " ", "-")
			listed[category] = true
			rows := byCategory[category]
			// checking if the table has rows of the category, or the index says why not
			if why, ok := notInTable[category]; ok {
				if len(rows) > 0 {
					t.Errorf("index.md: %s has rows in features.yaml now, take it out of notInTable", category)
				}
				t.Logf("not in features.yaml: %s, %s", category, why)
			} else {
				// invoking checkIndexRow to check the features the row names against the category's rows, its defined below
				checkIndexRow(t, m, category, rows, r)
			}
			// checking each page the row links to here exists
			for _, l := range mdLink.FindAllStringSubmatch(r[2], -1) {
				if strings.Contains(l[1], "/") {
					continue
				}
				if _, err := os.Stat(filepath.Join(featuresDir, l[1])); err != nil {
					t.Errorf("index.md: %s links to %s, which doesn't exist", r[0], l[1])
					continue
				}
				pageCategory[l[1]] = category
			}
		}
	}

	// checking that the index lists every page there is
	pages, err := filepath.Glob(filepath.Join(featuresDir, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pages {
		name := filepath.Base(p)
		if _, ok := pageCategory[name]; !ok && name != "index.md" {
			t.Errorf("index.md doesn't list %s in the features covered", name)
		}
	}

	// listing the categories with rows but no page of their own yet
	var undocumented []string
	documented := map[string]bool{}
	for _, c := range pageCategory {
		documented[c] = true
	}
	for c := range byCategory {
		if !documented[c] {
			undocumented = append(undocumented, c)
		}
		// checking if the index lists the category, or says why not yet
		why, waiting := notIndexed[c]
		switch {
		case !listed[c] && waiting:
			t.Logf("not in the index yet: %s, %s", c, why)
		case !listed[c]:
			t.Errorf("index.md: the features covered has no row for features.yaml's %s", c)
		case waiting:
			t.Errorf("index.md: the features covered lists %s now, take it out of notIndexed", c)
		}
	}
	sort.Strings(undocumented)
	for _, c := range undocumented {
		var names []string
		for _, f := range byCategory[c] {
			names = append(names, f.Name)
		}
		t.Logf("not yet documented: %s (%s)", c, strings.Join(names, ", "))
	}

	// checking each page's tables against its category's rows
	for page, category := range pageCategory {
		if _, ok := notInTable[category]; ok {
			continue
		}
		seen := map[string]bool{}
		for _, tb := range readTables(t, filepath.Join(featuresDir, page)) {
			switch {
			case len(tb.header) >= 2 && tb.header[0] == "Feature" && tb.header[1] == "Cloud":
				// a table of each feature and its cloud
				for _, r := range tb.rows {
					f := resolve(m, r[0])
					if f == nil || f.Category != category {
						t.Errorf("%s: %q isn't a %s row of features.yaml", page, r[0], category)
						continue
					}
					seen[f.Name] = true
					if strings.ToLower(r[1]) != string(f.Platform) {
						t.Errorf("%s: %s is on %s, features.yaml says %s", page, f.Name, r[1], f.Platform)
					}
				}
			case len(tb.header) >= 2 && tb.header[0] == "On the source":
				// invoking checkTargetsTable to check what each feature becomes on each cloud, its defined below
				checkTargetsTable(t, m, page, category, tb, seen)
			}
		}
		// checking that the page covers every row of its category
		for _, f := range byCategory[category] {
			if !seen[f.Name] {
				t.Errorf("%s: no table names %s (%s)", page, f.Name, f.Title)
			}
		}
	}
}

// checkIndexRow takes a row of the index's features covered, its category and the category's rows, and checks the features the row names are the category's rows, each of them
// a row features.yaml has that the index doesnt name yet is logged when notInIndex lists it
func checkIndexRow(t *testing.T, m *capability.Map, category string, rows []*capability.Feature, r []string) {
	t.Helper()
	if len(rows) == 0 {
		t.Errorf("index.md: category %q has no rows in features.yaml", r[0])
	}
	// checking that every feature the row names is one of the category's rows, and that it names each of them
	named := map[string]bool{}
	for _, name := range strings.Split(r[1], ", ") {
		f := resolve(m, name)
		switch {
		case f == nil:
			t.Errorf("index.md: %s names %q, which isn't a row of features.yaml", r[0], name)
		case f.Category != category:
			t.Errorf("index.md: %s names %q, which features.yaml puts in %s", r[0], name, f.Category)
		default:
			named[f.Name] = true
		}
	}
	for _, f := range rows {
		known := slices.Contains(notInIndex[category], f.Name)
		switch {
		case !named[f.Name] && known:
			t.Logf("not in the index yet: %s (%s)", f.Name, f.Title)
		case !named[f.Name]:
			t.Errorf("index.md: %s doesn't name %s (%s)", r[0], f.Name, f.Title)
		case known:
			t.Errorf("index.md: %s names %s now, take it out of notInIndex", r[0], f.Name)
		}
	}
}

// checkTargetsTable takes a page's table of what each feature becomes on each cloud, and checks each cell against the feature's targets in features.yaml
// seen gets each feature the table names, so the page can be checked for every row of its category
func checkTargetsTable(t *testing.T, m *capability.Map, page, category string, tb mdTable, seen map[string]bool) {
	t.Helper()
	for _, r := range tb.rows {
		f := resolve(m, r[0])
		if f == nil || f.Category != category {
			t.Errorf("%s: %q isn't a %s row of features.yaml", page, r[0], category)
			continue
		}
		seen[f.Name] = true
		for i, h := range tb.header[1:] {
			d, ok := cloudColumns[h]
			if !ok || i+1 >= len(r) {
				continue
			}
			cell := r[i+1]
			e := f.For(d)
			switch {
			case cell != "" && e == nil:
				t.Errorf("%s: %s names %q on %s, features.yaml has no target for it there", page, f.Name, cell, d)
			case cell == "" && e != nil:
				t.Errorf("%s: %s says nothing on %s, features.yaml has a target for it there", page, f.Name, d)
			case cell != "" && len(e.Features) > 0:
				// checking that the feature the cell names is one the target pairs it with
				if g := resolve(m, cell); g != nil && !slices.Contains(e.Features, g.Name) {
					t.Errorf("%s: %s becomes %s on %s, features.yaml pairs it with %s there", page, f.Name, g.Name, d, strings.Join(e.Features, ", "))
				}
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
