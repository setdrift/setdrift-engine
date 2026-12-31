// cleans the URLs other packages copy out of an object into the snapshot, like a release's chart repository, so no credential in one reaches an export

package redact

import (
	"net/url"
	"setdrift.io/setdrift-engine/internal/workcount"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// CleanURL takes a URL and gives it back without its userinfo, query and fragment, and false when it should be dropped instead
// it drops a URL that doesnt parse, or still holds an @ or reads as a credential once cleaned, its the rule Kustomize's origin repos get in origin.go
func CleanURL(u string) (string, bool) {
	// invoking cleanRepo to do the cleaning, its defined in origin.go
	return cleanRepo(u)
}

// hiddenURL is what ShownURL gives for a URL CleanURL drops, so a message still says a URL was there
const hiddenURL = "a URL that isn't shown since it may hold a credential"

// ShownURL takes a URL from user input, like a Kustomization's remote base, and gives it back safe to print in an error or log
// its the URL without its userinfo, query and fragment, with each part of its path that reads as a credential replaced by Placeholder and any ;params dropped
// a URL whose shape isnt safe, or that still reads as a credential after that, is replaced by a phrase saying a URL was there
func ShownURL(u string) string {
	// invoking strippedRepo to drop the userinfo, query and fragment, its defined in origin.go
	r, ok := strippedRepo(u)
	if !ok {
		return hiddenURL
	}
	// invoking shownPath to hide the path parts that read as a credential, its defined below
	shown := shownPath(r)
	// checking if a part was hidden and nothing readable is left, as for a bare token, or the whole still reads as a credential, invoking matchValue, its defined in patterns.go
	if (shown != r && strings.Trim(strings.ReplaceAll(shown, Placeholder, ""), "/,:") == "") || matchValue(shown) != "" {
		return hiddenURL
	}
	return shown
}

// shownPath takes a URL without its userinfo, query and fragment and gives it back with each path part that reads as a credential replaced by Placeholder
// the scheme and host are kept, a URL with no scheme, like github.com/acme/shop or git@ form github.com:acme/shop, has every part judged, the host reads as none
// the path is split at a slash, comma and colon, so the repo after an scp-style colon is judged on its own, and whatever follows a ; up to the next slash is dropped
// each slash segment is judged whole first, with its , : and ; taken out, and hidden whole if that reads as a credential
func shownPath(r string) string {
	start := 0
	// checking if theres a scheme, if so the host part after it is kept, up to the first slash
	if i := strings.Index(r, "://"); i >= 0 {
		start = len(r)
		if j := strings.Index(r[i+len("://"):], "/"); j >= 0 {
			start = i + len("://") + j
		}
	}
	head, path := r[:start], r[start:]
	// checking if the host part holds a ;, if so it and what follows are dropped
	if i := strings.IndexByte(head, ';'); i >= 0 {
		return head[:i]
	}
	var b strings.Builder
	b.WriteString(head)
	prev, from, skip, hideTo := "", 0, false, -1
	// going through the path, judging each part when a separator or the end is reached
	for i := 0; i <= len(path); i++ {
		// checking if a slash segment starts here, if so its judged whole with its , : and ; taken out, invoking hiddenSegment, its defined below
		if i == from && (i == 0 || path[i-1] == '/') {
			end := strings.IndexByte(path[i:], '/')
			if end < 0 {
				end = len(path) - i
			}
			if hiddenSegment(path[i : i+end]) {
				b.WriteString(Placeholder)
				prev, hideTo = "", i+end
			}
		}
		// checking if its still inside a part, or inside a segment thats hidden whole
		if i < len(path) && (i < hideTo || strings.IndexByte("/,:;", path[i]) < 0) {
			continue
		}
		part := path[from:i]
		// checking if the part comes after a ; or is in a hidden segment, if so its dropped
		if !skip && from >= hideTo {
			// invoking hiddenPart to judge the part by the one before it, its defined below
			// a hidden part isnt the name for the next, its own name went with it, unless its still escaped past maxUnescapes, then the next is hidden too
			if hiddenPart(prev, part) {
				b.WriteString(Placeholder)
				prev = ""
				if tooEscaped(part) {
					prev = part
				}
			} else {
				b.WriteString(part)
				if part != "" {
					prev = part
				}
			}
		}
		if i == len(path) {
			break
		}
		// checking which separator ended the part, a ; drops the rest up to the next slash
		switch c := path[i]; {
		case c == ';':
			skip = true
		case c == '/':
			skip = false
			b.WriteByte(c)
		case !skip && i >= hideTo:
			b.WriteByte(c)
		}
		from = i + 1
	}
	return b.String()
}

// hiddenPart takes a part of a URL's path and the one before it and tells if it reads as a credential, by the patterns, its randomness, or the name before it
// a part is judged in each form it reads as, unescaped up to maxUnescapes times and folded by NFKC, so a doubly escaped or fullwidth token is judged as the token
// one like token=x is judged by its name, as /token/x is by the part before it, and that part is unescaped and folded the same way
func hiddenPart(prev, part string) bool {
	workcount.Add(len(part))
	if part == "" || part == Placeholder {
		return false
	}
	// invoking tooEscaped to check if it, or the name before it, is still escaped past maxUnescapes, if so its hidden since its last form wasnt judged, its defined below
	if tooEscaped(part) || tooEscaped(prev) {
		return true
	}
	// invoking partForms to get each form the name before it reads as, its defined below
	names := []string{""}
	if prev != "" {
		names = partForms(prev)
	}
	// going through each form, judging it the way a value in a manifest is
	for _, v := range partForms(part) {
		// invoking matchValue, randomLooking and namedSecret, theyre defined in patterns.go, entropy.go and names.go
		if tokenLike(v) {
			return true
		}
		// going through each form of the name before it, checking if it says this part is a secret
		for _, name := range names {
			if namedSecret(name, v) {
				return true
			}
		}
		// checking if its a name and a value, if so the name says whether the value is a secret
		if name, val, ok := strings.Cut(v, "="); ok && namedSecret(name, val) {
			return true
		}
		// going through each run between characters a token isnt made of, so a token after x! or $ is judged on its own
		for _, run := range strings.FieldsFunc(v, notTokenChar) {
			if run != v && tokenLike(run) {
				return true
			}
		}
		// checking the part with those characters taken out, so a token split by dots, tildes or backslashes is judged whole
		if joined := strings.Map(func(r rune) rune {
			if notTokenChar(r) {
				return -1
			}
			return r
		}, v); joined != v && tokenLike(joined) {
			return true
		}
	}
	return false
}

// maxUnescapes is how many times a part is unescaped, a token escaped more than that many times over is beyond what a client would decode
const maxUnescapes = 4

// partForms takes a part of a URL's path and gives back each form it reads as, itself, each unescaping of it until its stable, and the NFKC fold of each
func partForms(part string) []string {
	forms := []string{part}
	v := part
	// going through the unescapings, stopping when one fails or changes nothing
	for range maxUnescapes {
		// invoking url.PathUnescape to check if it still holds an escape
		d, err := url.PathUnescape(v)
		if err != nil || d == v {
			break
		}
		forms = append(forms, d)
		v = d
	}
	// going through the forms, adding the NFKC fold of each that changes, so a fullwidth token reads as ASCII
	for _, f := range forms {
		// invoking norm.NFKC.String to fold it
		if n := norm.NFKC.String(f); n != f && !slices.Contains(forms, n) {
			forms = append(forms, n)
		}
	}
	return forms
}

// tooEscaped takes a part of a URL's path and tells if it still changes when unescaped once more after maxUnescapes, a token escaped that deep is hidden rather than shown unjudged
func tooEscaped(part string) bool {
	v := part
	// going through one more unescaping than partForms does, stopping when one fails or changes nothing
	for range maxUnescapes + 1 {
		// invoking url.PathUnescape to check if it still holds an escape
		d, err := url.PathUnescape(v)
		if err != nil || d == v {
			return false
		}
		v = d
	}
	return true
}

// hiddenSegment takes a slash segment of a URL's path and tells if it reads as a credential once its , : and ; are taken out, so a token split by them is judged whole
// the pieces between them that read as a credential on their own are left out first, the parts are judged one by one for those, so a name before one isnt hidden with it
// a ; tail is joined too, its dropped from what ShownURL gives, but a token split by one would show its first half
func hiddenSegment(seg string) bool {
	workcount.Add(len(seg))
	// checking if theres a , : or ;, if not the segment is a single part and judged as one
	if !strings.ContainsAny(seg, ",:;") {
		return false
	}
	var joined strings.Builder
	// going through each piece between them, keeping the ones that dont read as a credential on their own, invoking hiddenPart, its defined above
	for _, piece := range strings.FieldsFunc(seg, func(r rune) bool { return strings.ContainsRune(",:;", r) }) {
		if !hiddenPart("", piece) {
			joined.WriteString(piece)
		}
	}
	return hiddenPart("", joined.String())
}

// tokenLike takes a value and tells if the patterns take it for a credential or it looks random, invoking matchValue and randomLooking, theyre defined in patterns.go and entropy.go
func tokenLike(v string) bool {
	return v != "" && (matchValue(v) != "" || randomLooking(v))
}

// notTokenChar tells if a rune isnt one a token is made of, a letter, digit, underscore or dash in ASCII
func notTokenChar(r rune) bool {
	return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
}

// ShownSource takes a sync's source, a git repository, an OCI image or a Helm repository, and gives it back safe to print like ShownURL does
// a strict image reference is judged by the image rules, so a digest after its @ is kept, and an SSH repository keeps the git user its clone needs
func ShownSource(u string) string {
	s := strings.TrimSpace(u)
	// checking if its a strict image reference, if so judgeImage decides, its defined in image.go
	if s != "" && len(s) <= maxImageRef && imageRef.MatchString(s) {
		if judgeImage(s) == "" {
			return s
		}
		return hiddenURL
	}
	// invoking ShownURL to drop the userinfo, query and fragment, its defined above
	c := ShownURL(s)
	// checking if its hidden, or its userinfo isnt the git user alone, if so it stays as ShownURL gives it
	if c == hiddenURL || !gitUser(s) {
		return c
	}
	// checking if theres a scheme, if so git@ goes back after it
	if i := strings.Index(c, "://"); i >= 0 {
		return c[:i+len("://")] + "git@" + c[i+len("://"):]
	}
	return "git@" + c
}

// gitUser takes a repository and tells if its an SSH one whose whole userinfo is git, as in git@github.com:acme/shop.git or ssh://git@github.com/acme/shop.git
// the git user is the one GitHub, GitLab and Bitbucket clone over, its not a secret, any other user or a password isnt kept
func gitUser(s string) bool {
	host := s
	// checking if its an ssh:// URL, if so the host part starts after the scheme, any other scheme isnt SSH
	if after, ok := strings.CutPrefix(s, "ssh://"); ok {
		host = after
	} else if strings.Contains(s, "://") {
		return false
	}
	// checking if theres a slash, if so the host part ends there
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	return strings.HasPrefix(host, "git@") && strings.Count(host, "@") == 1
}

// cleanURLs takes a list of URLs and gives back each one cleaned, leaving out any CleanURL drops
func cleanURLs(us []string) []string {
	var out []string
	// going through each URL, keeping the ones that clean to something safe
	for _, u := range us {
		// invoking CleanURL to clean it, its defined above
		if c, ok := CleanURL(u); ok && c != "" {
			out = append(out, c)
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
