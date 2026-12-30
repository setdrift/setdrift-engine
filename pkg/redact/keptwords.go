// makes the words Scrub keeps around an error safe, the words SetDrift's own errors put around what they wrap, which can quote a value the code was given
// its Message, then the shapes a credential has in such words that Message, made for text an API server sent, leaves: a long hex or random token on its own, a URL's query with no scheme before it, userinfo with no scheme, and a password after a space

package redact

import (
	"regexp"
	"strings"
)

var (
	// query is a query after a path or a host with no scheme, like /blob?sv=2020&sig=x, its group is what comes before the ?
	query = regexp.MustCompile(`([^\s"'<>?]*)\?[^\s"'<>?]*=[^\s"'<>]*`)
	// signedKey is a URL signature's key and value, like ?sig=x, &sig=x or X-Amz-Signature=x on its own
	signedKey = regexp.MustCompile(`(?i)((?:^|[\s?&;,"'(])(?:sig|signature|x-amz-signature|x-amz-credential|x-amz-security-token|x-goog-signature|x-goog-credential|skoid|sktid)=)[^\s&;,"'<>)]*`)
	// bareUserinfo is userinfo with no scheme before it, a user and a password then an @ and the host, the groups are what comes before it and the host
	bareUserinfo = regexp.MustCompile(`(^|[\s"'(=<,])[^\s:/@"'<>]+:[^\s/@"'<>]+@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*(?::[0-9]{1,5})?)`)
	// digestHost is a host bareUserinfo found that is an image digest's algorithm, like the sha256 of shop:1.0@sha256:x, which is no userinfo
	digestHost = regexp.MustCompile(`(?i)^sha(?:1|224|256|384|512)$`)
	// spacedPassword is a password's key with its value after a space, password hunter2, the group is the key with the space
	spacedPassword = regexp.MustCompile(`(?i)(\b(?:passw(?:or)?d|passphrase|pwd)\s+)(\S+)`)
	// digest is a hash with its algorithm in front, like sha256:<hex> or an image's @sha256:<hex>, which is public, never a credential
	digest = regexp.MustCompile(`(?i)(?:^|[@:/=])sha(?:1|224|256|384|512)[:-][0-9a-f]+$`)
)

// passwordWords are the words after password that are SetDrift's own wording, never its value, like password is wrong or password for the user
var passwordWords = map[string]bool{
	"is": true, "was": true, "for": true, "of": true, "in": true, "on": true, "to": true, "from": true, "not": true, "and": true, "or": true,
	"the": true, "a": true, "an": true, "must": true, "cannot": true, "can't": true, "isn't": true, "wasn't": true, "doesn't": true, "has": true,
	"had": true, "missing": true, "required": true, "expired": true, "invalid": true, "empty": true, "set": true, "unset": true, "file": true,
	"field": true, "key": true, "policy": true, "change": true, "changed": true, "reset": true, "length": true, "too": true, "with": true,
	"without": true, "given": true, "needed": true, "authentication": true, "auth": true, "login": true, "prompt": true, "rejected": true,
}

// keptWords takes the words Scrub keeps around an error and gives them back with each credential in them replaced, by Message and by the shapes such words have
// invoking everyEncoding, so a key or a signature written with escapes is found too, its defined in unescape.go
func keptWords(s string) string { return everyEncoding(s, keptPlain) }

// keptPlain is keptWords of words as they are written
func keptPlain(s string) string {
	// Message first, as it takes the rest of a line after a key, so no shape below can take the key away from it
	s = message(s, 2)
	// invoking cutQueries for a query after a path or a host, its defined below
	s = cutQueries(s)
	s = signedKey.ReplaceAllString(s, "${1}"+Placeholder)
	s = bareUserinfo.ReplaceAllStringFunc(s, func(m string) string {
		g := bareUserinfo.FindStringSubmatch(m)
		// checking if the host is a digest's algorithm, if so its an image's reference, kept
		if digestHost.MatchString(strings.SplitN(g[2], ":", 2)[0]) {
			return m
		}
		return g[1] + Placeholder + "@" + g[2]
	})
	s = spacedPassword.ReplaceAllStringFunc(s, func(m string) string {
		g := spacedPassword.FindStringSubmatch(m)
		// checking if the word after is wording, if so its kept
		if passwordWords[strings.ToLower(strings.TrimRight(g[2], ".,;:)"))] {
			return m
		}
		return g[1] + Placeholder
	})
	// going through each word for a long hex or random token on its own, which Message keeps when no key is in front
	return credentialWord.ReplaceAllStringFunc(s, func(w string) string {
		bare := strings.Trim(w, `"',;:()[]{}.`)
		if bare == "" || bare == Placeholder || digest.MatchString(bare) {
			return w
		}
		// the punctuation around the word is kept, so a token never glues to what follows
		i := strings.Index(w, bare)
		if longRun.MatchString(bare) {
			return w[:i] + Placeholder + w[i+len(bare):]
		}
		// invoking keyParts for a key with a domain, judged as KeyHider judges it rather than as a token, its defined below
		if k, ok := keyParts(bare); ok {
			return w[:i] + k + w[i+len(bare):]
		}
		// invoking slashedToken for a token that holds slashes, which randomLooking would judge a path a slash at a time, its defined below
		if randomLooking(bare) || slashedToken(bare) {
			return w[:i] + Placeholder + w[i+len(bare):]
		}
		return w
	})
}

// stdBase64Word matches a word of standard base64, letters, digits, + and / with = after, like an AWS secret access key, which can start with a slash as a path does
var stdBase64Word = regexp.MustCompile(`^[A-Za-z0-9+/]+=*$`)

// slashedToken tells if a word with slashes in it is one random token, judged whole as KeyHider judges a key, rather than a path judged a slash at a time,
// so /Tp2p8LQHstCptgQe6/OU/OgledaVxheB7Ab/hII is hidden while /var/lib/kubelet, whose parts are words, is kept, invoking random, its defined in entropy.go
func slashedToken(w string) bool {
	return strings.Contains(w, "/") && stdBase64Word.MatchString(w) && random(strings.TrimRight(w, "="))
}

// keyDomain is the shape of a key's domain, a DNS name with a dot in it
var keyDomain = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// keyWord is the rest of a key after its domain, the letters, digits and marks a key's name, a path of names or a secret in base64 holds
var keyWord = regexp.MustCompile(`^[A-Za-z0-9._/+=-]+$`)

// keyParts takes a word and, when its a key with a domain, like acme.com/<name> or acme.com/<path>, gives it back with its domain or the rest as Placeholder where it holds a range that looks like a secret,
// judged as KeyHider judges a key (keySpans in label.go), and true, or the word and false when its no such key
// its the second line behind KeyHider, a command hides the keys it read in its error, this catches such a key in an error no KeyHider saw
// a word with no domain is left to the other checks, so an object's name, like pvc-<uuid>, or a namespace and name, like shop/pvc-<uuid>, is kept,
// and so is a volume's id under a domain, like disk.csi.azure.com/pvc-<uuid>, and a key whose domain and name only look random read as one, like vpc.amazonaws.com/PrivateIPv4Address
// the rest after the domain is hidden whole, so no piece of a secret that holds slashes is shown
func keyParts(w string) (string, bool) {
	// invoking domainCut for the slash after the domain, its defined in label.go
	cut := domainCut(w)
	if cut < 0 || !keyWord.MatchString(w[cut+1:]) || strings.Contains(w, Placeholder) {
		return w, false
	}
	domain, name := w[:cut], w[cut+1:]
	// checking if the key looks like a secret, as KeyHider judges it, if not its kept
	if !secretKey(w) {
		return w, true
	}
	hideDomain, hideName := false, false
	// invoking keySpans for the ranges that look like a secret, its defined in label.go, the side of the slash each is on is hidden
	for _, r := range keySpans(w) {
		hideDomain = hideDomain || r[0] < cut
		hideName = hideName || r[1] > cut
	}
	// checking if no range is found, the key was too long to judge, so its hidden whole
	if !hideDomain && !hideName {
		return Placeholder, true
	}
	if hideDomain {
		domain = Placeholder
	}
	if hideName {
		name = Placeholder
	}
	return domain + "/" + name, true
}

// cutQueries takes words and gives them back with each query after a path or a host with no scheme left out, like /blob?sv=2020&sig=x, the punctuation after it kept
func cutQueries(s string) string {
	return query.ReplaceAllStringFunc(s, func(m string) string {
		trimmed := strings.TrimRight(m, ".,;:)]}")
		before := query.FindStringSubmatch(trimmed)[1]
		return before + "?(a query, left out)" + m[len(trimmed):]
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
