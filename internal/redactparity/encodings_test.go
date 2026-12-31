// tests that a credential under any encoding the gatekeeper reads is caught by the collector first, so the agent's snapshot holds none and doesnt lock the gatekeeper down
// raw deflate and zlib whose output isnt text, streams cut short, deeper and mixed encodings, base64 wrapped across lines, a credential in a run past the 256th, and credentials written as keys
// and that a snapshot whose values together inflate past the gatekeeper's limit for a snapshot passes once the collector replaced what doesnt fit, while ordinary large ConfigMaps are kept as they are

package redactparity_test

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	crand "crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/leakfixture"
	"setdrift.io/setdrift-engine/internal/testguard"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// memSource is a collector of objects held in memory, for objects a file cant hold, like a key longer than YAML allows
type memSource []map[string]any

// Collect gives back the objects, as the collect.Collector interface asks
func (m memSource) Collect(context.Context) (*collect.Result, error) {
	res := &collect.Result{}
	for _, obj := range m {
		b, err := json.Marshal(obj)
		if err != nil {
			return nil, err
		}
		var copied map[string]any
		if err := json.Unmarshal(b, &copied); err != nil {
			return nil, err
		}
		res.Objects = append(res.Objects, resource.New(&unstructured.Unstructured{Object: copied}))
	}
	return res, nil
}

// memSnapshot runs objects through the agent's pipeline from memory and gives back the snapshot
func memSnapshot(t *testing.T, now time.Time, objs ...map[string]any) *snapshotv1alpha1.Snapshot {
	t.Helper()
	s, err := pipeline.New(memSource(objs)).Run(context.Background(), snapshot.Meta{ID: gapID, CapturedAt: now,
		Cluster: &snapshotv1alpha1.Cluster{Name: "acme"}, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.6.0-test"}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// direct checks objects as a broken collector would send them, unredacted, and gives back the gatekeeper's violation
func direct(t *testing.T, now time.Time, objs ...map[string]any) *contract.Violation {
	t.Helper()
	s := &snapshotv1alpha1.Snapshot{Id: gapID, Cluster: &snapshotv1alpha1.Cluster{Name: "acme"},
		Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.6.0-test"}, CapturedAt: timestamppb.New(now)}
	for _, obj := range objs {
		m, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		meta := obj["metadata"].(map[string]any)
		s.Resources = append(s.Resources, &snapshotv1alpha1.Resource{ApiVersion: obj["apiVersion"].(string), Kind: obj["kind"].(string),
			Namespace: meta["namespace"].(string), Name: meta["name"].(string), ManifestJson: string(m)})
	}
	_, v := contract.Check(context.Background(), gapBody(t, s), now)
	return v
}

// snapshotText gives back every manifest and every redaction path of a snapshot, as one text to search
func snapshotText(s *snapshotv1alpha1.Snapshot) string {
	var b strings.Builder
	for _, r := range s.GetResources() {
		b.WriteString(r.GetManifestJson())
		for _, rd := range r.GetRedactions() {
			b.WriteString(rd.GetPath())
		}
		for _, f := range r.GetFindings() {
			b.WriteString(f.GetMessage())
		}
	}
	return b.String()
}

// codes gives back the finding codes of a snapshot's resources
func codes(s *snapshotv1alpha1.Snapshot) map[string]bool {
	out := map[string]bool{}
	for _, r := range s.GetResources() {
		for _, f := range r.GetFindings() {
			out[f.GetCode()] = true
		}
	}
	return out
}

// awsKey gives back an AWS access key ID's shape, random and made at run time
func awsKey(r *rand.Rand) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	b := []byte("AKIA")
	for range 16 {
		b = append(b, alphabet[r.IntN(len(alphabet))])
	}
	return string(b)
}

// ghToken gives back a GitHub token's shape, random and made at run time
func ghToken(r *rand.Rand) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := []byte("ghp_")
	for range 36 {
		b = append(b, alphabet[r.IntN(len(alphabet))])
	}
	return string(b)
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func gz(b []byte) []byte {
	var o bytes.Buffer
	w := gzip.NewWriter(&o)
	_, _ = w.Write(b)
	_ = w.Close()
	return o.Bytes()
}

func zl(b []byte) []byte {
	var o bytes.Buffer
	w := zlib.NewWriter(&o)
	_, _ = w.Write(b)
	_ = w.Close()
	return o.Bytes()
}

// df gives back b as raw deflate, ended or only flushed, so the block isnt the last
func df(b []byte, final bool) []byte {
	var o bytes.Buffer
	w, _ := flate.NewWriter(&o, flate.BestCompression)
	_, _ = w.Write(b)
	if final {
		_ = w.Close()
	} else {
		_ = w.Flush()
	}
	return o.Bytes()
}

// wrap gives back s in lines of width, each indented as in a YAML block
func wrap(s string, width int) string {
	var lines []string
	for len(s) > width {
		lines = append(lines, "  "+s[:width])
		s = s[width:]
	}
	return "note: |\n" + strings.Join(append(lines, "  "+s), "\n") + "\n"
}

// binary gives back n bytes that arent text and barely compress, like a tarball's inside
func binary(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*i*37 + i*11 + 0x80)
	}
	return b
}

// nestBytes applies f to b n times
func nestBytes(b []byte, n int, f func([]byte) []byte) []byte {
	for range n {
		b = f(b)
	}
	return b
}

// encodedCases gives back a credential's text under each encoding the review found getting past both the collector and the gatekeeper, and whether its deeper than the gatekeeper reads
func encodedCases(r *rand.Rand) map[string]struct {
	value string
	deep  bool
} {
	cred := "aws_access_key_id = " + awsKey(r) + "\ntoken = " + ghToken(r) + "\n"
	ctrl := []byte(cred + "\x01")
	nest := func(s string, n int, f func([]byte) string) string {
		for range n {
			s = f([]byte(s))
		}
		return s
	}
	var harmless []string
	for i := range 300 {
		harmless = append(harmless, b64(fmt.Appendf(nil, "harmless setting number %06d for the shop", i)))
	}
	lowVariety := append(append(df([]byte(strings.Repeat(cred, 3)), false), 0x00, 0xff, 0xff, 0x00, 0x00), bytes.Repeat([]byte{' '}, 3000)...)
	out := map[string]struct {
		value string
		deep  bool
	}{}
	add := func(name, v string, deep bool) {
		out[name] = struct {
			value string
			deep  bool
		}{v, deep}
	}
	add("raw deflate whose output has a control character", b64(df(ctrl, true)), false)
	add("raw deflate cut short, a control character", b64(df(append(ctrl, bytes.Repeat([]byte("q"), 50)...), true)[:len(df(ctrl, true))-2]), false)
	add("zlib whose output has a control character", b64(zl(ctrl)), false)
	add("a block, then a stored block of spaces cut short", b64(lowVariety), false)
	add("base64 four times", nest(cred, 4, b64), false)
	add("base64 five times", nest(cred, 5, b64), true)
	add("base64 of gzip three times", nest(cred, 3, func(b []byte) string { return b64(gz(b)) }), false)
	add("base64 of hex", b64([]byte(hex.EncodeToString([]byte(cred)))), false)
	add("hex of base64", hex.EncodeToString([]byte(b64([]byte(cred)))), false)
	add("base64 of base32", b64([]byte(base32.StdEncoding.EncodeToString([]byte(cred)))), false)
	add("hex of gzip", hex.EncodeToString(gz([]byte(cred))), false)
	add("base32 of gzip", base32.StdEncoding.EncodeToString(gz([]byte(cred))), false)
	add("base64 of zstd", b64(leakfixture.Zstd(cred)), false)
	add("base64 wrapped at 64", wrap(b64([]byte(strings.Repeat("region: us-east-1\n", 3)+cred)), 64), false)
	add("base64 wrapped at 76", wrap(b64([]byte(strings.Repeat("region: us-east-1\n", 3)+cred)), 76), false)
	add("base64 wrapped at 20", wrap(b64([]byte(cred)), 20), false)
	add("raw deflate twice under four base64", nest(string(df(df([]byte(cred), true), true)), 4, b64), false)
	add("raw deflate three times under four base64", nest(string(df(df(df([]byte(cred), true), true), true)), 4, b64), false)
	add("cut raw deflate inside gzip", b64(gz(func() []byte { d := df([]byte(cred+strings.Repeat("q", 50)), true); return d[:len(d)-2] }())), false)
	add("gzip of binary under five base64", nest(string(gz(binary(200))), 5, b64), true)
	add("gzip inside gzip", b64(gz(gz([]byte(cred)))), false)
	add("raw deflate twelve times", b64(nestBytes([]byte(cred), 12, func(b []byte) []byte { return df(b, true) })), true)
	add("the 301st run", strings.Join(harmless, " ")+" "+b64([]byte(cred)), false)
	add("the 301st run, gzipped", strings.Join(harmless, " ")+" "+b64(gz([]byte(cred))), false)
	return out
}

// check that each encoded credential stops the gatekeeper meeting it directly, and that the agent's pipeline replaces it first, in data and in an annotation
// the snapshot passes the gatekeeper, holds none of it, and says why: a secret, or not checked for one encoded deeper than the gatekeeper reads
func TestEncodedCredentialsCaught(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 41))
	now := time.Now()
	for name, c := range encodedCases(r) {
		for _, where := range []string{"data", "annotation"} {
			t.Run(name+" in "+where, func(t *testing.T) {
				meta := map[string]any{"name": "web", "namespace": "shop"}
				data := map[string]any{"mode": "debug"}
				if where == "data" {
					data["blob"] = c.value
				} else {
					meta["annotations"] = map[string]any{"shop.example.com/state": c.value}
				}
				obj := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": data}
				want := "credential:"
				if c.deep {
					want = "encoded-too-deep"
				}
				if v := direct(t, now, obj); v == nil || !strings.HasPrefix(v.Rule, want) {
					t.Fatalf("the gatekeeper meeting it directly: got %v, want %s", v, want)
				}
				s := memSnapshot(t, now, obj)
				if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
					t.Fatalf("the pipeline's snapshot broke the contract: %v", v)
				}
				text := snapshotText(s)
				if strings.Contains(text, c.value) || strings.Contains(text, strings.TrimSpace(c.value)) {
					t.Fatal("the value reached the snapshot")
				}
				got := codes(s)
				if c.deep != got["VALUE_NOT_CHECKED"] || c.deep == got["SECRET_IN_MANIFEST"] {
					t.Fatalf("findings %v, want VALUE_NOT_CHECKED %v", got, c.deep)
				}
			})
		}
	}
}

// check that a credential written as a key of a custom resource, plain or encoded, is renamed to a stand-in, so the snapshot passes and neither the key nor a redaction path holds it
// and that a key the gatekeeper would stop on as it inflates, longer than a string outside a manifest may be, is renamed too, its path is then short and holds none of it
func TestCredentialKeysRenamed(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 43))
	now := time.Now()
	cred := "aws_access_key_id = " + awsKey(r) + "\n"
	var bomb strings.Builder
	for bomb.Len() <= 9<<10 {
		bomb.WriteString(b64(gz([]byte(strings.Repeat("region: us-east-1\n", 1<<20)))) + " ")
	}
	for name, key := range map[string]string{
		"plain":                ghToken(r),
		"base64":               b64([]byte(cred)),
		"base64 of gzip":       b64(gz([]byte(cred))),
		"raw deflate, cut":     b64(append(append(df([]byte(cred), false), 0x00, 0xff, 0xff, 0x00, 0x00), bytes.Repeat([]byte{' '}, 300)...)),
		"9 KiB, past a budget": bomb.String(),
	} {
		t.Run(name, func(t *testing.T) {
			obj := map[string]any{"apiVersion": "shop.example.com/v1", "kind": "Widget", "metadata": map[string]any{"name": "web", "namespace": "shop"},
				"spec": map[string]any{"settings": map[string]any{key: "on", "mode": map[string]any{key: "debug"}}}}
			if v := direct(t, now, obj); v == nil {
				t.Fatal("the gatekeeper meeting it directly passed it")
			}
			s := memSnapshot(t, now, obj)
			if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
				t.Fatalf("the pipeline's snapshot broke the contract: %v", v)
			}
			if strings.Contains(snapshotText(s), strings.TrimSpace(key)) {
				t.Fatal("the key reached the snapshot")
			}
			var spec map[string]any
			if err := json.Unmarshal([]byte(s.GetResources()[0].GetManifestJson()), &spec); err != nil {
				t.Fatal(err)
			}
			settings := spec["spec"].(map[string]any)["settings"].(map[string]any)
			if settings["redacted-key"] != "on" || settings["mode"].(map[string]any)["redacted-key"] != "debug" {
				t.Fatalf("the keys werent renamed to a stand-in: %v", settings)
			}
		})
	}
}

// check that a snapshot of ConfigMaps whose gzipped values together inflate past the gatekeeper's limit for a snapshot, though each fits its own, stops the gatekeeper meeting it directly
// and that the agent's pipeline keeps what fits half that limit and replaces the rest as not checked, so its snapshot passes
func TestSnapshotInflatePipelinePassesGatekeeper(t *testing.T) {
	testguard.Heavy(t)
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 47))
	now := time.Now()
	var objs []map[string]any
	for i := range 14 {
		data := map[string]any{}
		for j := range 3 {
			data[fmt.Sprintf("log-%d.gz", j)] = leakfixture.GzipBase64(settingsText(r, 900<<10))
		}
		objs = append(objs, map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": fmt.Sprintf("logs-%02d", i), "namespace": "shop"}, "data": data})
	}
	if v := direct(t, now, objs...); v == nil || v.Rule != "inflate-limit" {
		t.Fatalf("the gatekeeper meeting it directly: got %v, want inflate-limit", v)
	}
	s := memSnapshot(t, now, objs...)
	if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
		t.Fatalf("the pipeline's snapshot broke the contract: %v", v)
	}
	kept, notChecked := 0, 0
	for _, res := range s.GetResources() {
		var m map[string]any
		if err := json.Unmarshal([]byte(res.GetManifestJson()), &m); err != nil {
			t.Fatal(err)
		}
		for _, v := range m["data"].(map[string]any) {
			if v != "SETDRIFT_REDACTED" {
				kept++
			}
		}
		for _, f := range res.GetFindings() {
			if f.GetCode() == "VALUE_NOT_CHECKED" {
				notChecked++
			}
		}
	}
	// the collector keeps up to 16 MiB of the 37 MiB, about 18 values of 900 KiB
	if kept < 15 || kept > 18 || notChecked == 0 {
		t.Fatalf("kept %d of 42 values of 900 KiB, want 15 to 18, and %d objects say not checked", kept, notChecked)
	}
}

// check that an object whose gzipped values inflate to between 2 and 3 MiB together, each under 1 MiB, under what one object may, passes the pipeline as it is
func TestLargeInflateKept(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 53))
	now := time.Now()
	data := map[string]any{}
	for j := range 3 {
		data[fmt.Sprintf("log-%d.gz", j)] = leakfixture.GzipBase64(settingsText(r, 900<<10))
	}
	obj := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "logs", "namespace": "shop"}, "binaryData": data}
	s := memSnapshot(t, now, obj)
	if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
		t.Fatalf("the pipeline's snapshot broke the contract: %v", v)
	}
	for k, v := range data {
		if !strings.Contains(snapshotText(s), v.(string)) {
			t.Errorf("%s wasnt kept: %v", k, s.GetResources()[0].GetRedactions())
		}
	}
}

// check that ordinary large ConfigMaps pass the pipeline and the gatekeeper with nothing redacted: a trust bundle of 300 certificates copied into 60 namespaces, dashboards of JSON, digests one per line and a large binaryData file
func TestOrdinaryLargeConfigMapsKept(t *testing.T) {
	testguard.Heavy(t)
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 59))
	now := time.Now()
	var bundle strings.Builder
	// real certificates, since a block kept as a certificate must parse as one, 300 of about 10 lines each
	for i := range 300 {
		key, err := ecdsa.GenerateKey(elliptic.P256(), crand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 1)), Subject: pkix.Name{CommonName: fmt.Sprintf("shop-ca-%d", i)}, NotBefore: now, NotAfter: now.Add(time.Hour)}
		der, err := x509.CreateCertificate(crand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		bundle.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	var dashboard strings.Builder
	dashboard.WriteString(`{"panels":[`)
	for i := range 4000 {
		fmt.Fprintf(&dashboard, `{"id":%d,"title":"Orders per second, region us-east-1","targets":[{"expr":"sum(rate(shop_orders_total{region=\"us-east-1\"}[5m]))"}]},`, i)
	}
	dashboard.WriteString(`{}]}`)
	var digests strings.Builder
	for range 2000 {
		d := make([]byte, 32)
		for j := range d {
			d[j] = byte(r.Uint32())
		}
		digests.WriteString(hex.EncodeToString(d) + "\n")
	}
	blob := make([]byte, 900<<10)
	for j := range blob {
		blob[j] = byte(r.Uint32())
	}
	var objs []map[string]any
	for i := range 60 {
		objs = append(objs, map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "trust-bundle", "namespace": fmt.Sprintf("team-%02d", i)},
			"data": map[string]any{"ca-certificates.crt": bundle.String()}})
	}
	objs = append(objs,
		map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "dashboards", "namespace": "monitoring"}, "data": map[string]any{"shop.json": dashboard.String()}},
		map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "digests", "namespace": "shop"}, "data": map[string]any{"images.txt": digests.String()}},
		map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "model", "namespace": "shop"}, "binaryData": map[string]any{"weights.bin": b64(blob)}})
	if v := direct(t, now, objs...); v != nil {
		t.Fatalf("the gatekeeper meeting them directly: %v", v)
	}
	s := memSnapshot(t, now, objs...)
	if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
		t.Fatalf("the pipeline's snapshot broke the contract: %v", v)
	}
	for _, res := range s.GetResources() {
		if len(res.GetRedactions()) > 0 {
			t.Errorf("%s/%s was redacted: %v", res.GetNamespace(), res.GetName(), res.GetRedactions())
		}
	}
}

// check that the collector keeps what one object inflates under its own limit, 4 MiB, half the gatekeeper's for a manifest, so five zlib values of 900 KiB keep four and the fifth is replaced as not checked
// zlib rather than gzip, as the gzip the collector judges has its own limit of the same size
func TestFieldInflateLimited(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 59))
	now := time.Now()
	data := map[string]any{}
	for j := range 5 {
		data[fmt.Sprintf("log-%d.z", j)] = b64(zl([]byte(settingsText(r, 900<<10))))
	}
	obj := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "logs", "namespace": "shop"}, "binaryData": data}
	s := memSnapshot(t, now, obj)
	if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
		t.Fatalf("the pipeline's snapshot broke the contract: %v", v)
	}
	kept := 0
	for _, v := range data {
		if strings.Contains(snapshotText(s), v.(string)) {
			kept++
		}
	}
	if kept != 4 || !codes(s)["VALUE_NOT_CHECKED"] {
		t.Errorf("kept %d of 5, want 4, findings %v", kept, codes(s))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
