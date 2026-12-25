// checks that a submit comes from the collector: a projected ServiceAccount token made for the gatekeeper, verified offline against the cluster's public signing keys
// the gatekeeper has no route to the API server and no token of its own, so it never asks the cluster, the keys come from the chart at install

package gatekeeper

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"sync"
	"time"
)

// the limits of a token and a key file, a real token is about 1.5 KiB and a real key set a few
const (
	maxToken    = 8 << 10
	maxKeysFile = 256 << 10
	// how far the gatekeeper's clock may be behind the API server's before a new token counts as not valid yet
	clockLeeway = time.Minute
)

// the reasons a submit isnt the collector's, fixed texts for the gatekeeper's log, none holds any part of a token
var (
	errNoToken     = errors.New("no token")
	errBadToken    = errors.New("not a ServiceAccount token")
	errUnknownKey  = errors.New("signed by a key that isn't one of the cluster's signing keys the chart was given: if the cluster rotated them, helm upgrade with the new keys")
	errBadSig      = errors.New("signature doesn't verify")
	errExpired     = errors.New("token expired or not valid yet")
	errWrongAud    = errors.New("token isn't for the gatekeeper")
	errWrongSender = errors.New("token isn't the collector's ServiceAccount")
)

// Verifier checks the token on a submit
type Verifier struct {
	// KeysFile holds the cluster's public signing keys as a JWKS, what kubectl get --raw /openid/v1/jwks prints
	KeysFile string
	// Audience is who the token must be made for, the collector's projected token names it
	Audience string
	// Subject is the collector, system:serviceaccount:<namespace>:<name>
	Subject string
	// the clock, time.Now outside tests
	Now func() time.Time

	mu   sync.Mutex
	keys []signingKey
}

// signingKey is one public key of the cluster's
type signingKey struct {
	id  string
	key crypto.PublicKey
}

// jwk is one key of a JWKS, RSA or elliptic curve
type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// Load reads the key file, cmd/gatekeeper calls it at start so a gatekeeper without keys never runs
// Verify reads it again on each submit, so keys the chart replaced are picked up without a restart, and keeps the last good set when the file cant be read
func (v *Verifier) Load() error {
	b, err := os.ReadFile(v.KeysFile)
	if err != nil {
		return err
	}
	if len(b) > maxKeysFile {
		return errors.New("the key file is too large to be a key set")
	}
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(b, &set); err != nil {
		return fmt.Errorf("the key file isn't a JWKS: %w", err)
	}
	var keys []signingKey
	for _, k := range set.Keys {
		// a key of a kind the gatekeeper doesnt verify is skipped, the rest still count
		if pub := k.public(); pub != nil {
			keys = append(keys, signingKey{id: k.Kid, key: pub})
		}
	}
	if len(keys) == 0 {
		return errors.New("the key file holds no RSA or elliptic curve key")
	}
	v.mu.Lock()
	v.keys = keys
	v.mu.Unlock()
	return nil
}

// public gives back the key a JWK describes, nil for one the gatekeeper doesnt verify with
func (k jwk) public() crypto.PublicKey {
	num := func(s string) *big.Int {
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil || len(b) == 0 {
			return nil
		}
		return new(big.Int).SetBytes(b)
	}
	switch k.Kty {
	case "RSA":
		n, e := num(k.N), num(k.E)
		// checking the size, a short RSA key can be forged against
		if n == nil || e == nil || n.BitLen() < 2048 || !e.IsInt64() || e.Int64() < 3 || e.Int64() > 1<<31-1 {
			return nil
		}
		return &rsa.PublicKey{N: n, E: int(e.Int64())}
	case "EC":
		curve := map[string]elliptic.Curve{"P-256": elliptic.P256(), "P-384": elliptic.P384(), "P-521": elliptic.P521()}[k.Crv]
		x, y := num(k.X), num(k.Y)
		if curve == nil || x == nil || y == nil {
			return nil
		}
		// building the uncompressed point, 0x04 then X and Y each padded to the curve's size, a coordinate too big for it cant be on the curve
		size := (curve.Params().BitSize + 7) / 8
		if x.BitLen() > size*8 || y.BitLen() > size*8 {
			return nil
		}
		point := make([]byte, 1+2*size)
		point[0] = 4
		x.FillBytes(point[1 : 1+size])
		y.FillBytes(point[1+size:])
		// invoking ecdsa.ParseUncompressedPublicKey, which fails for a point thats not on the curve or is the point at infinity
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, point)
		if err != nil {
			return nil
		}
		return pub
	}
	return nil
}

// Verify takes a request's Authorization header and gives back nil when it carries the collector's token for the gatekeeper, and one of the reasons above otherwise
func (v *Verifier) Verify(header string) error {
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || token == "" {
		return errNoToken
	}
	parts := strings.Split(token, ".")
	if len(token) > maxToken || len(parts) != 3 {
		return errBadToken
	}
	var head struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	var claims struct {
		Sub string          `json:"sub"`
		Aud json.RawMessage `json:"aud"`
		Exp float64         `json:"exp"`
		Nbf float64         `json:"nbf"`
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || decodePart(parts[0], &head) != nil || decodePart(parts[1], &claims) != nil {
		return errBadToken
	}
	// the signature first, a claim means nothing until the cluster's key vouches for it
	// the key file is read again, a failure keeps the keys already loaded
	_ = v.Load()
	v.mu.Lock()
	keys := v.keys
	v.mu.Unlock()
	known, verified := false, false
	for _, k := range keys {
		// checking if the token names a key, if so only that one is tried
		if head.Kid != "" && k.id != head.Kid {
			continue
		}
		known = true
		if verifies(head.Alg, k.key, parts[0]+"."+parts[1], sig) {
			verified = true
			break
		}
	}
	switch {
	case !known:
		return errUnknownKey
	case !verified:
		return errBadSig
	}
	now := time.Now()
	if v.Now != nil {
		now = v.Now()
	}
	// checking the times, a token with no expiry is refused, the kubelet's always have one
	if claims.Exp <= 0 || !now.Before(time.Unix(int64(claims.Exp), 0)) || now.Add(clockLeeway).Before(time.Unix(int64(claims.Nbf), 0)) {
		return errExpired
	}
	if !audienceHas(claims.Aud, v.Audience) {
		return errWrongAud
	}
	if claims.Sub != v.Subject {
		return errWrongSender
	}
	return nil
}

// decodePart decodes one base64url JSON part of a token into out
func decodePart(part string, out any) error {
	b, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// audienceHas tells if a token's aud claim, one string or a list, names want
func audienceHas(aud json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(aud, &one) == nil {
		return one == want && want != ""
	}
	var many []string
	if json.Unmarshal(aud, &many) != nil {
		return false
	}
	for _, a := range many {
		if a == want && want != "" {
			return true
		}
	}
	return false
}

// verifies tells if sig is key's signature over signed with the algorithm the token names
// only the algorithms a cluster signs ServiceAccount tokens with, and only with a key of the matching kind, so a token cant pick "none" or pass a public key off as an HMAC secret
func verifies(alg string, key crypto.PublicKey, signed string, sig []byte) bool {
	switch k := key.(type) {
	case *rsa.PublicKey:
		if alg != "RS256" {
			return false
		}
		sum := sha256.Sum256([]byte(signed))
		return rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig) == nil
	case *ecdsa.PublicKey:
		var sum []byte
		switch {
		case alg == "ES256" && k.Curve == elliptic.P256():
			s := sha256.Sum256([]byte(signed))
			sum = s[:]
		case alg == "ES384" && k.Curve == elliptic.P384():
			s := sha512.Sum384([]byte(signed))
			sum = s[:]
		case alg == "ES512" && k.Curve == elliptic.P521():
			s := sha512.Sum512([]byte(signed))
			sum = s[:]
		default:
			return false
		}
		// a JWT's ECDSA signature is r and s side by side, each the curve's size
		size := (k.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*size {
			return false
		}
		return ecdsa.Verify(k, sum, new(big.Int).SetBytes(sig[:size]), new(big.Int).SetBytes(sig[size:]))
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
