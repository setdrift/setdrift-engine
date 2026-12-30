// tests that a value is found however its written, its spelling of the file, its quoting, spacing, encoding and place
// and that a file holding it any of those ways is never called clean, read whole or not

package main

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// writings are one meaning, a ConfigMap whose password key holds a value, written each way, by file name
func writings() map[string][2]string {
	head := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop}\n"
	plain := head + "data:\n  password: Hunter2Hunter2\n"
	object := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"password":"Hunter2Hunter2"}}`
	w := map[string][2]string{}
	add := func(name, file, body string) { w[name] = [2]string{file, body} }
	for name, line := range map[string]string{
		"plain": "password: Hunter2Hunter2", "single quoted": "password: 'Hunter2Hunter2'", "double quoted": `password: "Hunter2Hunter2"`,
		"escaped value": `password: "\x48unter2Hunter2"`, "escaped key": `"pass\x77ord": Hunter2Hunter2`, "quoted key": `"password": Hunter2Hunter2`,
		"literal block": "password: |\n    Hunter2Hunter2", "folded block": "password: >-\n    Hunter2Hunter2", "next line": "password:\n    Hunter2Hunter2",
		"space before colon": "password : Hunter2Hunter2", "tab after colon": "password:\tHunter2Hunter2", "tagged": "password: !!str Hunter2Hunter2",
		"complex key": "? password\n  : Hunter2Hunter2", "anchored": "a: &v Hunter2Hunter2\n  password: *v", "merged": "<<: &m {password: Hunter2Hunter2}",
		"trailing comment": "password: Hunter2Hunter2 # acme", "upper key": "PASSWORD: Hunter2Hunter2", "snake key": "db_password: Hunter2Hunter2",
		"camel key": "dbPassword: Hunter2Hunter2", "kebab key": "db-password: Hunter2Hunter2",
	} {
		add(name, "cm.yaml", head+"data:\n  "+line+"\n")
	}
	add("flow mapping", "cm.yaml", head+"data: {password: Hunter2Hunter2}\n")
	add("flow over lines", "cm.yaml", head+"data: {\n  password:\n  Hunter2Hunter2\n}\n")
	add("CRLF", "cm.yaml", strings.ReplaceAll(plain, "\n", "\r\n"))
	add("CR", "cm.yaml", strings.ReplaceAll(plain, "\n", "\r"))
	add("byte order mark", "cm.yaml", "\xef\xbb\xbf"+plain)
	add("UTF-16 LE", "cm.yaml", utf16Text(plain, true))
	add("UTF-16 BE", "cm.yaml", utf16Text(plain, false))
	add("upper extension", "CM.YAML", plain)
	add("yml", "cm.yml", plain)
	add("redacted copy", "cm.yaml.redacted", plain)
	add("second document", "cm.yaml", "a: acme\n---\n"+plain)
	add("list item", "cm.yaml", "apiVersion: v1\nkind: List\nitems:\n- "+strings.ReplaceAll(strings.TrimSuffix(plain, "\n"), "\n", "\n  ")+"\n")
	add("minified JSON", "cm.json", object)
	add("indented JSON", "cm.json", strings.NewReplacer("{", "{\n", ",", ",\n", "}", "\n}").Replace(object))
	add("escaped JSON key", "cm.json", strings.Replace(object, "password", `pass\u0077ord`, 1))
	add("escaped JSON value", "cm.json", strings.Replace(object, "Hunter2H", `\u0048unter2H`, 1))
	add("readable snapshot manifest", "snapshot.json", `{"resources":[{"manifest":`+object+`}]}`)
	add("readable snapshot manifestJson", "snapshot.json", `{"resources":[{"manifestJson":"`+strings.ReplaceAll(object, `"`, `\"`)+`"}]}`)
	return w
}

// empties are the ways of holding no value, each is clean when read whole
var empties = map[string]string{"empty": `password: ""`, "null": "password: null", "tilde": "password: ~", "no value": "password:", "missing": "note: acme"}

// check that each writing is listed when read whole, that the same held empty is clean, and that neither is called clean once past a bound
func TestSnapshotScanWritings(t *testing.T) {
	skipUnderRace(t)
	all := writings()
	for name, line := range empties {
		all["no value, "+name] = [2]string{"cm.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop}\ndata:\n  " + line + "\n"}
	}
	oldDoc, oldText := docCap, textCap
	t.Cleanup(func() { docCap, textCap = oldDoc, oldText })
	for _, bound := range []string{"none", "document", "text"} {
		docCap, textCap = oldDoc, oldText
		switch bound {
		case "document":
			docCap = 8
		case "text":
			textCap = 8
		}
		var missed []string
		for name, f := range all {
			empty := strings.HasPrefix(name, "no value")
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{f[0]: f[1]})
			stdout, stderr, err := runCmd(t, "snapshot", "scan", "--strict", dir)
			clean := strings.Contains(stderr, "no value looks like a credential")
			if strings.Contains(stdout+stderr, "Hunter2") {
				t.Errorf("%s, past %s: a value was printed", name, bound)
			}
			switch {
			case bound == "none" && !empty && stdout == "":
				t.Errorf("%s: not listed: %q %v", name, stderr, err)
			case bound == "none" && empty && (!clean || err != nil):
				t.Errorf("%s: not clean: %q %q %v", name, stdout, stderr, err)
			case bound != "none" && (clean || err == nil):
				t.Errorf("%s, past %s: clean %v, err %v: %q", name, bound, clean, err, stderr)
			case bound != "none" && !empty && stdout == "":
				missed = append(missed, name)
			}
		}
		// reading lines can miss a value split over them, so these are named as not parsed and logged, not failed
		if bound != "none" {
			t.Logf("past the %s bound, %d writings, found in no line: %q", bound, len(all), missed)
		}
	}
}

// check that a key spelled each way gives the same answer in every kind of file, read whole
func TestSnapshotScanSameAnswerEachKind(t *testing.T) {
	skipUnderRace(t)
	for _, key := range []string{"password", "PASSWORD", "passwd", "pwd", "DB_PASS", "apiKey", "api_key", "API-KEY", "token", "clientSecret", "note"} {
		for _, value := range []string{`"Hunter2Hunter2"`, `"12345678"`, `12345678`, `true`, `""`, `null`} {
			object := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"` + key + `":` + value + `}}`
			s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{ManifestJson: object}}}
			answers := map[bool][]string{}
			for file, body := range map[string]string{
				"cm.json": object, "cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop}\ndata:\n  " + key + ": " + value + "\n",
				"s.pb": pbFile(t, s, false), "s.pb.zst": pbFile(t, s, true),
				"snapshot.json": `{"schemaVersion":"` + snapshot.SchemaVersion + `","resources":[{"manifest":` + object + `}]}`,
			} {
				dir := t.TempDir()
				writeFiles(t, dir, map[string]string{file: body})
				stdout, _, _ := runCmd(t, "snapshot", "scan", dir)
				answers[stdout != ""] = append(answers[stdout != ""], file)
			}
			if len(answers) > 1 {
				t.Errorf("%s: %s: listed in %q, not in %q", key, value, answers[true], answers[false])
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
