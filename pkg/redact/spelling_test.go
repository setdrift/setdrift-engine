// tests that a literal given to a secret name is found however the same binding is spelled, spaced, encoded and wherever it sits, and that a signature with no literal stays code

package redact

import (
	"strings"
	"testing"
)

// check that each way of writing the same binding finds the literal and leaves none of it, the passwords are fake
func TestSpellingProperty(t *testing.T) {
	const pw = "Zq8xW2vLr5Tn9Kp3"
	// names, spelled in each case and joined each way, alone and at the end of a longer name or a member of something
	names := []string{"password", "Password", "PASSWORD", "passWord", "passwd", "PWD", "Secret", "clientSecret", "client_secret", "Token", "authToken", "AUTH-TOKEN", "apiKey", "ApiKey", "API_KEY", "api-key", "accessKey", "Access_Key", "privateKey", "PRIVATE-KEY", "self.password", "this.apiKey"}
	// each way is the whats between the name and the literal, spaced and typed differently, and the same type under its aliases
	ways := []string{"=", " = ", "\t=\t", "  =  ", ": ", ":str=", ": str = ", ":\tstr\t=\t", " : str = ", "?: string = ", ": Optional[str] = ", ": typing.Optional[str] = ", ": Union[str,None] = ", ": Union[ str, None ] = ", ": str|None = ", ": None | str = ", ": STR = "}
	// quotes, plain or escaped as in code held in a JSON string
	quotes := [][2]string{{`"`, `"`}, {`'`, `'`}, {`\"`, `\"`}, {`\'`, `\'`}, {`B"`, `"`}, {`Rb'`, `'`}}
	// the field it sits in, alone, among other lines of each ending, indented or after a comment
	fields := []string{"%s", "a = 1\n%s\nb = 2", "a = 1\r\n%s\r\nb = 2", "    %s", "# %s", "{%s}"}
	n, failed := 0, 0
	for _, name := range names {
		for _, way := range ways {
			for _, q := range quotes {
				for _, f := range fields {
					n++
					in := strings.Replace(f, "%s", name+way+q[0]+pw+q[1], 1)
					if CredentialKind(in) != "" && !strings.Contains(scrub("x = 1\n"+in), pw) {
						continue
					}
					failed++
					if failed <= 10 {
						t.Errorf("%q: found %q, scrubbed %q", in, CredentialKind(in), scrub("x = 1\n"+in))
					}
				}
			}
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d literals were missed or left", failed, n)
	}
	// the literal in a manifest's data, annotation and env var, as Scan reads them
	line := `def login(password: str = "` + pw + `"):`
	for field, obj := range map[string]map[string]any{
		"data":       {"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "shop"}, "data": map[string]any{"login.py": line}},
		"annotation": {"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "shop", "annotations": map[string]any{"acme.io/code": line}}},
		"env":        {"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "shop"}, "spec": map[string]any{"containers": []any{map[string]any{"name": "shop", "env": []any{map[string]any{"name": "CODE", "value": line}}}}}},
	} {
		if len(Scan(obj)) == 0 {
			t.Errorf("Scan missed the literal in %s", field)
		}
	}
	// a signature with no literal is code however its spaced, its default empty, null or missing
	for _, space := range []string{" ", "\t", "  "} {
		for _, sig := range []string{"def login(password:SecretStr)", "def login(password:_SecretStr)", "def login(password:_SecretStr_)", "def_login_(_password_:_SecretStr_)", "def_login(a,password:SecretStr_=_None_,b)", "def_login(password:SecretStr=null)", "def_login(password:SecretStr_=_undefined)", `def_login(password:str="")`, "def_login(password:str='')"} {
			in := strings.Replace(sig, "_", space, -1)
			n++
			if got := CredentialKind(in); got != "" {
				t.Errorf("CredentialKind(%q) = %q, want nothing", in, got)
			}
		}
	}
	t.Logf("%d spellings", n)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
