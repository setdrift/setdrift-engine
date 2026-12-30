// tests that every default a ConfigMap's config falls back to that could be a secret is redacted, in each syntax a default is written in, shell, Spring, Helm, Go and Jinja templates, .env, Python, Node, Java, Kotlin, Ruby, Go and C#
// and that the same syntaxes holding no secret, a reference, an empty default, a setting's name or a message, are kept as written

package redact_test

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// defaultConf takes one line of a config file and gives back what redact.Values makes of it, between two plain lines
func defaultConf(line string) string {
	text := "host: db\n" + line + "\nport: 5432\n"
	v, _ := redact.Values(map[string]any{"app.conf": text})
	got := v.(map[string]any)["app.conf"].(string)
	return strings.TrimSuffix(strings.TrimPrefix(got, "host: db\n"), "\nport: 5432\n")
}

// defaultSyntax is one syntax a default is written in, its forms, %k the variable it reads and %s the default, and the lines a file assigns it in, %n the name and %v the value
// quotes is true when the syntax takes ' as well as ", each form is tried both ways
type defaultSyntax struct {
	name    string
	forms   []string
	assigns []string
	quotes  bool
}

// defaultSecrets are made-up values a default can hold, random, a person's and Django's insecure key
var defaultSecrets = []string{"Zq8xW2vLr5Tn9Kp3", "Summer2024!x", "django-insecure-8f#k2l9q@z!x7v0m3w5"}

// defaultNames are the names a file assigns a password under
var defaultNames = []string{"password", "DB_PASSWORD", "api_key", "SECRET_KEY", "token"}

var (
	shellAssigns = []string{"%n=%v", "export %n=%v", "%n: %v", "%n = %v", "  %n: %v # set it"}
	codeAssigns  = []string{"%n = %v", "%n: %v", `"%n": %v,`, "%n := %v", "const %n = %v;", "%n=%v"}
)

// redactSyntaxes are the syntaxes whose default is a secret
var redactSyntaxes = []defaultSyntax{
	{"shell", []string{`${%k:-%s}`, `${%k-%s}`, `${%k:=%s}`, `${%k=%s}`, `"${%k:-%s}"`, `'${%k:-%s}'`, `${%k:-"%s"}`, `${OTHER:-${%k:-%s}}`, `"${OTHER}${%k:-%s}"`}, shellAssigns, false},
	{"spring", []string{`${%k:%s}`, `"${%k:%s}"`, `${db.password:%s}`, `${spring.datasource.password:%s}`, `${spring.data-source.password:%s}`}, shellAssigns, false},
	{"helm", []string{`{{ .Values.db.password | default "%s" }}`, `{{ default "%s" .Values.db.password }}`, `{{ coalesce .Values.db.password "%s" }}`, `{{ or .Values.db.password "%s" }}`, `"{{ .Values.db.password | default "%s" }}"`, `'{{ .Values.db.password | default "%s" }}'`, `{{ .Values.db.password | default "%s" | quote }}`}, shellAssigns, false},
	{"jinja", []string{`{{ db_password | default('%s') }}`, `{{ db_password | default("%s") }}`, `{{ db_password | d('%s') }}`, `"{{ db_password | default('%s', true) }}"`}, shellAssigns, false},
	{"python", []string{`os.environ.get("%k", "%s")`, `os.environ.setdefault("%k", "%s")`, `os.getenv("%k") or "%s"`, `str("%s")`, `SecretStr("%s")`, `decrypt("%s")`, `["%s"]`, `{"db": "%s"}`, `dict(db="%s")`, `config("%k", default="%s")`}, codeAssigns, true},
	{"node", []string{`process.env.%k || "%s"`, `process.env.%k ?? "%s"`, `process.env["%k"] ?? "%s"`, `String("%s")`, `Buffer.from("%s")`, `{ db: "%s" }`}, codeAssigns, true},
	{"java", []string{`System.getenv().getOrDefault("%k", "%s")`, `Optional.ofNullable(System.getenv("%k")).orElse("%s")`, `System.getProperty("%k", "%s")`, `new String("%s")`, `System.getenv("%k") ?: "%s"`}, codeAssigns, false},
	{"ruby, go, c#", []string{`ENV.fetch("%k", "%s")`, `ENV.fetch("%k") { "%s" }`, `ENV["%k"] || "%s"`, `cmp.Or(os.Getenv("%k"), "%s")`, `Environment.GetEnvironmentVariable("%k") ?? "%s"`}, codeAssigns, false},
}

// standaloneDefaults are lines whose only name is the expansion's own, %s the default
var standaloneDefaults = []string{`: "${DB_PASSWORD:=%s}"`, `: ${DB_PASSWORD:=%s}`, `@Value("${db.password:%s}")`, `exec app --db-pass "${DB_PASSWORD:-%s}"`, `  url: jdbc:postgresql://db/shop?password=${DB_PASSWORD:%s}`}

// check that every default that could be a secret is redacted and the line around it kept, for each syntax, quote, assignment, name and secret
func TestEverySyntaxDefault(t *testing.T) {
	type tally struct{ n, failed, kept int }
	counts := map[string]*tally{}
	total := &tally{}
	check := func(syntax, line, secret string, quote byte) {
		c := counts[syntax]
		if c == nil {
			c = &tally{}
			counts[syntax] = c
		}
		c.n++
		total.n++
		got := defaultConf(line)
		lit := string(quote) + secret + string(quote)
		want := strings.Replace(line, lit, string(quote)+redact.Placeholder+string(quote), 1)
		if quote == 0 {
			want = strings.Replace(line, secret, redact.Placeholder, 1)
		}
		if got != want {
			c.failed++
			total.failed++
			if strings.Contains(got, secret) {
				c.kept++
				total.kept++
			}
			if total.failed <= 40 {
				t.Errorf("%s: %q\n  got  %q\n  want %q", syntax, line, got, want)
			}
		}
	}
	for _, s := range redactSyntaxes {
		for _, form := range s.forms {
			variants := []string{form}
			if s.quotes {
				variants = append(variants, strings.ReplaceAll(form, `"`, `'`))
			}
			for _, f := range variants {
				for _, assign := range s.assigns {
					// a value with spaces or quotes isnt a shell word, so the shell's own assignments take only one without
					if strings.HasPrefix(assign, "export") || assign == "%n=%v" && s.name != "python" && s.name != "node" && s.name != "java" && s.name != "ruby, go, c#" {
						if strings.ContainsAny(f, ` '`) || strings.HasPrefix(f, `"`) && strings.Count(f, `"`) > 2 {
							continue
						}
					}
					for _, name := range defaultNames {
						for _, secret := range defaultSecrets {
							value := strings.NewReplacer("%k", strings.ToUpper(name), "%s", secret).Replace(f)
							line := strings.NewReplacer("%n", name, "%v", value).Replace(assign)
							check(s.name, line, secret, 0)
						}
					}
				}
			}
		}
	}
	for _, form := range standaloneDefaults {
		for _, secret := range defaultSecrets {
			check("standalone", strings.Replace(form, "%s", secret, 1), secret, 0)
		}
	}
	for name, c := range counts {
		t.Logf("%-12s %4d cases, %d failed, %d of them keeping the secret", name, c.n, c.failed, c.kept)
	}
	t.Logf("%-12s %4d cases, %d failed, %d of them keeping the secret", "all", total.n, total.failed, total.kept)
}

// keepSyntaxes are the same syntaxes holding no secret, a reference, an empty default, a setting's name, an encoding, a message or code
var keepSyntaxes = []defaultSyntax{
	{"shell", []string{`${%k}`, `${%k:-}`, `"${%k}"`, `${%k:-changeme}`, `${%k:-${OTHER}}`, `${%k#prefix}`, `"${%k:?%k is required}"`, `$(cat /run/secrets/db)`}, shellAssigns, false},
	{"spring", []string{`${db.password}`, `${db.password:}`, `${db.password:${OTHER}}`, `"${spring.datasource.password}"`}, shellAssigns, false},
	{"helm", []string{`{{ .Values.db.password }}`, `{{ .Values.db.password | quote }}`, `{{ required "db.password is required" .Values.db.password }}`, `{{ index .Values "db_password" }}`, `{{ .Values.db.password | default "" }}`, `{{ include "chart.password" . }}`, `{{ .Values.db.password | b64enc }}`}, shellAssigns, false},
	{"jinja", []string{`{{ db_password }}`, `{{ db_password | default(omit) }}`, `{{ vault_db_password | default('') }}`}, shellAssigns, false},
	{"python", []string{`os.environ.get("%k")`, `os.environ.get("%k", "")`, `os.environ.get("%k", None)`, `os.environ["%k"]`, `request.headers.get("Authorization", "").split(" ")[1]`, `cfg.get("db", "password", fallback="")`, `getenv("ALGO", "pbkdf2_sha256")`, `getenv("HASHER", "argon2")`, `os.environ.get("HASHER", "bcrypt")`, `str(os.environ["%k"])`, `input("Enter password: ")`, `getpass.getpass("Password: ")`, `vault.read("secret/db")["password"]`, `base64.b64decode(os.environ["%k"]).decode("utf-8")`, `hashlib.new("sha256")`, `os.environ.get("%k", "changeme")`}, codeAssigns, true},
	{"node", []string{`process.env.%k`, `process.env.%k || ""`, `process.env["%k"]`, `String(process.env.%k)`, `Buffer.from(process.env.%k, "base64").toString("utf8")`, `crypto.createHash("sha256")`, `req.headers["authorization"].split(" ")[1]`}, codeAssigns, true},
	{"java", []string{`System.getenv("%k")`, `System.getenv().getOrDefault("%k", "")`, `Optional.ofNullable(System.getenv("%k")).orElseThrow()`, `System.getProperty("db.password")`, `Optional.ofNullable(System.getenv("%k")).orElse(null)`, `System.getenv("%k") ?: ""`}, codeAssigns, false},
	{"ruby, go, c#", []string{`ENV.fetch("%k")`, `ENV["%k"]`, `os.Getenv("%k")`, `strings.TrimSpace(os.Getenv("%k"))`, `Environment.GetEnvironmentVariable("%k")`, `ENV.fetch("%k", nil)`, `fmt.Sprintf("%s.%s.%s", head, body, sig)`, `String.format("%s:%s", user, pass)`}, codeAssigns, false},
}

// check that each syntax holding no secret is kept as written, for each quote, assignment and name
func TestEverySyntaxKept(t *testing.T) {
	counts := map[string][2]int{}
	n, failed := 0, 0
	for _, s := range keepSyntaxes {
		for _, form := range s.forms {
			variants := []string{form}
			if s.quotes {
				variants = append(variants, strings.ReplaceAll(form, `"`, `'`))
			}
			for _, f := range variants {
				for _, assign := range s.assigns {
					if strings.HasPrefix(assign, "export") || assign == "%n=%v" && s.name != "python" && s.name != "node" && s.name != "java" && s.name != "ruby, go, c#" {
						if strings.ContainsAny(f, ` '`) || strings.HasPrefix(f, `"`) && strings.Count(f, `"`) > 2 {
							continue
						}
					}
					for _, name := range defaultNames {
						line := strings.NewReplacer("%n", name, "%v", strings.ReplaceAll(f, "%k", strings.ToUpper(name))).Replace(assign)
						c := counts[s.name]
						c[0]++
						n++
						if got := defaultConf(line); got != line {
							c[1]++
							failed++
							if failed <= 40 {
								t.Errorf("%s: %q: got %q", s.name, line, got)
							}
						}
						counts[s.name] = c
					}
				}
			}
		}
	}
	for name, c := range counts {
		t.Logf("%-12s %4d cases, %d failed", name, c[0], c[1])
	}
	t.Logf("%-12s %4d cases, %d failed", "all", n, failed)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
