// tests that one manifest cant make the check inflate without end, and that a check that runs too long or would inflate too much stops the snapshot

package contract

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"setdrift.io/setdrift-engine/internal/testguard"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// gzipped gives back s gzipped then in base64
func gzipped(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// configMap gives back a ConfigMap web in shop with data and annotations
func configMap(t *testing.T, data, ann map[string]any) *snapshotv1alpha1.Resource {
	t.Helper()
	meta := map[string]any{"name": "web", "namespace": "shop"}
	if ann != nil {
		meta["annotations"] = ann
	}
	b, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": data})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > MaxManifest {
		t.Fatalf("the manifest is %d bytes", len(b))
	}
	return &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: string(b)}
}

// check that a manifest of many small strings that each inflate to 4 MiB stops at its budget, fast, as inflate-limit, in its data and in an annotation
// each string had its own budget before, so 190 of them took three and a half minutes
// the bounds are on CPU time and bytes allocated, invoking testguard.Spent, which a busy machine doesnt add to, a check that inflated each string in full would allocate 760 MiB
func TestManifestInflateBounded(t *testing.T) {
	testguard.Heavy(t)
	v := gzipped(strings.Repeat("a", 4<<20))
	data := map[string]any{}
	for i := range 190 {
		data[fmt.Sprintf("k%03d", i)] = v
	}
	m := configMap(t, data, nil)
	var got *Violation
	took, alloc := testguard.Spent(func() { got = newChecker().checkObject(m) })
	if took > testguard.Within(15*time.Second) || alloc > 256<<20 {
		t.Errorf("used %s of CPU and allocated %d MiB", took, alloc>>20)
	}
	if got == nil || got.Rule != ruleInflate {
		t.Fatalf("got %v, want %s", got, ruleInflate)
	}
	// the same in annotations, which secretCopy reads too
	ann := map[string]any{}
	for i := range 40 {
		ann[fmt.Sprintf("shop.example.com/k%02d", i)] = gzipped(gzipped(strings.Repeat("region: us-east-1\n", 4<<20/18)))
	}
	m = configMap(t, map[string]any{"mode": "debug"}, ann)
	took, alloc = testguard.Spent(func() { got = newChecker().checkObject(m) })
	if took > testguard.Within(15*time.Second) || alloc > 256<<20 {
		t.Errorf("annotations: used %s of CPU and allocated %d MiB", took, alloc>>20)
	}
	// the annotation whose copy check ran the budget out is the one named
	if got == nil || got.Rule != ruleInflate || !strings.HasPrefix(got.Where, "metadata.annotations.") {
		t.Fatalf("got %v, want %s at an annotation", got, ruleInflate)
	}
}

// check that Check gives each manifest a budget of its own, two that each inflate 5 MiB pass, and that the manifests share one for the snapshot, past it stops
func TestCheckBudgets(t *testing.T) {
	testguard.Heavy(t)
	v := gzipped(strings.Repeat("region: us-east-1\n", (5<<20)/18))
	s := clean(func(s *snapshotv1alpha1.Snapshot) {
		s.Resources = []*snapshotv1alpha1.Resource{configMap(t, map[string]any{"a": v}, nil), configMap(t, map[string]any{"a": v}, nil)}
		s.Resources[1].Name = "web-2"
		s.Resources[1].ManifestJson = strings.Replace(s.Resources[1].ManifestJson, `"name":"web"`, `"name":"web-2"`, 1)
	})
	if _, got := Check(context.Background(), body(t, s), now); got != nil {
		t.Fatalf("two manifests of 5 MiB each: %v", got)
	}
	// seven manifests of 5 MiB each, 35 MiB, past what the snapshot may inflate
	s = clean(func(s *snapshotv1alpha1.Snapshot) {
		s.Resources = nil
		for i := range 7 {
			r := configMap(t, map[string]any{"a": v}, nil)
			r.Name = fmt.Sprintf("web-%d", i)
			r.ManifestJson = strings.Replace(r.ManifestJson, `"name":"web"`, fmt.Sprintf(`"name":"web-%d"`, i), 1)
			s.Resources = append(s.Resources, r)
		}
	})
	if _, got := Check(context.Background(), body(t, s), now); got == nil || got.Rule != ruleInflate || !strings.HasPrefix(got.Where, "resources[6]") {
		t.Fatalf("seven manifests of 5 MiB each: got %v, want %s at the seventh", got, ruleInflate)
	}
}

// check that detect looks under up to maxPeel layers, base64 four times holds a credential it finds, and that a value still encoded past them stops as encoded-too-deep
// what the bytes under the last layer inflate to is looked at too, so gzip under five layers of base64 is found, and only text, gzip or a clean stream under that stops
// as base64, hex, base32 and gzip in turn, mixed, and wrapped across lines at 64 and 76 columns inside an indented block
func TestLayersRead(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 17))
	cred := "aws_access_key_id = " + awsKey(r) + "\n"
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	hexed := func(s string) string { return fmt.Sprintf("%x", s) }
	b32 := func(s string) string { return base32.StdEncoding.EncodeToString([]byte(s)) }
	gz := func(s string) string { raw, _ := base64.StdEncoding.DecodeString(gzipped(s)); return string(raw) }
	df := func(s string) string { return string(deflated(s)) }
	cutDf := func(s string) string { d := deflated(s + strings.Repeat("q", 50)); return string(d[:len(d)-2]) }
	nest := func(s string, fs ...func(string) string) string {
		for _, f := range fs {
			s = f(s)
		}
		return s
	}
	wrap := func(s string, width int) string {
		var lines []string
		for len(s) > width {
			lines = append(lines, "    "+s[:width])
			s = s[width:]
		}
		return "settings: |\n" + strings.Join(append(lines, "    "+s), "\n") + "\n"
	}
	for name, c := range map[string]struct{ value, want string }{
		"base64 four times":          {nest(cred, b64, b64, b64, b64), "aws-key"},
		"base64 five times":          {nest(cred, b64, b64, b64, b64, b64), ruleDeep},
		"base64 of hex":              {nest(cred, hexed, b64), "aws-key"},
		"hex of base64":              {nest(cred, b64, hexed), "aws-key"},
		"base64 of base32":           {nest(cred, b32, b64), "aws-key"},
		"hex of gzip":                {nest(cred, gz, hexed), "aws-key"},
		"base32 of gzip":             {nest(cred, gz, b32), "aws-key"},
		"gzip four layers deep":      {nest(cred, gz, b64, gz, b64, gz, b64, gz, b64), "aws-key"},
		"gzip five layers deep":      {nest(cred, gz, b64, gz, b64, gz, b64, gz, b64, gz, b64), "aws-key"},
		"gzip six layers deep":       {nest(cred, gz, b64, gz, b64, gz, b64, gz, b64, gz, b64, gz, b64), ruleDeep},
		"wrapped at 64":              {wrap(b64(strings.Repeat("region: us-east-1\n", 3)+cred), 64), "aws-key"},
		"wrapped at 76":              {wrap(b64(strings.Repeat("region: us-east-1\n", 3)+cred), 76), "aws-key"},
		"wrapped at 76, gzipped":     {wrap(gzipped(strings.Repeat("region: us-east-1\n", 3)+cred), 76), "aws-key"},
		"base64 four times, wrapped": {wrap(nest(cred, b64, b64, b64, b64), 64), "aws-key"},
		"deflate twice under four":   {nest(cred, df, df, b64, b64, b64, b64), "aws-key"},
		"deflate 3x under four":      {nest(cred, df, df, df, b64, b64, b64, b64), "aws-key"},
		"cut deflate inside gzip":    {nest(cred, cutDf, gz, b64), "aws-key"},
		"gzip of binary under five":  {nest(string(binaryBytes(r, 200)), gz, b64, b64, b64, b64, b64), ruleDeep},
		"gzip inside gzip":           {nest(cred, gz, gz, b64), "aws-key"},
		"deflate twelve times":       {nest(cred, df, df, df, df, df, df, df, df, df, df, df, df, b64), ruleDeep},
	} {
		if got := detect(c.value); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	// settings under as many layers pass
	settings := strings.Repeat("region: us-east-1\n", 8)
	for name, v := range map[string]string{
		"base64 four times":        nest(settings, b64, b64, b64, b64),
		"gzip four layers deep":    nest(settings, gz, b64, gz, b64, gz, b64, gz, b64),
		"wrapped at 64":            wrap(b64(settings), 64),
		"deflate twice, base64 x4": nest(settings, df, df, b64, b64, b64, b64),
		"gzip of binary":           nest(string(binaryBytes(r, 4000)), gz, b64),
		"a certificate":            "-----BEGIN CERTIFICATE-----\n" + wrap(b64(string(append([]byte{0x30, 0x82}, randomText(r, 900)...))), 64) + "-----END CERTIFICATE-----\n",
	} {
		if got := detect(v); got != "" {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

// check that detect reads every encoded piece of a string however many there are, a credential in the 1000th is found, so a run past any count isnt passed over
func TestEveryRunRead(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 19))
	var b strings.Builder
	for i := range 999 {
		b.WriteString(base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "owner: team-web, region: us-east-1, %06d", i)) + " ")
	}
	b.WriteString(base64.StdEncoding.EncodeToString([]byte("aws_access_key_id = " + awsKey(r))))
	if got := detect(b.String()); got != "aws-key" {
		t.Fatalf("the credential in the 1000th run: got %q", got)
	}
	b.Reset()
	for i := range 999 {
		b.WriteString(base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "owner: team-web, region: us-east-1, %06d", i)) + " ")
	}
	b.WriteString(gzipped("aws_access_key_id = " + awsKey(r)))
	if got := detect(b.String()); got != "aws-key" {
		t.Fatalf("the credential in the 1000th run, gzipped: got %q", got)
	}
}

// check that a gzipped value that inflates to less than the budget passes, a large file kept compressed in a ConfigMap
func TestInflateUnderBudgetPasses(t *testing.T) {
	testguard.Heavy(t)
	var text strings.Builder
	for i := 0; text.Len() < 3<<20; i++ {
		fmt.Fprintf(&text, "line %d of the shop's access log, GET /orders/%d 200\n", i, i*7)
	}
	if v := newChecker().checkObject(configMap(t, map[string]any{"log.gz": gzipped(text.String())}, nil)); v != nil {
		t.Fatalf("got %v", v)
	}
}

// check that the snapshot's strings outside its manifests share one budget, and each manifest gets its own
func TestInflateBudgetPerManifest(t *testing.T) {
	testguard.Heavy(t)
	c := newChecker()
	v := gzipped(strings.Repeat("a", 5<<20))
	if got := c.checkObject(configMap(t, map[string]any{"a": v}, nil)); got != nil {
		t.Fatalf("first: %v", got)
	}
	if got := c.checkObject(configMap(t, map[string]any{"a": v}, nil)); got == nil || got.Rule != ruleInflate {
		t.Fatalf("second without a fresh budget: %v", got)
	}
	c.fresh()
	if got := c.checkObject(configMap(t, map[string]any{"a": v}, nil)); got != nil {
		t.Fatalf("third with a fresh budget: %v", got)
	}
}

// check that a compressed stream cut short is read for what came out before the cut, in data, in an annotation and under more base64, the gatekeeper meeting it directly as a broken collector would send it
// a cut stream of settings passes, one whose first part holds a credential stops, and so does a cut zlib stream whose first part isnt text
func TestCutStreamRead(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 11))
	cutOf := func(s string) string {
		raw, _ := base64.StdEncoding.DecodeString(gzipped(s))
		return base64.StdEncoding.EncodeToString(raw[:len(raw)-12])
	}
	settings := cutOf(strings.Repeat("region: us-east-1\n", 4096))
	key := cutOf("aws_access_key_id = " + awsKey(r) + "\n" + strings.Repeat("region: us-east-1\n", 4096))
	for name, place := range map[string]func(v string) *snapshotv1alpha1.Resource{
		"in data": func(v string) *snapshotv1alpha1.Resource { return configMap(t, map[string]any{"settings": v}, nil) },
		"in an annotation": func(v string) *snapshotv1alpha1.Resource {
			return configMap(t, map[string]any{"mode": "debug"}, map[string]any{"shop.example.com/state": v})
		},
		"under more base64": func(v string) *snapshotv1alpha1.Resource {
			return configMap(t, map[string]any{"settings": base64.StdEncoding.EncodeToString([]byte(v))}, nil)
		},
	} {
		if got := newChecker().checkObject(place(settings)); got != nil {
			t.Errorf("%s, settings: got %v", name, got)
		}
		if got := newChecker().checkObject(place(key)); got == nil || got.Rule != "credential:aws-key" {
			t.Errorf("%s, a credential: got %v, want credential:aws-key", name, got)
		}
	}
	// zlib's header then bytes that inflate to something other than text, a credential among them, cut short
	var zb bytes.Buffer
	w, _ := zlib.NewWriterLevel(&zb, zlib.NoCompression)
	_, _ = w.Write(append([]byte("\x01\x02 aws_access_key_id = "+awsKey(r)+" \x00"), bytes.Repeat([]byte{0x00, 0x01, 0x02, 0xff}, 64)...))
	_ = w.Close()
	z := base64.StdEncoding.EncodeToString(zb.Bytes()[:zb.Len()-8])
	if got := newChecker().checkObject(configMap(t, map[string]any{"blob": z}, nil)); got == nil || got.Rule != "credential:aws-key" {
		t.Errorf("a cut zlib stream of bytes that arent text: got %v, want credential:aws-key", got)
	}
}

// check that a check that reads past what it may stops the snapshot as check-too-slow, one Retry tells apart, and that the same snapshot passes with the full budget
// whats read is counted, not timed, so the same snapshot stops at the same budget whatever the load
func TestCheckReadBudget(t *testing.T) {
	s := clean(func(s *snapshotv1alpha1.Snapshot) {
		data := map[string]any{}
		for i := range 200 {
			data[fmt.Sprintf("k%03d", i)] = "the shop's settings, region us-east-1, owner team-shop"
		}
		s.Resources[0] = configMap(t, data, nil)
	})
	if _, v := Check(context.Background(), body(t, s), now); v != nil {
		t.Fatalf("with the full budget: %v", v)
	}
	defer SetCheckRead(5000)()
	for range 3 {
		if _, v := Check(context.Background(), body(t, s), now); v == nil || v.Rule != RuleSlow || !v.Retry() {
			t.Fatalf("got %v, want %s", v, RuleSlow)
		}
	}
	if v := (&Violation{Rule: "credential:aws-key"}); v.Retry() {
		t.Error("a credential is retried")
	}
}

// check that secretCopy reads each form of a Secret's copy the collector drops, and leaves copies of other kinds and YAML that only refers to a Secret
func TestSecretCopyForms(t *testing.T) {
	secret := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db"},"stringData":{"mode":"debug"}}`
	yamlSecret := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\nstringData:\n  mode: debug\n"
	quoted, _ := json.Marshal(secret)
	twice, _ := json.Marshal(string(quoted))
	for name, v := range map[string]string{
		"JSON":                 secret,
		"no apiVersion":        `{"kind":"Secret","stringData":{"mode":"debug"}}`,
		"another apiVersion":   `{"apiVersion":"shop.example.com/v1","kind":"Secret","data":{}}`,
		"no kind, stringData":  `{"metadata":{"name":"db"},"stringData":{"mode":"debug"}}`,
		"no kind, data, type":  `{"type":"Opaque","data":{"mode":"ZGVidWc="}}`,
		"a list":               `[{"kind":"ConfigMap"},` + secret + `]`,
		"a list of encoded":    `["` + gzipped(secret) + `"]`,
		"a List":               `{"apiVersion":"v1","kind":"List","items":[` + secret + `]}`,
		"JSON text twice":      string(twice),
		"hex":                  fmt.Sprintf("%x", secret),
		"spaced base64":        strings.Join(strings.SplitAfter(gzipped(secret), "A"), " \t"),
		"YAML":                 yamlSecret,
		"YAML gzipped":         gzipped(yamlSecret),
		"YAML in JSON text":    `["` + strings.ReplaceAll(yamlSecret, "\n", `\n`) + `"]`,
		"YAML, second doc":     "kind: ConfigMap\n---\n" + yamlSecret,
		"YAML List":            "apiVersion: v1\nkind: List\nitems:\n- apiVersion: v1\n  kind: ConfigMap\n- apiVersion: v1\n  kind: Secret\n",
		"YAML List, indented":  "kind: List\nitems:\n  - metadata:\n      name: db\n    kind: Secret\n",
		"YAML list of objects": "- kind: ConfigMap\n- kind: Secret\n  stringData:\n    mode: debug\n",
		"named, with values":   `{"kind":"Secret","name":"db","stringData":{"mode":"debug"}}`,
		"YAML named, values":   "- kind: Secret\n  name: db\n  data:\n    mode: ZGVidWc=\n",
	} {
		if !newChecker().secretCopy(v, maxPeel) {
			t.Errorf("%s: not found", name)
		}
	}
	for name, v := range map[string]string{
		"a ConfigMap copy":          `{"apiVersion":"v1","kind":"ConfigMap","data":{"mode":"debug"}}`,
		"a secretRef in JSON":       `{"valuesFrom":[{"kind":"Secret","name":"values"}],"interval":"5m"}`,
		"a secretRef in YAML":       "valuesFrom:\n- kind: Secret\n  name: values\n",
		"a list of references":      `[{"kind":"Secret","name":"values"},{"kind":"ConfigMap","name":"settings"}]`,
		"a YAML list of references": "- kind: Secret\n  name: values\n- kind: ConfigMap\n  name: settings\n",
		"a nested ref in a List":    "kind: List\nitems:\n- kind: HelmRelease\n  spec:\n    valuesFrom:\n    - kind: Secret\n      name: values\n",
		"prose":                     "rotate the Secret before Friday",
		"a kind other than Secret":  "kind: SecretStore\nmetadata:\n  name: vault\n",
	} {
		if newChecker().secretCopy(v, maxPeel) {
			t.Errorf("%s: taken for a Secret's copy", name)
		}
	}
}

// binaryBytes gives back n random bytes, like a tarball's inside
func binaryBytes(r *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// deflated gives back s as raw deflate, with no header
func deflated(s string) []byte {
	var b bytes.Buffer
	w, _ := flate.NewWriter(&b, flate.BestCompression)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

// zstded gives back s as zstd, the frame naming its size, as encoders write it
func zstded(t *testing.T, s string) []byte {
	t.Helper()
	w, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	return w.EncodeAll([]byte(s), nil)
}

// randomText gives back n letters and digits, random and made at run time
func randomText(r *rand.Rand, n int) string {
	return randomOf(r, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789", n)
}

// awsKey gives back an AWS access key ID's shape, random and made at run time
func awsKey(r *rand.Rand) string { return "AKIA" + randomOf(r, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", 16) }

// randomOf gives back n characters of alphabet, random and made at run time
func randomOf(r *rand.Rand, alphabet string, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

// check that raw deflate is read for what it holds, whole or cut short, text or not, in data and in an annotation, like zlib
// a credential in a block before an open stored block of spaces that is cut short is found, and so is one beside a control character
func TestRawDeflateRead(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 3))
	var text strings.Builder
	for i := 0; text.Len() < 64<<10; i++ {
		fmt.Fprintf(&text, "line %d of the shop's settings, region us-east-1, owner team-%s\n", i, randomText(r, 6))
	}
	full := deflated(text.String())
	cut := base64.StdEncoding.EncodeToString(full[:len(full)/2])
	for name, res := range map[string]*snapshotv1alpha1.Resource{
		"whole, in data":        configMap(t, map[string]any{"settings": base64.StdEncoding.EncodeToString(full)}, nil),
		"cut, in data":          configMap(t, map[string]any{"settings": cut}, nil),
		"cut, in an annotation": configMap(t, map[string]any{"mode": "debug"}, map[string]any{"shop.example.com/state": cut}),
	} {
		if got := newChecker().checkObject(res); got != nil {
			t.Errorf("%s: got %v", name, got)
		}
	}
	cred := "aws_access_key_id = " + awsKey(r) + "\n"
	// a block that isnt the last, then a stored block of spaces, cut short
	var b bytes.Buffer
	fw, _ := flate.NewWriter(&b, flate.BestCompression)
	_, _ = fw.Write([]byte(strings.Repeat(cred, 3)))
	_ = fw.Flush()
	lowVariety := append(append(b.Bytes(), 0x00, 0xff, 0xff, 0x00, 0x00), bytes.Repeat([]byte{' '}, 3000)...)
	ctrl := deflated(cred + "\x01")
	for name, v := range map[string][]byte{
		"cut after a stored block": lowVariety,
		"a control character":      ctrl,
		"cut, a control character": deflated(cred + "\x01" + strings.Repeat("q", 50))[:len(ctrl)-2],
	} {
		for where, res := range map[string]*snapshotv1alpha1.Resource{
			"in data":          configMap(t, map[string]any{"blob": base64.StdEncoding.EncodeToString(v)}, nil),
			"in an annotation": configMap(t, map[string]any{"mode": "debug"}, map[string]any{"shop.example.com/state": base64.StdEncoding.EncodeToString(v)}),
		} {
			if got := newChecker().checkObject(res); got == nil || got.Rule != "credential:aws-key" {
				t.Errorf("%s, %s: got %v, want credential:aws-key", name, where, got)
			}
		}
	}
	// a Secret's copy in raw deflate is found, and so is a credential, invoking secretCopy and detect, theyre defined in budget.go and detect.go
	secret := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db"},"stringData":{"mode":"debug"}}`
	if !newChecker().secretCopy(base64.StdEncoding.EncodeToString(deflated(secret)), maxPeel) {
		t.Error("a Secret's copy in raw deflate wasnt found")
	}
	key := awsKey(r)
	if got := detect("aws_access_key_id = " + base64.StdEncoding.EncodeToString(deflated("[default]\naws_access_key_id = "+key+"\nregion = us-east-1\n"))); got == "" {
		t.Error("a credential in raw deflate wasnt found")
	}
}

// check that zstd stops the snapshot as inflate-limit when its past the budget, with a full budget and one partly spent, and is read for what came out when its cut short
// the decoder refuses a frame larger than its memory limit without inflating any of it, which read as not compressed before
func TestZstdPastBudget(t *testing.T) {
	testguard.Heavy(t)
	big := base64.StdEncoding.EncodeToString(zstded(t, strings.Repeat("region: us-east-1\n", (MaxInflate+(1<<20))/18)))
	if got := newChecker().checkObject(configMap(t, map[string]any{"settings": big}, nil)); got == nil || got.Rule != ruleInflate {
		t.Errorf("past a full budget: got %v, want %s", got, ruleInflate)
	}
	// a budget partly spent by a gzipped value, then zstd that fits a full one but not what is left
	gz := gzipped(strings.Repeat("owner: team-web\n", (6<<20)/16))
	mid := base64.StdEncoding.EncodeToString(zstded(t, strings.Repeat("region: us-east-1\n", (3<<20)/18)))
	if got := newChecker().checkObject(configMap(t, map[string]any{"a": gz, "b": mid}, nil)); got == nil || got.Rule != ruleInflate {
		t.Errorf("past a budget partly spent: got %v, want %s", got, ruleInflate)
	}
	if got := newChecker().checkObject(configMap(t, map[string]any{"b": mid}, nil)); got != nil {
		t.Errorf("the same zstd with a full budget: %v", got)
	}
	// cut short, settings pass and a credential is found
	z := zstded(t, strings.Repeat("region: us-east-1\n", 4096))
	if got := newChecker().checkObject(configMap(t, map[string]any{"b": base64.StdEncoding.EncodeToString(z[:len(z)-8])}, nil)); got != nil {
		t.Errorf("cut short: got %v", got)
	}
	z = zstded(t, "aws_access_key_id = "+awsKey(rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 13)))+"\n"+strings.Repeat("region: us-east-1\n", 4096))
	if got := newChecker().checkObject(configMap(t, map[string]any{"b": base64.StdEncoding.EncodeToString(z[:len(z)-8])}, nil)); got == nil || got.Rule != "credential:aws-key" {
		t.Errorf("cut short, a credential: got %v, want credential:aws-key", got)
	}
}

// check that random base64 runs, like a trust bundle's lines, never stop the snapshot, 300,000 of them and as many again starting with a zlib header
// each run's bytes go to unpack, the step detect and secretCopy both take, and to deep, as a run with no layer left is read, a few go through detect whole
// the runs are the same every time, from the seed whose run 101866 starts like gzip and stopped the check once, the magic numbers themselves are TestMagicHeaders'
func TestRandomRunsDontStop(t *testing.T) {
	testguard.Heavy(t)
	if hits := randomRunsStopped(t, 1798667831579025191); hits > 0 {
		t.Fatalf("%d of 600,000 random runs stopped the check", hits)
	}
	// a random run whose raw deflate ends cleanly at its end, about once in 1.6 million, isnt taken for one still encoded, the run from seed 1 at 189,276
	raw := make([]byte, 48)
	f := rand.New(rand.NewPCG(1, 5))
	for range 189_277 {
		for j := range raw {
			raw[j] = byte(f.Uint32())
		}
	}
	if s := newChecker().stream(raw); !s.whole || len(s.out) < 8 {
		t.Fatalf("the run from seed 1 doesnt end cleanly, %d bytes out", len(s.out))
	}
	if got := newChecker().deep(raw); got != "" {
		t.Fatalf("a run that ends cleanly: got %q", got)
	}
}

// randomRunsStopped gives back how many of 600,000 random runs from seed stop the check, logging each
func randomRunsStopped(t *testing.T, seed uint64) int {
	r := rand.New(rand.NewPCG(seed, 5))
	raw := make([]byte, 48)
	hits := 0
	for i := range 600_000 {
		for j := range raw {
			raw[j] = byte(r.Uint32())
		}
		// the second half starts with a zlib header, one random bytes have about once in 500 runs
		if i >= 300_000 {
			raw[0] = 0x78
			raw[1] = byte(31 - (uint16(0x78)<<8)%31)
		}
		c := newChecker()
		c.unpack(raw)
		if stop, deep := c.stopped(), c.deep(raw); stop != "" || deep != "" {
			t.Logf("seed %d run %d: unpack %q, deep %q, bytes %x", seed, i, stop, deep, raw)
			hits++
		}
		// every thousandth run goes through detect whole, as a certificate's line
		if i%1000 == 0 {
			if rule := detect("-----BEGIN CERTIFICATE-----\n" + base64.StdEncoding.EncodeToString(raw) + "\n-----END CERTIFICATE-----"); rule != "" {
				t.Logf("seed %d run %d: detect %q, bytes %x", seed, i, rule, raw)
				hits++
			}
		}
	}
	return hits
}

// check that runs of one letter or a few, like a kind's padded name, never stop the snapshot, the bytes under them can read as raw deflate that runs on to their end
func TestRepeatedRunsDontStop(t *testing.T) {
	for _, unit := range []string{"X", "x", "y", "z", "a", "ab", "abc", "Kind", "0", "AAAB", "XyZ1"} {
		for n := 40; n <= 130; n++ {
			for i := range 9 {
				// the run alone, as in a group's name between its dots, then after a kind's name
				run := strings.Repeat(unit, n/len(unit)+1)
				if i > 0 {
					run = fmt.Sprintf("Kind%03d", i) + run
				}
				if rule := detect("g000." + run + ".example.com"); rule != "" {
					t.Errorf("%d of %q after Kind%03d: %s", n, unit, i, rule)
				}
			}
		}
	}
}

// check that detect looks under base64 runs one per line, a credential in the 200th is found
func TestManyRunsRead(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 7))
	var b strings.Builder
	for range 199 {
		b.WriteString(base64.StdEncoding.EncodeToString([]byte("owner: team-web, region: us-east-1")) + "\n")
	}
	key := awsKey(r)
	b.WriteString(base64.StdEncoding.EncodeToString([]byte("aws_access_key_id = " + key)))
	if detect(b.String()) == "" {
		t.Fatal("the credential in the 200th run wasnt found")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
