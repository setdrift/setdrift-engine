// tests that a map read from the kept JSON is the map read from the YAML, and that two reads share nothing

package capability

import (
	"io/fs"
	"reflect"
	"testing"
)

// check that every embedded file's JSON is kept, and that reading the map again from it gives the same map the YAML gave, so keeping the JSON never changes what Load says
func TestLoadFromKeptJSONSame(t *testing.T) {
	decoded.Clear()
	fromYAML, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	decoded.Range(func(any, any) bool { n++; return true })
	// the embedded files, each read once into one type
	want := 0
	if err := fs.WalkDir(files, ".", func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			want++
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != want {
		t.Errorf("%d of the %d embedded files kept as JSON, a file whose JSON reads differently is parsed as YAML on every Load", n, want)
	}
	fromJSON, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fromYAML, fromJSON) {
		t.Error("the map read from the kept JSON differs from the one read from the YAML")
	}
}

// check that a change to one loaded map doesn't show in the next, so no caller can change another's map
func TestLoadsShareNothing(t *testing.T) {
	a, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Platforms) == 0 || len(a.Features) == 0 {
		t.Fatal("the map has no platforms or features")
	}
	name, title := a.Platforms[0].Name, a.Features[0].Title
	a.Platforms[0].Name = "changed"
	a.Features[0].Title = "changed"
	b, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if b.Platforms[0].Name != name || b.Features[0].Title != title {
		t.Error("a change to one loaded map showed in the next")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
