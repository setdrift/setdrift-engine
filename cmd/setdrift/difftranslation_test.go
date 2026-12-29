// tests how diff --translation-dir reads a translation, finds its target side and notes objects from another run

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
	"setdrift.io/setdrift-engine/pkg/translate"
)

// check that --translation-dir takes only a translation, and names the export's translations otherwise
func TestLoadTranslationRefusesOthers(t *testing.T) {
	// invoking miniExport for a small export to put a translation in, its defined in translate_test.go
	root := miniExport(t, false)
	// writing a translation stamp, the errors are dropped since a missing stamp fails the checks below
	tr := filepath.Join(root, "translations", "te2g")
	_ = os.MkdirAll(tr, 0o750)
	_ = os.WriteFile(filepath.Join(tr, "translation.yaml"), []byte("code: te2g\nfrom: eks\nto: gke\n"), 0o600)
	// going through an export, an empty directory and a namespace folder, none of them a translation
	for dir, want := range map[string]string{
		root:                              "is an export, not a translation: give one of its translations, like " + tr,
		t.TempDir():                       "isn't a translation (it has no translation.yaml)",
		filepath.Join(root, "namespaces"): "isn't a translation",
	} {
		// invoking loadTranslation on each, its defined in difftranslation.go
		if _, err := loadTranslation(dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", dir, err, want)
		}
	}
	// checking if the translation itself is refused too, the mini export has no snapshot, which diff needs
	if _, err := loadTranslation(tr); err == nil || !strings.Contains(err.Error(), "export again") {
		t.Errorf("no snapshot: %v", err)
	}
}

// check that the target is the side whose objects carry the translation's code, else the side on the translation's platform, else its an error
func TestTranslationDirection(t *testing.T) {
	in := &translationInput{stamp: &translate.Stamp{Code: "te2g", From: "eks", To: "gke"}, dir: folder{kind: folderTranslation, rel: "translations/te2g", stamp: &translate.Stamp{Code: "te2g", From: "eks", To: "gke"}}}
	// snap builds a one-object snapshot, annotated with the translation code when tattoo is set, and classified as d unless its Unknown
	snap := func(tattoo bool, d platform.Distribution) *snapshotv1alpha1.Snapshot {
		m := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a"}}`
		if tattoo {
			m = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a","annotations":{"setdrift.io/translation":"te2g"}}}`
		}
		s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{}, Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Name: "a", ManifestJson: m}}}
		if d != platform.Unknown {
			s.Cluster.Classification = platform.Decide([]platform.Signal{{Distribution: d, Weight: 100, Source: "test"}}).Proto()
		}
		return s
	}
	// checking if the annotated side given second is left in place
	if swap, _, err := in.direction(snap(false, platform.Unknown), snap(true, platform.Unknown)); swap || err != nil {
		t.Errorf("target second: %v %v", swap, err)
	}
	// checking if the annotated side given first is swapped
	if swap, why, err := in.direction(snap(true, platform.Unknown), snap(false, platform.Unknown)); !swap || err != nil || !strings.Contains(why, "carry this translation's annotation") {
		t.Errorf("target first: %v %q %v", swap, why, err)
	}
	// checking if without annotations the side on the target platform is the target
	if swap, why, err := in.direction(snap(false, platform.GKE), snap(false, platform.EKS)); !swap || err != nil || !strings.Contains(why, "the translation's target") {
		t.Errorf("by platform: %v %q %v", swap, why, err)
	}
	// checking if neither side being the target is an error
	if _, _, err := in.direction(snap(false, platform.AKS), snap(false, platform.EKS)); err == nil || !strings.Contains(err.Error(), "neither side is this translation's target") {
		t.Errorf("neither: %v", err)
	}
}

// check that the target's objects from another run of the translation are noted, with how many and the run, and that the note is empty when theyre all from this one
func TestOlderApply(t *testing.T) {
	in := &translationInput{stamp: &translate.Stamp{Code: "te2g", ID: "aaaa1111", From: "eks", To: "gke"}, dir: folder{root: "/x/clusters/prod", rel: "translations/te2g"}}
	// snap builds a snapshot with one ConfigMap for each annotation value
	snap := func(values ...string) *snapshotv1alpha1.Snapshot {
		s := &snapshotv1alpha1.Snapshot{}
		for i, v := range values {
			s.Resources = append(s.Resources, &snapshotv1alpha1.Resource{Kind: "ConfigMap", Name: string(rune('a' + i)),
				ManifestJson: `{"metadata":{"annotations":{"setdrift.io/translation":"` + v + `"}}}`})
		}
		return s
	}
	// checking if objects all from this run give no note
	if note := in.olderApply(snap("te2g-aaaa1111", "te2g-aaaa1111")); note != "" {
		t.Errorf("current: %s", note)
	}
	// checking if another run is counted, and another translation code is ignored
	if note := in.olderApply(snap("te2g-aaaa1111", "te2g-bbbb2222", "te2g-bbbb2222", "tg2e-cccc")); !strings.Contains(note, "2 from te2g-bbbb2222") || strings.Contains(note, "tg2e") {
		t.Errorf("older: %s", note)
	}
}

// check that diff counts a cloud resource as held back and a provider's own config, like Crossplane's ProviderConfig, as not
func TestHeldBackKinds(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	res := func(apiVersion, kind string) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: apiVersion, Kind: kind, Name: "default",
			ManifestJson: `{"apiVersion":"` + apiVersion + `","kind":"` + kind + `","metadata":{"name":"default"}}`}
	}
	// checking each is held back or not as wanted
	for _, c := range []struct {
		r    *snapshotv1alpha1.Resource
		want bool
	}{
		{res("aws.upbound.io/v1beta1", "ProviderConfig"), false},
		{res("s3.aws.upbound.io/v1beta1", "Bucket"), true},
	} {
		if got := heldBack(m, c.r); got != c.want {
			t.Errorf("%s %s held back %v, want %v", c.r.ApiVersion, c.r.Kind, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
