// tests that only the collector's token for the gatekeeper passes, each way a token can be wrong is refused, and a forged submit is never read

package gatekeeper

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/cryptotest"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentconformance"
)

const (
	testAudience  = "setdrift-gatekeeper"
	testCollector = "system:serviceaccount:setdrift:acme"
)

// clusterKey stands in for the cluster's ServiceAccount signing key, made once for all tests, the same key every run, its scalar a hash of a fixed phrase made at run time
var clusterKey = sync.OnceValue(func() *ecdsa.PrivateKey {
	d := sha256.Sum256([]byte("setdrift test cluster key"))
	k, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), d[:])
	if err != nil {
		panic(err)
	}
	return k
})

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// jwkOf gives back the JWK of a public key under an id
func jwkOf(id string, pub crypto.PublicKey) map[string]string {
	switch k := pub.(type) {
	case *rsa.PublicKey:
		return map[string]string{"kty": "RSA", "kid": id, "alg": "RS256", "use": "sig", "n": b64(k.N.Bytes()), "e": b64(big.NewInt(int64(k.E)).Bytes())}
	case *ecdsa.PublicKey:
		// the uncompressed point is 0x04, then x and y at the curve's size each
		b, err := k.Bytes()
		if err != nil {
			panic(err)
		}
		size := (len(b) - 1) / 2
		return map[string]string{"kty": "EC", "kid": id, "crv": k.Curve.Params().Name, "x": b64(b[1 : 1+size]), "y": b64(b[1+size:])}
	}
	panic("unknown key")
}

// writeKeys writes a JWKS of the keys given to path
func writeKeys(t *testing.T, path string, keys ...map[string]string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"keys": keys})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// mint signs a token with the header and claims given, by key, with the algorithm the header names
func mint(t *testing.T, key crypto.Signer, head, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(head)
	c, _ := json.Marshal(claims)
	signed := b64(h) + "." + b64(c)
	var sig []byte
	var err error
	switch k := key.(type) {
	case *rsa.PrivateKey:
		sum := sha256.Sum256([]byte(signed))
		sig, err = rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
	case *ecdsa.PrivateKey:
		var sum []byte
		switch k.Curve {
		case elliptic.P256():
			s := sha256.Sum256([]byte(signed))
			sum = s[:]
		case elliptic.P384():
			s := sha512.Sum384([]byte(signed))
			sum = s[:]
		default:
			s := sha512.Sum512([]byte(signed))
			sum = s[:]
		}
		var r, s *big.Int
		r, s, err = ecdsa.Sign(rand.Reader, k, sum)
		if err == nil {
			size := (k.Curve.Params().BitSize + 7) / 8
			sig = append(r.FillBytes(make([]byte, size)), s.FillBytes(make([]byte, size))...)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + b64(sig)
}

// claimsNow gives back the claims of a collector's token the kubelet just made, after mut changed them
func claimsNow(mut func(map[string]any)) map[string]any {
	now := time.Now()
	c := map[string]any{"iss": "https://kubernetes.default.svc.cluster.local", "sub": testCollector, "aud": []string{testAudience},
		"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(time.Hour).Unix()}
	if mut != nil {
		mut(c)
	}
	return c
}

// testVerifier gives back a verifier that knows the test cluster's key
func testVerifier(t *testing.T) *Verifier {
	t.Helper()
	path := filepath.Join(t.TempDir(), "jwks.json")
	writeKeys(t, path, jwkOf("cluster-1", &clusterKey().PublicKey))
	v := &Verifier{KeysFile: path, Audience: testAudience, Subject: testCollector}
	if err := v.Load(); err != nil {
		t.Fatal(err)
	}
	return v
}

// collectorToken gives back a token as the collector's projected volume holds
func collectorToken(t *testing.T) string {
	t.Helper()
	return mint(t, clusterKey(), map[string]any{"alg": "ES256", "kid": "cluster-1"}, claimsNow(nil))
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// check that the collector's token passes, and every other token is refused for its own reason
func TestVerify(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	v := testVerifier(t)
	ec := clusterKey()
	es := map[string]any{"alg": "ES256", "kid": "cluster-1"}
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	// a token whose algorithm is none, and one signed with HMAC using the public key as the secret, the two classic ways around a verifier
	none := b64([]byte(`{"alg":"none","kid":"cluster-1"}`)) + "." + b64(mustJSON(claimsNow(nil))) + "."
	pubDER, _ := x509.MarshalPKIXPublicKey(&ec.PublicKey)
	hsSigned := b64([]byte(`{"alg":"HS256","kid":"cluster-1"}`)) + "." + b64(mustJSON(claimsNow(nil)))
	mac := hmac.New(sha256.New, pubDER)
	mac.Write([]byte(hsSigned))
	cases := []struct {
		name   string
		header string
		want   error
	}{
		{"the collector's", "Bearer " + collectorToken(t), nil},
		{"audience as one string", "Bearer " + mint(t, ec, es, claimsNow(func(c map[string]any) { c["aud"] = testAudience })), nil},
		{"no key id, the keys are tried", "Bearer " + mint(t, ec, map[string]any{"alg": "ES256"}, claimsNow(nil)), nil},
		{"no header", "", errNoToken},
		{"not a bearer token", "Basic YWNtZTpzaG9w", errNoToken},
		{"not a token", "Bearer acme", errBadToken},
		{"not base64", "Bearer a.b.c", errBadToken},
		{"too large", "Bearer " + strings.Repeat("a", maxToken) + ".b.c", errBadToken},
		{"algorithm none", "Bearer " + none, errBadSig},
		{"HMAC with the public key", "Bearer " + hsSigned + "." + b64(mac.Sum(nil)), errBadSig},
		{"another cluster's key under the same id", "Bearer " + mint(t, other, es, claimsNow(nil)), errBadSig},
		{"a key the chart wasn't given", "Bearer " + mint(t, ec, map[string]any{"alg": "ES256", "kid": "cluster-2"}, claimsNow(nil)), errUnknownKey},
		{"expired", "Bearer " + mint(t, ec, es, claimsNow(func(c map[string]any) { c["exp"] = time.Now().Add(-time.Second).Unix() })), errExpired},
		{"no expiry", "Bearer " + mint(t, ec, es, claimsNow(func(c map[string]any) { delete(c, "exp") })), errExpired},
		{"not valid yet", "Bearer " + mint(t, ec, es, claimsNow(func(c map[string]any) { c["nbf"] = time.Now().Add(10 * time.Minute).Unix() })), errExpired},
		{"the pod's API token, made for the API server", "Bearer " + mint(t, ec, es, claimsNow(func(c map[string]any) { c["aud"] = []string{"https://kubernetes.default.svc.cluster.local"} })), errWrongAud},
		{"no audience", "Bearer " + mint(t, ec, es, claimsNow(func(c map[string]any) { delete(c, "aud") })), errWrongAud},
		{"another ServiceAccount in the namespace", "Bearer " + mint(t, ec, es, claimsNow(func(c map[string]any) { c["sub"] = "system:serviceaccount:setdrift:default" })), errWrongSender},
		{"the same name in another namespace", "Bearer " + mint(t, ec, es, claimsNow(func(c map[string]any) { c["sub"] = "system:serviceaccount:shop:acme" })), errWrongSender},
	}
	for _, c := range cases {
		if got := v.Verify(c.header); !errors.Is(got, c.want) || (c.want == nil && got != nil) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// a clock a little behind the API server's still takes a token made just now
	v.Now = func() time.Time { return time.Now().Add(-30 * time.Second) }
	if err := v.Verify("Bearer " + collectorToken(t)); err != nil {
		t.Errorf("a clock 30 seconds behind: %v", err)
	}
}

// check RSA and the larger curves, and that a short RSA key or a file without keys is no key set
func TestVerifyKeyKinds(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "jwks.json")
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p521, _ := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	writeKeys(t, path, jwkOf("rsa", &rsaKey.PublicKey), jwkOf("p384", &p384.PublicKey), jwkOf("p521", &p521.PublicKey),
		map[string]string{"kty": "OKP", "kid": "ed", "crv": "Ed25519", "x": b64(make([]byte, 32))})
	v := &Verifier{KeysFile: path, Audience: testAudience, Subject: testCollector}
	if err := v.Load(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		alg, kid string
		key      crypto.Signer
	}{{"RS256", "rsa", rsaKey}, {"ES384", "p384", p384}, {"ES512", "p521", p521}} {
		if err := v.Verify("Bearer " + mint(t, c.key, map[string]any{"alg": c.alg, "kid": c.kid}, claimsNow(nil))); err != nil {
			t.Errorf("%s: %v", c.alg, err)
		}
	}
	// an RSA key named with an elliptic curve algorithm, and a curve named with another curve's
	if err := v.Verify("Bearer " + mint(t, rsaKey, map[string]any{"alg": "ES256", "kid": "rsa"}, claimsNow(nil))); !errors.Is(err, errBadSig) {
		t.Errorf("RSA key under ES256: %v", err)
	}
	if err := v.Verify("Bearer " + mint(t, p384, map[string]any{"alg": "ES256", "kid": "p384"}, claimsNow(nil))); !errors.Is(err, errBadSig) {
		t.Errorf("P-384 key under ES256: %v", err)
	}
	short, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	for name, write := range map[string]func(){
		"a 1024-bit RSA key": func() { writeKeys(t, path, jwkOf("short", &short.PublicKey)) },
		"no keys":            func() { writeKeys(t, path) },
		"not JSON":           func() { _ = os.WriteFile(path, []byte("not a key set"), 0o600) },
		"a point off the curve": func() {
			writeKeys(t, path, map[string]string{"kty": "EC", "kid": "off", "crv": "P-256", "x": b64([]byte{1}), "y": b64([]byte{1})})
		},
	} {
		write()
		if err := (&Verifier{KeysFile: path}).Load(); err == nil {
			t.Errorf("%s loaded as a key set", name)
		}
	}
	if err := (&Verifier{KeysFile: filepath.Join(dir, "missing")}).Load(); err == nil {
		t.Error("a missing file loaded")
	}
}

// check an EC key parses to the same key, with its coordinates padded or not, and a point off the curve, at infinity or too big for it gives no key
func TestECKeyParse(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	// generating P-256 keys until one has an X under 32 bytes, so the JWK with its leading zero cut still parses as the padded one does
	var key *ecdsa.PrivateKey
	for key == nil {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if point, _ := k.PublicKey.Bytes(); point[1] == 0 {
			key = k
		}
	}
	point, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	x, y := point[1:33], point[33:]
	for name, xb := range map[string][]byte{"padded": x, "leading zero cut": x[1:]} {
		// invoking public, its defined in auth.go
		pub, ok := jwk{Kty: "EC", Crv: "P-256", X: b64(xb), Y: b64(y)}.public().(*ecdsa.PublicKey)
		if !ok || !pub.Equal(&key.PublicKey) {
			t.Errorf("%s: got %v, want the generated key", name, pub)
		}
	}
	for name, k := range map[string]jwk{
		"off the curve":    {Kty: "EC", Crv: "P-256", X: b64([]byte{1}), Y: b64([]byte{1})},
		"at infinity":      {Kty: "EC", Crv: "P-256", X: b64([]byte{0}), Y: b64([]byte{0})},
		"too big":          {Kty: "EC", Crv: "P-256", X: b64(append([]byte{1}, x...)), Y: b64(y)},
		"unknown curve":    {Kty: "EC", Crv: "P-224", X: b64(x), Y: b64(y)},
		"empty coordinate": {Kty: "EC", Crv: "P-256", X: "", Y: b64(y)},
	} {
		if pub := k.public(); pub != nil {
			t.Errorf("%s: got a key", name)
		}
	}
}

// check that keys the chart replaces are used without a restart, and a file that cant be read keeps the last good keys
func TestVerifyFollowsNewKeys(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	v := testVerifier(t)
	next, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rotated := "Bearer " + mint(t, next, map[string]any{"alg": "ES256", "kid": "cluster-2"}, claimsNow(nil))
	if err := v.Verify(rotated); !errors.Is(err, errUnknownKey) {
		t.Fatalf("before the chart has the new key: %v", err)
	}
	// the cluster's key set during a rotation holds both
	writeKeys(t, v.KeysFile, jwkOf("cluster-1", &clusterKey().PublicKey), jwkOf("cluster-2", &next.PublicKey))
	if err := v.Verify(rotated); err != nil {
		t.Fatalf("after: %v", err)
	}
	if err := v.Verify("Bearer " + collectorToken(t)); err != nil {
		t.Fatalf("the old key during the rotation: %v", err)
	}
	if err := os.WriteFile(v.KeysFile, []byte("half a fi"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := v.Verify(rotated); err != nil {
		t.Fatalf("with the file unreadable the last keys were dropped: %v", err)
	}
}

// check that a submit without the collector's token is refused before its read: no lockdown even for a body that breaks the contract, nothing at ingest,
// and a locked-down gatekeeper tells a stranger nothing about the lockdown
func TestForgedSubmit(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, clean := shot(t, nil)
	_, bad := shot(t, planted)
	other := "Bearer " + mint(t, clusterKey(), map[string]any{"alg": "ES256", "kid": "cluster-1"},
		claimsNow(func(c map[string]any) { c["sub"] = "system:serviceaccount:setdrift:default" }))
	for name, authorization := range map[string]string{"no token": "", "another ServiceAccount's token": other, "a made-up token": "Bearer acme.shop.web"} {
		for what, body := range map[string][]byte{"a clean snapshot": clean, "a snapshot that breaks the contract": bad} {
			if code, id := r.postAs(body, authorization); code != http.StatusUnauthorized || id != "" {
				t.Fatalf("%s, %s: %d, lockdown %q", name, what, code, id)
			}
		}
	}
	if r.gate.Locked() != nil {
		t.Fatal("a forged submit locked the gatekeeper down")
	}
	if code, text := r.status(); code != http.StatusOK || !strings.HasPrefix(text, "ok") {
		t.Fatalf("status %d %q", code, text)
	}
	if n := len(r.received()); n != 0 {
		t.Fatalf("ingest got %d snapshots", n)
	}
	if !strings.Contains(r.log.String(), "isn't the collector's") || strings.Contains(r.log.String(), "acme.shop.web") || strings.Contains(r.log.String(), other[7:]) {
		t.Fatalf("the refusal isn't logged, or a token is:\n%s", r.log.String())
	}
	if h := r.gate.Health(); !strings.HasPrefix(h.LastError, "submit refused: ") {
		t.Fatalf("health doesn't say a submit was refused: %q", h.LastError)
	}
	// the collector still gets through, and once its locked down a stranger gets the same 401, not the lockdown
	if code, _ := r.post(clean); code != http.StatusOK {
		t.Fatalf("the collector's snapshot: %d", code)
	}
	if code, _ := r.post(bad); code != http.StatusLocked {
		t.Fatalf("the collector's bad snapshot: %d", code)
	}
	if code, id := r.postAs(clean, ""); code != http.StatusUnauthorized || id != "" {
		t.Fatalf("a stranger at a locked-down gatekeeper: %d, lockdown %q", code, id)
	}
	// a gatekeeper with no verifier refuses everything
	r.gate.Auth = nil
	if code, _ := r.post(clean); code != http.StatusUnauthorized {
		t.Fatalf("without a verifier: %d", code)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
