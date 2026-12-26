// tests that a file of nested yaml aliases is refused fast and in little memory wherever kustomize would decode it, and that ordinary anchors still build

package collect_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/collect/kbuild"
)

// aliasBomb gives back yaml lines of nested aliases, each level a list of 9 aliases of the one before, so levels expand to 9^levels nodes, every line indented by indent
func aliasBomb(levels int, indent string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%sl0: &l0 [lol, lol, lol, lol, lol, lol, lol, lol, lol]\n", indent)
	for i := 1; i <= levels; i++ {
		p := fmt.Sprintf("*l%d", i-1)
		fmt.Fprintf(&b, "%sl%d: &l%d [%s]\n", indent, i, i, strings.Repeat(p+", ", 8)+p)
	}
	return b.String()
}

// measure runs f and gives back how long it took and how many bytes it allocated
func measure(f func()) (time.Duration, uint64) {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	f()
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	return took, after.TotalAlloc - before.TotalAlloc
}

// check that nested aliases in a builtin plugin config, an inline one, a Kustomization, a patch and a plain manifest are each refused in under a second and 64 MiB, naming no content
func TestFileSourceAliasBombRefused(t *testing.T) {
	gen := func(levels int) string {
		return "apiVersion: builtin\nkind: ConfigMapGenerator\nmetadata: {name: db}\nliterals: [k=v]\n" + aliasBomb(levels, "")
	}
	for levels := 7; levels <= 10; levels++ {
		for _, tc := range []struct {
			name    string
			files   map[string]string
			builder bool
		}{
			{"generator file", map[string]string{"gen.yaml": gen(levels), "kustomization.yaml": "resources: [settings.yaml]\ngenerators: [gen.yaml]\n"}, true},
			{"transformer file", map[string]string{"t.yaml": "apiVersion: builtin\nkind: PatchTransformer\nmetadata: {name: p}\npatch: '{}'\n" + aliasBomb(levels, ""), "kustomization.yaml": "resources: [settings.yaml]\ntransformers: [t.yaml]\n"}, true},
			{"inline generator", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\ngenerators:\n- |\n  apiVersion: builtin\n  kind: ConfigMapGenerator\n  metadata: {name: db}\n" + aliasBomb(levels, "  ")}, true},
			{"kustomization", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\nnamespace: shop\n" + aliasBomb(levels, "")}, true},
			{"patch", map[string]string{"patch.yaml": configMap + aliasBomb(levels, ""), "kustomization.yaml": "resources: [settings.yaml]\npatches: [{path: patch.yaml}]\n"}, true},
			{"manifest built", map[string]string{"web.yaml": configMap + aliasBomb(levels, ""), "kustomization.yaml": "resources: [settings.yaml, web.yaml]\nnamespace: shop\n"}, true},
			{"manifest read", map[string]string{"web.yaml": configMap + aliasBomb(levels, "")}, false},
		} {
			t.Run(fmt.Sprintf("%s %d levels", tc.name, levels), func(t *testing.T) {
				files := map[string]string{"settings.yaml": configMap}
				for k, v := range tc.files {
					files[k] = v
				}
				src := collect.FileSource{Dir: writeFiles(t, files)}
				if tc.builder {
					src.Build = kbuild.Build
				}
				var err error
				took, alloc := measure(func() { _, err = src.Collect(context.Background()) })
				// checking if its refused, naming no value from the file
				if err == nil || strings.Contains(err.Error(), "lol") {
					t.Fatalf("got %v, want a refusal naming no content", err)
				}
				// checking if the refusal was fast and small
				if took > time.Second || alloc > 64<<20 {
					t.Errorf("took %v and allocated %d MiB, want under 1s and 64 MiB", took, alloc>>20)
				}
			})
		}
	}
}

// escaped gives back s as a double-quoted yaml string with each * written as \x2a, so the alias indicator only shows once the string decodes
func escaped(s string) string {
	return `"` + strings.NewReplacer(`*`, `\x2a`, "\n", `\n`, `"`, `\"`).Replace(s) + `"`
}

// indented gives back s with each line indented by indent
func indented(s, indent string) string {
	return indent + strings.ReplaceAll(strings.TrimSuffix(s, "\n"), "\n", "\n"+indent) + "\n"
}

// check that nested aliases in a string kustomize parses as yaml, a patch, an inline patch or plugin config, even escaped, and in a document past a document end are each refused by the alias check in under a second and 64 MiB, naming no content
func TestFileSourceNestedAliasBombRefused(t *testing.T) {
	bomb := configMap + aliasBomb(7, "")
	ops := "- op: add\n  path: /extra\n  value:\n" + aliasBomb(7, "    ")
	target := "  target: {kind: ConfigMap}\n"
	pt := "apiVersion: builtin\nkind: PatchTransformer\nmetadata: {name: p}\npatch: " + escaped(bomb) + "\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"patch", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\npatches:\n- patch: |\n" + indented(bomb, "    ")}},
		{"escaped patch", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\npatches:\n- patch: " + escaped(bomb) + "\n"}},
		{"json6902 patch", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\npatches:\n- patch: |\n" + indented(ops, "    ") + target}},
		{"escaped json6902 patch", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\npatches:\n- patch: " + escaped(ops) + "\n" + target}},
		{"patchesStrategicMerge", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\npatchesStrategicMerge:\n- |\n" + indented(bomb, "  ")}},
		{"escaped patchesStrategicMerge", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\npatchesStrategicMerge:\n- " + escaped(bomb) + "\n"}},
		{"patchesJson6902", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\npatchesJson6902:\n- patch: " + escaped(ops) + "\n" + target}},
		{"inline transformer patch", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\ntransformers:\n- |\n" + indented(pt, "  ")}},
		{"escaped inline transformer", map[string]string{"kustomization.yaml": "resources: [settings.yaml]\ntransformers:\n- " + escaped(pt) + "\n"}},
		{"transformer file patch", map[string]string{"t.yaml": pt, "kustomization.yaml": "resources: [settings.yaml]\ntransformers: [t.yaml]\n"}},
		{"after a document end", map[string]string{"web.txt": configMap + "...\n]\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: web, namespace: shop}\n" + aliasBomb(7, ""),
			"kustomization.yaml": "resources: [settings.yaml, web.txt]\nnamespace: shop\n"}},
		{"after a document end with crlf", map[string]string{"web.txt": strings.ReplaceAll(configMap+"...\n]\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: web, namespace: shop}\n"+aliasBomb(7, ""), "\n", "\r\n"),
			"kustomization.yaml": "resources: [settings.yaml, web.txt]\nnamespace: shop\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"settings.yaml": configMap}
			for k, v := range tc.files {
				files[k] = v
			}
			src := collect.FileSource{Dir: writeFiles(t, files), Build: kbuild.Build}
			var err error
			took, alloc := measure(func() { _, err = src.Collect(context.Background()) })
			// checking if the alias check refused it, naming no value from the file
			if err == nil || !strings.Contains(err.Error(), "yaml aliases expand past") || strings.Contains(err.Error(), "lol") || strings.Contains(err.Error(), "&l0") || strings.Contains(err.Error(), "x2a") {
				t.Fatalf("got %v, want an alias refusal naming no content", err)
			}
			// checking if the refusal was fast and small
			if took > time.Second || alloc > 64<<20 {
				t.Errorf("took %v and allocated %d MiB, want under 1s and 64 MiB", took, alloc>>20)
			}
		})
	}
}

// legitMerge gives back about 0.3 MB of yaml merging a 150-key defaults block into 4,000 entries, about 1.2 million nodes once expanded
func legitMerge() string {
	var b strings.Builder
	b.WriteString("defaults: &d {")
	for i := range 150 {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "k%d: v%d", i, i)
	}
	b.WriteString("}\n")
	for i := range 4000 {
		fmt.Fprintf(&b, "shop%04d: {<<: *d, name: shop%04d, tier: gold, zone: east, size: large}\n", i, i)
	}
	return b.String()
}

// check that a bomb in a plugin config file is refused by the alias check itself, with an error naming the file and why
func TestFileSourceAliasBombNamed(t *testing.T) {
	dir := writeFiles(t, map[string]string{"settings.yaml": configMap, "gen.yaml": "apiVersion: builtin\nkind: ConfigMapGenerator\nmetadata: {name: db}\n" + aliasBomb(9, ""),
		"kustomization.yaml": "resources: [settings.yaml]\ngenerators: [gen.yaml]\n"})
	_, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
	var aerr *collect.AliasError
	if !errors.As(err, &aerr) || !strings.HasSuffix(aerr.Path, "gen.yaml") || !strings.Contains(err.Error(), "yaml aliases expand past") {
		t.Errorf("got %v, want an AliasError naming gen.yaml", err)
	}
}

// check that the alias check is linear, aliases naming one anchor many times over, and an alias inside its own anchor, both answer at once
func TestRefuseAliases(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		want bool
	}{
		{"no aliases", configMap, false},
		{"merge keys", "defaults: &d {a: 1, b: 2}\nx: {<<: *d, c: 3}\ny: {<<: *d}\n", false},
		{"not yaml", "* [ {", false},
		{"bomb", aliasBomb(10, ""), true},
		{"bomb in a later document", configMap + "---\n" + aliasBomb(8, ""), true},
		{"alias in its own anchor", "a: &a [x, *a]\n", true},
		{"defaults merged 4,000 times", legitMerge(), false},
		{"bomb after a document end", configMap + "...\n]\n---\n" + aliasBomb(7, ""), true},
		{"bomb in a part that doesnt parse", configMap + "---\n" + aliasBomb(2, "") + "]\n", true},
		{"markdown", "# Shop\n\n* *gold* tier &nbsp;\n**bold** a*b\n", false},
		{"utf-16 bomb", utf16le(aliasBomb(8, "")), true},
		{"large file with stars", configMap + "data:\n" + strings.Repeat("  glob: \"a*b *c\"\n", 400_000), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			took, alloc := measure(func() { err = collect.RefuseAliases("shop.yaml", []byte(tc.data)) })
			if (err != nil) != tc.want {
				t.Errorf("got %v, want refused %v", err, tc.want)
			}
			if took > time.Second || alloc > 64<<20 {
				t.Errorf("took %v and allocated %d MiB, want under 1s and 64 MiB", took, alloc>>20)
			}
		})
	}
}

// utf16le gives back s encoded as utf-16 with a byte order mark, which yaml.v3 decodes too
func utf16le(s string) string {
	b := []byte{0xff, 0xfe}
	for _, r := range s {
		b = append(b, byte(r), 0)
	}
	return string(b)
}

// check that anchors, aliases and merge keys in a Kustomization's manifests, patches and plugin configs still build
func TestFileSourceAnchorsBuild(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"settings.yaml":      "defaults: &d {tier: gold, zone: east}\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\ndata:\n  <<: *d\n  zone: west\n",
		"patch.yaml":         "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\ndata: &p {size: large}\n",
		"gen.yaml":           "apiVersion: builtin\nkind: ConfigMapGenerator\nmetadata: &m {name: db, namespace: shop}\nliterals: &l [host=db]\n",
		"kustomization.yaml": "resources: [settings.yaml]\npatches: [{path: patch.yaml}]\ngenerators: [gen.yaml]\n",
	})
	res, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]string{}
	for _, o := range res.Objects {
		data, _, _ := unstructured.NestedStringMap(o.Object, "data")
		got[o.GetName()] = data
	}
	if s := got["settings"]; s["tier"] != "gold" || s["zone"] != "west" || s["size"] != "large" {
		t.Errorf("settings data = %v, want the merged tier gold, zone west and the patch's size large", s)
	}
	if len(res.Objects) != 2 {
		t.Errorf("got %d objects, want settings and the generated db", len(res.Objects))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
