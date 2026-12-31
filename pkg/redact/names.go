// tells from a key, env var or flag name whether its value is a secret, and whether a value under such a name could be the secret itself

package redact

import (
	"encoding/base64"
	"encoding/hex"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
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
		"pass": true, "pw": true, "auth": true, "basicauth": true, "dsn": true, "sas": true, "cookie": true,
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
		"port": true, "location": true,
	}
)

// secretName takes a key or env var name and tells if it says its value is a secret
// one segment after the secret word that means the value is about a secret, like file or ref, rules the name out
// id is the exception right after secret, a Vault AppRole secret ID like VAULT_SECRET_ID is a credential
func secretName(name string) bool {
	// invoking segments to split the name into lower-case words, its defined below, and credentialSegments to judge them
	return credentialSegments(segments(name))
}

// credentialSegments tells if a name's lower-case words say its value is a secret, as secretName does for the name
// CredentialName judges a CRD field's words by it too, so redaction and the role syncer read one list
func credentialSegments(segs []string) bool {
	// dropping trailing numbers, so DB_PASS_2 ends in pass like DB_PASS
	for len(segs) > 0 && isDigits(segs[len(segs)-1]) {
		segs = segs[:len(segs)-1]
	}
	// checking if its a name known to hold no secret despite its words, like etcd's initial-cluster-token
	if notSecretNames[strings.Join(segs, " ")] {
		return false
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

// notSecretNames are names, as their words, whose secret word doesnt make them secret
// etcd's --initial-cluster-token only keeps two clusters from joining by mistake while they bootstrap, its docs say its no credential
var notSecretNames = map[string]bool{"initial cluster token": true}

// secretWord takes a name's words and one position and tells if the word there makes the name secret-like
func secretWord(segs []string, i int) bool {
	s := segs[i]
	last := i == len(segs)-1
	// checking the word on its own, as a secret word, a last word in last place, or a secret ID run together
	if secretSegments[s] || (last && lastSegments[s]) || s == "secretid" {
		return true
	}
	// checking if its password written as two words, like adminPassWord
	if s == "word" && i > 0 && segs[i-1] == "pass" {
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
	// invoking folded so a name written with letters that look like Latin ones, like pаssword with a Cyrillic а, reads as it looks, its defined in candidate.go
	runes := []rune(folded(name))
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

// webhookAddress tells if a name says its value is a webhook URL and the URL ends in a token, on any host outside the cluster
func webhookAddress(name, value string) bool {
	segs := segments(name)
	if len(segs) < 2 || segs[len(segs)-1] != "url" || segs[len(segs)-2] != "webhook" {
		return false
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || inCluster(u.Host) {
		return false
	}
	last := u.Path[strings.LastIndexByte(u.Path, '/')+1:]
	// invoking drawnAtRandom for a token that happens to lack a digit or a case, its defined in drawn.go
	return len(last) >= 8 && strings.ContainsAny(last, "0123456789") && mixedCase(last) || drawnAtRandom(last)
}

// secretObjectName takes a name thats secret-like and the value under it, and tells if the value names a Secret rather than holding one
// a name ending in secret with a value shaped like an object name, --key-secret=setdrift-agent-key, is a reference, a password or token under such a name isnt
func secretObjectName(name, value string) bool {
	segs := segments(name)
	return len(segs) > 0 && (segs[len(segs)-1] == "secret" || segs[len(segs)-1] == "secrets") && objectName.MatchString(value)
}

// namedSecret takes a name and the value under it and tells if the name is secret-like and the value could be the secret
// invoking fillIn, constantStandIn and namedPlace to rule out a stand-in, one that repeats the name and a place the name says it holds, theyre defined below
// invoking sipHashKey for a SipHash key, a name secretName doesnt take for secret-like, its defined below
func namedSecret(name, value string) bool {
	if sipHashKey(name, value) || webhookAddress(name, value) {
		return true
	}
	return secretName(name) && plausibleValue(value) && !secretObjectName(name, value) && !fillIn(name, value) && !constantStandIn(name, value) && !namedPlace(name, value)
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

// fillInLeads start a stand-in in words, your-api-key or replace-db-password, fillInEnds end one, and fillInMiddles may come between, at most two
// fillInAngleWords are the words a stand-in in angle brackets is made of, with fillInMiddles and the name's own words, like <insert-token-here> or <SHOP_DB_PASSWORD> under SHOP_DB_PASSWORD
// Argo CD's redis config holds replace-default-auth, which its start script replaces with the password from the Secret
var (
	fillInLeads      = map[string]bool{"your": true, "replace": true}
	fillInEnds       = map[string]bool{"password": true, "token": true, "key": true, "secret": true, "apikey": true, "auth": true}
	fillInMiddles    = map[string]bool{"own": true, "real": true, "actual": true, "api": true, "access": true, "db": true, "admin": true, "app": true, "value": true, "here": true, "default": true}
	fillInAngleWords = map[string]bool{"insert": true, "enter": true, "your": true, "password": true, "token": true, "key": true, "secret": true, "here": true, "value": true}
	fillInAngle      = regexp.MustCompile(`^(?:<([A-Za-z]+(?:[-_ ][A-Za-z]+)*)>|<<([A-Za-z]+(?:[-_ ][A-Za-z]+)*)>>)$`)
	fillInMask       = regexp.MustCompile(`^(?:x{4,}|X{4,}|\*{4,})$`)
)

// plausibleValue takes a value under a secret-like name and tells if it may be the secret itself, rather than empty, a flag, or a reference to a variable or template
// only a whole value thats a reference is skipped, a password that starts with $ or a hash like $2b$ is still a value
func plausibleValue(v string) bool {
	v = strings.TrimSpace(v)
	// checking if its empty, a well-known non-secret word like true or changeme, or the placeholder itself
	switch strings.ToLower(v) {
	case "", "true", "false", "yes", "no", "null", "none", "nil", "changeme", "on", "off", "required", "optional", "disabled", "enabled", strings.ToLower(Placeholder):
		return false
	}
	// invoking fillIn to rule out a stand-in to fill in, its defined below
	return len(v) >= 4 && !reference.MatchString(v) && !pointer.MatchString(v) && !filePath.MatchString(v) && !fillIn("", v)
}

// fillIn takes the name a value is under, or empty, and the value, and tells if the value is a stand-in to fill in rather than a secret
// its all lower or all upper case, never mixed, and one of replace-me, a mask like xxxxx, your-api-key or replace-db-password with at most two middle words
// that are fillInMiddles or the name's own words, or <redacted>, or up to four words in angle brackets each of fillInAngleWords, fillInMiddles or the name
func fillIn(name, v string) bool {
	// checking if its replace-me or a mask
	switch v {
	case "replace-me", "replace_me", "REPLACE_ME":
		return true
	}
	if fillInMask.MatchString(v) {
		return true
	}
	lower := strings.ToLower(v)
	// checking if its mixed case, a stand-in is written in one case
	if v != lower && v != strings.ToUpper(v) {
		return false
	}
	// checking if its in angle brackets, if so it must hold a placeholder word
	// checking if its in angle brackets, if so its <redacted>, or at most four words that are each a placeholder word, a middle word or a word of the name
	if lower == "<redacted>" {
		return true
	}
	if m := fillInAngle.FindStringSubmatch(lower); m != nil {
		words := strings.FieldsFunc(m[1]+m[2], func(r rune) bool { return r == '-' || r == '_' || r == ' ' })
		own := segments(name)
		return len(words) <= 4 && !slices.ContainsFunc(words, func(w string) bool { return !fillInAngleWords[w] && !fillInMiddles[w] && !slices.Contains(own, w) })
	}
	words := strings.FieldsFunc(lower, func(r rune) bool { return r == '-' || r == '_' })
	// checking if it reads as words of letters, dropping a here at the end
	if len(words) > 0 && words[len(words)-1] == "here" {
		words = words[:len(words)-1]
	}
	if len(words) < 2 || !fillInLeads[words[0]] {
		return false
	}
	last := words[len(words)-1]
	middle := words[1 : len(words)-1]
	// checking if it ends in api key, the api is then the end, not a middle word
	if last == "key" && len(middle) > 0 && middle[len(middle)-1] == "api" {
		middle = middle[:len(middle)-1]
	}
	// checking if it ends in a secret word and has at most two middle words
	if !fillInEnds[last] || len(middle) > 2 {
		return false
	}
	own := segments(name)
	// going through the middle words, each must be a usual one or a word of the name
	for _, w := range middle {
		if !fillInMiddles[w] && !slices.Contains(own, w) {
			return false
		}
	}
	return true
}

// constantName matches a value written like an env var name with letters only, like MY_AWS_SECRET_ACCESS_KEY
// constantLeads are the words that may come before the name in it
var (
	constantName  = regexp.MustCompile(`^[A-Z]+(?:_[A-Z]+)+$`)
	constantLeads = map[string]bool{"my": true, "your": true, "the": true, "some": true, "enter": true, "insert": true}
)

// constantStandIn tells if value is the name written back as a constant, MY_AWS_SECRET_ACCESS_KEY under AWS_SECRET_ACCESS_KEY
// the value ends with all of the name's words, of which there are two or more, and only constantLeads or the name's own words come before them
// SHOP_PROD_DB_PASSWORD under DB_PASSWORD and DJANGO_SECRET_KEY_PROD under SECRET_KEY dont count
func constantStandIn(name, value string) bool {
	want := segments(name)
	// checking if its letters in capitals joined by underscores, and the name has two words or more
	if !constantName.MatchString(value) || len(want) < 2 {
		return false
	}
	got := segments(value)
	// checking if the value ends with the name's words
	if len(got) < len(want) || !slices.Equal(got[len(got)-len(want):], want) {
		return false
	}
	// going through the words before, each must be a lead or a word of the name
	for _, w := range got[:len(got)-len(want)] {
		if !constantLeads[w] && !slices.Contains(want, w) {
			return false
		}
	}
	return true
}

// namedPlace tells if value is a place the name says it holds, rather than a secret
// a URL with no credential under a name whose only secret word is auth or dsn, like additional_auth, a path or URI under a name ending in resource, like COCO_SECRET_RESOURCE,
// and a credential file's path under GOOGLE_APPLICATION_CREDENTIALS
// a name with password, token, secret, key, apikey or credential in it otherwise never has its value ruled out this way
func namedPlace(name, value string) bool {
	segs := segments(name)
	// checking if the name has any words
	if len(segs) == 0 {
		return false
	}
	// checking if its Google's variable for the path of a credential file, and the value is that path, invoking credentialPath, its defined below
	if strings.Join(segs, " ") == "google application credentials" {
		return credentialPath(value)
	}
	last := segs[len(segs)-1]
	// checking if the name ends in resource, a secret resource names where the secret is, so a path or URI isnt one
	// a URI or an absolute path with two parts or more, like kbs:///default/shop-key, whose parts arent token-like
	if last == "resource" {
		path := value
		// checking if its a URI, if so the path is what follows its scheme
		if _, rest, ok := strings.Cut(value, "://"); ok {
			path = "/" + strings.TrimLeft(rest, "/")
		}
		parts := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
		return strings.HasPrefix(path, "/") && len(parts) >= 2 && !randomLooking(value) && placeParts(parts)
	}
	// checking if the name's last word is auth or dsn and no word before it is a secret word, invoking secretWord, its defined above
	if last != "auth" && last != "basicauth" && last != "dsn" {
		return false
	}
	// going through the words before the last
	for i := range len(segs) - 1 {
		if secretWord(segs, i) {
			return false
		}
	}
	// invoking plainURL to check its a URL with no credential, its defined below
	return plainURL(value)
}

// mixedFilePath matches an absolute path after two lower-case folders, its group is the file name, like serviceAccountKey or key.json
// camelWords matches a file name of letters only in camel case, an extension matches one after a dot
var (
	mixedFilePath = regexp.MustCompile(`^(?:/[a-z0-9._-]+){2,}/([A-Za-z0-9._-]+)$`)
	camelWords    = regexp.MustCompile(`^[a-z]+(?:[A-Z][a-z]+)+$`)
	extension     = regexp.MustCompile(`^[A-Za-z0-9_-]+\.(?:json|pem|key|crt|p12|pfx|txt|ya?ml)$`)
)

// credentialPath tells if v is the path of a credential file, its name camel-case letters like serviceAccountKey or with an extension like key.json
// never one of 40 characters, the length of an AWS secret key, which can hold slashes
func credentialPath(v string) bool {
	m := mixedFilePath.FindStringSubmatch(v)
	return m != nil && len(v) != 40 && (camelWords.MatchString(m[1]) || extension.MatchString(m[1]))
}

// urlShape matches a URL with no user, password, query or fragment, like http://10.0.0.1:8080/auth/check, its groups are the host and the path
var urlShape = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://([A-Za-z0-9.:\[\]-]*)((?:/[A-Za-z0-9._~-]*)*)$`)

// plainURL tells if v is a URL that names a place and holds no credential
// a URL with a password or a token in its query is caught by the patterns first, a host or path part that could be a token means it may be the secret
func plainURL(v string) bool {
	m := urlShape.FindStringSubmatch(v)
	// checking if its a URL with nothing but a host and a path
	if m == nil {
		return false
	}
	// invoking splitHost to take the port off, a host or port that isnt one, like redis://shop:hunter2hunter2, means it may hold the secret, its defined below
	host, ok := splitHost(m[1])
	if !ok {
		return false
	}
	// checking if its an ntfy topic, the topic is what lets anyone publish to it
	if host == "ntfy.sh" || strings.HasPrefix(host, "ntfy.") {
		return false
	}
	// going through the host's labels, a mixed-case or random one could be the secret, like shop://Hunter2Hunter2, an IPv6 address in brackets has none
	for _, label := range strings.FieldsFunc(strings.Trim(host, "[]"), func(r rune) bool { return r == '.' || (r == ':' && !strings.HasPrefix(host, "[")) }) {
		// invoking mixedCaseWord and randomLooking, theyre defined below and in entropy.go
		if mixedCaseWord(label) || randomLooking(label) || digitCount(label) >= 8 {
			return false
		}
	}
	// invoking placeParts to check the path's parts, its defined below
	return placeParts(strings.Split(m[2], "/"))
}

// splitHost takes a URL's authority, a host with an optional port, and gives back the host, and false when its not one
// the port is 1 to 5 digits up to 65535, and a host in brackets is an IPv6 address, redis://[fd00::12]:6379 is one, redis://[shop:hunter2hunter2] isnt
func splitHost(authority string) (string, bool) {
	host, port := authority, ""
	// checking if the host is in brackets
	if strings.HasPrefix(authority, "[") {
		end := strings.IndexByte(authority, ']')
		// checking if the brackets close on an IP address
		if end < 0 || net.ParseIP(authority[1:end]) == nil {
			return "", false
		}
		host, port = authority[:end+1], authority[end+1:]
		// checking if anything but a port follows the brackets
		if port != "" && port[0] != ':' {
			return "", false
		}
	} else if i := strings.IndexByte(authority, ':'); i >= 0 {
		host, port = authority[:i], authority[i:]
	}
	// checking if theres no port
	if port == "" {
		return host, true
	}
	n, err := strconv.Atoi(port[1:])
	return host, err == nil && len(port) >= 2 && len(port) <= 6 && digitCount(port[1:]) == len(port)-1 && n >= 0 && n <= 65535
}

// placeParts takes the parts of a path and tells if none of them could be a token
// a part could be when its mixed case, 12 or more characters, holds 8 or more digits or looks random, or when 3 or more are short and mix letters and digits, like /ab12/cd34/ef56
func placeParts(parts []string) bool {
	short := 0
	// going through the parts
	for _, p := range parts {
		// checking if this part could be a token
		if mixedCaseWord(p) || len(p) >= 12 || digitCount(p) >= 8 || randomLooking(p) {
			return false
		}
		// checking if its short and mixes letters and digits
		if p != "" && digitCount(p) > 0 && strings.IndexFunc(p, unicode.IsLetter) >= 0 {
			short++
		}
	}
	return short < 3
}

// mixedCaseWord tells if s has both upper-case and lower-case letters
func mixedCaseWord(s string) bool {
	return strings.IndexFunc(s, unicode.IsUpper) >= 0 && strings.IndexFunc(s, unicode.IsLower) >= 0
}

// digitCount counts the digits in s
func digitCount(s string) int {
	n := 0
	// going through the bytes, counting digits
	for i := range len(s) {
		if s[i] >= '0' && s[i] <= '9' {
			n++
		}
	}
	return n
}

// sipKeyWords are the words that may follow siphash in a name for its key, SIPHASH_KEY, SIPHASH_SEED or SIPHASH_K0, or none, SIPHASH alone
var sipKeyWords = map[string]bool{"": true, "key": true, "keys": true, "seed": true, "k0": true, "k1": true}

// sipHashKey takes a name and its value and tells if its a SipHash key, SipHash is a keyed hash so a value under SIPHASH or sipHashKey is the key rather than a digest
// the value must be hex or base64 of 8 bytes or more, so a setting like SIPHASH_ROUNDS=2-4, SIPHASH=13 or an algorithm name like SipHash-2-4 isnt one
func sipHashKey(name, value string) bool {
	segs := segments(name)
	// going through the words, looking for siphash, or sip then hash, followed by a key word or nothing
	for i, s := range segs {
		next := i + 1
		// checking if its sip then hash, if so the word after hash is the next one
		if s == "sip" && next < len(segs) && segs[next] == "hash" {
			next++
		} else if s != "siphash" {
			continue
		}
		rest := ""
		// checking if theres one more word, a name with more than one after siphash, like siphash_output_length, isnt the key
		if next < len(segs) {
			rest = segs[next]
			if next+1 < len(segs) {
				return false
			}
		}
		return sipKeyWords[rest] && keyBytes(value) >= 8
	}
	return false
}

// keyBytes gives back how many bytes a key in hex or base64 holds, 0 when its neither
func keyBytes(v string) int {
	// checking if its hex
	if b, err := hex.DecodeString(v); err == nil {
		return len(b)
	}
	// checking if its base64, padded or not, of something that isnt text, a word like siphash24 decodes to text
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(v); err == nil && len(v) >= 16 && !printable(string(b)) {
			return len(b)
		}
	}
	return 0
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
