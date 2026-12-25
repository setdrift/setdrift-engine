// tells from a key, env var or flag name whether its value is a secret, and whether a value under such a name could be the secret itself

package redact

import (
	"regexp"
	"strings"
	"unicode"
)

// the name words secretName looks for
// secretSegments make a name secret-like wherever they are, like DB_PASSWORD or tokenValue
// lastSegments do only as the last word, like DB_PASS or SENTRY_DSN, since auth or cookie earlier in a name is usually about a setting, like authMethod or cookieDomain
// secretSuffixes end a word that runs words together, like pgpassword or clientsecret
// keyQualifiers make key secret-like as the word before it or run into it, like ENCRYPTION_KEY or storageAccountKey, a bare key is usually a lookup key, like a secretKeyRef's
// notValueSegments mean the value is about a secret rather than one, like secretName, tokenTTL, passwordFile or tokenSecretRef, when they come after the secret word
// before it they rule nothing out, trustStorePassword is a password, except the alwaysNotValue ones, Helm's existingSecret names a Secret and checksum/secret hashes one
// hash isnt one of them, a passwordHash or ADMIN_PASSWORD_HASH holds a hash that can be cracked, so its sent no more than the password
var (
	secretSegments = map[string]bool{
		"password": true, "passwd": true, "pwd": true, "secret": true, "token": true, "apikey": true,
		"credential": true, "credentials": true, "privatekey": true, "passphrase": true, "salt": true,
	}
	lastSegments = map[string]bool{
		"pass": true, "auth": true, "basicauth": true, "dsn": true, "sas": true, "cookie": true,
	}
	secretSuffixes = []string{
		"password", "passwd", "passphrase", "secret", "token", "apikey", "credential", "credentials",
	}
	keyQualifiers = map[string]bool{
		"api": true, "access": true, "private": true, "secret": true, "encryption": true, "encrypt": true,
		"signing": true, "sign": true, "storage": true, "account": true, "master": true, "client": true,
		"admin": true, "auth": true, "session": true, "hmac": true, "aes": true, "crypto": true,
		"license": true, "shared": true, "root": true, "jwt": true, "webhook": true, "sas": true,
		"subscription": true, "app": true, "cookie": true, "cipher": true, "ssh": true, "deploy": true,
		"gpg": true, "pgp": true, "write": true, "ingest": true, "service": true,
	}
	alwaysNotValue   = map[string]bool{"existing": true, "checksum": true, "digest": true}
	notValueSegments = map[string]bool{
		"name": true, "names": true, "ref": true, "refs": true, "selector": true, "file": true, "path": true,
		"dir": true, "mount": true, "ttl": true, "seconds": true, "duration": true, "expiry": true,
		"expiration": true, "lifetime": true, "policy": true, "type": true, "length": true, "mode": true,
		"enabled": true, "enable": true, "header": true, "issuer": true, "audience": true, "namespace": true,
		"endpoint": true, "existing": true, "rotation": true, "version": true, "kind": true, "env": true,
		"field": true, "store": true, "provider": true, "id": true, "url": true, "uri": true, "audiences": true,
		"required": true, "min": true, "max": true, "format": true, "source": true, "sources": true,
		"checksum": true, "digest": true, "method": true, "realm": true, "domain": true, "algorithm": true,
		"stdin": true, "prefix": true, "suffix": true, "count": true, "size": true, "strength": true,
		"issuers": true, "scope": true, "scopes": true, "iterations": true, "rounds": true, "cost": true, "bits": true,
		"regex": true, "pattern": true, "complexity": true, "history": true, "attempts": true, "retries": true,
		"timeout": true, "interval": true, "period": true, "level": true, "label": true, "labels": true,
		"helper": true, "helpers": true, "plugin": true, "plugins": true, "command": true, "providers": true,
		"port": true,
	}
)

// secretName takes a key or env var name and tells if it says its value is a secret
// one segment after the secret word that means the value is about a secret, like file or ref, rules the name out
// id is the exception right after secret, a Vault AppRole secret ID like VAULT_SECRET_ID is a credential
func secretName(name string) bool {
	// invoking segments to split the name into lower-case words, its defined below
	segs := segments(name)
	// dropping trailing numbers, so DB_PASS_2 ends in pass like DB_PASS
	for len(segs) > 0 && isDigits(segs[len(segs)-1]) {
		segs = segs[:len(segs)-1]
	}
	found := false
	// going through the words, looking for a secret word and for one that rules the name out
	for i, s := range segs {
		// checking if this word is id right after secret, if so its the secret ID and counts
		if s == "id" && i > 0 && strings.HasSuffix(segs[i-1], "secret") {
			found = true
			continue
		}
		// checking if this word means the value is about a secret and comes after the secret word, or always means that, if so the name isnt secret-like
		if notValueSegments[s] && (found || alwaysNotValue[s]) {
			return false
		}
		// invoking secretWord to check if this word, or it and the one before, make the name secret-like, its defined below
		if secretWord(segs, i) {
			found = true
		}
	}
	return found
}

// secretWord takes a name's words and one position and tells if the word there makes the name secret-like
func secretWord(segs []string, i int) bool {
	s := segs[i]
	last := i == len(segs)-1
	// checking the word on its own, as a secret word, a last word in last place, or a secret ID run together
	if secretSegments[s] || (last && lastSegments[s]) || s == "secretid" {
		return true
	}
	// checking if its key or ends in key after a qualifier, like signing key or storagekey
	if s == "key" && i > 0 && keyQualifiers[segs[i-1]] {
		return true
	}
	// checking if its a qualifier run into key, like encryptionkey
	if q, ok := strings.CutSuffix(s, "key"); ok && keyQualifiers[q] {
		return true
	}
	// checking if its words run together that end in a secret word, like pgpassword or clientsecret
	for _, suf := range secretSuffixes {
		// checking if the word ends in this one and has more before it
		if len(s) > len(suf) && strings.HasSuffix(s, suf) {
			return true
		}
	}
	// checking if its a last word run together that ends in pass or pwd, like dbpass or mysqlpwd, but not bypass or compass
	return last && (strings.HasSuffix(s, "pwd") || (len(s) > 4 && strings.HasSuffix(s, "pass") && !strings.HasSuffix(s, "ypass") && !strings.HasSuffix(s, "mpass")))
}

// isDigits tells if s is all digits, like the 2 of DB_PASS_2
func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// segments takes a name and splits it into lower-case words, so DB_PASSWORD, dbPassword and db-password all give [db password]
func segments(name string) []string {
	var out []string
	var cur []rune
	// flush ends the current word and adds it to out
	flush := func() {
		// checking if a word was started, so empty words are never added
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(name)
	// going through the name one rune at a time
	for i, r := range runes {
		// checking where a word ends, at a separator or where a lower-case letter is followed by an upper-case one
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && i > 0 && unicode.IsLower(runes[i-1]):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return out
}

// objectName matches a Kubernetes object name with a dash in it, like shop-db-creds, the shape of a Secret's name
// each part between dashes is shorter than minLongSegment, a long random run with a dash in it isnt taken for a name
var objectName = regexp.MustCompile(`^[a-z0-9]{1,15}(?:-[a-z0-9]{1,15})+$`)

// secretObjectName takes a name thats secret-like and the value under it, and tells if the value names a Secret rather than holding one
// a name ending in secret with a value shaped like an object name, --key-secret=setdrift-agent-key, is a reference, a password or token under such a name isnt
func secretObjectName(name, value string) bool {
	segs := segments(name)
	return len(segs) > 0 && (segs[len(segs)-1] == "secret" || segs[len(segs)-1] == "secrets") && objectName.MatchString(value)
}

// namedSecret takes a name and the value under it and tells if the name is secret-like and the value could be the secret
func namedSecret(name, value string) bool {
	return secretName(name) && plausibleValue(value) && !secretObjectName(name, value)
}

// reference matches a value that only points at a variable or template, $(VAR), ${VAR}, {{ .x }} or <%= x %>, never a secret itself
// a bare $ word isnt one, $uperS3cret could be a password as easily as a shell variable
// Argo CD's $secret:key and $dex.github.clientSecret, a lower-case word then dotted or colon parts, are references too, its argocd-cm would be kept out of the applied set otherwise
// so are Grafana's $__file{/etc/secrets/x}, $__env{X} and $__vault{x}, which read the value from a file, a variable or Vault when Grafana starts
var reference = regexp.MustCompile(`^(?:\$\([A-Za-z_][A-Za-z0-9_.-]*\)|\$\{[A-Za-z_][A-Za-z0-9_.:-]*(?:[:]?[-=?+][^{}]*)?\}|\$[a-z][a-z0-9_-]*(?:[.:][A-Za-z0-9_-]+)+|\$__(?:file|env|vault)\{[^{}]*\}|\{\{.*\}\}|<%.*%>)$`)

// pointer matches a value that names a secret kept in a cloud secret manager, which points at the value rather than holding it
// an AWS Secrets Manager, Parameter Store or KMS ARN, an Azure Key Vault URI, and a Google Secret Manager secret or version
var pointer = regexp.MustCompile(`^(?:arn:aws[a-z-]*:(?:secretsmanager|ssm|kms):[A-Za-z0-9:/_+=.@!-]+|https://[a-z0-9-]+\.vault\.(?:azure\.net|azure\.cn|usgovcloudapi\.net)(?::443)?(?:/[A-Za-z0-9/_.-]*)?|(?:projects/[a-z0-9-]+/)?(?:locations/[a-z0-9-]+/)?secrets/[A-Za-z0-9_-]+(?:/versions/(?:latest|\d+))?)$`)

// filePath matches an absolute file path in lower case, like /run/secrets/db, which points at a secret rather than holding one
var filePath = regexp.MustCompile(`^(?:/[a-z0-9._-]+)+/?$`)

// plausibleValue takes a value under a secret-like name and tells if it may be the secret itself, rather than empty, a flag, or a reference to a variable or template
// only a whole value thats a reference is skipped, a password that starts with $ or a hash like $2b$ is still a value
func plausibleValue(v string) bool {
	v = strings.TrimSpace(v)
	// checking if its empty, a well-known non-secret word like true or changeme, or the placeholder itself
	switch strings.ToLower(v) {
	case "", "true", "false", "yes", "no", "null", "none", "nil", "changeme", "on", "off", "required", "optional", "disabled", "enabled", strings.ToLower(Placeholder):
		return false
	}
	return len(v) >= 4 && !reference.MatchString(v) && !pointer.MatchString(v) && !filePath.MatchString(v)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
