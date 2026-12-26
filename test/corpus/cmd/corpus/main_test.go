// tests for the corpus picker, that a seed always gives the same sets and tags filter them

package main

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func names(sets []Set) []string {
	var out []string
	for _, s := range sets {
		out = append(out, s.Name)
	}
	return out
}

func TestPickSameSeedSamePicks(t *testing.T) {
	sets := []Set{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}, {Name: "e"}}
	first := names(Pick(sets, 42, 3, nil))
	// checking the order of the input doesnt matter, only the seed and names do
	reversed := []Set{sets[4], sets[3], sets[2], sets[1], sets[0]}
	if again := names(Pick(reversed, 42, 3, nil)); !reflect.DeepEqual(first, again) {
		t.Fatalf("seed 42 gave %v, then %v", first, again)
	}
	// checking a set added later doesnt reorder the ones already there
	more := append([]Set{{Name: "f"}}, sets...)
	all := names(Pick(more, 42, 6, nil))
	var without []string
	for _, n := range all {
		if n != "f" {
			without = append(without, n)
		}
	}
	if !reflect.DeepEqual(without[:3], first) {
		t.Fatalf("adding f changed the order: %v, was %v", without, first)
	}
}

func TestPickTags(t *testing.T) {
	sets := []Set{
		{Name: "aws-helm", Tags: []string{"cloud=aws", "delivery=helm"}},
		{Name: "aws-kustomize", Tags: []string{"cloud=aws", "delivery=kustomize"}},
		{Name: "gcp-helm", Tags: []string{"cloud=gcp", "delivery=helm"}},
	}
	got := names(Pick(sets, 1, 10, []string{"cloud=aws", "delivery=helm"}))
	if !reflect.DeepEqual(got, []string{"aws-helm"}) {
		t.Fatalf("got %v, want [aws-helm]", got)
	}
}

func TestPickSample(t *testing.T) {
	var out, errOut bytes.Buffer
	sample := filepath.Join("..", "..", "testdata", "sample", "sets.yaml")
	if err := runPick([]string{"--sets", sample, "--seed", "7", "--count", "2", "--tag", "shape=app-stack"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	// checking the seed is logged, so a failing run can be replayed
	if !strings.Contains(errOut.String(), "seed=7") {
		t.Fatalf("seed not logged: %q", errOut.String())
	}
	if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); len(lines) != 2 {
		t.Fatalf("want 2 picks, got %q", out.String())
	}
}

func TestIndexSample(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "sample")
	rows, err := readSources(filepath.Join(dir, "sources.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	idx, err := buildIndex(dir, rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Sets) != 4 {
		t.Fatalf("want 4 sets, got %d", len(idx.Sets))
	}
	// checking the bad-yaml set counts its values file as unparsed and the shop sets get a size tag
	for _, s := range idx.Sets {
		if s.Name == "bad-yaml-small" && s.Unparsed != 1 {
			t.Errorf("bad-yaml-small unparsed = %d, want 1", s.Unparsed)
		}
		if s.Name == "shop-aws-small" && (s.Objects != 5 || !hasTags(s, []string{"cloud=aws", "size=small"})) {
			t.Errorf("shop-aws-small = %d objects, tags %v", s.Objects, s.Tags)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
