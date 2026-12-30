// tests that every way a check reads a string is counted against what it may read, so TestCheckReadBound and the prescan, calibrated by it, never count less than a check reads
// and that a check stops when its context is done, and stops on the same violation every time, whatever order a map's keys come in

package contract

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// readOf gives back what checking one ConfigMap with data and annotations reads, failing on a violation
func readOf(t *testing.T, data, ann map[string]any) int {
	t.Helper()
	s := clean(func(s *snapshotv1alpha1.Snapshot) {
		s.Resources = []*snapshotv1alpha1.Resource{configMap(t, data, ann)}
	})
	_, v, read := check(context.Background(), body(t, s), now)
	if v != nil {
		t.Fatalf("got %v", v)
	}
	return read
}

// check that the percent pass is counted, a value with a percent escape reads at least its length again
func TestPercentPassCounted(t *testing.T) {
	v := prose(4000)
	plain := readOf(t, map[string]any{"notes": v}, nil)
	escaped := readOf(t, map[string]any{"notes": v + "%41"}, nil)
	if escaped-plain < len(v) {
		t.Errorf("the percent pass read %d more, want at least %d", escaped-plain, len(v))
	}
}

// check that reading an annotation for a Secret's copy is counted, a value in an annotation reads at least its length more than in data
func TestSecretCopyCounted(t *testing.T) {
	v := prose(4000)
	data := readOf(t, map[string]any{"notes": v}, nil)
	ann := readOf(t, map[string]any{"notes": "teal"}, map[string]any{"acme.io/notes": v})
	if ann-data < len(v) {
		t.Errorf("an annotation read %d more than data, want at least %d", ann-data, len(v))
	}
}

// check that a check stops once its context is done, as check-timed-out, which is asked for again and never locks down
func TestCheckStopsOnContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, v, read := check(ctx, body(t, typical(t, 4<<20)), now)
	if v == nil || v.Rule != RuleCancelled || !v.Retry() || v.Refuse() {
		t.Fatalf("got %v, want %s", v, RuleCancelled)
	}
	if read > 2*ctxEvery+MaxManifest {
		t.Errorf("read %d after the context was done", read)
	}
}

// check that a manifest with a string that runs the inflate budget out and one that reads past what the check may stops on the same one every time, its keys are gone over in sorted order
func TestCheckOrderFixed(t *testing.T) {
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	_, _ = w.Write(make([]byte, MaxInflate+1))
	_ = w.Close()
	bomb := base64.StdEncoding.EncodeToString(z.Bytes())
	s := clean(func(s *snapshotv1alpha1.Snapshot) {
		s.Resources = []*snapshotv1alpha1.Resource{configMap(t, map[string]any{"a": bomb, "b": prose(64 << 10), "c": prose(64 << 10), "d": prose(64 << 10)}, nil)}
	})
	b := body(t, s)
	restore := SetCheckRead(2*len(bomb) + 8<<10)
	defer restore()
	_, first, _ := check(context.Background(), b, now)
	if first == nil {
		t.Fatal("no violation")
	}
	t.Logf("stops on %v", first)
	for range 30 {
		if _, v, _ := check(context.Background(), b, now); v == nil || *v != *first {
			t.Fatalf("got %v, then %v", first, v)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
