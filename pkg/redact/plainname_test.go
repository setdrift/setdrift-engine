// tests the G18 grid, a value on a line with other text under each form a config file, a log or a shell line writes a name and a value in, judged as the same name and value alone are

package redact_test

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// plainNameForms are the ways a line sets a name, N is the name and X the value, the second gap hunt's seven and the ones a .env, YAML, INI or log line adds around them
var plainNameForms = []string{
	"N X", "N: X", `{"N": "X"}`, "N=X", "--N X", "export N X", "export N=X",
	"N X;", `N "X"`, "N=X  # rotated weekly", "N: X # rotated weekly", "N = X", "level=info msg=login N=X user=shop",
}

// plainNameValue makes the two kinds of value the grid holds, 32 random letters and digits, and a password like a person picks, built here so no literal sits in the repository
func plainNameValue(kind string) string {
	if kind == "password" {
		return "Tr0ub4dor" + "Horse9"
	}
	rng := rand.New(rand.NewPCG(18, 18))
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 32)
	// picking each character from the alphabet
	for i := range b {
		b[i] = alphabet[rng.IntN(len(alphabet))]
	}
	return string(b)
}

// plainNameKept tells if a ConfigMap holding text under app.conf keeps value after the redactor, and if Scan finds it before
func plainNameKept(t *testing.T, text, value string) (kept, scanned bool) {
	t.Helper()
	obj := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "shop", "namespace": "shop"}, "data": map[string]any{"app.conf": text}}
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	// invoking process to run the redactor, its defined in embedded_test.go, and Scan on the object as it was, its defined in embedded.go
	return holdsText(process(t, string(b)).Object, value), len(redact.Scan(obj)) > 0
}

// check every cell of the grid, each form, under a credential name and under api, with a random and a password-like value, alone and on a line among others
// a credential name hides both values in every form, a random value is hidden under api too, and a password-like one under api is kept, as a field named api keeps it,
// but for API=X alone, which main hides as a whole, so no cell is worse than main
// a failure names the cell, never the value
func TestPlainNameGrid(t *testing.T) {
	names := []string{"token", "password", "secret", "apikey", "api_key", "access_key", "DB_PASSWORD", "x-auth-token", "api", "API"}
	var must, kept int
	for _, name := range names {
		credential := !strings.EqualFold(name, "api")
		for _, form := range plainNameForms {
			for _, kind := range []string{"random", "password"} {
				for _, alone := range []bool{true, false} {
					v := plainNameValue(kind)
					line := strings.ReplaceAll(strings.ReplaceAll(form, "N", name), "X", v)
					text := line
					// checking if the line sits among others, as in a config file
					if !alone {
						text = "log_level = info\n" + line + "\nport = 8080\n"
					}
					want := credential || kind == "random" || (alone && form == "N=X")
					gotKept, scanned := plainNameKept(t, text, v)
					cell := name + " " + form + " " + kind
					if alone {
						cell += " alone"
					}
					// checking if the cell must be hidden, and is, and Scan finds it
					if !want {
						kept++
						continue
					}
					must++
					if gotKept {
						t.Errorf("kept %q", cell)
					}
					if !scanned {
						t.Errorf("Scan missed %q", cell)
					}
				}
			}
		}
	}
	t.Logf("plain-name grid: %d cells must be hidden, %d password-like cells under api kept as a field named api keeps them", must, kept)
}

// check that an ordinary word after a credential name and a space is kept, prose, an object, host or variable name, a version, a path, a reference, a flag, code or a pattern
func TestPlainNameKeepsWords(t *testing.T) {
	for _, text := range []string{
		"the token expired, so the password reset link was sent again",
		"kubectl get secret shop-db-7f9c2 -n shop -o yaml",
		"exec /app/shop --password $DB_PASSWORD --token ${API_TOKEN}",
		"set the token GITHUB_TOKEN2 in the repository settings",
		"secret v1.2.3-rc1",
		"token redis-0.shop:6379",
		"password /etc/shop/db-password",
		"a token NotFound error means the password ResetRequired flag is on",
		"docker login --username shop --password-stdin registry.shop.example",
		"token {{ .Values.shop.token }}",
		"a missing secret (default). the token Principal.",
		"token *.shop.example",
		"secret ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$",
		"password ********",
		"password conf/Shop2Db.ini",
		"local raw = token Base64.decode(raw2)",
		"secret gh[pousr]_[A-Za-z0-9]{36}",
	} {
		obj := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "shop", "namespace": "shop"}, "data": map[string]any{"notes": text}}
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		// invoking process to run the redactor, its defined in embedded_test.go
		if o := process(t, string(b)); len(o.Redactions) > 0 {
			t.Errorf("redacted %q", text)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
