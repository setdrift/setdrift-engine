// tests that an inline patch named by many aliases counts its own nodes each time it appears, and that yaml in utf-16 is checked as kustomize decodes it, each refused before kustomize parses it

package kbuild

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// copiedTarget is the shop's ConfigMap, the resource the patches here change
const copiedTarget = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\ndata:\n  tier: gold\n"

// copiedPatches gives back a Kustomization whose first patches entry anchors an inline ConfigMap patch with items items, and copies more entries name it by alias
func copiedPatches(items, copies int) string {
	var b strings.Builder
	b.WriteString(kustomizationHead + "resources:\n- cm.yaml\npatches:\n- &p\n  patch: |\n    apiVersion: v1\n    kind: ConfigMap\n    metadata:\n      name: shop\n    items: [" + strings.TrimSuffix(strings.Repeat("0,", items), ",") + "]\n")
	for range copies {
		b.WriteString("- *p\n")
	}
	return b.String()
}

// peakHeap runs f and gives back the most heap in use at any of the samples taken while it ran, every millisecond
func peakHeap(f func()) uint64 {
	runtime.GC()
	done := make(chan struct{})
	peak := make(chan uint64)
	go func() {
		var m runtime.MemStats
		var top uint64
		for {
			runtime.ReadMemStats(&m)
			top = max(top, m.HeapAlloc)
			select {
			case <-done:
				peak <- top
				return
			default:
			}
			time.Sleep(time.Millisecond)
		}
	}()
	f()
	close(done)
	return <-peak
}

// check that 999 aliases of a 30,000-item inline patch, 30 million nodes once kustomize parses each, are refused naming only the patches field, in bounded heap, while a small patch named by a few aliases builds
func TestBuildCountsCopiedPatches(t *testing.T) {
	t.Run("1000 copies", func(t *testing.T) {
		dir := writeTree(t, map[string]string{"kustomization.yaml": copiedPatches(30_000, 999), "cm.yaml": copiedTarget})
		var err error
		heap := peakHeap(func() { _, err = Build(dir, []string{filepath.Join(dir, "kustomization.yaml")}) })
		if err == nil || !strings.Contains(err.Error(), dir+" is a Kustomize directory the read won't build (its patches field holds a string whose yaml aliases expand past") || strings.Contains(err.Error(), "items") {
			t.Errorf("got %v, want an alias refusal naming only the patches field", err)
		}
		t.Logf("peak heap %d MiB", heap>>20)
		if heap > 1<<30 {
			t.Errorf("heap reached %d MiB, want under 1 GiB", heap>>20)
		}
	})
	t.Run("3 copies", func(t *testing.T) {
		dir := writeTree(t, map[string]string{"kustomization.yaml": copiedPatches(10, 2), "cm.yaml": copiedTarget})
		out, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
		if err != nil || len(out) != 1 || !strings.Contains(string(out[0].Output), "items:") {
			t.Errorf("got %v, want the patched ConfigMap", err)
		}
	})
}

// copiedTransformers gives back an inline List of PatchTransformers for a Kustomization's transformers, the first anchoring one whose patch is a ConfigMap with items items, and copies more naming it by alias, the whole map when whole is set, else only its patch
func copiedTransformers(items, copies int, whole bool) string {
	var b strings.Builder
	b.WriteString("  apiVersion: v1\n  kind: List\n  items:\n  - &t\n    apiVersion: builtin\n    kind: PatchTransformer\n    metadata:\n      name: p\n    target:\n      kind: ConfigMap\n    patch: &bp |\n      apiVersion: v1\n      kind: ConfigMap\n      metadata:\n        name: shop\n      items: [" + strings.TrimSuffix(strings.Repeat("0,", items), ",") + "]\n")
	for i := range copies {
		if whole {
			b.WriteString("  - *t\n")
			continue
		}
		fmt.Fprintf(&b, "  - apiVersion: builtin\n    kind: PatchTransformer\n    metadata:\n      name: p%d\n    target:\n      kind: ConfigMap\n    patch: *bp\n", i)
	}
	return b.String()
}

// check that a PatchTransformer's 30,000-item patch in an inline List, named by 999 aliases of the config or of the patch, is refused, inline or in a file, in bounded heap, while a few copies of a small patch build
func TestBuildCountsCopiedTransformerPatches(t *testing.T) {
	for _, whole := range []bool{true, false} {
		t.Run(fmt.Sprintf("whole %v", whole), func(t *testing.T) {
			list := copiedTransformers(30_000, 999, whole)
			for _, tc := range []struct{ name, k, file, want string }{
				{"inline", kustomizationHead + "resources:\n- cm.yaml\ntransformers:\n- |\n" + list, "", "its transformers field holds a string whose yaml aliases expand past"},
				{"file", kustomizationHead + "resources:\n- cm.yaml\ntransformers:\n- t.yaml\n", strings.ReplaceAll(strings.TrimPrefix(list, "  "), "\n  ", "\n"), "its transformers name t.yaml, a plugin config whose yaml aliases expand past"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					files := map[string]string{"kustomization.yaml": tc.k, "cm.yaml": copiedTarget}
					if tc.file != "" {
						files["t.yaml"] = tc.file
					}
					dir := writeTree(t, files)
					var err error
					heap := peakHeap(func() { _, err = Build(dir, []string{filepath.Join(dir, "kustomization.yaml")}) })
					if err == nil || !strings.Contains(err.Error(), tc.want) {
						t.Errorf("got %v, want %q", err, tc.want)
					}
					t.Logf("peak heap %d MiB", heap>>20)
					if heap > 1<<30 {
						t.Errorf("heap reached %d MiB, want under 1 GiB", heap>>20)
					}
				})
			}
			// kustomize refuses two configs of the same name, so only copies of the patch are built small
			if whole {
				return
			}
			t.Run("small", func(t *testing.T) {
				dir := writeTree(t, map[string]string{"kustomization.yaml": kustomizationHead + "resources:\n- cm.yaml\ntransformers:\n- |\n" + copiedTransformers(10, 2, whole), "cm.yaml": copiedTarget})
				out, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
				if err != nil || len(out) != 1 || !strings.Contains(string(out[0].Output), "items:") {
					t.Errorf("got %v, want the patched ConfigMap", err)
				}
			})
		})
	}
}

// utf16be gives back s in utf-16, big-endian, with a byte order mark, which yaml.v3 decodes
func utf16be(s string) string {
	b := []byte{0xfe, 0xff}
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u>>8), byte(u))
	}
	return string(b)
}

// check that a resource in utf-16be whose anchor names end in U+2028 is refused naming only the file, in bounded heap
func TestBuildRefusesUTF16Bomb(t *testing.T) {
	var bomb strings.Builder
	bomb.WriteString("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\nl0: &l0\u2028  [lol, lol, lol, lol, lol, lol, lol, lol, lol]\n")
	for i := 1; i <= 7; i++ {
		p := fmt.Sprintf("*l%d", i-1)
		fmt.Fprintf(&bomb, "l%d: &l%d\u2028  [%s]\n", i, i, strings.Repeat(p+", ", 8)+p)
	}
	dir := writeTree(t, map[string]string{"kustomization.yaml": kustomizationHead + "resources:\n- cm.yaml\n", "cm.yaml": utf16be(bomb.String())})
	var err error
	heap := peakHeap(func() { _, err = Build(dir, []string{filepath.Join(dir, "kustomization.yaml")}) })
	if err == nil || !strings.Contains(err.Error(), collect.AliasFileReason(filepath.Join(dir, "cm.yaml"))) || strings.Contains(err.Error(), "lol") {
		t.Errorf("got %v, want an alias refusal naming only cm.yaml", err)
	}
	t.Logf("peak heap %d MiB", heap>>20)
	if heap > 256<<20 {
		t.Errorf("heap reached %d MiB, want under 256 MiB", heap>>20)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
