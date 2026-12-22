// tests that the state survives its trip through the state file, and the watch filter that keeps status updates from counting as changes

package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// check that the file store writes a key on first load, keeps the chain on save, survives a new store on the same file, and never leaves its temporary file
func TestFileStore(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1765900000, 0).UTC()
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "state.json")
	s := &FileStore{Path: path}
	st, err := s.Load(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if st.Key == nil || !st.KeyCreated.Equal(now) || st.Sequence != 0 {
		t.Fatalf("first load gave %+v", st)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("the state file is readable by others: %v", fi.Mode())
	}
	st.Sequence, st.Previous, st.ClusterID = 7, "abc", "c-1"
	if err := s.Save(ctx, st); err != nil {
		t.Fatal(err)
	}
	back, err := (&FileStore{Path: path}).Load(ctx, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !back.Key.Equal(st.Key) || back.Sequence != 7 || back.Previous != "abc" || back.ClusterID != "c-1" || !back.KeyCreated.Equal(now) {
		t.Fatalf("the state didn't survive: %+v", back)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("the state directory holds %d files, want only the state file", len(entries))
	}
	// a file that isnt the agent's is an error that never quotes it
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&FileStore{Path: path}).Load(ctx, now); err == nil || strings.Contains(err.Error(), "not json") {
		t.Fatalf("a broken state file gave %v", err)
	}
}

// check which updates count as changes
func TestChanged(t *testing.T) {
	meta := func(gen int64, rv string, labels map[string]string) *metav1.PartialObjectMetadata {
		return &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Generation: gen, ResourceVersion: rv, Labels: labels}}
	}
	cases := []struct {
		name     string
		old, cur any
		want     bool
	}{
		{"status only", meta(2, "1", nil), meta(2, "2", nil), false},
		{"spec", meta(2, "1", nil), meta(3, "2", nil), true},
		{"labels", meta(2, "1", nil), meta(2, "2", map[string]string{"app": "web"}), true},
		{"no generation, like a ConfigMap", meta(0, "1", nil), meta(0, "2", nil), true},
		{"resync", meta(0, "1", nil), meta(0, "1", nil), false},
	}
	for _, c := range cases {
		if got := changed(c.old, c.cur); got != c.want {
			t.Errorf("%s: changed %v, want %v", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
