// tests that a file of nested yaml aliases is refused fast and in little memory wherever kustomize would decode it, and that ordinary anchors still build

package collect_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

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
			if err == nil || !strings.Contains(err.Error(), "expand past the read's limit") || strings.Contains(err.Error(), "lol") || strings.Contains(err.Error(), "&l0") || strings.Contains(err.Error(), "x2a") {
				t.Fatalf("got %v, want an alias refusal naming no content", err)
			}
			// checking if the refusal was fast and small
			if took > time.Second || alloc > 64<<20 {
				t.Errorf("took %v and allocated %d MiB, want under 1s and 64 MiB", took, alloc>>20)
			}
		})
	}
}

// legitMerge gives back about 0.15 MB of yaml merging a 150-key defaults block into 2,000 entries, about 0.6 million nodes once expanded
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
	for i := range 2000 {
		fmt.Fprintf(&b, "shop%04d: {<<: *d, name: shop%04d, tier: gold, zone: east, size: large}\n", i, i)
	}
	return b.String()
}

// check that a bomb in a plugin config file is refused by the alias check itself, with an error naming the file and why
func TestFileSourceAliasBombNamed(t *testing.T) {
	dir := writeFiles(t, map[string]string{"settings.yaml": configMap, "gen.yaml": "apiVersion: builtin\nkind: ConfigMapGenerator\nmetadata: {name: db}\n" + aliasBomb(9, ""),
		"kustomization.yaml": "resources: [settings.yaml]\ngenerators: [gen.yaml]\n"})
	_, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
	var kerr *collect.KustomizeError
	if !errors.As(err, &kerr) || kerr.Reason != collect.AliasFileReason(filepath.Join(dir, "gen.yaml")) {
		t.Errorf("got %v, want a refusal naming gen.yaml", err)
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
		{"defaults merged 2,000 times", legitMerge(), false},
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

// nearBudget gives back a Shop manifest named name, merging a 150-key defaults block into 3,000 entries, its aliases adding just under the million nodes a file may add
func nearBudget(name string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "apiVersion: acme.example/v1\nkind: Shop\nmetadata: {name: %s, namespace: shop}\nspec:\n  defaults: &d {", name)
	for i := range 150 {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "k%d: v%d", i, i)
	}
	b.WriteString("}\n  shops:\n")
	for i := range 3000 {
		fmt.Fprintf(&b, "    shop%04d: {<<: *d, tier: gold}\n", i)
	}
	return b.String()
}

// check that a file just under the budget passes alone, while files adding past it between them, all read by one build or one base read by several overlays, are refused naming no content
func TestFileSourceBuildAliasBudget(t *testing.T) {
	a, err := collect.AliasesAdd("shop.yaml", []byte(nearBudget("web")))
	if err != nil || a.Nodes < 800_000 || a.Nodes > collect.MaxBuildAliasNodes {
		t.Fatalf("nearBudget adds %d nodes (%v), want between 800,000 and %d", a.Nodes, err, collect.MaxBuildAliasNodes)
	}
	eight := map[string]string{}
	var names []string
	for i := range 8 {
		name := fmt.Sprintf("shop%d.yaml", i)
		eight[name] = nearBudget(fmt.Sprintf("shop%d", i))
		names = append(names, name)
	}
	eight["kustomization.yaml"] = "namespace: shop\nresources: [" + strings.Join(names, ", ") + "]\n"
	overlays := map[string]string{"base/shop.yaml": nearBudget("web"), "base/kustomization.yaml": "resources: [shop.yaml]\n"}
	for _, env := range []string{"dev", "test", "stage", "prod"} {
		overlays[env+"/kustomization.yaml"] = "resources: [../base]\nnamePrefix: " + env + "-\n"
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"eight files", eight},
		{"one base under four overlays", overlays},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			took, _ := measure(func() {
				_, err = collect.FileSource{Dir: writeFiles(t, tc.files), Build: kbuild.Build}.Collect(context.Background())
			})
			if err == nil || !strings.Contains(err.Error(), collect.BuildAliasReason) || strings.Contains(err.Error(), "k149") {
				t.Fatalf("got %v, want a build alias refusal naming no content", err)
			}
			t.Logf("refused in %v", took)
		})
	}
}

// check that overlays of a base with ordinary anchors all build, their small aliases counted on every read
func TestFileSourceOverlaysAnchorsBuild(t *testing.T) {
	files := map[string]string{
		"base/settings.yaml":      "defaults: &d {tier: gold, zone: east}\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings, namespace: shop}\ndata:\n  <<: *d\n  size: large\n",
		"base/kustomization.yaml": "resources: [settings.yaml]\n",
	}
	for _, env := range []string{"dev", "test", "stage", "prod"} {
		files[env+"/kustomization.yaml"] = "resources: [../base]\nnamePrefix: " + env + "-\n"
	}
	res, err := collect.FileSource{Dir: writeFiles(t, files), Build: kbuild.Build}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, o := range res.Objects {
		data, _, _ := unstructured.NestedStringMap(o.Object, "data")
		got[o.GetName()] = data["tier"]
	}
	for _, env := range []string{"dev", "test", "stage", "prod"} {
		if got[env+"-settings"] != "gold" {
			t.Errorf("objects = %v, want %s-settings with the merged tier gold", got, env)
		}
	}
}

// check that a string in a Kustomization named by many aliases is checked once, so a 1 MB patch aliased 50 times, just under the bytes aliases may add, is checked in well under 2 seconds past the decode itself, ten times that under the race detector
// kustomize parses the patch once for each alias, about 120,000 nodes each, so 50 aliases are refused for the nodes they cost there, while one passes
// sigs.k8s.io/yaml's decode expands the aliases into 100 copies, which takes most of the time under -race, so its timed alone and taken off
func TestRefuseRemoteAliasedString(t *testing.T) {
	// each \\ decodes to one backslash in the Kustomization's string, so the patch decodes to valid yaml with a backslash, which the check parses for its strings
	patch := configMap + "data:\n" + strings.Repeat(`  path: 'C:\\shop\\web'`+"\n", 40_000)
	for _, n := range []int{1, 50} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			k := []byte("resources: [settings.yaml]\npatchesStrategicMerge:\n- &s " + escaped(patch) + "\n" + strings.Repeat("- *s\n", n))
			decode, _ := measure(func() {
				var m map[string]any
				_ = yaml.Unmarshal(k, &m)
			})
			var err error
			took, _ := measure(func() { err = collect.RefuseRemote("kustomization.yaml", k) })
			switch {
			case n == 1 && err != nil:
				t.Fatal(err)
			case n > 1 && (err == nil || !strings.Contains(err.Error(), "its patchesStrategicMerge field holds a string whose yaml aliases expand past")):
				t.Fatalf("got %v, want a refusal naming the patchesStrategicMerge field", err)
			}
			t.Logf("%d aliases of a %.1f MB string checked in %v, %v of it the decode", n, float64(len(patch))/1e6, took, decode)
			if took-decode > 2*time.Second*raceSlowdown {
				t.Errorf("took %v past the decode, want well under %v", took-decode, 2*time.Second*raceSlowdown)
			}
		})
	}
}

// check that a 20 MB string named by 50 aliases, a gigabyte once expanded though only 50 nodes, is refused in a Kustomization or a manifest, read or built, in under 2 seconds and 512 MiB, ten times the time under the race detector, naming only the file
// sigs.k8s.io/yaml and kustomize copy an aliased string once per alias, so the check has to run on the raw bytes before either decodes it
func TestFileSourceAliasedStringRefused(t *testing.T) {
	big := strings.Repeat("x", 20<<20)
	aliased := func(indent string) string {
		var b strings.Builder
		fmt.Fprintf(&b, "%sa: &s %s\n", indent, big)
		for i := range 50 {
			fmt.Fprintf(&b, "%sb%d: *s\n", indent, i)
		}
		return b.String()
	}
	manifest := configMap + "data:\n" + aliased("  ")
	for _, tc := range []struct {
		name  string
		files map[string]string
		build bool
		want  string
	}{
		{"kustomization", map[string]string{"settings.yaml": configMap, "kustomization.yaml": "resources: [settings.yaml]\ncommonAnnotations:\n" + aliased("  ")}, false, "kustomization.yaml"},
		{"kustomization built", map[string]string{"settings.yaml": configMap, "kustomization.yaml": "resources: [settings.yaml]\ncommonAnnotations:\n" + aliased("  ")}, true, "kustomization.yaml"},
		{"manifest", map[string]string{"settings.yaml": manifest}, false, "settings.yaml"},
		{"manifest built", map[string]string{"settings.yaml": manifest, "kustomization.yaml": "resources: [settings.yaml]\nnamePrefix: dev-\n"}, true, "settings.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, tc.files)
			var err error
			took, alloc := measure(func() {
				// checking if its built, if so kbuild.Build is run on its own, so its copy is checked before kustomize decodes anything
				if tc.build {
					_, err = kbuild.Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
					return
				}
				_, err = collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
			})
			if err == nil || !strings.Contains(err.Error(), "expand past the read's limit") || !strings.Contains(err.Error(), tc.want) && !strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "xxxx") {
				t.Fatalf("got %v, want an alias refusal naming only %s", err, tc.want)
			}
			t.Logf("refused in %v, %d MiB allocated", took, alloc>>20)
			if took > 2*time.Second*raceSlowdown || alloc > 512<<20 {
				t.Errorf("took %v and %d MiB, want under %v and 512 MiB", took, alloc>>20, 2*time.Second*raceSlowdown)
			}
		})
	}
}

// check that a string aliased a few times, well under the bytes aliases may add, still builds with its copies
func TestFileSourceAliasedStringBuilds(t *testing.T) {
	note := strings.Repeat("x", 1<<20)
	dir := writeFiles(t, map[string]string{
		"settings.yaml":      configMap + "data:\n  a: &n " + note + "\n  b: *n\n  c: *n\n",
		"kustomization.yaml": "resources: [settings.yaml]\nnamePrefix: dev-\n",
	})
	res, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Objects) != 1 {
		t.Fatalf("got %d objects, want dev-settings", len(res.Objects))
	}
	data, _, _ := unstructured.NestedStringMap(res.Objects[0].Object, "data")
	if data["c"] != note {
		t.Errorf("data c is %d bytes, want the 1 MiB note", len(data["c"]))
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

// check that a manifest holding anchors that doesnt parse is refused with its syntax error and line in the file, not as an alias refusal
func TestFileSourceBrokenAnchorsSyntax(t *testing.T) {
	broken := "base: &base\n  replicas: 1\nshop:\n  <<: *base\n  image: \"acme/shop\n\tbad: [\n"
	for _, tc := range []struct {
		name, data, want string
	}{
		{"one document", broken, "yaml doesn't parse at line 5 ("},
		{"after a separator", configMap + "---\n" + broken, "yaml doesn't parse at line 9 ("},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := collect.FileSource{Dir: writeFiles(t, map[string]string{"shop.yaml": tc.data})}.Collect(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "aliases") || strings.Contains(err.Error(), "acme/shop") {
				t.Errorf("got %v, want a syntax error with %q naming no content", err, tc.want)
			}
		})
	}
}

// check that a refusal of a Kustomization string names a Kustomization field, and never a key of any other name, which could be a secret pasted in
func TestRefuseRemoteNamesNoKey(t *testing.T) {
	esc := strings.ReplaceAll(aliasBomb(10, ""), "\n", "\\n")
	for _, tc := range []struct {
		name, key, want string
	}{
		{"a Kustomization field", "patches", "its patches field holds a string whose yaml aliases expand past"},
		{"any other key", "shop_db_password_hunter2", "a field holds a string whose yaml aliases expand past"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\n" + tc.key + ": [\"" + esc + "\"]\n"
			err := collect.RefuseRemote("/acme/kustomization.yaml", []byte(k))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// check that a secret-shaped key never reaches an error, wherever the read refuses the file holding it
func TestAliasErrorsNameNoKey(t *testing.T) {
	const secret = "shop_db_password_hunter2"
	esc := strings.ReplaceAll(aliasBomb(10, ""), "\n", "\\n")
	broken := secret + ": &s\n  replicas: 1\nshop:\n  <<: *s\n  image: \"acme/shop\n\tbad: [\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"kustomization string", map[string]string{"settings.yaml": configMap, "kustomization.yaml": "resources: [settings.yaml]\n" + secret + ": \"" + esc + "\"\n"}},
		{"kustomization bomb", map[string]string{"settings.yaml": configMap, "kustomization.yaml": "resources: [settings.yaml]\n" + secret + ":\n" + aliasBomb(10, "  ")}},
		{"kustomization that doesnt parse", map[string]string{"settings.yaml": configMap, "kustomization.yaml": "resources: [settings.yaml]\n" + broken}},
		{"manifest bomb", map[string]string{"shop.yaml": configMap + secret + ":\n" + aliasBomb(10, "  ")}},
		{"manifest that doesnt parse", map[string]string{"shop.yaml": broken}},
		{"plugin config", map[string]string{"settings.yaml": configMap, "gen.yaml": "apiVersion: builtin\nkind: ConfigMapGenerator\nmetadata: {name: db}\n" + secret + ":\n" + aliasBomb(10, "  "), "kustomization.yaml": "resources: [settings.yaml]\ngenerators: [gen.yaml]\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := collect.FileSource{Dir: writeFiles(t, tc.files), Build: kbuild.Build}.Collect(context.Background())
			if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("got %v, want a refusal naming no key", err)
			}
		})
	}
}

// check that a file of millions of separators around one alias is checked in a parse of the file, not a parse per part
func TestRefuseAliasesManySeparators(t *testing.T) {
	data := "a: &x 1\nb: *x\n" + strings.Repeat("---\n", 1<<20)
	var err error
	took, alloc := measure(func() { err = collect.RefuseAliases("shop.yaml", []byte(data)) })
	if err != nil {
		t.Errorf("got %v, want it to pass", err)
	}
	// a parse per part took about 3.4 GiB here
	if took > raceSlowdown*time.Second || alloc > 2<<30 {
		t.Errorf("took %v and allocated %d MiB, want under %v and 2 GiB", took, alloc>>20, raceSlowdown*time.Second)
	}
}

// check that a large annotation holding a backslash, which kustomize never parses, costs about a plain decode and not a parse of the string, under 256 MiB for a 10 MB Kustomization
func TestCheckKustomizationBackslashCost(t *testing.T) {
	k := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\ncommonAnnotations:\n  acme.com/shop: \"[" + strings.Repeat("0,", 5_000_000) + "0] #\\\\\"\n"
	var err error
	took, alloc := measure(func() { _, err = collect.CheckKustomization("/acme/kustomization.yaml", []byte(k)) })
	if err != nil {
		t.Fatalf("got %v, want it to pass", err)
	}
	t.Logf("checked in %v, %d MiB allocated", took, alloc>>20)
	if alloc > 256<<20 {
		t.Errorf("allocated %d MiB, want at most 256", alloc>>20)
	}
}

// check that a plugin config holding anchors and aliases that doesnt parse is refused as one that doesnt parse, naming no content
func TestCheckPluginConfigDoesntParse(t *testing.T) {
	cfg := "apiVersion: builtin\nkind: PatchTransformer\nmetadata: {name: shop}\npatch: &p shop\nlabels: [*p\n\tbad: [\n"
	_, err := collect.CheckPluginConfig("/acme", "transformers", "pt.yaml", []byte(cfg))
	var kerr *collect.KustomizeError
	if !errors.As(err, &kerr) || kerr.Reason != "its transformers name pt.yaml, a plugin config that holds yaml anchors and aliases and doesn't parse" {
		t.Errorf("got %v, want a refusal saying pt.yaml doesn't parse", err)
	}
}

// check that a resource with a large annotation holding a backslash, a string FileAdds scans but never parses, since it cant hold an alias naming its own anchor, costs about a parse of the file, under 256 MiB for 10 MB
func TestFileAddsBackslashCost(t *testing.T) {
	r := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\n  annotations:\n    acme.com/shop: \"[" + strings.Repeat("0,", 5_000_000) + "0] #\\\\\"\n"
	var err error
	took, alloc := measure(func() { _, err = collect.FileAdds("/acme/cm.yaml", []byte(r)) })
	if err != nil {
		t.Fatalf("got %v, want it to pass", err)
	}
	t.Logf("checked in %v, %d MiB allocated", took, alloc>>20)
	if alloc > 256<<20 {
		t.Errorf("allocated %d MiB, want at most 256", alloc>>20)
	}
}

// check that FileAdds counts the aliases in a resource's strings, refusing json in a string whose 100 aliases copy a 1 MiB string, while AliasesAdd, which counts the file's own, passes it
func TestFileAddsStringAliases(t *testing.T) {
	r := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\ndata:\n  cfg: |\n    {\"a\": &s \"" + strings.Repeat("x", 1<<20) + "\", \"b\": [" + strings.TrimSuffix(strings.Repeat("*s, ", 100), ", ") + "]}\n"
	if _, err := collect.AliasesAdd("/acme/cm.yaml", []byte(r)); err != nil {
		t.Fatalf("AliasesAdd got %v, want it to pass", err)
	}
	var aerr *collect.AliasError
	if _, err := collect.FileAdds("/acme/cm.yaml", []byte(r)); !errors.As(err, &aerr) || aerr.Path != "/acme/cm.yaml" {
		t.Errorf("FileAdds got %v, want an AliasError naming cm.yaml", err)
	}
}

// check that json in a resource's string whose & and * are written as escapes, \x26, \u002a or a \x5c that makes one, is still refused, while 15 MiB of json holding only an escaped quote is checked in a scan, under 200 MiB
func TestFileAddsEscapedAliases(t *testing.T) {
	body := `{\"a\": %sa \"` + strings.Repeat("x", 1<<20) + `\", \"b\": [` + strings.TrimSuffix(strings.Repeat("%sa, ", 100), ", ") + `]}`
	for name, esc := range map[string][2]string{
		"x26 and x2a":  {`\x26`, `\x2a`},
		"u0026, raw *": {`\u0026`, `*`},
		"raw &, U2A":   {`&`, `\U0000002A`},
	} {
		t.Run(name, func(t *testing.T) {
			s := strings.Replace(body, "%s", esc[0], 1)
			s = strings.ReplaceAll(s, "%s", esc[1])
			r := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\ndata:\n  cfg: \"" + s + "\"\n"
			var aerr *collect.AliasError
			if _, err := collect.FileAdds("/acme/cm.yaml", []byte(r)); !errors.As(err, &aerr) {
				t.Errorf("got %v, want an AliasError", err)
			}
		})
	}
	t.Run("15 MiB, escaped quote", func(t *testing.T) {
		data := []byte("[" + strings.Repeat("0,", 7_500_000) + "\"\\\"\"]\n")
		var err error
		took, alloc := measure(func() { _, err = collect.FileAdds("/acme/shop.json", data) })
		if err != nil {
			t.Fatalf("got %v, want it to pass", err)
		}
		t.Logf("checked in %v, %d MiB allocated", took, alloc>>20)
		if alloc > 200<<20 {
			t.Errorf("allocated %d MiB, want at most 200", alloc>>20)
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
