// tests that a --from-dir read never reaches the network, whatever shape the url takes, and that a refusal never shows the rest of the value it came from

package collect_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf16"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/collect/kbuild"
)

// utf16Text takes text and gives it back as utf-16 with a byte order mark, little endian or big endian, which kustomize's parser decodes
func utf16Text(s string, bigEndian bool) string {
	b := []byte{0xff, 0xfe}
	if bigEndian {
		b = []byte{0xfe, 0xff}
	}
	// writing each code unit in the byte order asked for
	for _, r := range utf16.Encode([]rune(s)) {
		if bigEndian {
			b = append(b, byte(r>>8), byte(r))
		} else {
			b = append(b, byte(r), byte(r>>8))
		}
	}
	return string(b)
}

// check that no shape of url reaches the server: a files entry on several lines, utf-16 plugin configs, duplicate keys, odd tags, merge keys, a case-changed key, crlf and odd separators
// each read either is refused or fails to build, nothing reaches the server, and a refusal never shows a url's query
func TestFileSourceNeverFetchesOddShapes(t *testing.T) {
	u, hits := fetchServer(t)
	// gen is a builtin ConfigMapGenerator config with the files given
	gen := func(files string) string {
		return "apiVersion: builtin\nkind: ConfigMapGenerator\nmetadata: {name: db}\n" + files
	}
	const genK = "resources: [settings.yaml]\ngenerators: [gen.yaml]\n"
	for name, files := range map[string]map[string]string{
		"files entry on several lines, quoted":          {"app/kustomization.yaml": "resources: [settings.yaml]\nconfigMapGenerator:\n- name: db\n  files:\n  - \"k\\n=" + u + "/a1?sig=tok3n-value\"\n"},
		"files entry on several lines, a block scalar":  {"app/kustomization.yaml": "resources: [settings.yaml]\nconfigMapGenerator:\n- name: db\n  files:\n  - |-\n    k\n    =" + u + "/a2\n"},
		"secretGenerator files entry on several lines":  {"app/kustomization.yaml": "resources: [settings.yaml]\nsecretGenerator:\n- name: db\n  files:\n  - \"k\\n=" + u + "/a3\"\n"},
		"plugin file files entry on several lines":      {"app/gen.yaml": gen("files:\n- \"k\\n=" + u + "/a4\"\n"), "app/kustomization.yaml": genK},
		"inline generator files entry on several lines": {"app/kustomization.yaml": "resources: [settings.yaml]\ngenerators:\n- |\n  apiVersion: builtin\n  kind: ConfigMapGenerator\n  metadata: {name: db}\n  files:\n  - \"k\\n=" + u + "/a5\"\n"},
		"one-line inline generator":                     {"app/kustomization.yaml": "resources: [settings.yaml]\ngenerators:\n- '{apiVersion: builtin, kind: ConfigMapGenerator, metadata: {name: db}, files: [\"k\\n=" + u + "/a6\"]}'\n"},
		"plugin file utf-16le":                          {"app/gen.yaml": utf16Text(gen("files: ["+u+"/b1]\n"), false), "app/kustomization.yaml": genK},
		"plugin file utf-16be":                          {"app/gen.yaml": utf16Text(gen("files: ["+u+"/b2]\n"), true), "app/kustomization.yaml": genK},
		"transformer file utf-16le": {"app/t.yaml": utf16Text("apiVersion: builtin\nkind: PatchTransformer\nmetadata: {name: p}\npath: "+u+"/b3\ntarget: {kind: ConfigMap}\n", false),
			"app/kustomization.yaml": "resources: [settings.yaml]\ntransformers: [t.yaml]\n"},
		"utf-16 plugin file in an export's snapshots": {"clusters/prod/.setdrift-export": "{}", "clusters/prod/settings.yaml": configMap, "snapshots/g/gen.yaml": utf16Text(gen("files: ["+u+"/b4]\n"), false),
			"snapshots/g/kustomization.yaml": "generators: [gen.yaml]\n", "kustomization.yaml": "resources: [snapshots/g]\nnamespace: shop\n"},
		"kustomization utf-16le":           {"app/kustomization.yaml": utf16Text("resources: [settings.yaml, "+u+"/b5]\n", false)},
		"plugin file duplicate key":        {"app/gen.yaml": gen("files: [" + u + "/c1]\nfiles: [" + u + "/c2]\n"), "app/kustomization.yaml": genK},
		"plugin file duplicate name":       {"app/gen.yaml": "apiVersion: builtin\nkind: ConfigMapGenerator\nmetadata: {name: db, name: db}\nfiles: [" + u + "/c3]\n", "app/kustomization.yaml": genK},
		"inline generator duplicate name":  {"app/kustomization.yaml": "resources: [settings.yaml]\ngenerators:\n- |\n  apiVersion: builtin\n  kind: ConfigMapGenerator\n  metadata: {name: db, name: db}\n  files: [" + u + "/c4]\n"},
		"plugin file binary apiVersion":    {"app/gen.yaml": "apiVersion: !!binary YnVpbHRpbg==\nkind: ConfigMapGenerator\nmetadata: {name: db}\nfiles: [" + u + "/d1]\n", "app/kustomization.yaml": genK},
		"plugin file json escape":          {"app/gen.json": "{\"apiVersion\":\"\\u0062uiltin\",\"kind\":\"ConfigMapGenerator\",\"metadata\":{\"name\":\"db\"},\"files\":[\"" + u + "/d2\"]}", "app/kustomization.yaml": "resources: [settings.yaml]\ngenerators: [gen.json]\n"},
		"plugin file key Files":            {"app/gen.yaml": gen("Files: [" + u + "/d3]\n"), "app/kustomization.yaml": genK},
		"plugin file merge key":            {"app/gen.yaml": "apiVersion: builtin\nkind: ConfigMapGenerator\nmetadata: {name: db}\n<<: {files: [" + u + "/d4]}\n", "app/kustomization.yaml": genK},
		"plugin file crlf":                 {"app/gen.yaml": strings.ReplaceAll(gen("files:\n- "+u+"/d5\n"), "\n", "\r\n"), "app/kustomization.yaml": genK},
		"plugin file odd separators":       {"app/gen.yaml": "--- \n# c\n---   \n" + gen("files:\n- "+u+"/d6\n") + "---\n", "app/kustomization.yaml": genK},
		"replacement transformer path":     {"app/t.yaml": "apiVersion: builtin\nkind: ReplacementTransformer\nmetadata: {name: p}\nreplacements:\n- path: " + u + "/d7\n", "app/kustomization.yaml": "resources: [settings.yaml]\ntransformers: [t.yaml]\n"},
		"plugin file in a subfolder":       {"app/g/gen.yaml": gen("files: [" + u + "/d8]\n"), "app/kustomization.yaml": "resources: [settings.yaml]\ngenerators: [g/gen.yaml]\n"},
		"envs entry on several lines":      {"app/kustomization.yaml": "resources: [settings.yaml]\nconfigMapGenerator:\n- name: db\n  envs:\n  - \"x\\n" + u + "/e1\"\n"},
		"resources entry on several lines": {"app/kustomization.yaml": "resources:\n- settings.yaml\n- \"x\\n" + u + "/e2\"\n"},
		"a patch writing a url into a generator it builds": {"app/gen.yaml": gen("files: [ok.txt]\n"), "app/ok.txt": "x",
			"app/kustomization.yaml": "resources: [settings.yaml]\ngenerators: [gen.yaml]\npatches:\n- target: {kind: ConfigMapGenerator}\n  patch: |\n    - op: replace\n      path: /files/0\n      value: " + u + "/e3\n"},
		"plugin file custom tag":  {"app/gen.yaml": gen("junk: !foo bar\nfiles: [k=" + u + "/f1]\n"), "app/kustomization.yaml": genK},
		"plugin file int tag":     {"app/gen.yaml": gen("junk: !!int abc\nfiles: [k=" + u + "/f2]\n"), "app/kustomization.yaml": genK},
		"plugin file map tag":     {"app/gen.yaml": gen("junk: !!map [a]\nfiles: [k=" + u + "/f3]\n"), "app/kustomization.yaml": genK},
		"plugin file complex key": {"app/gen.yaml": gen("junk: {? [a, b] : c}\nfiles: [k=" + u + "/f4]\n"), "app/kustomization.yaml": genK},
	} {
		t.Run(name, func(t *testing.T) {
			files["app/settings.yaml"] = configMap
			before := hits.Load()
			_, err := collect.FileSource{Dir: writeFiles(t, files), Build: kbuild.Build}.Collect(context.Background())
			// checking if nothing reached the server and the query never shows
			if n := hits.Load() - before; n != 0 {
				t.Fatalf("%d requests reached the server, err %v", n, err)
			}
			if err != nil && strings.Contains(err.Error(), "tok3n-value") {
				t.Errorf("the error shows the url's query: %v", err)
			}
		})
	}
}

// check that a refusal shows only the url, never what follows it in a one-line inline generator, a json one or a plugin file, like a secret literal
func TestFileSourceRefusalShowsOnlyTheURL(t *testing.T) {
	const value = "Hunter2SuperSecret"
	for name, k := range map[string]string{
		"flow inline, files then literals": "resources: [s.yaml]\ngenerators:\n- '{apiVersion: builtin, kind: SecretGenerator, metadata: {name: db}, files: [k=https://vault.example/x], literals: [db=" + value + "]}'\n",
		"flow inline, a url with no =":     "resources: [s.yaml]\ngenerators:\n- '{apiVersion: builtin, kind: SecretGenerator, metadata: {name: db}, envs: [https://vault.example/x " + value + "]}'\n",
		"flow inline, literals then files": "resources: [s.yaml]\ngenerators:\n- '{apiVersion: builtin, kind: SecretGenerator, metadata: {name: db}, literals: [db=" + value + "], files: [k=https://vault.example/x]}'\n",
		"json inline":                      "resources: [s.yaml]\ngenerators:\n- '{\"apiVersion\":\"builtin\",\"kind\":\"SecretGenerator\",\"metadata\":{\"name\":\"db\"},\"files\":[\"k=https://vault.example/x\"],\"literals\":[\"" + value + "\"]}'\n",
		"json inline, a key=value literal": "resources: [s.yaml]\ngenerators:\n- '{\"apiVersion\":\"builtin\",\"kind\":\"SecretGenerator\",\"metadata\":{\"name\":\"db\"},\"files\":[\"k=https://vault.example/x\"],\"literals\":[\"password=" + value + "\"]}'\n",
		"plugin file":                      "resources: [s.yaml]\ngenerators: [g.yaml]\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"app/s.yaml": configMap, "app/kustomization.yaml": k,
				"app/g.yaml": "{apiVersion: builtin, kind: SecretGenerator, metadata: {name: db}, files: [\"k=https://vault.example/x], literals: [password=" + value + "\"]}\n"})
			_, err := collect.FileSource{Dir: dir, Build: kbuild.Build}.Collect(context.Background())
			// checking if it was refused naming the url and never the value
			var kerr *collect.KustomizeError
			if !errors.As(err, &kerr) || strings.Contains(err.Error(), value) {
				t.Errorf("got %v, want a refusal without the value", err)
			}
		})
	}
}

// check that what isnt a builtin plugin config, or isnt named by a plugin field, still builds: a CRD group starting builtins, a file no Kustomization names, and the usual fields
func TestFileSourceKustomizeNotOverRefused(t *testing.T) {
	const dep = "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: shop, annotations: {docs: \"https://acme.example/shop\"}}\nspec:\n  selector: {matchLabels: {app: web}}\n  template:\n    metadata: {labels: {app: web}}\n    spec: {containers: [{name: web, image: acme/web:1}]}\n"
	for name, files := range map[string]map[string]string{
		"images":                        {"app/kustomization.yaml": "resources: [d.yaml]\nimages:\n- name: acme/web\n  newName: registry.example.com/acme/web\n  newTag: \"2\"\n"},
		"a literal url":                 {"app/kustomization.yaml": "resources: [d.yaml]\nconfigMapGenerator:\n- name: cfg\n  namespace: shop\n  literals:\n  - API_URL=https://api.acme.example/v1\n"},
		"files key=file":                {"app/app.properties": "url=https://x\n", "app/kustomization.yaml": "resources: [d.yaml]\nconfigMapGenerator:\n- name: cfg\n  namespace: shop\n  files: [conf=app.properties]\n  envs: [app.properties]\n"},
		"a CRD group builtins":          {"app/r.yaml": "apiVersion: builtins.acme.example/v1\nkind: Probe\nmetadata: {name: p, namespace: shop}\nspec: {url: \"https://acme.example/health\"}\n", "app/kustomization.yaml": "resources: [d.yaml, r.yaml]\nnamespace: shop\n"},
		"a builtin config no one names": {"app/kustomization.yaml": "resources: [d.yaml]\nnamespace: shop\n", "docs/example.yaml": "apiVersion: builtin\nkind: PatchTransformer\nmetadata: {name: example}\npath: https://example.com/acme/patch.yaml\n"},
		"a transformer file":            {"app/t.yaml": "apiVersion: builtin\nkind: LabelTransformer\nmetadata: {name: l}\nlabels: {team: shop}\nfieldSpecs: [{path: metadata/labels, create: true}]\n", "app/kustomization.yaml": "resources: [d.yaml]\ntransformers: [t.yaml]\n"},
		"a patch file with a url value": {"app/p.yaml": "- op: add\n  path: /metadata/labels\n  value: {a: \"https://x\"}\n", "app/kustomization.yaml": "resources: [d.yaml]\npatches:\n- path: p.yaml\n  target: {kind: Deployment}\n"},
		"crlf":                          {"app/kustomization.yaml": "resources:\r\n- d.yaml\r\nnamespace: shop\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			files["app/d.yaml"] = dep
			_, err := collect.FileSource{Dir: writeFiles(t, files), Build: kbuild.Build}.Collect(context.Background())
			if err != nil {
				t.Errorf("got %v, want a build", err)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
