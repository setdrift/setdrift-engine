// tests, over every way a secret name can be given a literal, that the literal is found and replaced, and that only a type-only signature is read as code

package redact

import (
	"strings"
	"testing"
)

// check that for every secret name, type, quote, literal prefix and declaration, the literal given to the name is found and isnt left after scrub, the passwords are fake
func TestLiteralProperty(t *testing.T) {
	names := []string{"password", "passwd", "pwd", "secret", "token", "apikey", "api_key", "api-key", "access_key", "private_key", "db_password", "DB_PASSWORD"}
	types := []string{"", "str", "bytes", "int", "string", "String", "SecretStr", "pydantic.SecretStr", `"str"`, "Optional[str]", "Union[str, None]", `Literal["a"]`, "Annotated[str, Field(min_length=8)]", "dict[str, list[int]]", "str | None", "string | undefined", "String?", "string[]", "&str", "&'static str", "&'a mut str", "Vec<u8>", "Map<string, List<string>>"}
	quotes := []string{`"`, `'`, "`", `"""`, `'''`}
	prefixes := []string{"", "b", "r", "f", "u", "rb", "B"}
	values := []string{"Zq8xW2vLr5Tn9Kp3", "Zq8x):W2vL):", "Zq8x[1]W2vL[2]", "Zq8xW2vLr5Tn9Kp3:", "Zq8x#%!W2vL"}
	forms := []string{"%s", "const %s", "let %s", "var %s", "val %s", "def f(%s):", "def f(a, %s, b=1):", "function f(%s) {", "fn f(%s)", "func f(%s)", "class A:\r\n    %s"}
	n, failed := 0, 0
	// invoking check for one input, a few failures are printed and the rest counted
	check := func(in, value string) {
		n++
		got := scrub("a = 1\n" + in)
		if CredentialKind(in) != "" && !strings.Contains(got, value) {
			return
		}
		failed++
		if failed <= 12 {
			t.Errorf("%q: found %q, scrubbed %q", in, CredentialKind(in), got)
		}
	}
	// given takes a name, a type and a literal and gives back the binding
	given := func(name, typ, lit string) string {
		if typ == "" {
			return name + " = " + lit
		}
		return name + ": " + typ + " = " + lit
	}
	for _, name := range names {
		for _, typ := range types {
			for _, q := range quotes {
				check(given(name, typ, q+values[0]+q), values[0])
			}
		}
	}
	for _, typ := range types {
		for _, p := range prefixes {
			for _, q := range quotes {
				check(given("password", typ, p+q+values[0]+q), values[0])
			}
		}
	}
	for _, v := range values {
		for _, typ := range types {
			for _, f := range forms {
				check(strings.Replace(f, "%s", given("password", typ, `"`+v+`"`), 1), v)
			}
		}
	}
	// Go writes the type with no colon
	for _, name := range []string{"password", "apiKey", "dbToken"} {
		for _, f := range []string{"var %s string", "const %s string", "var %s *string", "var (\n\t%s string"} {
			for _, q := range []string{`"`, "`"} {
				check(strings.Replace(f, "%s", name, 1)+" = "+q+values[0]+q, values[0])
			}
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d literals were missed or left", failed, n)
	}
	t.Logf("%d literals", n)
}

// check that a signature is read as code only when its on one line, opens its line and gives a type and no literal, and that any change to that has the value judged, the passwords are fake
func TestSignatureProperty(t *testing.T) {
	const pw = "Zq8xW2vLr5Tn9Kp3"
	keywords := []string{"def", "function", "fn", "func"}
	modifiers := []string{"", "  ", "async ", "export ", "export default async ", "public static ", "private ", "protected ", "pub "}
	types := []string{"SecretStr", "TokenHolder2", "pydantic.SecretStr", "Optional[str]", "Vec[Option[Token]]", "str | None", "string"}
	ends := []string{")", "):", ") -> None:", ") {", ", retries)", " = None)", " = null)", " = undefined)", ` = "")`, " = '')", ", other: int = 3)"}
	n := 0
	for _, k := range keywords {
		for _, m := range modifiers {
			for _, typ := range types {
				for _, end := range ends {
					for _, eol := range []string{"", "\n", "\r\n", "\r"} {
						in := "x = 1" + eol + m + k + " login(password: " + typ + end + eol
						// checking if theres no line ending, if so the line stands alone
						if eol == "" {
							in = m + k + " login(user, password: " + typ + end
						}
						n++
						if got := CredentialKind(in); got != "" {
							t.Fatalf("%q = %q, want nothing", in, got)
						}
					}
				}
			}
		}
	}
	// the same signature with the value in the types place, changed so its no signature
	base := []string{"def", " ", "login", "(", "password", ": ", pw, ")"}
	var changed []string
	for _, k := range keywords {
		for _, before := range []string{"# ", "// ", "description: call ", "command: ", "x = ", "- ", "please "} {
			changed = append(changed, before+k+" login(password: "+pw+")")
		}
		changed = append(changed, strings.ToUpper(k)+" login(password: "+pw+")", k+" login(password: "+pw, k+" login(the password: "+pw+")", k+"login(password: "+pw+")")
		for _, after := range []string{"!)", " and more)", " = 'x')", " = x)", "", "=)", ";)", ".)"} {
			changed = append(changed, k+" login(password: "+pw+after)
		}
	}
	// a line break of each kind between each two parts
	for i := 1; i < len(base); i++ {
		for _, eol := range []string{"\n", "\r\n", "\r"} {
			changed = append(changed, strings.Join(base[:i], "")+eol+strings.Join(base[i:], ""))
		}
	}
	for _, in := range changed {
		n++
		if CredentialKind(in) == "" {
			t.Errorf("CredentialKind(%q) found nothing", in)
		}
	}
	t.Logf("%d signatures and changes", n)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
