// judges a config file held in a value, an ini, properties, toml or env file, nginx, or YAML or JSON, normalized first, then a line and a word at a time, by the rules a top-level value is judged by
// a secret under a neutral key, like greeting = <token> in a settings.ini, is a value like any other, so its judged as a ConfigMap's own greeting would be
// it fails closed, every layer of escapes is undone, every line ending splits, JSON in a string is parsed, and base64 of text is decoded and judged as a file of its own
// a value with anything secret in it, or a JSON value that doesnt parse, is hidden whole, never spliced, and the RESTORE.md step names the key whose value to supply

package redact

import (
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	yaml "go.yaml.in/yaml/v3"
	"golang.org/x/text/unicode/norm"
)

const (
	// maxPayloadDepth is how many times decoded or parsed text is decoded or parsed again, so base64 of JSON of base64 is still read, and a value cant make it recurse without end
	maxPayloadDepth = 6
	// maxPayloadUnescapes is the most layers of escapes undone, a value with a layer left after them is hidden whole, failing closed
	maxPayloadUnescapes = 8
	// maxPayloadDecodes is the most words decoded in one value, a value with more is hidden whole, failing closed
	maxPayloadDecodes = 256
	// minRunPiece is the narrowest piece rejoined starts a run with, narrower ones are words
	minRunPiece = 4
	// maxWrappedBinary is the most bytes of a decoded word thats binary once its padding or UTF-16 is taken out, and so is hidden, a larger one is a file
	maxWrappedBinary = 4096
	// cappedWhy is why a value past a cap is hidden, what the rest held cant be told
	cappedWhy = "a value escaped or encoded past what is undone"
	// unparsedWhy is why a JSON value that doesnt parse is hidden, what it holds cant be read so it fails closed
	unparsedWhy = "a structured value that doesnt parse"
)

// UnparsedWhy is why a JSON value that doesnt parse is hidden, so a reader of a window of a long line, which never parses as it starts and ends mid-value, can leave it out
const UnparsedWhy = unparsedWhy

var (
	// innerAssign matches a line of a config file that sets a key, key = x, key: x, "key": "x", export KEY=x, its groups are what comes before the key, the key, the separator and the value, and what ends the line
	innerAssign = regexp.MustCompile(`^(\s*(?:export\s+|-\s+)?["']?)([A-Za-z0-9_][A-Za-z0-9_.\-/]*)(["']?\s*[:=]\s*)(.*?)(\s*,?\s*)$`)
	// pemBlock matches a whole PEM block, its groups are the types its BEGIN and END lines name
	pemBlock = regexp.MustCompile(`-----BEGIN ([A-Z0-9 ]+)-----[\s\S]*?-----END ([A-Z0-9 ]+)-----`)
	// sshKey matches an SSH public key as known_hosts and authorized_keys write one, its type then its base64, the groups are the type and the base64
	sshKey = regexp.MustCompile(`\b(ssh-rsa|ssh-dss|ssh-ed25519|ecdsa-sha2-nistp(?:256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com)[ \t]+([A-Za-z0-9+/]+={0,2})`)
	// sectionLine matches an ini or toml section's header, like [server], which starts a file that isnt JSON
	sectionLine = regexp.MustCompile(`^\[\[?[^\[\]\n\r]*\]\]?[ \t]*(?:[\r\n]|$)`)
)

// publicPEM are the PEM blocks that hold nothing secret, a certificate, a request for one, a revocation list and a public key, kept only when the block parses as one (publicBlock)
var publicPEM = map[string]bool{"CERTIFICATE": true, "TRUSTED CERTIFICATE": true, "CERTIFICATE REQUEST": true, "NEW CERTIFICATE REQUEST": true, "X509 CRL": true, "PUBLIC KEY": true, "RSA PUBLIC KEY": true}

// holdsPayload tells if a value could be a config file, long enough to hide a secret word and of more than one line by any line ending, escaped or not,
// or of one line with a file's shape, a single word, which could be encoded, JSON or a quoted string, a ; or a { as nginx writes, or a key set with = or : as .env writes
// a line of words with none of those, like prose or a CEL expression such as variables.x == true, is judged as a value is, not word by word
func holdsPayload(s string) bool {
	if len(s) < minPayloadWord {
		return false
	}
	t := strings.TrimSpace(s)
	if strings.ContainsAny(t, "\n\r;{`\\") || !strings.ContainsAny(t, " \t") || t[0] == '[' || t[0] == '"' {
		return true
	}
	// invoking setsKey to check for a key set on the line, its defined below
	return setsKey(t)
}

// setsKey tells if a line sets a key, a name then = or : that isnt part of ==, !=, <=, >= or :=, like GREETING=x or greeting: x
func setsKey(s string) bool {
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c != '=' && c != ':' {
			continue
		}
		// checking if its a comparison, another operator or a URL's scheme, if so it sets nothing
		if i+1 < len(s) && (s[i+1] == '=' || c == ':' && s[i+1] == '/') || strings.IndexByte("=!<>:", s[i-1]) >= 0 {
			continue
		}
		// checking if a name ends right before it, a letter, a digit, _, a quote or a space after one
		j := i - 1
		for j >= 0 && (s[j] == ' ' || s[j] == '\t' || s[j] == '"' || s[j] == '\'') {
			j--
		}
		if j >= 0 && (alnum(s[j]) || s[j] == '_') {
			return true
		}
	}
	return false
}

// keyPayload tells if a name or key could be a config file, more than one line, or JSON or a YAML flow on one
func keyPayload(s string) bool {
	t := strings.TrimSpace(s)
	return strings.ContainsAny(t, "\n\r") || strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")
}

// payloadSecrets takes a value that could hold a config file and gives it back as Placeholder when anything in it is a secret, and why, or as it is and empty when nothing is
// the value is hidden whole, never spliced, so a secret split over lines, escaped or encoded cant leave a piece behind
func payloadSecrets(s string) (out, why string) { return payloadSecretsAs(s, true) }

// payloadSecretsAfterRest is payloadSecrets of a value judgeRestOf judged already, so the value as one word isnt judged by innerWhy again, only decoded
func payloadSecretsAfterRest(s string) string {
	j := payloadJudge{value: true, rest: s}
	return j.judge(s, 0, false)
}

// payloadSecretsAs is payloadSecrets of a value, or of a name or key when value is false, which isnt hidden for not parsing as JSON
func payloadSecretsAs(s string, value bool) (out, why string) {
	j := payloadJudge{value: value}
	// invoking judge for the value and each form it normalizes to, its defined below
	if why := j.judge(s, 0, false); why != "" {
		return Placeholder, why
	}
	return s, ""
}

// payloadJudge judges one value, counting the words it decodes
type payloadJudge struct {
	decodes int
	value   bool
	// rest is the whole value when judgeRestOf judged it already, a word that is all of it is only decoded
	rest string
	// unescaped is how many forms with escapes undone the text being judged is inside, such text isnt hidden for not parsing
	unescaped int
	// names caches mayNameSecret for a JSON key
	names map[string]bool
}

// judge takes text, how deep in decoding it is, and whether its a normalized form, and tells why its a secret, or empty when it isnt one
// a normalized form, decoded, unescaped or parsed, is judged by the credential patterns and the assignment check too, the value as written was judged by them before this
func (j *payloadJudge) judge(s string, depth int, normalized bool) string {
	// invoking cutPublicPEM and cutPublicSSH to leave out each certificate and public key that parses as one, theyre defined below
	// and withoutExamples for the vendors' documented example keys, which grant nothing, its defined in examples.go
	s = cutPublicSSH(cutPublicPEM(s))
	s, _ = withoutExamples(s, s)
	if normalized {
		// invoking matchValue and assignedSecret, theyre defined in patterns.go and assign.go
		if why := matchValue(s); why != "" {
			return why
		}
		if assignedSecret(s) {
			return "a secret-like setting"
		}
	}
	// checking if its JSON that parses, if so its keys and strings are what it holds, each judged as it reads once parsed, invoking judgeJSON, its defined below
	if t := strings.TrimSpace(s); t != "" && (t[0] == '{' || t[0] == '[') && len(t) <= maxJSON && json.Valid(stringBytes(t)) {
		return j.judgeValidJSON(t, depth)
	}
	// checking if its JSON with comments, like a tsconfig or VS Code settings, if so the JSON without them is judged as JSON and the comments as text, invoking cutJSONComments, its defined below
	if t := strings.TrimSpace(s); t != "" && (t[0] == '{' || t[0] == '[') && len(t) <= maxJSON && strings.Contains(t, "/") {
		if code, notes, ok := cutJSONComments(t); ok && json.Valid(stringBytes(code)) {
			if why := j.judgeLines(notes, depth); why != "" {
				return why
			}
			return j.judgeJSON(code, depth)
		}
	}
	// invoking judgeLines to judge each line and word, its defined below
	if why := j.judgeLines(s, depth); why != "" {
		return why
	}
	// invoking joinsWhy for a token cut into pieces, by lines, spaces, tabs, commas, a list or words between them, joined back, its defined below
	if why := j.joinsWhy(s, depth); why != "" {
		return why
	}
	// checking if it holds an escape or a rune that takes no place, if so its judged again with every layer undone, invoking normalized, its defined below
	if strings.ContainsAny(s, `\%&`) || !asciiOnly(s) {
		u, ok := normalForm(s)
		if !ok {
			return cappedWhy
		}
		if u != s {
			if depth >= maxPayloadDepth {
				return cappedWhy
			}
			// the form with escapes undone is judged, but not held to parse, undoing the escapes in a JSON string breaks the JSON around it
			j.unescaped++
			why := j.judge(u, depth+1, true)
			j.unescaped--
			if why != "" {
				return why
			}
		}
	}
	if depth >= maxPayloadDepth {
		return ""
	}
	// invoking judgeJSON for JSON in the text, or the text as a JSON string, its defined below
	return j.judgeJSON(s, depth)
}

// cutJSONComments takes JSON with // and /* */ comments and gives it back without them, with the comments' text apart, and false if it holds none or one is never closed
func cutJSONComments(t string) (code, notes string, ok bool) {
	var c, n strings.Builder
	inString := false
	for i := 0; i < len(t); i++ {
		b := t[i]
		switch {
		case inString:
			c.WriteByte(b)
			if b == '\\' && i+1 < len(t) {
				i++
				c.WriteByte(t[i])
			} else if b == '"' {
				inString = false
			}
		case b == '"':
			inString = true
			c.WriteByte(b)
		case b == '/' && i+1 < len(t) && t[i+1] == '/':
			end := strings.IndexAny(t[i:], "\n\r")
			if end < 0 {
				end = len(t) - i
			}
			n.WriteString(t[i+2 : i+end])
			n.WriteByte('\n')
			i += end - 1
			ok = true
		case b == '/' && i+1 < len(t) && t[i+1] == '*':
			end := strings.Index(t[i+2:], "*/")
			if end < 0 {
				return "", "", false
			}
			n.WriteString(t[i+2 : i+2+end])
			n.WriteByte('\n')
			c.WriteByte(' ')
			i += end + 3
			ok = true
		default:
			c.WriteByte(b)
		}
	}
	return c.String(), n.String(), ok
}

// judgeJSON takes text and judges what it holds as JSON, each string in it a file of its own, each key by itself and as the name of its value, and fails closed on JSON that doesnt parse
func (j *payloadJudge) judgeJSON(s string, depth int) string {
	t := strings.TrimSpace(s)
	if t == "" || len(t) > maxJSON {
		return ""
	}
	switch t[0] {
	case '"':
		// a JSON string, like a value escaped for JSON, judged as it reads once unquoted
		var v string
		if json.Unmarshal([]byte(t), &v) == nil && v != s {
			return j.judge(v, depth+1, true)
		}
		return ""
	case '{', '[':
	default:
		return ""
	}
	if !json.Valid(stringBytes(t)) {
		// invoking structured to check if it was written as JSON or a YAML flow, if so and it parses as neither, its hidden whole, its defined below
		if j.value && j.unescaped == 0 && structured(t) {
			var y any
			if yaml.Unmarshal([]byte(t), &y) != nil {
				return unparsedWhy
			}
		}
		return ""
	}
	// invoking judgeValidJSON, its defined below
	return j.judgeValidJSON(t, depth)
}

// judgeValidJSON is judgeJSON of trimmed text that is valid JSON
func (j *payloadJudge) judgeValidJSON(t string, depth int) string {
	seen := map[string]bool{}
	// the values in the order written, a token cut across keys or list items, numbers among them, joined back below
	var r rejoiner
	var b pieces
	why := ""
	// invoking jsonItems to read its keys and values in one pass, its defined below
	jsonItems(t, func(it jsonItem) bool {
		if !it.key && !it.pair {
			r.add(it.text)
			// a number, true, false or null is a filler between the pieces of a token, it holds no letter a piece needs
			if it.str {
				b.add(it.text, 0)
			} else {
				b.endShorts()
				b.gap++
			}
		}
		switch {
		case it.pair:
			// a name and value pair, like an env var written as JSON, judged by its name, invoking namedSecret, its defined in names.go
			if namedSecret(it.name, it.text) {
				// invoking jsonKeyWhy, its defined in decode.go
				why = jsonKeyWhy(it.name)
			}
		case it.key:
			// checking if the key looks like a secret itself, invoking innerWhy, its defined below
			if len(it.text) >= minPayloadWord {
				why = innerWhy(it.text)
			}
		case !it.str:
		default:
			// checking if its key is secret-like, as a ConfigMap's own key is judged, invoking mayNameSecret and namedSecret, theyre defined below and in names.go
			if it.name != "" && j.mayNameSecret(it.name) && namedSecret(it.name, it.text) {
				why = jsonKeyWhy(it.name)
				break
			}
			// a string written with no escape but \", which reads as the text around it does, was matched with the text already, so only its lines and words are judged
			// one with any other escape, like \u or \n, is judged by the patterns too, as it reads
			// a string judged already in this value, as a dashboard repeats its queries, isnt judged again
			if len(it.text) >= minPayloadWord && !seen[it.text] {
				seen[it.text] = true
				why = j.judge(it.text, depth+1, it.escaped)
			}
		}
		return why == ""
	})
	if why != "" {
		return why
	}
	// invoking joinsOfWhy for the joins of the values, its defined below
	return j.joinsOfWhy(&r, &b, depth)
}

// mayNameSecret tells if a JSON key could make its value a secret, secret-like or SipHash's, cached for the keys a value repeats
func (j *payloadJudge) mayNameSecret(name string) bool {
	if v, ok := j.names[name]; ok {
		return v
	}
	if j.names == nil {
		j.names = map[string]bool{}
	}
	// invoking secretName, its defined in names.go, and sip for sipHashKey's names
	v := secretName(name) || strings.Contains(strings.ToLower(name), "sip")
	j.names[name] = v
	return v
}

// a pair item is an object's "name" and "value" strings, given when the object ends, its name in name and its value in text
// jsonItem is a key, a string or another scalar of JSON text, its text unquoted, name the key it is under, the list's key for an item of a list, and escaped if it was written with an escape other than \"
type jsonItem struct {
	text, name              string
	key, str, escaped, pair bool
}

// jsonItems reads valid JSON text in one pass, giving its keys and scalars in the order written to each, until each says to stop
func jsonItems(t string, each func(jsonItem) bool) {
	// names holds each open object's or list's key, the key a list's items are under, and objects whether each is an object
	names := []string{""}
	objects := []bool{false}
	// pairs holds each open object's "name" and "value" strings, when it has them
	pairs := [][2]string{{}}
	last := ""
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch c {
		case '{', '[':
			names = append(names, last)
			objects = append(objects, c == '{')
			pairs = append(pairs, [2]string{})
		case '}', ']':
			if len(names) > 1 {
				if p := pairs[len(pairs)-1]; c == '}' && p[0] != "" && p[1] != "" && !each(jsonItem{name: p[0], text: p[1], pair: true}) {
					return
				}
				names, objects, pairs = names[:len(names)-1], objects[:len(objects)-1], pairs[:len(pairs)-1]
			}
		case '"':
			k := i + 1
			// backslash says if it holds an escape, escaped if one other than \", which leaves the text as the JSON reads around the quote
			backslash, escaped := false, false
			for k < len(t) && t[k] != '"' {
				if t[k] == '\\' {
					backslash = true
					escaped = escaped || k+1 < len(t) && t[k+1] != '"'
					k++
				}
				k++
			}
			raw := t[i+1 : min(k, len(t))]
			text := raw
			if backslash {
				// invoking unquoteJSON, its defined below
				text = unquoteJSON(raw)
			}
			i = k
			// a key is a string in an object followed by a colon
			n := i + 1
			for n < len(t) && (t[n] == ' ' || t[n] == '\t' || t[n] == '\n' || t[n] == '\r') {
				n++
			}
			if n < len(t) && t[n] == ':' && objects[len(objects)-1] {
				if !each(jsonItem{text: text, key: true, escaped: escaped}) {
					return
				}
				last = text
				continue
			}
			name := last
			if !objects[len(objects)-1] {
				name = names[len(names)-1]
			} else if last == "name" {
				pairs[len(pairs)-1][0] = text
			} else if last == "value" {
				pairs[len(pairs)-1][1] = text
			}
			if !each(jsonItem{text: text, name: name, str: true, escaped: escaped}) {
				return
			}
		default:
			// a number, true, false or null
			if c == '-' || c >= '0' && c <= '9' || c == 't' || c == 'f' || c == 'n' {
				k := i
				for k < len(t) && strings.IndexByte(",]} \t\r\n", t[k]) < 0 {
					k++
				}
				if !each(jsonItem{text: t[i:k]}) {
					return
				}
				i = k - 1
			}
		}
	}
}

// unquoteJSON undoes the escapes of a JSON string's text, \" \\ \/ \b \f \n \r \t and \uXXXX, a surrogate pair as one rune
func unquoteJSON(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c != '\\' || i+1 >= len(raw) {
			b.WriteByte(c)
			continue
		}
		i++
		switch raw[i] {
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'u':
			r, n := jsonRune(raw[i+1:])
			if n == 0 {
				b.WriteString(`\u`)
				continue
			}
			i += n
			// a high surrogate then a \u low surrogate is one rune
			if utf16.IsSurrogate(r) && strings.HasPrefix(raw[i+1:], `\u`) {
				if r2, n2 := jsonRune(raw[i+3:]); n2 > 0 {
					if d := utf16.DecodeRune(r, r2); d != unicode.ReplacementChar {
						r, i = d, i+2+n2
					}
				}
			}
			b.WriteRune(r)
		default:
			b.WriteByte(raw[i])
		}
	}
	return b.String()
}

// jsonRune reads the 4 hex digits of a \u escape, giving the rune and 4, or 0 when they arent there
func jsonRune(s string) (rune, int) {
	if len(s) < 4 {
		return 0, 0
	}
	var r rune
	for _, c := range []byte(s[:4]) {
		switch {
		case '0' <= c && c <= '9':
			r = r<<4 | rune(c-'0')
		case 'a' <= c && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case 'A' <= c && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			return 0, 0
		}
	}
	return r, 4
}

// structured tells if trimmed text was written as JSON or a YAML flow, it starts with { or [, but not a template's {{ or an ini or toml section's [name]
func structured(t string) bool {
	if strings.HasPrefix(t, "{{") || strings.HasPrefix(t, "{%") {
		return false
	}
	if t[0] == '{' {
		return true
	}
	// a list as JSON writes one starts with a value, an object, a list, a string, a number, true, false or null, not a section's name or a pattern like Kyverno's [*/*,kyverno,*]
	u := strings.TrimLeft(t[1:], " \t\r\n")
	return t[0] == '[' && !sectionLine.MatchString(t) && (u == "" || strings.IndexByte(`{["-0123456789tfn]`, u[0]) >= 0)
}

// judgeLines takes text and judges it a line at a time, split at every line ending, \n, \r\n and \r, each line that sets a key by its value, and every word of each by itself
func (j *payloadJudge) judgeLines(s string, depth int) string {
	for _, line := range splitLines(s) {
		// checking if it sets a key, if so its value is judged whole as a value, a secret-like key's was judged with the rest of the file already (assignedSecret in assign.go)
		// invoking spacedAssign, which skips the lines whose value is one word the words below judge, its defined below
		if m := spacedAssign(line); m != nil {
			v := m[4]
			// checking if the value is quoted, if so its judged without the quotes
			if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
				v = v[1 : len(v)-1]
			}
			if v != "" && v != Placeholder && strings.ContainsAny(v, " \t") && !strings.ContainsAny(v[:1], "{[|>&*!#") {
				if w := innerWhy(v); w != "" {
					return w
				}
			}
		}
		// invoking judgeWords to judge each word of the line as a value with no name, its defined below
		if why := j.judgeWords(line, depth); why != "" {
			return why
		}
	}
	return ""
}

// splitLines splits text at every line ending, \n, \r\n and \r
func splitLines(s string) []string {
	if !strings.ContainsRune(s, '\r') {
		return strings.Split(s, "\n")
	}
	return strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' })
}

// minPayloadWord is the shortest word judgeWords judges, no random token or encoded credential is shorter
const minPayloadWord = 16

// payloadByte tells if a byte is part of a word judgeWords judges, a letter, a digit, or one of _ + / = . ~ : -, the characters a token, base64, a JWT, a URL or a key=value holds, as tokenShape reads a token
// every other byte ends a word, a space, a backslash, a quote, a bracket, a ; a , a | a $ and a backtick among them
func payloadByte(c byte) bool {
	return c < 0x80 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_+/=.~:-", c) >= 0)
}

// judgeWords takes a line and judges each word of minPayloadWord or more, by itself and, when it decodes to text, the text as a file of its own
func (j *payloadJudge) judgeWords(line string, depth int) string {
	for i := 0; i < len(line); {
		if !payloadByte(line[i]) {
			i++
			continue
		}
		k := i
		for k < len(line) && payloadByte(line[k]) {
			k++
		}
		w := line[i:k]
		i = k
		// invoking goose, the cheap check first, its defined in candidate.go
		if !goose(w) || strings.Contains(w, Placeholder) {
			continue
		}
		// invoking judgeWord, its defined below
		if why := j.judgeWord(w, depth); why != "" {
			return why
		}
	}
	return ""
}

// judgeWord judges one word, by itself and, when it decodes to text, the text as a file of its own
func (j *payloadJudge) judgeWord(w string, depth int) string {
	// invoking innerWhy, its defined below, unless the word is the whole value judgeRestOf judged as innerWhy does
	if w != j.rest || depth > 0 {
		if r := innerWhy(w); r != "" {
			return r
		}
	}
	// checking if it, or a flag's or a key's value after its =, decodes to text, if so the text is judged as a file, invoking decodedWord, its defined below
	for _, x := range []string{w, w[strings.IndexByte(w, '=')+1:]} {
		text, wrapped, ok := decodedWord(x)
		// checking if it was wrapped, padded or UTF-16, and is still binary, if so it fails closed
		if wrapped {
			return "a value padded or in UTF-16 that isnt text once unwrapped"
		}
		if !ok {
			continue
		}
		// checking if a cap is reached, if so it fails closed
		if depth >= maxPayloadDepth || j.decodes >= maxPayloadDecodes {
			return cappedWhy
		}
		j.decodes++
		if why := j.judge(text, depth+1, true); why != "" {
			return why + " once decoded"
		}
		break
	}
	return ""
}

// decodedWord takes a word and gives back the text its base64, base64url, base32 or hex of, when that text is mostly printable once its wrapping is taken out, NUL padding or UTF-16
// wrapped is true when the decoded bytes had such wrapping and are still binary after it, under maxWrappedBinary and of no known binary format, a value that fails closed
func decodedWord(w string) (text string, wrapped, ok bool) {
	// invoking decodedText for the encodings the other judges read, its defined in decode.go
	if text, _, ok := decodedText(w); ok {
		return text, false, true
	}
	var raws [][]byte
	if hexShape.MatchString(w) {
		if b, err := hex.DecodeString(w); err == nil {
			raws = append(raws, b)
		}
	}
	bare := strings.TrimRight(w, "=")
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(bare); err == nil {
			raws = append(raws, b)
			break
		}
	}
	for _, b := range raws {
		// invoking textForms, its defined below
		forms, unwrapped := textForms(b)
		if len(forms) > 0 {
			return strings.Join(forms, "\n"), false, true
		}
		if unwrapped && len(b) <= maxWrappedBinary && !knownBinary(b) {
			return "", true, false
		}
	}
	return "", false, false
}

// textForms takes decoded bytes and gives back each form of them thats text, as they are, with NUL and padding runs taken out, and as UTF-16 when they read as it
// unwrapped tells if a wrapping was found, NULs, a run of padding, a byte order mark or bytes that alternate with NULs
func textForms(b []byte) (forms []string, unwrapped bool) {
	if mostlyPrintable(b) {
		return []string{string(b)}, false
	}
	// UTF-16, by its byte order mark or by every other byte being NUL
	// a byte order mark alone, two bytes any random run starts with one time in 32768, is read as UTF-16 but isnt a wrapping when what it reads isnt text, NULs between bytes are
	if le, be, ok, nuls := utf16Forms(b); ok {
		unwrapped = nuls
		for _, f := range []string{le, be} {
			if f != "" && mostlyPrintable([]byte(f)) {
				forms = append(forms, f)
			}
		}
	}
	// NULs and runs of padding taken out, its wrapped when a run of 4 NULs or of 8 of one byte was, a NUL or two is in any random bytes
	if stripped, padded := stripPadding(b); len(stripped) != len(b) {
		unwrapped = unwrapped || padded
		if mostlyPrintable(stripped) {
			forms = append(forms, string(stripped))
		}
	}
	return forms, unwrapped
}

// utf16Forms decodes bytes as UTF-16 little and big endian, when they start with a byte order mark or a third or more of their bytes at even or odd places are NUL, nuls tells if they are
func utf16Forms(b []byte) (le, be string, ok, nuls bool) {
	if len(b) < 8 || len(b)%2 == 1 && b[len(b)-1] != 0 {
		return "", "", false, false
	}
	b = b[:len(b)/2*2]
	even, odd := 0, 0
	for i := 0; i+1 < len(b); i += 2 {
		if b[i] == 0 {
			even++
		}
		if b[i+1] == 0 {
			odd++
		}
	}
	bom := b[0] == 0xFF && b[1] == 0xFE || b[0] == 0xFE && b[1] == 0xFF
	nuls = even*3 >= len(b)/2 || odd*3 >= len(b)/2
	if !bom && !nuls {
		return "", "", false, false
	}
	read := func(order func(lo, hi byte) uint16) string {
		u := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			if c := order(b[i], b[i+1]); c != 0 && c != 0xFEFF && c != 0xFFFE {
				u = append(u, c)
			}
		}
		return string(utf16.Decode(u))
	}
	le = read(func(x, y byte) uint16 { return uint16(x) | uint16(y)<<8 })
	be = read(func(x, y byte) uint16 { return uint16(x)<<8 | uint16(y) })
	return le, be, true, nuls
}

// stripPadding gives back bytes without their NULs and without each run of 8 or more of one byte, the padding a block or a fixed-size field adds, and if a run of 4 NULs or 8 of one byte was there
func stripPadding(b []byte) ([]byte, bool) {
	out := make([]byte, 0, len(b))
	padded := false
	for i := 0; i < len(b); {
		k := i
		for k < len(b) && b[k] == b[i] {
			k++
		}
		if b[i] != 0 && k-i < 8 {
			out = append(out, b[i:k]...)
		}
		padded = padded || k-i >= 8 || b[i] == 0 && k-i >= 4
		i = k
	}
	return out, padded
}

// knownBinary tells if bytes start as a known binary format does, gzip, zlib, zip, PNG, JPEG, GIF, PDF, or DER that parses as a certificate
func knownBinary(b []byte) bool {
	for _, magic := range []string{"\x1f\x8b", "PK\x03\x04", "\x89PNG", "\xff\xd8\xff", "GIF8", "%PDF", "\x78\x9c", "\x78\xda", "\x78\x01"} {
		if strings.HasPrefix(string(b), magic) {
			return true
		}
	}
	if len(b) > 2 && b[0] == 0x30 {
		if _, err := x509.ParseCertificate(b); err == nil {
			return true
		}
	}
	return false
}

// mostlyPrintable tells if bytes are text, at least 8 of them, valid UTF-8 with nine in ten runes printable or white space
func mostlyPrintable(b []byte) bool {
	if len(b) < 8 || !utf8.Valid(b) {
		return false
	}
	n, ok := 0, 0
	for _, r := range string(b) {
		n++
		if unicode.IsPrint(r) || r == '\n' || r == '\r' || r == '\t' {
			ok++
		}
	}
	return ok*10 >= n*9
}

// unescapeAll undoes every layer of escapes in s, to a fixed point or maxPayloadUnescapes layers, the backslash escapes JSON and a shell write and the ones unescapedLayer undoes
// it gives back false when a layer is left after maxPayloadUnescapes, so the value fails closed
func unescapeAll(s string) (string, bool) {
	for range maxPayloadUnescapes {
		// invoking unescaped and backslashes, theyre defined in unescape.go and below
		next := backslashes(unescapedLayer(s))
		if next == s {
			return s, true
		}
		s = next
	}
	return s, backslashes(unescapedLayer(s)) == s
}

// normalForm gives back s with every layer of escapes undone (unescapeAll), the runes that take no place taken out and compatibility forms made plain by NFKC, and false when a layer is left
func normalForm(s string) (string, bool) {
	u, ok := unescapeAll(s)
	u = strings.Map(func(r rune) rune {
		if zeroWidth(r) {
			return -1
		}
		return r
	}, u)
	if !norm.NFKC.IsNormalString(u) {
		u = norm.NFKC.String(u)
	}
	// invoking folded for the letters that look like Latin ones, its defined in candidate.go
	return folded(u), ok
}

// zeroWidth tells if a rune takes no place, a zero-width space, joiner or non-joiner, a word joiner, a byte order mark or a soft hyphen, which can be put inside a token to cut it
func zeroWidth(r rune) bool {
	return r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\u2060' || r == '\ufeff' || r == '\u00ad'
}

// asciiOnly tells if s is all ASCII
func asciiOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// rejoined takes text and gives back each run of two or more pieces of one width, and a narrower last one, of minRunPiece or more each and minPayloadWord or more joined, a token cut into pieces
// a piece is a run of a token's characters (payloadByte), what is between them, line endings, spaces, tabs, commas, quotes, a list's dashes or short keys, is left out
func rejoined(s string) []piecesRun {
	var r rejoiner
	r.add(s)
	return r.done()
}

// rejoiner gathers the runs rejoined gives from texts fed to it in order
type rejoiner struct {
	out []piecesRun
	// run holds the pieces of the one width so far
	run []string
	// keep is whether each run keeps its pieces, as error text hides them one by one
	keep bool
}

// add feeds s to the rejoiner
func (r *rejoiner) add(s string) {
	for i := 0; i < len(s); {
		if !payloadByte(s[i]) {
			i++
			continue
		}
		k := i
		for k < len(s) && payloadByte(s[k]) {
			k++
		}
		// a piece narrower than minRunPiece, like a list's dash or a short key, is between pieces
		if p := s[i:k]; len(p) >= minRunPiece {
			if len(r.run) > 0 && len(p) != len(r.run[0]) {
				r.flush(p)
			}
			r.run = append(r.run, p)
		}
		i = k
	}
}

// flush ends a run, at least two pieces of the one width, and last, a narrower piece after them, a narrower piece alone after one isnt a run
func (r *rejoiner) flush(last string) {
	if len(r.run) >= 2 {
		ps := r.run
		if last != "" && len(last) < len(ps[0]) {
			ps = append(ps[:len(ps):len(ps)], last)
		}
		if n := len(ps) * len(ps[0]); n >= minPayloadWord {
			tokens := 0
			for _, p := range ps {
				if tokenPiece(p) {
					tokens++
				}
			}
			// invoking tokenPiece, its defined below, the run is judged as a random token when two in three of its pieces are pieces of one
			run := piecesRun{text: strings.Join(ps, ""), narrow: tokens*3 >= len(ps)*2}
			if r.keep {
				run.pieces = slices.Clone(ps)
			}
			r.out = append(r.out, run)
		}
	}
	r.run = r.run[:0]
}

// done gives the runs fed so far
func (r *rejoiner) done() []piecesRun {
	r.flush("")
	return r.out
}

// wordPiece matches a piece that is a word or words run together in camel case, with a small number after it, like Checkout2 or orderService12, a module's or a feature's name
var wordPiece = regexp.MustCompile(`^[A-Za-z][a-z]+(?:[A-Z][a-z]+)*[A-Z]?[0-9]{0,4}$`)

// tokenPiece tells if a piece of text could be a piece of a cut token, not a UUID, hex, a dotted name or a key=value, and its longest part between - and _ mixes letters and digits, or both cases past the first letter
// a word with a number after it, like Checkout2, a constant's name, like HEALTH_PORT, and a dashed name, like k8s-sidecar, arent
func tokenPiece(p string) bool {
	if uuid.MatchString(p) || hexOnly.MatchString(p) || strings.ContainsAny(p, ".:/") || strings.Contains(strings.TrimRight(p, "="), "=") {
		return false
	}
	seg := ""
	for _, x := range strings.FieldsFunc(strings.TrimRight(p, "="), func(r rune) bool { return r == '-' || r == '_' }) {
		if len(x) > len(seg) {
			seg = x
		}
	}
	if len(seg) < minRunPiece || wordPiece.MatchString(seg) && !randomCaps(seg) || capsWord.MatchString(seg) {
		return false
	}
	letters, digits, upper := false, false, false
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case c >= '0' && c <= '9':
			digits = true
		case c >= 'A' && c <= 'Z':
			letters = true
			upper = upper || i > 0
		case c >= 'a' && c <= 'z':
			letters = true
		}
	}
	return letters && (digits || upper)
}

// randomCaps tells if a run of letters of 12 or more has more than one capital in four, as a random half of a token does, a camel-case name has one a word, like orderServiceName
func randomCaps(s string) bool {
	upper := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			upper++
		}
	}
	return len(s) >= 12 && upper*4 > len(s)
}

// capsWord matches a word in capitals, with a small number after it, like PORT or V2, a constant's part
var capsWord = regexp.MustCompile(`^[A-Z]+[0-9]{0,4}$`)

// piecesRun is a run rejoined gave, its pieces joined, and whether theyre pieces of a token, judged as a random token joined
type piecesRun struct {
	text   string
	narrow bool
	// pieces are the run's pieces, kept only for error text
	pieces []string
}

// errorPayloads takes error text, raw as the error gave it and s with the words kept made safe, and hides in s each candidate that is a secret, by itself or decoded, and each piece of a token cut into pieces, as a value's judge finds them
// the joins are judged in raw too, as keptWords can hide one half of a cut token and leave the other no join to be found in, and in the values the lines of an error quoting a config file set, so a token cut across its keys is joined as a file's are
// error text is never restored, so the words are hidden one by one, the rest of the text stays to tell what failed
func errorPayloads(raw, s string) string {
	j := payloadJudge{}
	hide := map[string]bool{}
	texts := []string{raw, s}
	if vals := errorValues(raw); len(vals) > 1 {
		texts = append(texts, strings.Join(vals, "\n"))
	}
	for _, t := range texts {
		// invoking joinWhy for a token cut into pieces, each piece it took is hidden and left out of the next join, its defined in candidate.go
		ps := pieceList(t)
		for range maxJoinPieces {
			why, took := j.joinWhy(ps)
			if why == "" {
				break
			}
			for _, k := range took {
				hide[ps[k].text] = true
			}
			ps = slices.DeleteFunc(ps, func(p tokPiece) bool { return hide[p.text] })
		}
		// a run of pieces of one width, like base64 wrapped at a column, is judged joined
		r := rejoiner{keep: true}
		r.add(t)
		for _, run := range r.done() {
			if j.judgeRun(run, 0) != "" {
				for _, p := range run.pieces {
					hide[p] = true
				}
			}
		}
	}
	for _, p := range slices.SortedFunc(maps.Keys(hide), func(a, b string) int { return len(b) - len(a) }) {
		s = strings.ReplaceAll(s, p, Placeholder)
	}
	// invoking nextToHidden for the piece of a token whose other piece was hidden already, by itself or by keptWords, its defined below
	s = nextToHidden(s)
	var b strings.Builder
	for i := 0; i < len(s); {
		k := i
		for k < len(s) && payloadByte(s[k]) {
			k++
		}
		if k == i {
			b.WriteByte(s[i])
			i++
			continue
		}
		w := s[i:k]
		i = k
		// invoking goose and judgeWord, theyre defined in candidate.go and above
		if goose(w) && !strings.Contains(w, Placeholder) && j.judgeWord(w, 1) != "" {
			w = Placeholder
		}
		b.WriteString(w)
	}
	return b.String()
}

// errorSetting matches a line that ends in = or : and one word, the value a line of an error quoting a config file sets after the error's own words
var errorSetting = regexp.MustCompile(`[=:][ \t]*(\S+)[ \t]*$`)

// errorValues gives the values the lines of error text set, in order, a YAML anchor or alias left out as it names a block
func errorValues(raw string) []string {
	if !strings.Contains(raw, "\n") {
		return nil
	}
	var vals []string
	for _, line := range splitLines(raw) {
		v := ""
		if m := innerAssign.FindStringSubmatch(line); m != nil {
			v = m[4]
		} else if m := errorSetting.FindStringSubmatch(line); m != nil {
			v = m[1]
		}
		if v = strings.Trim(v, `"'`); v != "" && v[0] != '&' && v[0] != '*' {
			vals = append(vals, v)
		}
	}
	return vals
}

// nextToHidden takes error text and hides each piece of a token, 8 characters or more, that is a join's step from a piece hidden already, the other half of a token cut in two
func nextToHidden(s string) string {
	if !strings.Contains(s, Placeholder) {
		return s
	}
	ps := allPieces(s)
	hide := map[string]bool{}
	for i, p := range ps {
		if p != Placeholder {
			continue
		}
		for _, k := range []int{-1, 1} {
			for x, filler := i+k, 0; x >= 0 && x < len(ps) && filler <= maxJoinFiller; x += k {
				if t := ps[x]; len(t) >= 8 && (partPiece(t) || loosePart(t)) {
					hide[t] = true
					break
				}
				filler++
			}
		}
	}
	for t := range hide {
		s = strings.ReplaceAll(s, t, Placeholder)
	}
	return s
}

// joinsOfWhy judges the runs and pieces fed to a rejoiner and pieces, as joinsWhy does a text's
func (j *payloadJudge) joinsOfWhy(r *rejoiner, b *pieces, depth int) string {
	for _, run := range r.done() {
		if why := j.judgeRun(run, depth); why != "" {
			return why
		}
	}
	why, _ := j.joinWhy(b.list())
	return why
}

// joinsWhy judges the joins of text's pieces, runs of one width, like base64 wrapped at a column, decoded, and joins of a token's pieces (joinWhy in candidate.go)
func (j *payloadJudge) joinsWhy(s string, depth int) string {
	// invoking rejoined, its defined above
	for _, r := range rejoined(s) {
		if why := j.judgeRun(r, depth); why != "" {
			return why
		}
	}
	why, _ := j.joinWhy(pieceList(s))
	return why
}

// judgeRun judges a run rejoined gave, decoded as a word is, and by the credential patterns and as a random token when its pieces are a token's
func (j *payloadJudge) judgeRun(r piecesRun, depth int) string {
	run := r.text
	// checking if its pieces are a token's, if so the join is matched and judged as a random token, a join of other words could read as a setting or a token by chance
	if r.narrow {
		if why := matchValue(run); why != "" {
			return why + " cut into pieces"
		}
		if randomLooking(run) {
			return "a random-looking value cut into pieces"
		}
	}
	text, wrapped, ok := decodedWord(run)
	if wrapped {
		return "a value padded or in UTF-16 that isnt text once unwrapped"
	}
	if ok {
		if depth >= maxPayloadDepth || j.decodes >= maxPayloadDecodes {
			return cappedWhy
		}
		j.decodes++
		if why := j.judge(text, depth+1, true); why != "" {
			return why + " once decoded"
		}
	}
	return ""
}

// backslashes undoes one layer of backslash escapes, \n, \r and \t to the line ending or tab, \", \', \\ and \/ to the character, any other kept as written
func backslashes(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		switch c := s[i+1]; c {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '"', '\'', '\\', '/':
			b.WriteByte(c)
		default:
			b.WriteByte('\\')
			continue
		}
		i++
	}
	return b.String()
}

// cutPublicPEM gives back text without each whole PEM block that parses as a certificate, a request, a revocation list or a public key, which hold nothing secret
// a block that doesnt parse, isnt closed, or names another type stays in, so its lines, and any text on the lines around it, are judged
func cutPublicPEM(s string) string {
	if !strings.Contains(s, "-----BEGIN ") {
		return s
	}
	return pemBlock.ReplaceAllStringFunc(s, func(m string) string {
		g := pemBlock.FindStringSubmatch(m)
		// invoking publicBlock to parse it, its defined below
		if g[1] == g[2] && publicPEM[g[1]] && publicBlock(g[1], m) {
			return "\n"
		}
		return m
	})
}

// sshFields are how many length-prefixed fields an SSH public key of each type holds, its type among them
var sshFields = map[string]int{"ssh-rsa": 3, "ssh-dss": 5, "ssh-ed25519": 2, "ecdsa-sha2-nistp256": 3, "ecdsa-sha2-nistp384": 3, "ecdsa-sha2-nistp521": 3,
	"sk-ssh-ed25519" + openSSH: 3, "sk-ecdsa-sha2-nistp256" + openSSH: 4}

// openSSH ends a security key's SSH key type, an @ then OpenSSH's domain, apart from the type so it doesnt read as an address
const openSSH = "@" + "openssh.com"

// stringBytes gives s's bytes without a copy, for json.Valid, which only reads them
func stringBytes(s string) []byte {
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

// cutPublicSSH gives back text without the base64 of each SSH public key that parses as one, its type and fields as the wire format writes them, which holds nothing secret
// base64 after a key type that doesnt parse as that type stays in and is judged
func cutPublicSSH(s string) string {
	// a key's base64 starts with its type's length, AAAA, so text without it holds none
	if !strings.Contains(s, "AAAA") || !strings.Contains(s, "ssh") && !strings.Contains(s, "ecdsa") {
		return s
	}
	return sshKey.ReplaceAllStringFunc(s, func(m string) string {
		g := sshKey.FindStringSubmatch(m)
		b, err := base64.StdEncoding.DecodeString(g[2])
		if err != nil {
			return m
		}
		// going through the fields, each a 4-byte length then its bytes, the first the type
		n := 0
		for len(b) > 0 {
			if len(b) < 4 {
				return m
			}
			l := int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3])
			if l > len(b)-4 || n == 0 && string(b[4:4+l]) != g[1] {
				return m
			}
			b, n = b[4+l:], n+1
		}
		if n != sshFields[g[1]] {
			return m
		}
		return g[1]
	})
}

// publicBlock takes a PEM block of a public type and tells if it parses as that type, with nothing else in it
func publicBlock(kind, block string) bool {
	block = strings.ReplaceAll(strings.ReplaceAll(block, "\r\n", "\n"), "\r", "\n")
	p, rest := pem.Decode([]byte(block))
	if p == nil || p.Type != kind || strings.TrimSpace(string(rest)) != "" || len(p.Headers) > 0 {
		return false
	}
	var err error
	switch kind {
	case "CERTIFICATE":
		_, err = x509.ParseCertificate(p.Bytes)
	case "TRUSTED CERTIFICATE":
		// OpenSSL's form, the certificate then its trust settings
		var raw asn1.RawValue
		if _, err = asn1.Unmarshal(p.Bytes, &raw); err == nil {
			_, err = x509.ParseCertificate(raw.FullBytes)
		}
	case "CERTIFICATE REQUEST", "NEW CERTIFICATE REQUEST":
		_, err = x509.ParseCertificateRequest(p.Bytes)
	case "X509 CRL":
		_, err = x509.ParseRevocationList(p.Bytes)
	case "PUBLIC KEY":
		_, err = x509.ParsePKIXPublicKey(p.Bytes)
	case "RSA PUBLIC KEY":
		_, err = x509.ParsePKCS1PublicKey(p.Bytes)
	}
	return err == nil
}

// spacedAssign gives back innerAssign's groups for a line whose value could be more than one word, nil for any other line
func spacedAssign(line string) []string {
	if !spacedValue(line) {
		return nil
	}
	return innerAssign.FindStringSubmatch(line)
}

// spacedValue tells if a line has a space or a tab after its first = or :, so a value of more than one word could follow
func spacedValue(line string) bool {
	i := strings.IndexAny(line, "=:")
	return i >= 0 && strings.TrimSpace(line[i+1:]) != "" && strings.ContainsAny(strings.TrimSpace(line[i+1:]), " \t")
}

// innerWhy takes a value inside a config file and tells why its a secret with no name to go on, or empty when it isnt one
// its judge without the credential patterns and the assignment check, which judged the whole file before payloadSecrets, a random token or a credential once decoded
func innerWhy(v string) string {
	// invoking randomLooking and judgeDecodedRest, theyre defined in entropy.go and assign.go
	// a name in camel case, like oldPodHasNodeP7SAAudience, a CEL variable or a feature's name, isnt a token (strictName in entropy.go)
	if randomLooking(v) {
		if !strictName(longestSegment(v, separators)) {
			return "a random-looking value"
		}
	}
	return judgeDecodedRest(nil, v)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
