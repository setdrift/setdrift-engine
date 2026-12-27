// the gatekeeper's own credential detector, strong formats only, since one hit stops every snapshot
// it shares no code with pkg/redact, the collector's detector, so a bug or a bad release of one doesnt blind the other, a test keeps it that way

package contract

import (
	"encoding/base64"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// marker is what the collector replaces a detected value with, it never counts as a hit
const marker = "SETDRIFT_REDACTED"

// format is one credential shape the detector knows
type format struct {
	// the rule code a hit is reported as, never the value
	rule string
	re   *regexp.Regexp
}

// formats are the shapes, each with a fixed prefix or structure a real value has and ordinary configuration doesnt
var formats = []format{
	// the BEGIN line and the start of the key itself, base64 after any PEM header lines, raw or with JSON's escaped newlines,
	// so a placeholder after the BEGIN line, like the <private-key> in a CRD description's example layout, isn't one
	{"private-key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]{0,40}PRIVATE KEY-----(?:\s|\\[nr])*(?:[A-Za-z-]{2,20}: [^\n\\]{1,200}(?:\s|\\[nr])+)*[A-Za-z0-9+/]{32}`)},
	{"aws-key", regexp.MustCompile(`(^|[^A-Z0-9])(AKIA|ASIA)[A-Z2-7]{16}($|[^A-Z0-9])`)},
	{"github-token", regexp.MustCompile(`(^|[^A-Za-z0-9_])(gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{60,})`)},
	{"slack-token", regexp.MustCompile(`(^|[^A-Za-z0-9])xox[abprs]-[A-Za-z0-9-]{20,}`)},
	{"stripe-key", regexp.MustCompile(`(^|[^A-Za-z0-9])[sr]k_live_[A-Za-z0-9]{20,}`)},
	{"google-key", regexp.MustCompile(`(^|[^A-Za-z0-9_-])AIza[A-Za-z0-9_-]{35}($|[^A-Za-z0-9_-])`)},
	{"jwt", regexp.MustCompile(`(^|[^A-Za-z0-9_-])eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{16,}`)},
	{"setdrift-api-token", regexp.MustCompile(`(^|[^A-Za-z0-9_])sdt_[A-Za-z0-9_-]{43}($|[^A-Za-z0-9_-])`)},
	{"azure-storage-key", regexp.MustCompile(`AccountKey=[A-Za-z0-9+/]{86}==`)},
}

// the users have no length limit, a bounded repeat in Go's regexp tops out at 1000 and a longer user would slip past one, the string itself is capped, by MaxManifest at most, and the match is linear in it

// slash matches one of the slashes after a scheme, plain or escaped by up to 7 backslashes, as a URL in JSON escaped up to three times has them, like :// or :\\/\\/,
// or encoded, as a URL inside another URL's query, a JSON string or HTML has them, %2F, \u002f, \x2f, &#x2F; or &#47;, the hex in either case
// the collector takes the same forms, so the gatekeeper backstops a URL it finds in any of them
const slash = `(?:\\{0,7}/|%2[fF]|\\{1,7}u002[fF]|\\{1,7}x2[fF]|&#[xX]0{0,4}2[fF];|&#0{0,4}47;)`

// urlPassword finds scheme://user:password@host, its groups are the scheme's first slash, the user and the password
// a password of any length is one, and it can hold a slash, a plus or an equals sign, like base64, the user can be empty, as in redis://:<password>@redis
// the scheme can have up to eight slashes, like https:///admin:<password>@db.acme.internal, a browser skips the extra ones
// the host can be empty, as the collector has it, so a://:<password>@ and a://:<password>@/x are found, an @ right after the @ isnt a host's end
// a password can hold a ' between two letters or digits, as RFC 3986 allows, like the q'Z7 of postgres://app:q'Z7<password>@db, a quote around the URL isnt one, the collector has it alike
// a password can start with an @, like the @<password> of https://u:@<password>@db, the collector takes it whole as the password too
// it can be @s alone, like the @ of https://u:@@db, and one that starts with an @ holds no slash, so the empty password and @ref of https://ops:@github.com/acme/shop.git@v1.2.3 isnt one, the collector stays broader there and redacts it
var urlPassword = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]{0,20}:(` + slash + `)` + slash + `{1,7}([^/\s:@\[\]"'<>?#\x60]*):((?:[^\s@"'<>\x60]|[A-Za-z0-9](?:'[A-Za-z0-9])+)+|@+(?:[^\s@/"'<>\x60]|[A-Za-z0-9](?:'[A-Za-z0-9])+)*)@(?:[^@]|$)`)

// urlUser finds scheme://user@host, with or without a password after the user, its groups are the scheme, the scheme's first slash, the user and the password
var urlUser = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]{0,20}):(` + slash + `)` + slash + `{1,7}([^/\s:@\[\]"'<>?#\x60]+)(?::([^/\s@"'<>\x60]*))?@[^\s/@]`)

// the patterns of a URL encoded whole write each escape's % as \x25, so the same URL encoded twice, its escapes written %25, has its pattern made from them (twice)
// a plain % inside brackets stays %, a URL encoded twice holds none

// percentUser matches one character of a URL's user when the URL is encoded whole, as encodeURIComponent writes it, any but a plain or encoded slash, colon, @, ?, # or bracket
// a plain &, + or = or an encoded space, control character, quote, comma, semicolon, equals sign, <, >, | or backtick isnt one either, those are a form's fields or text around a URL,
// like the %20owner of text=Alert%20from%20https%3A%2F%2Fgrafana.acme.io%20owner%3A%20ops%20on%20call or the %22%2C%22email of an encoded JSON object
// so a user never holds the scheme's own %2F, a match runs past no host, and an image like https%3A%2F%2Fghcr.io%2Facme%2Fshop%3Av1%40sha256%3A0123 holds none
// a plain ' between two letters or digits is one, encodeURIComponent leaves it, like the o'brien of https%3A%2F%2Fo'brien%3A<password>%40cache, a quote around a field isnt
const percentUser = `(?:[^%/\s:@\[\]"'<>?#\x60&+=]|[A-Za-z0-9]'[A-Za-z0-9]|\x25(?:2[14-689abdeABDE]|3[0-9]|4[1-9a-fA-F]|5[0-9ac-fAC-F]|6[1-9a-fA-F]|7[0-9abdeABDE]|[89a-fA-F][0-9a-fA-F]))`

// percentPasswordEscape matches an escape in a URL's password when the URL is encoded whole, any but an encoded space, control character, quote, <, > or backtick
// a % that starts no escape is one, like the % of 100%ZZ, but never the start of one of those escapes, so %22 is never read as a % then 22
const percentPasswordEscape = `\x25(?:2[13-689a-fA-F]|3[0-9abdfABDF]|[45][0-9a-fA-F]|6[1-9a-fA-F]|7[0-9a-eA-E]|[89a-fA-F][0-9a-fA-F])|\x25(?:[^0-9a-fA-F%\s"'<>\x60&]|[0-9a-fA-F][^0-9a-fA-F%\s"'<>\x60&])`

// percentPasswordChar matches one character of a URL's password when the URL is encoded whole, an escape percentPasswordEscape takes, or a plain one but a space, control character, quote, <, >, backtick or &
// a plain ' between two letters or digits is one, as in percentUser, like the s3'cret of https%3A%2F%2Fo'brien%3As3'cret%40cache
const percentPasswordChar = `(?:[^%\s"'<>\x60&]|[A-Za-z0-9]'[A-Za-z0-9]|` + percentPasswordEscape + `)`

// percentHost matches one character of the host after a URL's encoded @, any but a plain or encoded @, slash, ?, # or what ends a password, which end it
// it can be an escape from the start, like the %5B of an IPv6 host or the %C3%A9 of a host with an accent
const percentHost = `(?:[^%\s@/?#"'<>\x60&]|\x25(?:2[14-689a-eA-E]|3[0-9abdABD]|4[1-9a-fA-F]|5[0-9a-fA-F]|6[1-9a-fA-F]|7[0-9a-eA-E]|[89a-fA-F][0-9a-fA-F]))`

// percentHostEnd matches what ends the host, a plain or encoded slash, ? or #, an encoded space, control character, quote, < or >, a plain one, an &, a % that starts no escape, or the end of the string
// a plain host holds a stray %, like the %Z of cache,%Zfoo, so an encoded one ends there and its password is still found
const percentHostEnd = `(?:\x252[fF]|\x253[fF]|\x2523|\x25[01][0-9a-fA-F]|\x252[027]|\x253[cCeE]|\x2560|\x257[fF]|\x25(?:[^0-9a-fA-F]|[0-9a-fA-F](?:[^0-9a-fA-F]|$)|$)|[/?#&\s"'<>\x60]|$)`

// percentURL is the pattern of scheme%3A%2F%2Fuser%3Apassword%40host, a URL encoded whole, its groups are the user and the password, an & ends it, encodeURIComponent writes a password's as %26
// the password is the last before a host, which holds no @ and ends the URL or goes on with a path, query, fragment or the next field, the collector and the gatekeeper match it alike
const percentURL = `[a-zA-Z][a-zA-Z0-9+.-]*\x253[aA]\x252[fF]\x252[fF](` + percentUser + `*)\x253[aA](` + percentPasswordChar + `+?)\x2540` + percentHost + `+` + percentHostEnd

// urlPercentPassword finds a URL encoded whole with a password, as percentURL has it
var urlPercentPassword = regexp.MustCompile(percentURL)

// urlTwicePassword finds the same encoded twice, like https%253A%252F%252Fu%253A<password>%2540db.acme.io, each escape's % written %25
// its host also ends at an escape encoded once but %25, like the %26 after redis%253A%252F%252F%253A<password>%2540cache inside a query encoded once,
// or at a plain % that starts no escape, like the %Z of redis%253A%252F%252F%253A<password>%2540cache,%Zfoo, as a host encoded once ends at its own stray %
var urlTwicePassword = regexp.MustCompile(strings.ReplaceAll(strings.TrimSuffix(percentURL, percentHostEnd), `\x25`, `%25`) + `(?:` + strings.ReplaceAll(percentHostEnd, `\x25`, `%25`) + `|%(?:[013-9a-fA-F][0-9a-fA-F]|2[0-46-9a-fA-F]|[^0-9a-fA-F]|[0-9a-fA-F](?:[^0-9a-fA-F]|$)|$))`)

// partURL is the pattern of a URL encoded in part, its scheme's colon, each of its two slashes, its userinfo's colon and its @ each plain or encoded, its groups are the user and the password
// like https://admin%3A<password>%40db.acme.io with its userinfo alone encoded, https://u:<password>%40db with its @ alone, or postgresql%3A//u:<password>@db with its scheme's colon alone
// the password holds no plain slash, ?, # or @, so a path after a port, like the 8443/acme/shop.git@v1.2.3 of https://git.acme.io%3A8443/acme/shop.git@v1.2.3, isnt one
// the user can hold an encoded @, like the ops%40acme of https%3A//ops%40acme:<password>@db, and the password a plain ' between two letters or digits, as the user can
// a URL with all of them plain is matched too, urlPassword finds its password first, but its matches count among this pattern's, like a list of template URLs before a URL encoded in part, every match is checked, as the collector checks them, the collector and the gatekeeper match it alike
const partURL = `[a-zA-Z][a-zA-Z0-9+.-]*(?::|\x253[aA])(?:/|\x252[fF]){2}((?:` + percentUser + `|\x2540)*)(?::|\x253[aA])((?:[^%\s"'<>\x60&/?#@]|[A-Za-z0-9]'[A-Za-z0-9]|` + percentPasswordEscape + `)+?)(?:@|\x2540)` + percentHost + `+` + percentHostEnd

// urlPartPassword finds a URL encoded in part with a password, as partURL has it
var urlPartPassword = regexp.MustCompile(partURL)

// with encoded slashes a user, which stops at a plain slash, runs on over the host and path to the next colon, like https:%2F%2Fghcr.io%2Facme%2Fshop:v1@sha256:0123
// so a match whose user holds the slash its scheme is written with, or for a token as the user whose password does, runs past the host and isnt one
// only that form, a slash inside userinfo is encoded one level deeper, like %252F in a %2F URL, so a password is never passed over for it, the collector judges them alike

// maxPassedOver is how many matches of a URL pattern one string can have passed over, each is searched again from its user, the rest are judged as they are, so a string is searched a bounded number of times
const maxPassedOver = 32

// maxPassedLen is the longest match of a URL pattern that can be passed over, an image or a redirect URL is far shorter, a longer one is judged as it is, so each search again is short
const maxPassedLen = 4096

// scpUser finds git's scp form, user@github.com:acme/shop.git, a host with a dot then a colon, so an image digest like shop@sha256: isnt one, the user is its group
var scpUser = regexp.MustCompile(`(?:^|[\s"'=,(\[])([A-Za-z0-9_.~+-]{20,})@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+:`)

// containerSchemes are the schemes whose userinfo is an Azure Blob container's name, like the shop-data of abfss://shop-data at acme.dfs.core.windows.net, not a user
var containerSchemes = map[string]bool{"abfs": true, "abfss": true, "wasb": true, "wasbs": true}

// driveSlash matches what urlPassword takes for a password when it starts with a slash, in any form slash has
var driveSlash = regexp.MustCompile(`^` + slash)

// driveURL matches a URL a drive can follow, a file URL, or one with three slashes or more after its scheme, like https:///C:/x, a one-letter user elsewhere, like the a of redis://a:/s3cret@db, has a password, the collector has them alike
var driveURL = regexp.MustCompile(`^(?:(?i:file):|[a-zA-Z][a-zA-Z0-9+.-]*:(?:` + slash + `){3})`)

// drivePath tells if a URL's user and password are a Windows drive and the path after it, a one-letter user then a password that starts with a slash,
// like the C and /app/node_modules/ of file:///C:/app/node_modules/@acme/ui/index.js, the collector has them alike
func drivePath(user, password string) bool {
	return len(user) == 1 && ('a' <= user[0] && user[0] <= 'z' || 'A' <= user[0] && user[0] <= 'Z') && driveSlash.MatchString(password)
}

// portPath matches what urlPassword takes for a password when its a port then a path, query or fragment, like 8443/acme/shop.git in https://git.acme.io:8443/acme/shop.git@v1.2.3
// only a number, a word before a slash, like the s3cret of deploy:s3cret/pass@, is a password, the slash can be escaped or encoded as slash lists, like 8443%2Facme
var portPath = regexp.MustCompile(`^\d{1,5}(?:` + slash + `|[?#])`)

// encoded finds a run long enough to be base64 of something worth decoding
var encoded = regexp.MustCompile(`[A-Za-z0-9+/]{40,}={0,2}`)

// Detect is detect for the gatekeeper's own texts, like an error from ingest it is about to log
func Detect(s string) string { return detect(s) }

// detect takes one string and gives back the rule code of the first credential shape in it, empty when theres none
// it looks at the string as it is and at one layer of base64 inside it
func detect(s string) string {
	// nothing shorter holds any of the shapes but a URL with a password, like s3://:pw@redis, which has an @, or x://u%3Apw%40h, which has it encoded
	if len(s) < 16 && !strings.Contains(s, "@") && !strings.Contains(s, "%40") {
		return ""
	}
	if rule := detectPlain(s); rule != "" {
		return rule
	}
	// going over each base64-looking run, decoding it and looking once more, like a key in a ConfigMap's binaryData
	for _, run := range encoded.FindAllString(s, 16) {
		raw, err := base64.StdEncoding.DecodeString(run)
		if err != nil {
			raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(run, "="))
		}
		if err != nil {
			continue
		}
		if rule := detectPlain(string(raw)); rule != "" {
			return rule
		}
	}
	return ""
}

// detectPlain is detect without the decoding
func detectPlain(s string) string {
	for _, f := range formats {
		if f.re.MatchString(s) {
			return f.rule
		}
	}
	// checking if it holds no @, if so only a URL encoded whole can be one, invoking detectPercent, its defined below
	if !strings.Contains(s, "@") {
		return detectPercent(s)
	}
	// going over each URL or scp-form address whose user is itself a token, like https://<PAT>@dev.azure.com
	// every match is checked, a credential after many harmless URLs is still one
	// invoking urlFind, its defined below
	userPast := func(m []string) bool { return sameSlash(m[2], m[3]) || sameSlash(m[2], m[4]) }
	if urlFind(urlUser, s, 6, userPast, func(m []string) bool { return !containerSchemes[strings.ToLower(m[1])] && tokenUser(m[3]) }) {
		return "url-token-user"
	}
	for _, m := range scpUser.FindAllStringSubmatch(s, -1) {
		if tokenUser(m[1]) {
			return "url-token-user"
		}
	}
	// going over each URL with a password, one thats a reference, the marker, a port before a path or a Windows drive's path isnt a value
	if urlFind(urlPassword, s, 4, func(m []string) bool { return sameSlash(m[1], m[2]) }, func(m []string) bool {
		return !reference(m[3]) && !portPath.MatchString(m[3]) && !(driveURL.MatchString(m[0]) && drivePath(m[2], m[3]))
	}) {
		return "url-password"
	}
	return detectPercent(s)
}

// detectPercent takes a string and gives back url-password when it holds a URL encoded whole, encoded twice or encoded in part, with a password, empty when it doesnt
// it holds no plain @, so its checked whether the string has one or not, a password judged decoded, so an encoded ${PW} or 8443%2Facme isnt one, once decoded twice for a URL encoded twice
// a URL encoded twice holds %253, and one encoded in part an encoded colon or @ and two slashes, plain or encoded, a string without them isnt searched for it
func detectPercent(s string) string {
	if percentFind(urlPercentPassword, s, 1) {
		return "url-password"
	}
	if strings.Contains(s, "%253") && percentFind(urlTwicePassword, s, 2) {
		return "url-password"
	}
	if partShape(s) && percentFind(urlPartPassword, s, 1) {
		return "url-password"
	}
	return ""
}

// partShape tells if a string could hold a URL encoded in part that urlPassword doesnt find, one with an encoded colon or @, and two slashes, plain or encoded
func partShape(s string) bool {
	return (strings.Contains(s, "%3A") || strings.Contains(s, "%3a") || strings.Contains(s, "%40")) && (strings.Contains(s, "//") || strings.Contains(s, "%2F") || strings.Contains(s, "%2f"))
}

// percentFind takes a pattern of an encoded URL, a string and how many times its encoded, and tells if a match holds a password once decoded that many times
// a reference, a port before a path or a Windows drive's path, like the C and %2Fx of file%3A%2F%2FC%3A%2Fx%40y, isnt one
// a match that isnt one and holds what starts another URL, its colon and slash plain or encoded, is searched again from its user, as urlFind does,
// like the second URL of https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2Chttps%3A%2F%2Fu%3A<password>%40db, whose host the first runs on over, the collector has it alike
func percentFind(re *regexp.Regexp, s string, times int) bool {
	passed := 0
	// a pattern thats not in passwordPatterns isnt searched again from a URL inside it, TestPercentFindPatternsInTable checks each caller's is in it
	pp := passwordPatterns[re]
	// going through the matches, from where the last one ended, or from where the user of one searched again starts
	for off := 0; off <= len(s); {
		ix := re.FindStringSubmatchIndex(s[off:])
		// checking if theres no other match
		if ix == nil {
			return false
		}
		whole, user, p := s[off+ix[0]:off+ix[1]], s[off+ix[2]:off+ix[3]], s[off+ix[4]:off+ix[5]]
		// decoding each part as many times as its encoded, checking if it decodes, if not its judged as it is
		for range times {
			whole, user, p = unescape(whole), unescape(user), unescape(p)
		}
		if !reference(p) && !portPath.MatchString(p) && !(driveURL.MatchString(fileScheme(whole)) && drivePath(user, p)) {
			return true
		}
		// checking if it holds what starts another URL, if so the search goes on from its user
		if passed < maxPassedOver && ix[1]-ix[0] <= maxPassedLen && (nextScheme(s, off+ix[2], off+ix[1]) || encodedScheme.MatchString(s[off+ix[2]:off+ix[1]])) {
			passed++
			off += ix[2]
			continue
		}
		// checking if its judged as it is, if so the search goes on from a URL inside it, invoking resumeAt, its defined below
		if (passed >= maxPassedOver || ix[1]-ix[0] > maxPassedLen) && pp != nil {
			off = resumeAt(pp, s, off, ix)
			continue
		}
		// going on from the % its host ends at when it ends at one, else from its end, invoking nextFrom, its defined below
		off = nextFrom(s, off+ix[0], off+ix[1])
	}
	return false
}

// escapeEnd matches a host's end at a %, an escape plain or with its % encoded, or a % that starts no escape, with what the end takes after it, at the end of a match
// like the %2F of db%2Fs3%3A%2F%2F, the %db of cache%db%253A%252F%252F, whose escape encoded once is the scheme db, or the %Fs of db%Fs3%3A%2F%2F, each taking what starts the next URL's scheme
var escapeEnd = regexp.MustCompile(`(?:%25|%)(?:[0-9a-fA-F]{2}|[^0-9a-fA-F]|[0-9a-fA-F](?:[^0-9a-fA-F]|$)|$)$`)

// maxEscapeEnd is the longest a host's end at a % can be, %25, a hex digit and a character of 4 bytes
const maxEscapeEnd = 8

// nextFrom takes a string and where a match of an encoded URL's pattern starts and ends, and gives back where the search goes on after it
// from the % its host ends at when it ends at one, as the end can take what starts the next URL, else from where it ends
// a match from there starts after the match's password, the same as one from the end but for the letters of its scheme the end took
func nextFrom(s string, start, stop int) int {
	from := max(start, stop-maxEscapeEnd)
	// checking if its host ends at a %, if so the search goes on from it
	if loc := escapeEnd.FindStringIndex(s[from:stop]); loc != nil {
		return max(from+loc[0], start+1)
	}
	return max(stop, start+1)
}

// encodedScheme matches what starts another URL with its colon encoded, once or twice, a colon then a slash plain or encoded, in any case, the collector has it alike
var encodedScheme = regexp.MustCompile(`(?i)%3a(?:/|%2f)|%253a%252f`)

// fileScheme takes a decoded URL and gives it back from its file scheme, when its scheme ends in one, else as it is
// an escape's last hex digit can run into the scheme, like the D of path%3Dfile%3A%2F%2FC%3A%2Fx%40y, so its still read as a file URL
func fileScheme(s string) string {
	// checking if the scheme ends in file
	if i := strings.IndexByte(s, ':'); i >= 4 && strings.EqualFold(s[i-4:i], "file") {
		return s[i-4:]
	}
	return s
}

// unescape takes a part of an encoded URL and gives it back decoded, or as it is when it doesnt decode
func unescape(s string) string {
	if d, err := url.PathUnescape(s); err == nil {
		return d
	}
	return s
}

// urlFind takes a URL pattern, a string, where in a match's places its user starts, a test of a match that runs past its host and a test of a credential, and tells if a match passes the second
// a match the first test says runs past its host isnt one, and the search goes on from where its user starts, so a URL inside it is still found
// like the next= of https:%2F%2Fa.io%2Fcb&next=https:%2F%2Fu:<password>@git.acme.io
// a match the second test fails that holds what starts another URL, a colon then a slash, is searched again from its user too, like the redis URL after https://git.acme.io:8443/acme/shop.git@v1.2.3,
// after maxPassedOver such matches the rest are judged as they are, and so is one longer than maxPassedLen, for a pattern whose last group is a password the search goes on from a URL inside it (resumeAt)
func urlFind(re *regexp.Regexp, s string, user int, past, ok func(m []string) bool) bool {
	passed := 0
	pp := passwordPatterns[re]
	// going through the matches, from where the last one ended, or from where the user of one passed over starts
	for off := 0; off <= len(s); {
		ix := re.FindStringSubmatchIndex(s[off:])
		// checking if theres no other match
		if ix == nil {
			return false
		}
		m := make([]string, len(ix)/2)
		// filling in the groups
		for k := range m {
			if ix[2*k] >= 0 {
				m[k] = s[off+ix[2*k] : off+ix[2*k+1]]
			}
		}
		pass := passed < maxPassedOver && ix[1]-ix[0] <= maxPassedLen
		// checking if it runs past its host
		if pass && past(m) {
			passed++
			off += ix[user]
			continue
		}
		if ok(m) {
			return true
		}
		// checking if it holds what starts another URL, if so the search goes on from its user
		if pass && nextScheme(s, off+ix[user], off+ix[1]) {
			passed++
			off += ix[user]
			continue
		}
		// checking if its a password judged as it is, if so the search goes on from a URL inside it, invoking resumeAt, its defined below
		if !pass && pp != nil {
			off = resumeAt(pp, s, off, ix)
			continue
		}
		off += ix[1]
	}
	return false
}

// passwordPatterns are the URL patterns whose last group is a password, a match of one judged as it is can run on over the start of another URL
// each with the same pattern anchored and if its an encoded URL's pattern, a URL encoded whole, encoded twice or encoded in part, so a try from a URL inside the password (resumeAt) searches only as far as a match from there goes, not to the match's end each time
var passwordPatterns = passwordTable(
	passwordPattern{re: urlPassword},
	passwordPattern{re: urlPercentPassword, encoded: true},
	passwordPattern{re: urlTwicePassword, encoded: true},
	passwordPattern{re: urlPartPassword, encoded: true},
)

// passwordPattern is a URL pattern whose last group is a password, the same pattern anchored at the start and if its an encoded URL's pattern, whose colon can be encoded too
// resumeAt and startsMatch take one whole, so a caller cant pair a pattern with another's anchor or the wrong encoded flag
type passwordPattern struct {
	re, anchor *regexp.Regexp
	encoded    bool
}

// passwordTable takes URL patterns whose last group is a password, each with if its an encoded URL's pattern, and gives back each by its pattern with its anchored copy, made once
func passwordTable(ps ...passwordPattern) map[*regexp.Regexp]*passwordPattern {
	m := make(map[*regexp.Regexp]*passwordPattern, len(ps))
	// going through each pattern
	for _, p := range ps {
		p.anchor = regexp.MustCompile(`^(?:` + p.re.String() + `)`)
		m[p.re] = &p
	}
	return m
}

// resumeAt takes a URL pattern whose last group is a password, a string, where a search started and a match of it with a password judged as it is, after maxPassedOver passed over or longer than maxPassedLen, and gives back where the search goes on
// from the last URL that starts inside its password and starts a match before the match's end, the one its @ is for, like the redis URL after a list of https://git.acme.io:8443/acme/shop.git, whose ports and paths the first's password runs on over
// the URLs are tried from last to first, as the secret's own password can hold a colon and a slash, like the :/ of redis://u:Zq8v:/N2kLp4X, that starts nothing, so the last alone would pass the secret over
// only a colon then two slashes isnt enough, a password can hold :// too, so whats tried is whether a match starts there, at most maxResumeTries of them, each searched only up to the match's end
// when none starts one the search goes on from the last, else from the first URL that starts inside its host, like the second of https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2Chttps%3A%2F%2Fu%3A<password>%40db, whose https%3A the first's host runs on over, else from where it ends
// the URLs are found in one pass and each try is anchored where its match would start, so the tries together search about as far as the password is long, the collector has it alike
func resumeAt(p *passwordPattern, s string, off int, ix []int) int {
	start, end, stop := off+ix[len(ix)-2], off+ix[len(ix)-1], off+ix[1]
	// invoking schemeColons, schemeStart and startsMatch, theyre defined below
	colons := schemeColons(s, start, end, p.encoded, maxResumeTries)
	// going through the URLs that start inside the password, from the last
	for _, c := range colons {
		at := schemeStart(s, start, c)
		// checking if a match starts there before the match's end, if so the search goes on from it
		if startsMatch(p, s, at, c, stop) {
			return at
		}
	}
	// checking if a URL starts inside the password, if so the search goes on from the last
	if len(colons) > 0 {
		return schemeStart(s, start, colons[0])
	}
	// checking if a URL starts inside the host, if so the search goes on from the first
	if c := schemeColon(s, end, stop, p.encoded); c >= 0 {
		return schemeStart(s, end, c)
	}
	// checking if its an encoded URL's pattern, if so the search goes on from the % its host ends at when it ends at one
	if p.encoded {
		return nextFrom(s, off+ix[0], stop)
	}
	return max(stop, off+ix[0]+1)
}

// maxResumeTries is how many URLs inside a judged match's password are tried, from the last, for one a match starts at
const maxResumeTries = 32

// startsMatch takes a URL pattern whose last group is a password, a string, where a URL's scheme starts, where its colon is and where the judged match ends, and tells if a match starts with that URL before that end
// a scheme can start with what a pattern's cant, a digit, +, . or -, so whats tried is from its first letter, and a pattern can take at most maxScheme of it, as the gatekeeper's urlPassword does,
// so when its longer its also tried from its first letter at most maxScheme before the colon, like the a of 1a://u:<password>@db or the last 21 of a longer scheme
func startsMatch(p *passwordPattern, s string, at, colon, stop int) bool {
	i := firstLetter(s, at, colon)
	// checking if the scheme holds no letter
	if i < 0 {
		return false
	}
	if p.anchor.MatchString(s[i:stop]) {
		return true
	}
	// checking if the scheme is longer than a pattern can take, if so its tried from a letter nearer the colon
	if colon-i <= maxScheme {
		return false
	}
	j := firstLetter(s, colon-maxScheme, colon)
	return j >= 0 && p.anchor.MatchString(s[j:stop])
}

// maxScheme is the longest scheme a URL pattern can take, a letter then 20 more, as the gatekeeper's urlPassword has it
const maxScheme = 21

// firstLetter takes a string, a place to start and a place to end, and gives back where the first letter between them is, -1 when theres none
func firstLetter(s string, from, to int) int {
	// going through each character
	for i := from; i < to; i++ {
		if c := s[i] | 0x20; c >= 'a' && c <= 'z' {
			return i
		}
	}
	return -1
}

// schemeColons takes a string, a place to start, a place to end, if the colon can be encoded and how many are wanted, and gives back where the last that many colons that start another URL are between them, from the last
// a colon then a slash in any of the forms slash takes, as nextScheme finds them, or for an encoded URL's pattern an encoded one, as encodedScheme finds them
func schemeColons(s string, from, to int, encoded bool, n int) []int {
	var found []int
	// going back through each colon
	for i := to - 1; i >= from && len(found) < n; i-- {
		// checking if its a colon a slash follows
		if s[i] == ':' && oneSlash.MatchString(s[i+1:min(len(s), i+1+maxSlash)]) {
			found = append(found, i)
		}
	}
	// checking if its an encoded URL's pattern, if so an encoded colon counts too
	if encoded {
		for _, e := range encodedScheme.FindAllStringIndex(s[from:to], -1) {
			found = append(found, from+e[0])
		}
		slices.SortFunc(found, func(a, b int) int { return b - a })
		found = found[:min(n, len(found))]
	}
	return found
}

// schemeColon takes a string, a place to start, a place to end and if the colon can be encoded, and gives back where the first colon that starts another URL is between them, -1 when none does
// a colon then a slash in any of the forms slash takes, as nextScheme finds them, or for an encoded URL's pattern an encoded one, as encodedScheme finds them
func schemeColon(s string, from, to int, encoded bool) int {
	found := -1
	// going through each colon
	for i := from; i < to; i++ {
		// checking if its a colon a slash follows
		if s[i] == ':' && oneSlash.MatchString(s[i+1:min(len(s), i+1+maxSlash)]) {
			found = i
			break
		}
	}
	// checking if its an encoded URL's pattern, if so an encoded colon counts too
	if encoded {
		if e := encodedScheme.FindStringIndex(s[from:to]); e != nil && (found < 0 || from+e[0] < found) {
			found = from + e[0]
		}
	}
	return found
}

// schemeStart takes a string, a place not to go before and where a URL's colon is, and gives back where its scheme starts, as far back as a scheme's letters, digits, +, . and - go
func schemeStart(s string, from, colon int) int {
	i := colon
	// going back over the scheme's characters
	for i > from && strings.IndexByte(schemeChars, s[i-1]) >= 0 {
		i--
	}
	return i
}

// schemeChars are the characters a scheme can hold
const schemeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+.-"

// nextScheme tells if a string has, from one place to another, what starts another URL, a colon then a slash in any of the forms slash takes
// the slash can run on past the end, like the &#x2F; of a match that ends at its #
func nextScheme(s string, from, to int) bool {
	// going through each colon
	for i := strings.IndexByte(s[from:to], ':'); i >= 0; {
		c := from + i + 1
		// checking if a slash follows it
		if oneSlash.MatchString(s[c:min(len(s), c+maxSlash)]) {
			return true
		}
		next := strings.IndexByte(s[c:to], ':')
		// checking if theres another colon
		if next < 0 {
			break
		}
		i += next + 1
	}
	return false
}

// oneSlash matches a slash in any of the forms slash takes at the start of a string
var oneSlash = regexp.MustCompile(`^` + slash)

// maxSlash is the longest a slash in slash's forms can be, 7 backslashes then u002f
const maxSlash = 12

// sameSlash takes a slash as a scheme writes it and a string, and tells if the string holds that slash, in any case, and for one escaped by backslashes, by just as many
// a plain slash, escaped or not, is never held, a user and a token's password stop at one
func sameSlash(form, s string) bool {
	// checking if its a plain slash
	if strings.HasSuffix(form, "/") {
		return false
	}
	form, s = asciiLower(form), asciiLower(s)
	n := len(form) - len(strings.TrimLeft(form, `\`))
	// going through each place the form is, one with a backslash before it is escaped once more and a different form
	for i := strings.Index(s, form); i >= 0; {
		if n == 0 || i == 0 || s[i-1] != '\\' {
			return true
		}
		next := strings.Index(s[i+1:], form)
		// checking if theres another
		if next < 0 {
			break
		}
		i += next + 1
	}
	return false
}

// asciiLower takes a string and gives it back with only its ASCII letters in lower case, so no other letter folds into one a slash's form is written with
func asciiLower(s string) string {
	b := []byte(s)
	// going through each byte
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// labelUsers are the users a git host or registry takes in place of a person, the token is the password after them, like oauth2:<token>@gitlab.com
var labelUsers = map[string]bool{
	"git": true, "oauth": true, "oauth2": true, "x-access-token": true, "x-token-auth": true, "x-oauth-basic": true, "gitlab-ci-token": true,
	"aws": true, "_json_key": true, "_json_key_base64": true, "_token": true, "token": true, "pat": true, "anonymous": true,
}

// the limits a user must pass to count as a token, the same as the collector's, so the two judge a user alike
const (
	// minTokenUser is the shortest user judged, shorter ones are account names
	minTokenUser = 20
	// minTokenRun is the length of the longest run between separators a token needs, so dashed and dotted names, made of short words, dont count
	minTokenRun = 16
	// minTokenEntropy is the Shannon entropy per character a run needs, random base62 of 20 characters gives about 4, an English word about 3
	minTokenEntropy = 3.7
)

// userSeparators split a URL's user into the runs tokenUser measures
var userSeparators = regexp.MustCompile(`[._~-]+`)

// tokenUser tells if a URL's user is itself a token, like Azure DevOps' https://<PAT>@dev.azure.com, rather than an account name like git, deploy or oauth2
// its a token if a format knows its shape, like ghp_, or its 20 characters or more of a token's characters and is
// hex of 16 bytes or more, or has a run of 16 or more between dots, dashes, underscores and tildes that holds a digit or both cases, with a random token's entropy and isnt a camel-case name
// an Azure DevOps PAT, 52 characters of lower-case base32, isnt read as words
// so deploy-bot-production and ServiceAccountForCiCd are kept, a 52-character Azure DevOps PAT, a 40-character hex token and a random 32-character one arent
func tokenUser(u string) bool {
	// checking if its the marker, a variable, or a label user, if so its no token
	if reference(u) || labelUsers[strings.ToLower(u)] {
		return false
	}
	// checking the formats, a user holds no :// or @, so the URL patterns dont judge it again
	for _, f := range formats {
		if f.re.MatchString(u) {
			return true
		}
	}
	// checking if its too short or holds a character a token isnt made of, like the %40 of an email
	if len(u) < minTokenUser || strings.Trim(u, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.~-") != "" {
		return false
	}
	// checking if its hex, if so its a token at 20 bytes or more, like a 40-character token
	// shorter hex isnt, like a Sentry DSN's 32-character public key, which is safe to publish, or a UUID without its dashes
	if strings.Trim(u, "0123456789abcdefABCDEF") == "" {
		return len(u) >= 40
	}
	var run string
	// going over the runs between separators, keeping the longest
	for _, r := range userSeparators.Split(u, -1) {
		if len(r) > len(run) {
			run = r
		}
	}
	// checking if its longest run is short, or holds neither a digit nor both cases, if so its words
	if len(run) < minTokenRun || !(strings.ContainsAny(run, "0123456789") || (strings.ToLower(run) != run && strings.ToUpper(run) != run)) {
		return false
	}
	// checking if its an Azure DevOps PAT, 52 characters of lower-case base32 with a random token's entropy, which can read as words run together, if so its a token
	if len(run) == 52 && strings.Trim(run, "abcdefghijklmnopqrstuvwxyz234567") == "" && entropy(run) >= 4 {
		return true
	}
	// checking if its lower case and words run together, like svcacctk8sprdusw2shop, if so its a name, invoking wordsRunTogether, its defined in runon.go
	// a run beside it of minSideRun or more that holds a digit or both cases and isnt words is a token the name hides, like svcacctk8sprdusw2shopapi.<random>, invoking randomBeside, its defined in runon.go
	if lowerAlnum(run) && wordsRunTogether(run) {
		return randomBeside(u, run)
	}
	return entropy(run) >= minTokenEntropy && !camelName(run)
}

// entropy takes a string and gives back its Shannon entropy in bits per character
func entropy(s string) float64 {
	counts := map[rune]int{}
	for _, r := range s {
		counts[r]++
	}
	n := float64(len([]rune(s)))
	e := 0.0
	// adding up each rune's share
	for _, c := range counts {
		p := float64(c) / n
		e -= p * math.Log2(p)
	}
	return e
}

// camelName tells if s is a name in camel case, like ServiceAccountForCiCd or K8sNodeHealthV2AlertRule, rather than a token
// a word is a capital or none then two lower-case letters or more, one a vowel, words are half of s or more, with 9 letters or more of them side by side
// between its words a name holds capitals and digits, like CPU, V2 and X1, or a version or K8s, a lower-case letter there, like the q of 7Xq, is a token's
// a word like Token, Secret or Auth says its a credential however its shaped
func camelName(s string) bool {
	covered, side, longest, clean := 0, 0, 0, true
	var gap strings.Builder
	// going through the words and what lies between them, adding up the letters in words and the longest run of words side by side
	for i := 0; i < len(s); {
		j := i
		if 'A' <= s[j] && s[j] <= 'Z' {
			j++
		}
		k := j
		for k < len(s) && 'a' <= s[k] && s[k] <= 'z' {
			k++
		}
		// checking if its a word, two lower-case letters or more with a vowel, the capital counts, like the O of Ops
		if k-j >= 2 && strings.ContainsAny(strings.ToLower(s[i:k]), "aeiouy") {
			// the Auth of OAuth names a protocol rather than a credential
			w := strings.ToLower(s[i:k])
			if !nameGap(gap.String()) || (credentialWords[w] && !(w == "auth" && strings.HasSuffix(gap.String(), "O"))) {
				clean = false
			}
			gap.Reset()
			covered, side = covered+k-i, side+k-i
			longest = max(longest, side)
			i = k
			continue
		}
		next := max(k, i+1)
		gap.WriteString(s[i:next])
		side, i = 0, next
	}
	words := longest >= 9 && covered*2 >= len(s)
	return words && clean && nameGap(gap.String())
}

// nameGap takes what lies between two words of a name and tells if a name could hold it, capitals and digits, with versions like v1beta2 and rc1, K8s, and short words like In
func nameGap(gap string) bool {
	return !strings.ContainsAny(nameGapParts.ReplaceAllString(gap, ""), "abcdefghijklmnopqrstuvwxyz")
}

var (
	// nameGapParts matches the parts with lower-case letters a name holds between its words, K8s, versions like v2, beta2 and rc1, and words of two letters like In and On
	nameGapParts = regexp.MustCompile(`(?i:k8s|v\d+|alpha\d*|beta\d*|rc\d*)|At|By|Go|In|Is|No|Of|On|Or|To|Up`)
	// credentialWords are the words that say a value is a credential, a name joined from words that holds one isnt taken for a name
	credentialWords = map[string]bool{"token": true, "tokens": true, "secret": true, "secrets": true, "password": true, "passwd": true, "key": true, "keys": true, "auth": true, "credential": true, "credentials": true}
)

// referenceForm matches a value made only of references, like ${DB_PASSWORD}, $(DB_PASSWORD), {{.password}}, <password> or %(password)s, then any more, like ${DB_USER}$DB_PASSWORD
// a value that only starts with $ or <, like $ecretPassw0rd, is a value, and so is a bare variable, like $DB_PASSWORD, as the collector has it, $uperS3cret could be a password as easily
var referenceForm = regexp.MustCompile(`^(?:\$\{[^}]*\}|\$\([^)]*\)|\{\{.*?\}\}|<[^>]*>|%\([A-Za-z0-9_.-]+\)s)(?:\$\{[^}]*\}|\$\([^)]*\)|\{\{.*?\}\}|<[^>]*>|%\([A-Za-z0-9_.-]+\)s|\$[A-Z_][A-Z0-9_]*)*$`)

// collectorRef matches the other references the collector takes for a password that names a value, like $vault:acme/shop, $__file{/run/secrets/db} or <%= ENV['DB'] %>,
// with referenceForm and the prefixes ${, $( and {{ the gatekeeper keeps what the collector keeps
var collectorRef = regexp.MustCompile(`^(?:\$[a-z][a-z0-9_-]*(?:[.:][A-Za-z0-9_-]+)+|\$__(?:file|env|vault)\{[^{}]*\}|<%.*%>)$`)

// reference tells if a URL's password or user names a value rather than being one, or is the marker
func reference(p string) bool {
	return strings.Contains(p, marker) || referenceForm.MatchString(p) || collectorRef.MatchString(p) || strings.HasPrefix(p, "${") || strings.HasPrefix(p, "$(") || strings.HasPrefix(p, "{{")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
