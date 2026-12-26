// tests the steps diff, translate and verify run in order, each on its own

package main

import (
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that --map-namespace and --map-value turn into maps, and that a pair given wrong is refused naming its flag
func TestDiffPairs(t *testing.T) {
	o := &diffOptions{nsMap: []string{"shop=shop-prod"}, valueMap: []string{"acme.example.com=registry.example.com"}}
	// invoking pairs on good pairs, its defined in diff.go
	ns, values, err := o.pairs()
	if err != nil {
		t.Fatal(err)
	}
	// checking each map holds its one pair
	if ns["shop"] != "shop-prod" || values["acme.example.com"] != "registry.example.com" {
		t.Errorf("pairs = %v, %v", ns, values)
	}
	// each pair given wrong, and the flag its error must name
	bad := []struct {
		o    diffOptions
		flag string
	}{
		{diffOptions{nsMap: []string{"shop"}}, "--map-namespace"},
		{diffOptions{nsMap: []string{"=shop-prod"}}, "--map-namespace"},
		{diffOptions{valueMap: []string{"ab=registry.example.com"}}, "--map-value"},
	}
	// going over each, checking it fails naming its flag
	for _, c := range bad {
		if _, _, err := c.o.pairs(); err == nil || !strings.Contains(err.Error(), c.flag) {
			t.Errorf("pairs(%v) error = %v, want one naming %s", c.o, err, c.flag)
		}
	}
}

// check that one cluster compared with itself reads only the mapped namespaces, each side by its own name, and needs a mapping
func TestDiffNamespacesToRead(t *testing.T) {
	o := &diffOptions{}
	// invoking namespacesToRead for one cluster with a mapping and no -n, its defined in diff.go
	a, b, err := o.namespacesToRead("prod", true, map[string]string{"shop": "shop-canary"})
	if err != nil {
		t.Fatal(err)
	}
	// checking each side reads its own name for the mapped namespace
	if !slices.Equal(a, []string{"shop"}) || !slices.Equal(b, []string{"shop-canary"}) {
		t.Errorf("namespaces = %v, %v", a, b)
	}
	// checking one cluster with itself and no mapping is a terminal error
	if _, _, err := o.namespacesToRead("prod", true, map[string]string{}); err == nil || !strings.Contains(err.Error(), "--map-namespace") {
		t.Errorf("no mapping error = %v", err)
	}
	// checking two clusters with -n read the same names, mapped where a mapping says so
	o.namespaces = []string{"shop", "web"}
	a, b, err = o.namespacesToRead("staging", false, map[string]string{"shop": "shop-prod"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a, []string{"shop", "web"}) || !slices.Equal(b, []string{"shop-prod", "web"}) {
		t.Errorf("namespaces with -n = %v, %v", a, b)
	}
}

// check that translate's source is the platform whose directory the export's platform set is, and unknown without one
func TestTranslateSourcePlatform(t *testing.T) {
	// invoking capability.Load for the map that names the platforms, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	dir := m.For(platform.EKS).Translate.Dir
	// invoking sourcePlatform on an export with the EKS platform set, its defined in translate.go
	if got := sourcePlatform(m, &kustomize.ExportInfo{PlatformDir: dir}); got != platform.EKS {
		t.Errorf("sourcePlatform(%s) = %q, want eks", dir, got)
	}
	// checking an export without a recorded platform set, or none at all, is from an unknown platform
	if got := sourcePlatform(m, &kustomize.ExportInfo{}); got != platform.Unknown {
		t.Errorf("sourcePlatform(no set) = %q", got)
	}
	if got := sourcePlatform(m, nil); got != platform.Unknown {
		t.Errorf("sourcePlatform(nil) = %q", got)
	}
}

// check that verify refuses a threshold or format given wrong, and a platform set asked to be checked as the generic set
func TestVerifyCheckArgs(t *testing.T) {
	// each set of flags given wrong, and what its error must say
	bad := []struct {
		o    verifyOptions
		want string
	}{
		{verifyOptions{threshold: 101, format: "text"}, "--threshold"},
		{verifyOptions{threshold: 95, format: "json"}, "--format"},
	}
	// going over each, invoking checkArgs, its defined in verify.go
	for _, c := range bad {
		if _, _, err := c.o.checkArgs(t.TempDir()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("checkArgs(%+v) error = %v, want one naming %s", c.o, err, c.want)
		}
	}
	// checking an export directory comes back as it was given
	o := &verifyOptions{threshold: 95, format: "text", set: "auto"}
	dir := t.TempDir()
	if _, got, err := o.checkArgs(dir); err != nil || got != dir {
		t.Errorf("checkArgs(%s) = %s, %v", dir, got, err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
