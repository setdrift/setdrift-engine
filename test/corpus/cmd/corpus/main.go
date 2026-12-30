// corpus indexes the test corpus into sets.yaml and picks sets from it at random, reproducibly from a seed
// index reads the sets fetch.sh built and sources.tsv, pick reads sets.yaml, see test/corpus/README.md
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// Index is sets.yaml, every set one test run can apply or translate as a unit
type Index struct {
	Version int   `json:"version"`
	Sets    []Set `json:"sets"`
}

// Set is one directory of manifests under the corpus, with where it came from and its tags
type Set struct {
	Name string `json:"name"`
	// Dir is the set's directory, relative to the directory sets.yaml is in
	Dir     string         `json:"dir"`
	Files   []string       `json:"files"`
	Objects int            `json:"objects"`
	Kinds   map[string]int `json:"kinds"`
	// Unparsed counts the documents that arent Kubernetes objects, a bad-yaml fixture has some on purpose
	Unparsed int      `json:"unparsed,omitempty"`
	Tags     []string `json:"tags"`
	Sources  []Source `json:"sources"`
}

// Source names the repo, commit or chart version, path and license a set came from
type Source struct {
	Repo    string `json:"repo"`
	Ref     string `json:"ref"`
	Path    string `json:"path"`
	License string `json:"license"`
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: corpus index|pick [flags]")
		os.Exit(2)
	}
	var err error
	// checking which subcommand was asked for
	switch os.Args[1] {
	case "index":
		err = runIndex(os.Args[2:])
	case "pick":
		err = runPick(os.Args[2:], os.Stdout, os.Stderr)
	default:
		err = fmt.Errorf("unknown command %q, want index or pick", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "corpus:", redact.Scrub(err))
		os.Exit(1)
	}
}

// runIndex writes <corpus>/sets.yaml from the sets under <corpus>/sets and the rows of sources.tsv
func runIndex(args []string) error {
	fl := flag.NewFlagSet("index", flag.ContinueOnError)
	corpus := fl.String("corpus", defaultCorpus(), "the corpus directory")
	sources := fl.String("sources", "test/corpus/sources.tsv", "the sources table")
	if err := fl.Parse(args); err != nil {
		return err
	}
	rows, err := readSources(*sources)
	if err != nil {
		return err
	}
	idx, err := buildIndex(*corpus, rows)
	if err != nil {
		return err
	}
	out, err := yaml.Marshal(idx)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%d sets indexed\n", len(idx.Sets))
	return os.WriteFile(filepath.Join(*corpus, "sets.yaml"), out, 0o600)
}

// row is one line of sources.tsv
type row struct {
	set, method string
	src         Source
	tags        []string
}

// readSources reads sources.tsv, skipping comments and blank lines
func readSources(path string) ([]row, error) {
	data, err := os.ReadFile(path) //#nosec G304 -- the sources table named on the command line
	if err != nil {
		return nil, err
	}
	var rows []row
	// going through each line
	for _, line := range strings.Split(string(data), "\n") {
		// checking if its a comment or blank, if so its skipped
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 7 {
			return nil, fmt.Errorf("%s: %q has %d columns, want 8", path, f[0], len(f))
		}
		rows = append(rows, row{set: f[0], method: f[1], src: Source{Repo: f[2], Ref: f[3], Path: f[4], License: f[5]}, tags: strings.Split(f[6], ",")})
	}
	return rows, nil
}

// buildIndex reads each set directory a row built, the hf row builds several numbered ones
func buildIndex(corpus string, rows []row) (*Index, error) {
	idx := &Index{Version: 1}
	// going through each row for its directories
	for _, r := range rows {
		dirs := []string{r.set}
		// checking if its the bulk sample, which fetch.sh splits into <set>-01, -02 and so on
		if r.method == "hf" {
			m, _ := filepath.Glob(filepath.Join(corpus, "sets", r.set+"-[0-9][0-9]"))
			dirs = dirs[:0]
			for _, d := range m {
				dirs = append(dirs, filepath.Base(d))
			}
			sort.Strings(dirs)
		}
		for _, d := range dirs {
			s, err := readSet(corpus, d)
			if errors.Is(err, fs.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "skipping %s: not built\n", d)
				continue
			}
			if err != nil {
				return nil, err
			}
			s.Tags = append(normalizeTags(r.tags), "size="+sizeOf(s.Objects))
			s.Sources = []Source{r.src}
			idx.Sets = append(idx.Sets, *s)
		}
	}
	return idx, nil
}

// normalizeTags turns a shape list like shape=platform-addon,crd-heavy into one key=value per tag
func normalizeTags(in []string) []string {
	var out []string
	key := ""
	for _, t := range in {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		// checking if it carries its own key, if not it takes the one before it
		if k, _, ok := strings.Cut(t, "="); ok {
			key = k
			out = append(out, t)
			continue
		}
		out = append(out, key+"="+t)
	}
	return out
}

// sizeOf buckets a set by its object count
func sizeOf(n int) string {
	switch {
	case n < 20:
		return "small"
	case n < 150:
		return "medium"
	}
	return "large"
}

// readSet lists a set's manifest files and counts its objects by kind
func readSet(corpus, name string) (*Set, error) {
	dir := filepath.Join(corpus, "sets", name)
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	s := &Set{Name: name, Dir: filepath.ToSlash(filepath.Join("sets", name)), Kinds: map[string]int{}}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		switch filepath.Ext(path) {
		case ".yaml", ".yml", ".json":
		default:
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		s.Files = append(s.Files, filepath.ToSlash(rel))
		return countKinds(path, s)
	})
	return s, err
}

// countKinds adds the kinds of a file's documents to s, a document that isnt an object counts as unparsed
func countKinds(path string, s *Set) error {
	data, err := os.ReadFile(path) //#nosec G304 -- a file in the corpus
	if err != nil {
		return err
	}
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
	for {
		doc, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			s.Unparsed++
			return nil
		}
		if len(bytes.TrimSpace(doc)) == 0 {
			continue
		}
		var m map[string]any
		// checking if it parses as a map with a kind, if not its unparsed
		if err := yaml.Unmarshal(doc, &m); err != nil {
			s.Unparsed++
			continue
		}
		// checking if its empty or only comments, if so its no document at all
		if m == nil {
			continue
		}
		kind, _ := m["kind"].(string)
		if kind == "" {
			s.Unparsed++
			continue
		}
		s.Objects++
		s.Kinds[kind]++
	}
}

// runPick prints, or copies, count sets chosen from sets.yaml by seed, among those carrying every --tag
func runPick(args []string, stdout, stderr io.Writer) error {
	fl := flag.NewFlagSet("pick", flag.ContinueOnError)
	fl.SetOutput(stderr)
	setsFile := fl.String("sets", "", "sets.yaml to pick from (default: $SETDRIFT_CORPUS/sets.yaml, else the committed sample)")
	seed := fl.Int64("seed", -1, "the seed; the same seed always gives the same picks (default: from the clock, and printed)")
	count := fl.Int("count", 1, "how many sets to pick")
	copyTo := fl.String("copy", "", "copy each picked set into this directory, as <dir>/<set>/")
	var tags multiFlag
	fl.Var(&tags, "tag", "pick only sets with this tag, as key=value (repeatable, all must match)")
	if err := fl.Parse(args); err != nil {
		return err
	}
	// checking if a seed was given, if not one comes from the clock so the run can still be replayed
	if *seed < 0 {
		*seed = time.Now().UnixNano() % 1_000_000
	}
	path := *setsFile
	if path == "" {
		path = defaultSets()
	}
	data, err := os.ReadFile(path) //#nosec G304 -- the sets file named on the command line or the default one
	if err != nil {
		return err
	}
	var idx Index
	if err := yaml.Unmarshal(data, &idx); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	picked := Pick(idx.Sets, *seed, *count, tags)
	fmt.Fprintf(stderr, "corpus pick: seed=%d count=%d tags=%s from %s (%d picked)\n", *seed, *count, strings.Join(tags, ","), path, len(picked))
	base := filepath.Dir(path)
	for _, s := range picked {
		src := filepath.Join(base, filepath.FromSlash(s.Dir))
		// checking if the sets are to be copied, if not each is printed with its directory
		if *copyTo == "" {
			fmt.Fprintf(stdout, "%s\t%s\t%s\n", s.Name, src, strings.Join(s.Tags, ","))
			continue
		}
		dst := filepath.Join(*copyTo, s.Name)
		if err := copyDir(src, dst); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s\t%s\n", s.Name, dst)
	}
	return nil
}

// Pick chooses up to count of the sets that carry every tag, in an order fixed by the seed alone
// each set's rank is a hash of the seed and its name, so the picks dont depend on the Go version or on sets added later beside them
func Pick(sets []Set, seed int64, count int, tags []string) []Set {
	var match []Set
	for _, s := range sets {
		if hasTags(s, tags) {
			match = append(match, s)
		}
	}
	rank := func(name string) uint64 {
		h := sha256.Sum256([]byte(strconv.FormatInt(seed, 10) + "\x00" + name))
		return binary.BigEndian.Uint64(h[:8])
	}
	sort.Slice(match, func(i, j int) bool { return rank(match[i].Name) < rank(match[j].Name) })
	if count < len(match) {
		match = match[:count]
	}
	return match
}

// hasTags tells if s carries every tag
func hasTags(s Set, tags []string) bool {
	for _, t := range tags {
		found := false
		for _, have := range s.Tags {
			if have == t {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// copyDir copies a set's files into dst
func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		data, err := os.ReadFile(path) //#nosec G304 -- a file in the corpus
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
}

// defaultCorpus is $SETDRIFT_CORPUS, or ~/.cache/setdrift-corpus
func defaultCorpus() string {
	if c := os.Getenv("SETDRIFT_CORPUS"); c != "" {
		return c
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "setdrift-corpus")
}

// defaultSets is the corpus's sets.yaml when its been fetched, else the sample committed beside this tool
func defaultSets() string {
	p := filepath.Join(defaultCorpus(), "sets.yaml")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return filepath.Join("test", "corpus", "testdata", "sample", "sets.yaml")
}

// multiFlag collects a repeatable flag
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	if !strings.Contains(v, "=") {
		return fmt.Errorf("tag %q is not key=value", v)
	}
	*m = append(*m, v)
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
