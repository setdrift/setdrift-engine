// tells from a CRD field's name whether its value is a credential, for the role syncer, by redaction's own word list plus words only a schema needs

package redact

import (
	"slices"
	"strings"
)

// CredentialName tells if a field, key or env var name says its value is a credential, like password, apiKey, client_secret, tlsKey or connectionString,
// by its words in any case and with any separator, and not a name that's about one, like passwordSecretRef or tokenTTL
// it judges the words by credentialSegments, the one list redaction uses, after schemaSegments puts schema-only words as the credential word they stand for
// a plural counts as its word does, like tokens or apiKeys, since a schema's list of them holds as many credentials
func CredentialName(name string) bool {
	return credentialSegments(schemaSegments(segments(name))) ||
		(len(name) > 1 && strings.HasSuffix(name, "s") && credentialSegments(schemaSegments(segments(name[:len(name)-1]))))
}

// schemaWords are words a schema field can name a credential by that redaction doesn't judge on their own: pw for a password, pem and key data for a private key,
// and a connection string, kubeconfig, bearer, authorization, PAT, JWK, OTP, or a database's or webhook's URL, which hold a password or a token
// each stands in for the credential word, so the words after it still rule the name out, like pemFile or webhookUrlSecretRef
var schemaWords = map[string]string{
	"pw": "password", "pem": "privatekey", "keydata": "privatekey", "databaseurl": "credential", "webhookurl": "credential",
	"connectionstring": "credential", "kubeconfig": "credential", "bearer": "token", "authorization": "credential",
	"pat": "token", "jwk": "privatekey", "otp": "secret",
	// an encoding, encoder or hasher says how a credential is written, like passwordEncoding or PEM_ENCODING, so it rules the name out as format does
	"encoding": "format", "encoder": "format", "encoders": "format", "hasher": "format",
}

// schemaPairs are schemaWords written as two words, like passWord, key_data or tlsKey
var schemaPairs = map[[2]string]string{
	{"pass", "word"}: "password", {"key", "data"}: "privatekey", {"database", "url"}: "credential", {"webhook", "url"}: "credential",
	{"connection", "string"}: "credential", {"kube", "config"}: "credential", {"tls", "key"}: "privatekey", {"cert", "key"}: "privatekey",
	{"certificate", "key"}: "privatekey",
}

// certificateWords before pem make it a certificate's file, like caPem, root-cert.pem or chain.pem, not a private key's
var certificateWords = map[string]bool{"ca": true, "cert": true, "crt": true, "root": true, "chain": true, "bundle": true, "public": true}

// schemaSegments gives back a name's words with each of schemaWords and schemaPairs put as the credential word it stands for, and a last word seed as a secret,
// as a walletSeed holds one; pem after a certificate word stays as it is
func schemaSegments(segs []string) []string {
	out := make([]string, 0, len(segs))
	for i := 0; i < len(segs); i++ {
		if segs[i] == "pem" && i > 0 && certificateWords[segs[i-1]] {
			out = append(out, segs[i])
			continue
		}
		if segs[i] == "seed" && i == len(segs)-1 {
			out = append(out, "secret")
			continue
		}
		if i+1 < len(segs) {
			if w, ok := schemaPairs[[2]string{segs[i], segs[i+1]}]; ok {
				out = append(out, w)
				i++
				continue
			}
		}
		if w, ok := schemaWords[segs[i]]; ok {
			out = append(out, w)
			continue
		}
		out = append(out, segs[i])
	}
	return out
}

// pointerWords end a name that points to where a credential is kept rather than holding it, like secretRef, secretName or keyFile
var pointerWords = map[string]bool{"ref": true, "refs": true, "name": true, "names": true, "selector": true, "file": true, "path": true}

// CredentialPointer tells if a field name points to a credential kept elsewhere, like secretRef, passwordSecretRef, secretName, keyFile or existingSecret,
// by its last word, or existing as its first with secret after it, as Helm's existingSecret and existingSecretPasswordKey name a Secret and a key in it;
// existingToken or existingPassword could hold the value itself, so they don't count
// the role syncer lets such a field through, but takes every string under it for a credential unless it points too
func CredentialPointer(name string) bool {
	segs := segments(name)
	return len(segs) > 0 && (pointerWords[segs[len(segs)-1]] || (segs[0] == "existing" && slices.ContainsFunc(segs[1:], func(w string) bool { return w == "secret" || w == "secrets" })))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
