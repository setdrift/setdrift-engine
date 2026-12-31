// measures the redaction of credentials outside Secrets against the corpus in testdata/credentials.txt, its miss rate and its false-positive rate

package redact_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hash/fnv"
	"math/big"
	"math/rand/v2"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// corpusCase is one line of the corpus, a value, where it sits and whether it must be redacted
type corpusCase struct {
	// want is secret, plain or fp, as the corpus file explains
	want string
	// id names the case in the test's output, the value never is
	id string
	// where says which kind of object and field the value goes in
	where string
	// name is the env var, key, field or annotation name
	name string
	// value is the value with its random parts filled in
	value string
	// leaks are the parts that must not survive, the whole value unless the case marks them with [[x]]
	leaks []string
}

// alphabets are the characters each «X12» part of a corpus value is made of
var alphabets = map[string]string{
	"A": "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789",
	"B": "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/",
	"W": "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_",
	"H": "0123456789abcdef",
	"U": "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789",
	"L": "abcdefghijklmnopqrstuvwxyz0123456789",
	"D": "0123456789",
	"C": "./ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789",
	"G": "QPZRY9X8GF2TVDW0S3JN54KHCE6MUA7L",
	"N": "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz+/",
	"E": "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz",
	"Z": "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567",
}

var (
	// randomPart matches a «A32» part, its groups are the alphabet and the length
	randomPart = regexp.MustCompile(`«([A-Z])(\d+)»`)
	// encodedPart matches a «b64:text», «b32:text», «hex:text» or «gz64:text» part, its groups are the encoding and the text
	encodedPart = regexp.MustCompile(`«(b64|b32|hex|gz64):([^«»]*)»`)
	// leakPart matches the [[x]] mark of the part that must not survive
	leakPart = regexp.MustCompile(`\[\[(.*?)\]\]`)
	// plainKey matches a map key diff writes after a dot, any other it quotes in brackets, as join in pkg/diff/diff.go does
	plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// loadCorpus reads testdata/credentials.txt and gives back its cases with their random parts filled in, the same on every run
func loadCorpus(t *testing.T) []corpusCase {
	t.Helper()
	f, err := os.Open("testdata/credentials.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []corpusCase
	sc := bufio.NewScanner(f)
	// going through the lines, skipping comments and blank ones
	for sc.Scan() {
		line := sc.Text()
		// checking if its a comment or blank
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.SplitN(line, "\t", 5)
		// checking if the line has all five fields
		if len(fields) != 5 {
			t.Fatalf("corpus line %q has %d fields, want 5", line, len(fields))
		}
		c := corpusCase{want: fields[0], id: fields[1], where: fields[2], name: fields[3]}
		// invoking fill to make the random parts, seeded by the case id so each run is the same, its defined below
		c.value = fill(fields[4], c.id)
		c.leaks = []string{c.value}
		// checking if the case marks the parts that must not survive, if so those are the leaks and the marks are dropped
		// otherwise an args case checks its last item, the args are split into items so the whole value is never one string
		if ms := leakPart.FindAllStringSubmatch(c.value, -1); ms != nil {
			c.leaks = nil
			// keeping each marked part
			for _, m := range ms {
				c.leaks = append(c.leaks, m[1])
			}
			c.value = leakPart.ReplaceAllString(c.value, "$1")
		} else if c.where == "arg" {
			items := strings.Split(c.value, "||")
			c.leaks = []string{items[len(items)-1]}
		}
		out = append(out, c)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// corpusCert is a real certificate in PEM, which parses as one, from a fixed key so its the same each run
var corpusCert = sync.OnceValue(func() string {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "shop"}, NotBefore: time.Unix(0, 0).UTC(), NotAfter: time.Unix(1<<32, 0).UTC()}
	der, err := x509.CreateCertificate(nil, tmpl, tmpl, key.Public(), key)
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
})

// fill takes a corpus value and its case id and gives back the value with line breaks, random parts and base64 parts filled in
func fill(v, id string) string {
	h := fnv.New64a()
	h.Write([]byte(id))
	rng := rand.New(rand.NewPCG(h.Sum64(), 1))
	v = strings.ReplaceAll(v, "«cert»", corpusCert())
	v = strings.ReplaceAll(v, "«nl»", "\n")
	v = strings.ReplaceAll(v, "«pk»", "PRIVATE"+" KEY")
	v = strings.ReplaceAll(v, "«uuid»", "«H8»-«H4»-4«H3»-a«H3»-«H12»")
	v = randomPart.ReplaceAllStringFunc(v, func(m string) string {
		g := randomPart.FindStringSubmatch(m)
		n, _ := strconv.Atoi(g[2])
		alphabet := alphabets[g[1]]
		b := make([]byte, n)
		// picking each character from the alphabet
		for i := range b {
			b[i] = alphabet[rng.IntN(len(alphabet))]
		}
		return string(b)
	})
	return encodedPart.ReplaceAllStringFunc(v, func(m string) string {
		g := encodedPart.FindStringSubmatch(m)
		// invoking encode to encode the text, its defined below
		return encode(g[1], g[2])
	})
}

// encode takes an encoding, b64, b32, hex or gz64 (gzip then base64), and text, and gives back the text encoded
func encode(how, text string) string {
	// checking which encoding the part asks for
	switch how {
	case "b32":
		return base32.StdEncoding.EncodeToString([]byte(text))
	case "hex":
		return hex.EncodeToString([]byte(text))
	case "gz64":
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = w.Write([]byte(text))
		_ = w.Close()
		return base64.StdEncoding.EncodeToString(b.Bytes())
	}
	return base64.StdEncoding.EncodeToString([]byte(text))
}

// manifest takes a case and gives back the object the value sits in, as JSON, and the texts that must not survive in it
func manifest(c corpusCase) (map[string]any, []string) {
	meta := map[string]any{"name": "shop", "namespace": "shop"}
	container := map[string]any{"name": "api", "image": "ghcr.io/acme/shop:1.0"}
	deployment := func() map[string]any {
		return map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta,
			"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{}, "spec": map[string]any{"containers": []any{container}}}}}
	}
	leak := c.leaks
	// checking where the value goes, and building that object around it
	switch c.where {
	case "env":
		container["env"] = []any{map[string]any{"name": c.name, "value": c.value}}
		return deployment(), leak
	case "arg":
		var args []any
		// adding each item of the args
		for _, a := range strings.Split(c.value, "||") {
			args = append(args, a)
		}
		container["args"] = args
		return deployment(), leak
	case "image":
		container["image"] = c.value
		return deployment(), leak
	case "podannotation":
		d := deployment()
		d["spec"].(map[string]any)["template"].(map[string]any)["metadata"] = map[string]any{"annotations": map[string]any{c.name: c.value}}
		return d, leak
	case "annotation":
		meta["annotations"] = map[string]any{c.name: c.value}
		return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": map[string]any{"mode": "debug"}}, leak
	case "key", "keyobject":
		return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": map[string]any{c.name: c.value}}, leak
	case "gkeimages":
		// a key in GKE's kube-system kubedns-config-images ConfigMap
		gke := map[string]any{"name": "kubedns-config-images", "namespace": "kube-system"}
		return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": gke, "data": map[string]any{c.name: c.value}}, leak
	case "binary":
		enc := base64.StdEncoding.EncodeToString([]byte(c.value))
		return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "binaryData": map[string]any{c.name: enc}}, []string{enc}
	case "eso":
		// an ExternalSecret, the name is a key in its target template's data
		return map[string]any{"apiVersion": "external-secrets.io/v1", "kind": "ExternalSecret", "metadata": meta, "spec": map[string]any{
			"secretStoreRef": map[string]any{"name": "shop", "kind": "SecretStore"},
			"target":         map[string]any{"name": "shop-db", "template": map[string]any{"data": map[string]any{c.name: c.value}}},
			"data":           []any{map[string]any{"secretKey": "db-password", "remoteRef": map[string]any{"key": "shop/db", "property": "password"}}},
		}}, leak
	case "esokey":
		// an ExternalSecret, the value is the secretKey of one of its data items
		return map[string]any{"apiVersion": "external-secrets.io/v1", "kind": "ExternalSecret", "metadata": meta, "spec": map[string]any{
			"secretStoreRef": map[string]any{"name": "shop", "kind": "SecretStore"},
			"data":           []any{map[string]any{"secretKey": c.value, "remoteRef": map[string]any{"key": "shop/db", "property": c.name}}},
		}}, leak
	case "field":
		return map[string]any{"apiVersion": "shop.example.com/v1", "kind": "Store", "metadata": meta, "spec": map[string]any{c.name: c.value}}, leak
	case "cabundle":
		enc := base64.StdEncoding.EncodeToString([]byte(c.value))
		return map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingWebhookConfiguration", "metadata": meta,
			"webhooks": []any{map[string]any{"name": "shop.example.com", "clientConfig": map[string]any{"caBundle": enc}}}}, []string{enc}
	}
	return nil, nil
}

// holdsAny takes a decoded value and strings and tells if any of them is in any string in it
func holdsAny(v any, ss []string) bool {
	// checking each string
	for _, s := range ss {
		// invoking holdsText, its defined below
		if holdsText(v, s) {
			return true
		}
	}
	return false
}

// holdsText takes a decoded value and a string and tells if the string is in any string in it
func holdsText(v any, s string) bool {
	// checking what kind of value it is, strings are searched, maps and lists are walked
	switch v := v.(type) {
	case string:
		return strings.Contains(v, s)
	case map[string]any:
		// searching each entry
		for _, e := range v {
			// checking if the entry holds the string
			if holdsText(e, s) {
				return true
			}
		}
	case []any:
		// searching each item
		for _, e := range v {
			// checking if the item holds the string
			if holdsText(e, s) {
				return true
			}
		}
	}
	return false
}

// check that every credential shape in the corpus is redacted and every ordinary value is kept, and report both rates
// a failure names the case id, never the value, so the test output never holds a credential shape
func TestCorpus(t *testing.T) {
	var secrets, missed, plains, falsePositives, accepted, misses int
	// going through the cases, each in its own object
	for _, c := range loadCorpus(t) {
		obj, leak := manifest(c)
		// checking if the case names a place the test knows
		if obj == nil {
			t.Fatalf("case %s: unknown where %q", c.id, c.where)
		}
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		// invoking process to run the object through the redactor, its defined in embedded_test.go
		o := process(t, string(b))
		survived := holdsAny(o.Object, leak)
		// checking what the case wants and counting the result
		switch c.want {
		case "secret":
			secrets++
			// checking if the credential survived, if so its a miss
			if survived {
				missed++
				t.Errorf("missed %s (%s %s)", c.id, c.where, c.name)
			}
		case "plain", "fp":
			plains++
			// checking if the ordinary value was redacted, or anything else in the object was
			if !survived || len(o.Redactions) > 0 {
				falsePositives++
				// checking if its an accepted false positive, if so its counted and not failed
				if c.want == "fp" {
					accepted++
					continue
				}
				t.Errorf("false positive %s (%s %s), redacted %v", c.id, c.where, c.name, paths(o))
			} else if c.want == "fp" {
				t.Errorf("case %s is marked fp but was kept, mark it plain", c.id)
			}
		case "miss":
			misses++
			// checking if a credential the redactor is known to miss was redacted, if so it should say so
			if !survived {
				t.Errorf("case %s is marked miss but was redacted, mark it secret", c.id)
			}
		default:
			t.Fatalf("case %s: unknown want %q", c.id, c.want)
		}
	}
	t.Logf("corpus: %d credential shapes known to be missed", misses)
	t.Logf("corpus: %d credential shapes, %d missed (%s); %d ordinary values, %d redacted (%s, %d accepted)",
		secrets, missed, rate(missed, secrets), plains, falsePositives, rate(falsePositives, plains), accepted)
}

// check that Scan, which snapshot scan uses on files an older version wrote, finds each credential in the corpus as it was before redaction, and no ordinary value
// and that it finds nothing once the object went through the redactor, so an export this version wrote scans clean, and that it still misses each known miss
func TestCorpusScan(t *testing.T) {
	// going through the cases, each in its own object
	for _, c := range loadCorpus(t) {
		obj, _ := manifest(c)
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		// invoking Scan on the object as it was, its defined in embedded.go
		hits := redact.Scan(m)
		// checking if Scan agrees with the case
		switch {
		case c.want == "secret" && len(hits) == 0:
			t.Errorf("Scan missed %s", c.id)
		case c.want == "plain" && len(hits) > 0:
			t.Errorf("Scan false positive %s", c.id)
		case c.want == "miss" && len(hits) > 0:
			t.Errorf("case %s is marked miss but Scan found it, mark it secret", c.id)
		}
		// invoking process to redact it, then checking a second scan finds nothing, its defined in embedded_test.go
		if again := redact.Scan(process(t, string(b)).Object); len(again) > 0 {
			t.Errorf("Scan found %d in %s after redaction", len(again), c.id)
		}
	}
}

// rate takes a count and a total and gives back the share as a percentage, like 2.5%
func rate(n, total int) string {
	// checking if theres nothing to divide by
	if total == 0 {
		return "0%"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(total))
}

// check that the corpus's ordinary values agree with FieldValue, which verify uses on values read from a cluster, and its credentials and known misses too
func TestCorpusFieldValue(t *testing.T) {
	// going through the env and key cases, the ones FieldValue sees with a name
	for _, c := range loadCorpus(t) {
		var path string
		// checking where the case sits, only env vars and ConfigMap keys have a path FieldValue reads a name from
		// a keyobject case is left out, its judged by the object it sits in, which FieldValue isnt given
		switch c.where {
		case "env":
			path = "spec.template.spec.containers[api].env[" + c.name + "].value"
		case "key", "gkeimages":
			path = "data." + c.name
			// checking if the key isnt identifier-like, like kubedns.token-broker-adc-init, if so its quoted in brackets as diff writes it
			if !plainKey.MatchString(c.name) {
				path = "data[" + strconv.Quote(c.name) + "]"
			}
		default:
			continue
		}
		got := redact.FieldValue(path, c.value)
		// invoking holdsAny to check if a part that must not survive is still there, its defined above
		redacted := !holdsAny(got, c.leaks)
		// checking if the value is the placeholder itself, FieldValue gives it back either way
		if c.value == redact.Placeholder {
			continue
		}
		// checking if FieldValue agrees with the case
		if c.want == "secret" && !redacted {
			t.Errorf("FieldValue missed %s", c.id)
		}
		if c.want == "plain" && redacted {
			t.Errorf("FieldValue false positive %s", c.id)
		}
		if c.want == "miss" && redacted {
			t.Errorf("case %s is marked miss but FieldValue redacted it, mark it secret", c.id)
		}
	}
}

// check that random tokens under a name that says nothing are redacted, 1000 of each alphabet and length, and report the share missed
// a token of letters only can pass for words run together, so a few are missed, the test fails when more than 10% of 20-character tokens are, or 3% of longer ones
func TestRandomTokens(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	// going through the alphabets and lengths tokens come in
	for _, a := range []string{"A", "B", "W"} {
		for _, n := range []int{20, 32, 40, 64} {
			missed := 0
			// making 1000 tokens of this kind and redacting each under a neutral key
			for range 1000 {
				b := make([]byte, n)
				// picking each character from the alphabet
				for i := range b {
					b[i] = alphabets[a][rng.IntN(len(alphabets[a]))]
				}
				// invoking Values on a document with the token under a neutral key, its defined in embedded.go
				_, redacted := redact.Values(map[string]any{"value": string(b)})
				// checking if the token was kept
				if len(redacted) == 0 {
					missed++
				}
			}
			t.Logf("random %s%d: %d of 1000 missed", a, n, missed)
			limit := 30
			// checking if its the shortest kind, those have the most that pass for words
			if n == 20 {
				limit = 100
			}
			// checking if more were missed than the limit
			if missed > limit {
				t.Errorf("random %s%d: %d of 1000 missed, want at most %d", a, n, missed, limit)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
