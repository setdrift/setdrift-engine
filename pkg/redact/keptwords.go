// makes the words Scrub keeps around an error safe, the words SetDrift's own errors put around what they wrap, which can quote a value the code was given
// its Message, then the shapes a credential has in such words that Message, made for text an API server sent, leaves: a word that holds a token, judged as a key is, a URL's query with no scheme before it, userinfo with no scheme, and a password after a space

package redact

import (
	"setdrift.io/setdrift-engine/internal/workcount"
	"strings"
)

var (
	// query is a query after a path or a host with no scheme, like /blob?sv=2020&sig=x, its group is what comes before the ?
	query = workcount.MustCompile(`([^\s"'<>?]*)\?[^\s"'<>?]*=[^\s"'<>]*`)
	// signedKey is a URL signature's key and value, like ?sig=x, &sig=x or X-Amz-Signature=x on its own
	signedKey = workcount.MustCompile(`(?i)((?:^|[\s?&;,"'(])(?:sig|signature|x-amz-signature|x-amz-credential|x-amz-security-token|x-goog-signature|x-goog-credential|skoid|sktid)=)[^\s&;,"'<>)]*`)
	// bareUserinfo is userinfo with no scheme before it, a user and a password then an @ and the host, the groups are what comes before it and the host
	bareUserinfo = workcount.MustCompile(`(^|[\s"'(=<,])[^\s:/@"'<>]+:[^\s/@"'<>]+@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*(?::[0-9]{1,5})?)`)
	// digestHost is a host bareUserinfo found that is an image digest's algorithm, like the sha256 of shop:1.0@sha256:x, which is no userinfo
	digestHost = workcount.MustCompile(`(?i)^sha(?:1|224|256|384|512)$`)
	// spacedPassword is a password's key with its value after a space, password hunter2, the group is the key with the space
	spacedPassword = workcount.MustCompile(`(?i)(\b(?:passw(?:or)?d|passphrase|pwd)\s+)(\S+)`)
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

// keptPlain is keptWords of words as they are written, the shapes of a value first, then each word judged as a key is
func keptPlain(s string) string { return keptKeyWords(keptShapes(s)) }

// keptShapes is the first half of keptPlain, the shapes a value has in such words, Message's assignments, a query, a signature, userinfo and a password after a space
func keptShapes(s string) string {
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
	return s
}

// keptKeyWords is the second half of keptPlain, each word, a token on its own, which Message keeps when no key is in front, judged as every key is (scrubWord below)
func keptKeyWords(s string) string {
	budget := newLabelBudget()
	return credentialWord.ReplaceAllStringFunc(s, func(w string) string {
		bare := strings.Trim(w, `"',;:()[]{}.`)
		if bare == "" {
			return w
		}
		// the punctuation around the word is kept, so a token never glues to what follows
		// the word with its punctuation is judged too, as a key judge reads a key whole, like the dot of .0001120789+ABCXYZab that makes it long enough to judge
		i := strings.Index(w, bare)
		if bare != w && bare != Placeholder && !strings.Contains(w, Placeholder) && len(budget.secretSpans(w)) > 0 {
			return w[:i] + Placeholder + w[i+len(bare):]
		}
		return w[:i] + scrubWord(budget, bare) + w[i+len(bare):]
	})
}

// scrubWord takes one word of the words Scrub keeps and gives it back with Placeholder where it holds a range that looks like a secret, judged as KeyHider, Labeler and Scan judge a key (keySpans in label.go)
// so a word is never split at its slashes, nor skipped for the UUID or the volume's id it holds, like subscriptions/<uuid>/<key> or pvc-<uuid>/<key>, and a digest is kept only when its provably one (digestSpans in label.go)
// a word with a domain, like acme.com/<name>, keeps its domain or its name when only the other holds a range, any other word is hidden whole, so no piece of a secret that holds slashes is shown
// a word already holding Placeholder is judged by the pieces either side of it, and hidden whole when one holds a range
func scrubWord(b *labelBudget, w string) string {
	workcount.Add(len(w))
	if w == Placeholder {
		return w
	}
	if strings.Contains(w, Placeholder) {
		// going through the pieces around each placeholder
		for _, p := range strings.Split(w, Placeholder) {
			if len(b.secretSpans(p)) > 0 {
				return Placeholder
			}
		}
		return w
	}
	// invoking secretSpans for the ranges that look like a secret, its defined in label.go, a word too long to judge is one range whole
	spans := b.secretSpans(w)
	if len(spans) == 0 {
		return w
	}
	// invoking domainCut for the slash after the domain, its defined in label.go, the side of the slash each range is on is hidden
	cut := domainCut(w)
	if cut < 0 {
		return Placeholder
	}
	domain, name := w[:cut], w[cut+1:]
	hideDomain, hideName := false, false
	for _, r := range spans {
		hideDomain = hideDomain || r[0] < cut
		hideName = hideName || r[1] > cut
	}
	if hideDomain {
		domain = Placeholder
	}
	if hideName {
		name = Placeholder
	}
	return domain + "/" + name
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
