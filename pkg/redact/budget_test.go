// tests that judging an object's names is bounded in all, by the bytes judged, not only for each name, so an object of many long keys is judged quickly and its keys left past the budget are hidden

package redact

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/racebuild"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// manyKeys builds a custom resource whose spec has n keys of size bytes each, dotted parts of one letter, the costliest shape to judge, each holding value
func manyKeys(n, size int, value string) map[string]any {
	spec := map[string]any{}
	for i := range n {
		k := fmt.Sprintf("k%05d.", i)
		spec[k+strings.Repeat("a.", (size-len(k))/2)] = value
	}
	return map[string]any{"apiVersion": "acme.io/v1", "kind": "Shop", "metadata": map[string]any{"name": "shop"}, "spec": spec}
}

// judged runs f and gives back how many bytes secretWhole judged while it ran
func judged(f func()) int64 {
	before := judgedBytes.Load()
	f()
	return judgedBytes.Load() - before
}

// check that labelWork is at least what judging a name takes, so the budget bounds the work
func TestLabelWorkBoundsJudging(t *testing.T) {
	for _, s := range []string{"shop.config.timeout", strings.Repeat("a.", 200), "spec.containers[web].env[DB_PASS].value", "x" + strings.Repeat("ab-", 100)} {
		plainLabels.Delete(s)
		got := judged(func() { newLabelBudget().secretLabel(s) })
		if work := int64(labelWork(s)); got > work {
			t.Errorf("judging a %d byte name took %d bytes, labelWork said %d", len(s), got, work)
		}
	}
}

// check that Scan and Object judge an object of 128 keys of 4 KB each with no work on the keys, each is past the cap and hidden whole
func TestManyLongKeysBounded(t *testing.T) {
	obj := manyKeys(128, 4096, "password=Hunter2Hunter2x")
	var hits []Hit
	if work := judged(func() { hits = Scan(obj) }); work > 0 {
		t.Errorf("Scan judged %d bytes of keys past the cap", work)
	}
	// checking no hit shows a key
	for _, h := range hits {
		if strings.Contains(h.Path, "a.a.a.") {
			t.Errorf("Scan path shows a key, %d bytes", len(h.Path))
		}
	}
	o := resource.New(&unstructured.Unstructured{Object: deepCopy(obj).(map[string]any)})
	if work := judged(func() { Object(o) }); work > 0 {
		t.Errorf("Object judged %d bytes of keys past the cap", work)
	}
	// checking the finding shows no key
	for _, f := range o.Findings {
		if strings.Contains(f.GetMessage(), "a.a.a.") {
			t.Errorf("finding shows a key, %d bytes", len(f.GetMessage()))
		}
	}
}

// check that Scan and Object of a 1 MB object of keys under the cap judge at most the budget, so the work is bounded by bytes in all, and keys past it are hidden whole
func TestManyKeysBudget(t *testing.T) {
	obj := manyKeys(2048, maxLabelJudged, "password=Hunter2Hunter2x")
	if work := judged(func() { Scan(obj) }); work > maxLabelWork {
		t.Errorf("Scan judged %d bytes, the budget is %d", work, maxLabelWork)
	}
	o := resource.New(&unstructured.Unstructured{Object: deepCopy(obj).(map[string]any)})
	if work := judged(func() { Object(o) }); work > maxLabelWork {
		t.Errorf("Object judged %d bytes, the budget is %d", work, maxLabelWork)
	}
	// checking the keys past the budget are hidden whole, Scan gives each as a key that looks like a credential, the ones judged hold no secret and arent
	hits := Scan(manyKeys(2048, maxLabelJudged, "shop"))
	if len(hits) == 0 || len(hits) == 2048 {
		t.Errorf("Scan gave %d of 2048 keys, want those past the budget", len(hits))
	}
	// checking a hidden key's path shows none of it
	for _, h := range hits {
		if strings.Contains(h.Path, "a.a.a.") {
			t.Errorf("Scan path shows a key past the budget, %d bytes", len(h.Path))
		}
	}
}

// check that a 1 MB object of 4 KB keys is scanned and redacted quickly, the cap on wall time is loose, the work is bounded above
func TestMegabyteOfLongKeys(t *testing.T) {
	// checking if the race detector is on, if so its skipped, the race detector's slowdown is what it would time
	if racebuild.On {
		t.Skip("times the code, the race detector's slowdown would be what it measures")
	}
	const maxTook = 10 * time.Second
	obj := manyKeys(256, 4096, "password=Hunter2Hunter2x")
	start := time.Now()
	Scan(obj)
	Object(resource.New(&unstructured.Unstructured{Object: deepCopy(obj).(map[string]any)}))
	if took := time.Since(start); took > maxTook {
		t.Errorf("a 1 MB object of 4 KB keys took %.2fs, the cap is %s", took.Seconds(), maxTook)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
