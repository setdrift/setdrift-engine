// tests that a password ending in a colon is judged a credential, and that a name whose value is the next line's key, like secret: then name:, isnt

package redact

import (
	"strings"
	"testing"
)

// check that a password ending in a colon on its own line is judged a credential, the passwords are fake
func TestColonEndedPassword(t *testing.T) {
	for _, in := range []string{
		"password: Zq8xW2vLr5Tn9Kp3:",
		"a = 1\ndb password: Zq8xW2vLr5Tn9Kp3:\nb = 2",
		"--password=Zq8xW2vLr5Tn9Kp3:",
		"db_password = 'Zq8xW2vLr5Tn9Kp3:'",
	} {
		if CredentialKind(in) == "" {
			t.Errorf("CredentialKind(%q) found nothing", in)
		}
	}
}

// check that a name whose value is the next line's key, opening a block, isnt judged a credential
func TestColonNextLineKey(t *testing.T) {
	for _, in := range []string{
		"enableToken: false\nshopToken:\n  audience: shop",
		"dbPassword:\n  shopVault:\n    path: shop/db",
		"secret:\r\n  name: shop-db",
	} {
		if got := CredentialKind(in); got != "" {
			t.Errorf("CredentialKind(%q) = %q, want nothing", in, got)
		}
	}
}

// check that only a parameter and its type in a signature on one line is read as code, the passwords are fake
func TestTypedParam(t *testing.T) {
	const pw = "Zq8xW2vLr5Tn9Kp3"
	for _, in := range []string{
		"def login(password: SecretStr):",
		"  async def login(user, password: str | None = None) -> None:",
		"export default function login(password: string) {",
		"pub fn login(token: Vec[Option[Token]], retries: u8)",
		"def login(secret: pydantic.SecretStr = \"\", retries=3):",
		"x = 1\ndef login(password: SecretStr)\ny = 2",
		"x = 1\r\ndef login(password: SecretStr)\r\ny = 2",
		"x = 1\rdef login(password: SecretStr)\ry = 2",
		// an earlier default means its not read as a signature, but the ): ending still refuses it
		"def login(self, retries=3, password: SecretStr):",
		// a type's name with a bit width or a standard's number in it, in each language's signature
		"function hash(key: Uint8Array) {",
		"def decode(token: Base64Str):",
		"def sign(key: ed25519.Ed25519PrivateKey, retries=3):",
		"func load(cert: X509Certificate) {",
		"fn read(token: u64, retries: u8) {",
		"def f(user, password: Optional[str]):",
		"    def rotate(self, token: TokenHolder2) -> None:",
		"def login(self, retries=3, password: Base64Str):",
	} {
		if got := CredentialKind(in); got != "" {
			t.Errorf("CredentialKind(%q) = %q, want nothing", in, got)
		}
	}
	for _, in := range []string{
		"def a( password: " + pw,
		"# def run( password: " + pw + ")",
		"command: fn x( password: " + pw + ")",
		"FUNCTION setup( password: " + pw + ")",
		"def a(the password: " + pw + ")",
		"def\nlogin(password: " + pw + ")",
		"def login\n(password: " + pw + ")",
		"def login(\npassword: " + pw + ")",
		"def login(password:\n" + pw + ")",
		// a carriage return alone ends a line too
		"def login(x,\rpassword: " + pw + ")",
		"def login(x, y,\r\npassword: " + pw + ")",
		"def login(password: " + pw + "\r)",
		"func f(password: X\npassword: " + pw,
		// a password where a type would be is no type, whatever ends the parameter or the language
		"function login(password: " + pw + ") {",
		"export async function login(password: " + pw + ", retries: number) {",
		"fn login(password: " + pw + ",",
		"pub fn login(password: " + pw + ") -> Result<()> {",
		"def login(password: " + pw + " = None):",
		"def login(password: " + pw + "):",
		"def login(password: " + pw + "]):",
		"func login(password: " + pw + ") {",
		"def login(password: " + pw + ") -> None:",
		"def login(password: " + pw + " | None):",
		"def login(password: " + pw + "[str]):",
		"def login(password: shop." + pw + "):",
		"password: " + pw + "):",
		// a longer literal form matched by its own pattern takes no match from the config file pattern
		"secret = \nr\"\"${PW}password://):str|None",
		// a default in any language or form is judged as if there were no signature
		"def login(password: str = \"" + pw + "\", retries=3):",
		"def login(password: Annotated[str, Field(min_length=8)] = \"" + pw + "\"):",
		"def login(password: Optional[str] = \"" + pw + "\"):",
		"def login(token: str, password: str = \"" + pw + "\"):",
		"function login(password: string | undefined = '" + pw + "') {",
		"async function login(password: string = `" + pw + "`) {",
		"def login(password = " + pw + ")",
		"def login(password: " + pw + "!)",
		"def login(password: str | Token = \"" + pw + "\")",
		"def login(password: Union[str, None] = \"" + pw + "\"):",
		"def " + strings.Repeat("a", maxSignature) + "(password: " + pw + ")",
		"x\n" + strings.Repeat(" ", maxSignature) + "def f(password: " + pw + ")",
		// matches read as code use up the limit, so the password past it isnt lost
		strings.Repeat("def f(password: SecretStr)\n", 32) + "password: " + pw,
		strings.Repeat("def f(password: SecretStr)\n", 31) + "password: ${PW}\npassword: " + pw,
		strings.Repeat("def f(password: SecretStr)\n", 31) + "password: " + pw,
	} {
		if CredentialKind(in) == "" {
			t.Errorf("CredentialKind(%q) found nothing", in)
		}
	}
	if got := CredentialKind(strings.Repeat("def f(password: SecretStr)\n", 31)); got != "" {
		t.Errorf("31 signatures = %q, want nothing", got)
	}
}

// check that a quoted value given to a typed name is found and replaced, whatever the language or the type, the passwords are fake
func TestTypedDefault(t *testing.T) {
	const pw = "Zq8xW2vLr5Tn9Kp3"
	for _, in := range []string{
		`def login(password: str = "` + pw + `", retries=3):`,
		`def login(user, token: int = '` + pw + `'):`,
		`def login(password: SecretStr = "` + pw + `"):`,
		`def login(password: Optional[str] = "` + pw + `"):`,
		`def login(password: str | None = "` + pw + `"):`,
		`def login(password: Annotated[str, Field(min_length=8)] = "` + pw + `"):`,
		`password: str = "` + pw + `"`,
		`    api_key: "str" = "` + pw + `"`,
		`function login(password: string = "` + pw + `") {`,
		`const password?: string | undefined = '` + pw + `'`,
		"const token: String = `" + pw + "`",
		`let password: &str = "` + pw + `";`,
		`fn login(password: &'a mut str, token: Vec<u8> = "` + pw + `")`,
		`val password: String? = "` + pw + `"`,
		`var password string = "` + pw + `"`,
		`const apiKey string = "` + pw + `"`,
	} {
		if CredentialKind(in) == "" {
			t.Errorf("CredentialKind(%q) found nothing", in)
		}
		if got := scrub("a = 1\n" + in); strings.Contains(got, pw) {
			t.Errorf("scrub(%q) = %q, the password stays", in, got)
		}
	}
	for _, in := range []string{
		`def login(password: str = None):`,
		`def login(password: str = ""):`,
		`password: str = os.getenv("SHOP_PASSWORD")`,
		`password: str = "${SHOP_PASSWORD}"`,
		`var password string = cfg.Password`,
	} {
		if got := CredentialKind(in); got != "" {
			t.Errorf("CredentialKind(%q) = %q, want nothing", in, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
