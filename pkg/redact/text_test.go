// checks that text in any script, encoded, is kept as text, and that random bytes are rarely taken for it

package redact

import (
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"math/rand/v2"
	"testing"
	"unicode/utf16"
)

// greetings are text people put in a ConfigMap or an env var, in the scripts they write in
var greetings = map[string]string{
	"Russian": "Добро пожаловать в службу заказов", "Chinese": "欢迎使用订单服务", "Japanese": "ご注文サービスへようこそ", "Korean": "주문 서비스에 오신 것을 환영합니다",
	"Greek": "Καλώς ήρθατε στην υπηρεσία παραγγελιών", "Hebrew": "ברוכים הבאים לשירות ההזמנות", "Arabic": "مرحبا بكم في خدمة الطلبات", "Hindi": "ऑर्डर सेवा में आपका स्वागत है",
	"Thai": "ยินดีต้อนรับสู่บริการสั่งซื้อ", "Ukrainian": "Ласкаво просимо до служби замовлень!", "Vietnamese": "Chào mừng đến với dịch vụ đặt hàng", "mixed": "Orders: Добро пожаловать 👋",
	"short": "Привет, мир",
}

// textEncodings are the encodings the redactor decodes, a greeting is kept in each
var textEncodings = map[string]func([]byte) string{
	"base64": base64.StdEncoding.EncodeToString, "base64url": base64.RawURLEncoding.EncodeToString, "base32": base32.StdEncoding.EncodeToString, "hex": hex.EncodeToString,
}

// utf16Bytes gives back text in UTF-16, little or big endian
func utf16Bytes(s string, big bool) []byte {
	var b []byte
	// writing each unit in the byte order
	for _, u := range utf16.Encode([]rune(s)) {
		if big {
			b = append(b, byte(u>>8), byte(u))
		} else {
			b = append(b, byte(u), byte(u>>8))
		}
	}
	return b
}

// check that each greeting, in each encoding, in UTF-8 and in UTF-16 when its script isnt CJK, is kept, judged alone and under a field that says nothing
// main kept them, base64 of text decodes to text, the drawn rule took those beyond ASCII for random bytes
func TestEncodedTextKept(t *testing.T) {
	forms := map[string]func(string) []byte{
		"UTF-8":    func(s string) []byte { return []byte(s) },
		"UTF-16LE": func(s string) []byte { return utf16Bytes(s, false) },
		"UTF-16BE": func(s string) []byte { return utf16Bytes(s, true) },
	}
	for script, text := range greetings {
		for form, bytes := range forms {
			if form != "UTF-8" && (script == "Chinese" || script == "Japanese" || script == "Korean" || script == "mixed") {
				continue
			}
			for enc, encode := range textEncodings {
				v := encode(bytes(text))
				if why := judge(v); why != "" {
					t.Errorf("%s text in %s %s is judged %q", script, form, enc, why)
				}
				for _, p := range []string{"data.greeting", "data.banner", "spec.template.spec.containers[web].env[GREETING].value"} {
					if FieldValue(p, v) != any(v) {
						t.Errorf("%s text in %s %s under %s is redacted", script, form, enc, p)
					}
				}
			}
		}
	}
}

// check that random bytes are rarely taken for text, of 200,000 seeded draws of 16 to 32 bytes at most 40 per million read as text in a script beyond ASCII or as UTF-16
// what decodes as mostly ASCII was text on main too, so its not counted
func TestRandomBytesNotText(t *testing.T) {
	const draws = 200000
	r := rand.New(rand.NewPCG(628, 3))
	taken := 0
	for i := range draws {
		b := make([]byte, 16+i%17)
		// drawing each byte
		for j := range b {
			b[j] = byte(r.IntN(256))
		}
		v := base64.StdEncoding.EncodeToString(b)
		if text, _, ok := decodedText(v); ok && !mostlyASCII(text) && readsAsText(text) || utf16Text(v) {
			taken++
		}
	}
	if taken*1000000 > 40*draws {
		t.Errorf("%d of %d random draws read as text", taken, draws)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
