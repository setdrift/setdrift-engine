// tests that every value a config file's code holds that could be a secret is redacted, whatever code is around it, and that the code itself is kept
// the cases are the product of each dimension a value takes, its secret, the code around it, its quotes, the file's assignment and the name

package redact_test

import (
	"fmt"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// codeConf takes one line of a config file and gives back what redact.Values makes of it, between two plain lines
func codeConf(line string) string {
	text := "host: db\n" + line + "\nport: 5432\n"
	v, _ := redact.Values(map[string]any{"app.conf": text})
	got := v.(map[string]any)["app.conf"].(string)
	return strings.TrimSuffix(strings.TrimPrefix(got, "host: db\n"), "\nport: 5432\n")
}

// codeSecrets are made-up values a default can hold, random, a person's and Django's insecure key
var codeSecrets = []string{"Zq8xW2vLr5Tn9Kp3", "Summer2024!x", "django-insecure-8f#k2l9q@z!x7v0m3w5"}

// check that a default a script falls back to is redacted and the code around it kept, for each way code falls back, each quote, assignment, name and spacing
// a default is any value after a call's first argument, or after ||, ??, or or else
func TestCodeDefaults(t *testing.T) {
	// forms are the code around a default, %s is where it goes, %k the lookup's key
	forms := []string{
		`os.environ.get("%k", %s)`,
		`os.environ.get('%k', %s)`,
		`os.getenv("%k", %s)`,
		`settings.get("%k", %s)`,
		`cfg.get("%k", default=%s)`,
		`os.environ.get("%k", os.environ.get("OTHER", %s))`,
		`getenv("%k") or %s`,
		`(os.getenv("%k") or %s)`,
		`process.env.%k || %s`,
		`process.env.%k ?? %s`,
		`process.env["%k"] || %s`,
		`load(cfg) if cfg else %s`,
		`ENV.fetch("%k") { %s }`,
		`get(x) || %s`,
		`env.%k ?? %s`,
		`DEFAULT or %s`,
	}
	// quotes are how the default is written, and the code around it is kept as written
	quotes := []func(string) string{
		func(s string) string { return `"` + s + `"` },
		func(s string) string { return `'` + s + `'` },
	}
	// assignments are the file's line around the value, %n the name, %v the value
	assigns := []string{"%n = %v", "%n: %v", "%n := %v", `"%n": %v,`, "local %n = %v", "const %n = %v;", "%n => %v", "%n=%v  # set it"}
	names := []string{"password", "SECRET_KEY", "api_key", "db_password", "token"}
	// spacings change the spaces around the operators and after commas
	spacings := []func(string) string{
		func(s string) string { return s },
		func(s string) string { return strings.NewReplacer(", ", ",", " || ", "||", " ?? ", "??").Replace(s) },
		func(s string) string { return strings.ReplaceAll(s, " ", "\t") },
	}
	n, failed, kept := 0, 0, 0
	for _, secret := range codeSecrets {
		for _, form := range forms {
			for qi, quote := range quotes {
				for _, assign := range assigns {
					for _, name := range names {
						for si, space := range spacings {
							// a tab before a name in an assignment isnt read as one, and a word operator needs its spaces, so those pairs are skipped
							if si == 2 && (strings.Contains(assign, "local") || strings.Contains(assign, "const") || strings.Contains(form, " or ") || strings.Contains(form, " if ")) {
								continue
							}
							value := strings.NewReplacer("%k", strings.ToUpper(name), "%s", quote(secret)).Replace(form)
							line := space(strings.NewReplacer("%n", name, "%v", value).Replace(assign))
							n++
							got := codeConf(line)
							// the code is kept, the default is the placeholder in its quotes
							want := strings.Replace(line, quote(secret), quote(redact.Placeholder), 1)
							if got != want {
								failed++
								// counting the ones that keep the secret, the rest redact too much
								if strings.Contains(got, secret) {
									kept++
								}
								if failed <= 40 {
									t.Errorf("secret %d, quote %d: %q\n  got  %q\n  want %q", strings.Index(strings.Join(codeSecrets, "|"), secret), qi, line, got, want)
								}
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d cases, %d failed, %d of them keeping the secret", n, failed, kept)
	// unquoted, a default after an operator is a word, judged the same way
	for _, secret := range []string{"Zq8xW2vLr5Tn9Kp3", "Zq8x!W2vLr5"} {
		for _, form := range []string{"get(x) || %s", "get(x)||%s", "process.env.X ?? %s", "env.X %s", "(a, b) %s", "f(x) %s"} {
			line := "password = " + strings.Replace(form, "%s", secret, 1)
			if got, want := codeConf(line), strings.Replace(line, secret, redact.Placeholder, 1); got != want {
				t.Errorf("%q: got %q, want %q", line, got, want)
			}
		}
	}
}

// check that a value written like a call that isnt one is redacted whole, for each shape and each place a file assigns it
// a call is code only when its name is shaped like a name in code and its arguments are names, strings or code, never only digits or symbols
func TestCodeCallShapedValues(t *testing.T) {
	values := []string{
		"Summer(2024)", "Welcome(1)", "Spring2024(!)", "hunter(42)", "Kx7(9)",
		"Zq8x(W2)", "Zq8x(w2)", "zq8X(W2)", "Zq8xy(W2)", "Tr0ub(W2)", "Fn(Zq8xW2)", "Zq8x(W2,K9)", "Zq8x(W2, K9)", "Tr0ub(4dor)", "Pa(ssw0rd)", "x(Q7mP2vL9)", "abc.def(Zq8xW2vLr5)", "ENC(Zq8xW2vLr5Tn9Kp3==)",
		"Zq8x(W2).x", "Zq8x(W2)!", "Zq8x(W2)abc", "get(x)Zq8xW2", "a(b(c(d)))Z9q", "get(x)]Zq8xW2vLr5", "get(x):Zq8xW2vLr5",
		`Zq8x["W2"]`, `Zq8x['W2']`, `os.environ['X']Zq8xW2`, "(Zq8x,W2)", "(Zq8x, W2pL9q)", "(hunter2)", "env.Zq8xW2", "env.Zq8x!9", "process.env.Zq8x", "Hunter2Hunter2??x9", "Zq8x||W2vL",
	}
	// places are how a file assigns it, as a config file, an environment file, a Makefile, a connection string and a flag
	places := []string{"password: %v", "password = %v", "PASSWORD=%v", "DB_PASSWORD := %v", "DB_PASSWORD ?= %v", "Server=db;User Id=sa;Password=%v;", "app --password=%v", "token: %v # comment", "secret_key = %v"}
	n, failed := 0, 0
	for _, v := range values {
		for _, place := range places {
			// a connection string ends a value at a ;, a flag at a space, so values holding either arent in them
			if strings.HasPrefix(place, "Server") && strings.ContainsAny(v, " ;") || strings.HasPrefix(place, "app") && strings.ContainsAny(v, ` "'`) {
				continue
			}
			line := strings.Replace(place, "%v", v, 1)
			n++
			got := codeConf(line)
			// the value is replaced whole, and the line around it is kept, but for a comment after it, which the line's value can take with it, as it always has
			want := strings.Replace(place, "%v", redact.Placeholder, 1)
			if got != want && got != strings.TrimSuffix(want, " # comment") {
				failed++
				t.Errorf("%q: got %q", line, got)
			}
		}
	}
	t.Logf("%d cases, %d failed", n, failed)
}

// check that code reading a value is kept as written, for each call, lookup and field, in each place a file assigns it
// these are names in code, like getenv, base64, SHA256 or Base64, with arguments that are names, like DB or K8S, strings or code
func TestCodeKept(t *testing.T) {
	values := []string{
		"getenv(DB)", "base64(V2)", "Fn(X1)", "Get(V2)", "SHA256(X1)", "MD5(A1)", "Base64(K8S)", "B64(TOKEN2)", "env(DB_PASS)", "Env(DB_PASS1)", "utf8Encode(raw)", "b64decode(raw)",
		`os.environ.get("X")`, `os.getenv("X", "")`, `os.getenv("X", '')`, `config("SECRET_KEY")`, `env.str("DJANGO_SECRET_KEY")`, `viper.GetString("db.password")`, `os.Getenv("TOKEN")`,
		"getpass.getpass()", `base64.b64decode(os.environ["X"])`, `vault.read("secret/db")["password"]`, `data.get("password")["value"]`, `cfg["db"]["password"]`,
		"load(cfg).password", "load(cfg)?.password", "(USER, PASS)", "(USER, PASS) if a else None", `process.env.DB_PASSWORD || ""`, `process.env["DB_PASSWORD"]`, "process.env.DB_PASSWORD",
		"process.env.DB_PASSWORD!", "env.DB_PASSWORD", `sign(payload, key)`, `get_password(user, "x)y")`, `(os.getenv("A") or "")`, `os.getenv("A") or DEFAULT_PASSWORD`, `get(x) || fallback`,
		`os.environ.get("X", os.environ.get("Y"))`, `strings.TrimSpace(os.Getenv("X"))`, `getenv("X") # the real one`, `os.environ.get("X", None)`, `cfg.get("x", default=None)`, `os.environ.get("X", "${DEFAULT}")`,
	}
	places := []string{"password: %v", "password = %v", "DB_PASSWORD := %v", "local token = %v", "  secret_key = %v", `"password": %v,`}
	n, failed := 0, 0
	for _, v := range values {
		for _, place := range places {
			line := strings.Replace(place, "%v", v, 1)
			n++
			if got := codeConf(line); got != line {
				failed++
				t.Errorf("%q: got %q", line, got)
			}
		}
	}
	t.Logf("%d cases, %d failed", n, failed)
}

// check that a connection string's password thats code holding a default has only the default replaced, like a line a script builds a connection string on
func TestCodeConnectionDefault(t *testing.T) {
	for _, c := range []struct{ line, want string }{
		{`Password=getenv("PW","Zq8xW2vLr5")`, fmt.Sprintf(`Password=getenv("PW","%s")`, redact.Placeholder)},
		{`Server=db;Password=Summer(2024);`, fmt.Sprintf(`Server=db;Password=%s;`, redact.Placeholder)},
		{`Server=db;Password=getenv(PW);`, `Server=db;Password=getenv(PW);`},
	} {
		if got := codeConf(c.line); got != c.want {
			t.Errorf("%q: got %q, want %q", c.line, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
