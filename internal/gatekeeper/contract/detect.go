// the gatekeeper's own credential detector, strong formats only, since one hit stops every snapshot
// it shares no code with pkg/redact, the collector's detector, so a bug or a bad release of one doesnt blind the other, a test keeps it that way

package contract

import (
	"cmp"
	"math"
	"net/url"
	"setdrift.io/setdrift-engine/internal/workcount"
	"strings"
	"unicode/utf8"
)

// marker is what the collector replaces a detected value with, it never counts as a hit
const marker = "SETDRIFT_REDACTED"

// format is one credential shape the detector knows
type format struct {
	// the rule code a hit is reported as, never the value
	rule string
	re   *workcount.Regexp
}

// formats are the shapes, each with a fixed prefix or structure a real value has and ordinary configuration doesnt
var formats = []format{
	// the BEGIN line and the start of the key itself, base64 after any PEM header lines, raw or with JSON's escaped newlines,
	// so a placeholder after the BEGIN line, like the <private-key> in a CRD description's example layout, isn't one
	{"private-key", workcount.MustCompile(`-----BEGIN [A-Z0-9 ]{0,40}PRIVATE KEY-----(?:\s|\\[nr])*(?:[A-Za-z-]{2,20}: [^\n\\]{1,200}(?:\s|\\[nr])+)*[A-Za-z0-9+/]{32}`)},
	{"aws-key", workcount.MustCompile(`(^|[^A-Z0-9])(AKIA|ASIA)[A-Z2-7]{16}($|[^A-Z0-9])`)},
	// each starts with a fixed prefix, so an _ before it is a boundary, like prod_ then a token, a fine-grained one can hold an _ after its prefix but none runs on before it
	{"github-token", workcount.MustCompile(`(^|[^A-Za-z0-9])(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{60,})`)},
	{"slack-token", workcount.MustCompile(`(^|[^A-Za-z0-9])xox[abprs]-[A-Za-z0-9-]{20,}`)},
	{"stripe-key", workcount.MustCompile(`(^|[^A-Za-z0-9])[sr]k_live_[A-Za-z0-9]{20,}`)},
	{"google-key", workcount.MustCompile(`(^|[^A-Za-z0-9_-])AIza[A-Za-z0-9_-]{35}($|[^A-Za-z0-9_-])`)},
	{"jwt", workcount.MustCompile(`(^|[^A-Za-z0-9_-])eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{16,}`)},
	{"setdrift-api-token", workcount.MustCompile(`(^|[^A-Za-z0-9_])sdt_[A-Za-z0-9_-]{43}($|[^A-Za-z0-9_-])`)},
	{"azure-storage-key", workcount.MustCompile(`AccountKey=[A-Za-z0-9+/]{86}==`)},
}

// the users have no length limit, a bounded repeat in Go's regexp tops out at 1000 and a longer user would slip past one, the string itself is capped, by MaxManifest at most, and the match is linear in it

// slash matches one of the slashes after a scheme, plain or escaped by up to 7 backslashes, as a URL in JSON escaped up to three times has them, like :// or :\\/\\/,
// or encoded, as a URL inside another URL's query, a JSON string or HTML has them, %2F, \u002f, \x2f, &#x2F; or &#47;, the hex in either case
// the collector takes the same forms, so the gatekeeper backstops a URL it finds in any of them
const slash = `(?:\\{0,7}/|%2[fF]|\\{1,7}u002[fF]|\\{1,7}x2[fF]|&#[xX]0{0,4}2[fF];|&#0{0,4}47;)`

// quoteRun matches a run of up to six plain ', YAML inside single quotes writes each one twice, so a password holding a run of two has four there and one holding three has six
const quoteRun = `'{1,6}`

// encodedQuoteRun matches the same in a URL encoded whole or with its userinfo alone encoded, each ' plain or %27, like the %27%27 of postgres%3A%2F%2Fapp%3Aq%27%27Z7<password>%40db
const encodedQuoteRun = `(?:'|\x2527){1,6}`

// withQuotes takes the pattern of one character of a URL's user or password, of one a run of ' can sit next to, a run of ' and the repeat, and gives back the pattern of the whole part
// a run can start or end the part, like the ' of app:'Z7<password>@db or of app:Z7<password>'@db, inside it a run needs a neighbor on each side,
// a neighbor is any character the part takes but one that splits fields, a comma, semicolon, colon, bracket, brace, parenthesis, |, +, =, & or @,
// so a quoted list like 'a://u:p','x@y' runs into no password, and a part of quotes alone isnt one
func withQuotes(char, near, run, repeat string) string {
	return `(?:` + run + `)?(?:` + char + `|` + near + `(?:` + run + near + `)+)` + repeat + `(?:` + run + `)?`
}

// userChar and userNear are what withQuotes takes for a URL's user, passwordChar and passwordNear for its password
const (
	userChar     = `[^/\s:@\[\]"'<>?#\x60]`
	userNear     = `[^/\s:@\[\]"'<>?#\x60,;(){}|+=&]`
	passwordChar = `[^\s@"'<>\x60]`
	passwordNear = `[^\s"'<>\x60@,;:\[\](){}|+=&]`
)

// urlPassword finds scheme://user:password@host, its groups are the scheme's first slash, the user and the password
// a password of any length is one, and it can hold a slash, a plus or an equals sign, like base64, the user can be empty, as in redis://:<password>@redis
// the scheme can have up to eight slashes, like https:///admin:<password>@db.acme.internal, a browser skips the extra ones
// the host can be empty, as the collector has it, so a://:<password>@ and a://:<password>@/x are found, an @ right after the @ isnt a host's end
// the user and the password can hold a run of ' (withQuotes), like postgres://o'brien:q'Z7<password>@db or postgres://app:'Z7<password>@db
// a password can start with @s or be @s alone, like the @<password> of https://u:@<password>@db or the @ of https://u:@@db, the collector takes them too
// one that starts with an @ holds no slash, so the empty password then the git ref of https://ops:@github.com/acme/shop.git@v1.2.3 isnt one
var urlPassword = workcount.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]{0,20}:(` + slash + `)` + slash + `{1,7}((?:` + withQuotes(userChar, userNear, quoteRun, "+") + `)?):(` + withQuotes(passwordChar, passwordNear, quoteRun, "+") + `|@+[^\s@/"'<>\x60]*)@(?:[^@]|$)`)

// urlUser finds scheme://user@host, with or without a password after the user, its groups are the scheme, the scheme's first slash, the user and the password
var urlUser = workcount.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]{0,20}):(` + slash + `)` + slash + `{1,7}([^/\s:@\[\]"'<>?#\x60]+)(?::([^/\s@"'<>\x60]*))?@[^\s/@]`)

// the patterns of a URL encoded whole write each escape's % as \x25, so the same URL encoded twice, its escapes written %25, has its pattern made from them (twice)
// a plain % inside brackets stays %, a URL encoded twice holds none

// percentUser matches one character of a URL's user when the URL is encoded whole, as encodeURIComponent writes it, any but a plain or encoded slash, colon, @, ?, # or bracket
// a plain &, + or = or an encoded space, control character, quote, comma, semicolon, equals sign, <, >, | or backtick isnt one either, those are a form's fields or text around a URL,
// like the %20owner of text=Alert%20from%20https%3A%2F%2Fgrafana.acme.io%20owner%3A%20ops%20on%20call or the %22%2C%22email of an encoded JSON object
// so a user never holds the scheme's own %2F, a match runs past no host, and an image like https%3A%2F%2Fghcr.io%2Facme%2Fshop%3Av1%40sha256%3A0123 holds none
// a ' plain or %27 is one as withQuotes has it, encodeURIComponent leaves it plain, like the o'brien of https%3A%2F%2Fo'brien%3A<password>%40cache, a quote around a field isnt
const percentUser = `(?:[^%/\s:@\[\]"'<>?#\x60&+=]|\x25(?:2[14-689abdeABDE]|3[0-9]|4[1-9a-fA-F]|5[0-9ac-fAC-F]|6[1-9a-fA-F]|7[0-9abdeABDE]|[89a-fA-F][0-9a-fA-F]))`

// percentPasswordEscape matches an escape in a URL's password when the URL is encoded whole, any but an encoded space, control character, quote, <, > or backtick
// a % that starts no escape is one, like the % of 100%ZZ, but never the start of one of those escapes, so %22 is never read as a % then 22
const percentPasswordEscape = `\x25(?:2[13-689a-fA-F]|3[0-9abdfABDF]|[45][0-9a-fA-F]|6[1-9a-fA-F]|7[0-9a-eA-E]|[89a-fA-F][0-9a-fA-F])|\x25(?:[^0-9a-fA-F%\s"'<>\x60&]|[0-9a-fA-F][^0-9a-fA-F%\s"'<>\x60&])`

// percentPasswordChar matches one character of a URL's password when the URL is encoded whole, an escape percentPasswordEscape takes, or a plain one but a space, control character, quote, <, >, backtick or &
// a ' plain or %27 is one, as in percentUser, like the s3'cret of https%3A%2F%2Fo'brien%3As3'cret%40cache or the q%27Z7 of postgres%3A%2F%2Fapp%3Aq%27Z7<password>%40db
const percentPasswordChar = `(?:[^%\s"'<>\x60&]|` + percentPasswordEscape + `)`

// percentNearEscape matches an escape a run of ' can sit next to in an encoded URL's user, one of !, $, %, *, -, ., _ or ~ or a byte of a character past ASCII, none splits fields
const percentNearEscape = `\x25(?:2[145aAdDeE]|5[fF]|7[eE]|[89a-fA-F][0-9a-fA-F])`

// percentPasswordNearEscape matches the same in a password, or an encoded slash, ? or #, like the %2F of q%2F%27Z7<password>, as a plain one is in q/'Z7<password>
const percentPasswordNearEscape = `\x25(?:2[13-5aAdDeEfF]|3[fF]|5[fF]|7[eE]|[89a-fA-F][0-9a-fA-F])`

// percentUserNear and percentPasswordNear are what withQuotes takes for a neighbor in an encoded URL's user and password
const (
	percentUserNear     = `(?:[^%/\s:@\[\]"'<>?#\x60&+=,;(){}|]|` + percentNearEscape + `)`
	percentPasswordNear = `(?:[^%\s"'<>\x60&@,;:\[\](){}|+=/?#]|` + percentPasswordNearEscape + `)`
)

// percentHost matches one character of the host after a URL's encoded @, any but a plain or encoded @, slash, ?, # or what ends a password, which end it
// it can be an escape from the start, like the %5B of an IPv6 host or the %C3%A9 of a host with an accent
const percentHost = `(?:[^%\s@/?#"'<>\x60&]|\x25(?:2[14-689a-eA-E]|3[0-9abdABD]|4[1-9a-fA-F]|5[0-9a-fA-F]|6[1-9a-fA-F]|7[0-9a-eA-E]|[89a-fA-F][0-9a-fA-F]))`

// percentHostStart matches the first character of that host, a letter, digit, bracket, $, { or _, plain or encoded, or one past ASCII, as a hostname, an IP or a variable starts
// so what follows an encoded @ inside a password, like the -'0' or )%23 of app%3A-'Z7%40-'0'<password>@db, isnt a host and the password runs on to the next @
const percentHostStart = `(?:[A-Za-z0-9\[$_{]|[^\x00-\x7f]|\x25(?:5[bBfF]|24|7[bB]|[3][0-9]|[46][1-9a-fA-F]|[57][0-9aA]|[89a-fA-F][0-9a-fA-F]))`

// percentHostQuote matches a run of ' plain or %27 that closes a quote around the URL, one followed by what cant go on in a host or password, a space, quote, comma, bracket or the end
// a ' between characters never ends a host, like the ' of %40-'0'<password>@db, a host holds none
const percentHostQuote = `(?:'|\x2527)+(?:[\s"<>\x60,;)\]}&/?#|]|\x25(?:2[029cC]|3[bB]|5[dD]|7[dD])|$)`

// percentHostEnd matches what ends the host, a plain or encoded slash, ? or #, an encoded space, control character, " , < or >, a plain one, an &, a closing quote, or the end of the string
const percentHostEnd = `(?:\x252[fF]|\x253[fF]|\x2523|\x25[01][0-9a-fA-F]|\x252[02]|\x253[cCeE]|\x2560|\x257[fF]|` + strayEnd + `|[/?#&\s"<>\x60]|` + percentHostQuote + `|$)`

// percentWholeHostEnd is what ends the host of a URL encoded whole or twice, as percentHostEnd but a plain ' or %27 always ends it and the host can start with any character it takes
// these keep the wider host they had, so these keep the wider host, the gatekeeper only tells if a password is there
// a % that starts no escape ends it too, like the %Z of cache,%Zfoo, a plain host holds one, so the password before it is still found (strayEnd)
const percentWholeHostEnd = `(?:\x252[fF]|\x253[fF]|\x2523|\x25[01][0-9a-fA-F]|\x252[027]|\x253[cCeE]|\x2560|\x257[fF]|` + strayEnd + `|[/?#&\s"'<>\x60]|$)`

// strayEnd matches a % that starts no escape, with what follows it, the end of the string, a character thats no hex digit, or one hex digit then one thats none
const strayEnd = `\x25(?:[^0-9a-fA-F]|[0-9a-fA-F](?:[^0-9a-fA-F]|$)|$)`

// percentURL is the pattern of scheme%3A%2F%2Fuser%3Apassword%40host, a URL encoded whole, its groups are the user and the password, an & ends it, encodeURIComponent writes a password's as %26
// the password is the last before a host, which holds no @ and ends the URL or goes on with a path, query, fragment or the next field, the collector and the gatekeeper match it alike
var percentURL = `[a-zA-Z][a-zA-Z0-9+.-]*\x253[aA]\x252[fF]\x252[fF]((?:` + withQuotes(percentUser, percentUserNear, encodedQuoteRun, "+") + `)?)\x253[aA](` + withQuotes(percentPasswordChar, percentPasswordNear, encodedQuoteRun, "+?") + `)\x2540` + percentHost + `+` + percentWholeHostEnd

// urlPercentPassword finds a URL encoded whole with a password, as percentURL has it
var urlPercentPassword = workcount.MustCompile(percentURL)

// urlTwicePassword finds the same encoded twice, like https%253A%252F%252Fu%253A<password>%2540db.acme.io, each escape's % written %25
// its host also ends at an escape encoded once but %25, like the %26 after redis%253A%252F%252F%253A<password>%2540cache inside a query encoded once,
// or at a plain % that starts no escape, like the %Z of x%253A%252F%252Fu%253A<password>%2540cache,%Zfoo
var urlTwicePassword = workcount.MustCompile(strings.ReplaceAll(strings.TrimSuffix(percentURL, percentWholeHostEnd), `\x25`, `%25`) + `(?:` + strings.ReplaceAll(percentWholeHostEnd, `\x25`, `%25`) + `|%(?:[013-9a-fA-F][0-9a-fA-F]|2[0-46-9a-fA-F])|` + strayEnd + `)`)

// urlPartPassword finds a URL encoded in part, each of its scheme's colon, two slashes, userinfo's colon and @ plain or encoded, like https%3A//admin:<password>@db or https://admin:<password>%40db
// its groups are the user and the password, judged decoded, a password holds no plain slash, ?, # or @, so a port before a path, like https%3A//git.acme.io:8443/acme/shop.git@v1.2.3, isnt one
// the forms the other patterns take, plain or encoded throughout, it takes too, the collector has it alike
var urlPartPassword = workcount.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*(?::|\x253[aA])(?:/|\x252[fF]){2}((?:` + withQuotes(`(?:`+percentUser+`|\x2540)`, percentUserNear, encodedQuoteRun, "+") + `)?)(?::|\x253[aA])(` + withQuotes(`(?:[^%\s"'<>\x60&/?#@]|`+percentPasswordEscape+`)`, percentPasswordNear, encodedQuoteRun, "+?") + `)(?:@|\x2540)` + percentHost + `+` + percentWholeHostEnd)

// partMixed takes a match of a URL encoded in part, its user and its password, and tells if its delimiters are mixed in a way no other URL pattern takes
// a plain colon after the scheme and plain colon and @ in the userinfo are a plain URL's, a plain :// with an encoded colon in the userinfo is one whose userinfo alone is encoded, every one encoded is a URL encoded whole
// so a URL those judge is judged once, as before, the collector has it alike
func partMixed(whole, user, password string) bool {
	workcount.Add(len(whole))
	i := 0
	for i < len(whole) && strings.IndexByte(schemeChars, whole[i]) >= 0 {
		i++
	}
	// enc takes a delimiter at a place, plain or encoded, and gives back its length and whether its encoded
	enc := func(k int) (int, bool) {
		if k < len(whole) && whole[k] == '%' {
			return 3, true
		}
		return 1, false
	}
	n, colon := enc(i)
	i += n
	n, first := enc(i)
	i += n
	n, second := enc(i)
	i += n + len(user)
	n, userColon := enc(i)
	_, at := enc(i + n + len(password))
	switch {
	case !colon && !userColon && !at:
		return false
	case !colon && !first && !second && userColon:
		return false
	case colon && first && second && userColon && at:
		return false
	}
	return true
}

// partShape tells if a string could hold a URL encoded in part, an encoded colon or @ and two slashes, plain or encoded, in any case
func partShape(s string) bool {
	return (strings.Contains(s, "%3A") || strings.Contains(s, "%3a") || strings.Contains(s, "%40")) && (strings.Contains(s, "//") || strings.Contains(s, "%2F") || strings.Contains(s, "%2f"))
}

// urlUserinfoPassword finds scheme://user%3Apassword%40host or scheme://user%3Apassword@host, a URL whose userinfo alone is encoded, its groups are the user and the password
// the password holds no plain slash, ?, # or @, so a path after a port, like the 8443/acme/shop.git@v1.2.3 of https://git.acme.io%3A8443/acme/shop.git@v1.2.3, isnt one
// the user can hold an encoded @, like the alice%40acme of https://alice%40acme%3A<password>@db, and the user and the password a ' plain or %27, as withQuotes has it
var urlUserinfoPassword = workcount.MustCompile(strings.TrimSuffix(userinfoURL, userinfoAt) + `(?:@` + percentHostStart + percentHost + `*` + percentHostEnd + `|(?:\x2540|\x252540)(?:` + percentHostStart + percentHost + `*` + percentHostEnd + `)?)`)

// userinfoURL is the pattern of that URL up to its host, its user, password and @
var userinfoURL = `[a-zA-Z][a-zA-Z0-9+.-]*://((?:` + withQuotes(`(?:`+percentUser+`|\x2540)`, percentUserNear, encodedQuoteRun, "+") + `)?)\x253[aA](` + withQuotes(`(?:[^%\s"'<>\x60&/?#@]|`+percentPasswordEscape+`)`, percentPasswordNear, encodedQuoteRun, "+?") + `)` + userinfoAt

// userinfoAt is the @ that ends that URL's password, plain, %40 or %2540, an encoded one needs no host after it, the password runs on to the last @ (userinfoLastAt)
const userinfoAt = `(?:\x2540|\x252540|@)`

// userinfoLastAt takes a string and the places of a match of urlUserinfoPassword or urlUserinfoAnyHost, and when the @ that ends its password is encoded, %40 or %2540, moves the password's end to the last @ before the URL ends (urlEnd)
// thats the real host, so a password holding an encoded @ then what ends a host, like the ab mK2 after the first %40 of app%3Az7%40ab mK2%40db, is judged whole, the collector has it alike
func userinfoLastAt(s string, ix []int) {
	workcount.Add(len(s))
	// checking if the @ is encoded
	if atLen(s[ix[5]:]) < 3 {
		return
	}
	at := -1
	// going through the URL to where it ends, invoking urlEnd, its defined below, keeping the last @
	k := ix[5] + 1
	for ; k < len(s) && !urlEnd(s, k); k++ {
		if atLen(s[k:]) > 0 {
			at = k
		}
	}
	// counting the bytes gone through, for the tests that bound how work grows, invoking workcount.Add, it does nothing unless a test counts
	workcount.Add(k - ix[5])
	if at > ix[5] {
		ix[5] = at
		ix[1] = max(ix[1], at)
	}
}

// urlEnd tells if a URL ends at a place of a string, at a line break, an = after a space and a name, a quote then a comma, a space before a #, or what starts another URL, ://, %3A%2F%2F or %253A%252F%252F in any case
// so the value after it, like the --git= flag, the ,"owner": field or the # owner comment after a URL, or another URL, isnt read as its password, the collector has it alike
// a space, quote, slash, ? or # alone doesnt end it, a password can hold them, like the ' mK2 of app%3Az7%40ab' mK2%40db
func urlEnd(s string, k int) bool {
	switch c := s[k]; c {
	case '\n', '\r':
		return true
	case '=':
		// checking if a name after a space is before it, like the --git of --git=, an = inside a password isnt
		j := k
		for j > 0 && nameByte(s[j-1]) {
			j--
		}
		return j < k && j > 0 && (s[j-1] == ' ' || s[j-1] == '\t')
	case '"', '\'':
		return k+1 < len(s) && s[k+1] == ','
	case ' ', '\t':
		return k+1 < len(s) && s[k+1] == '#'
	case ':':
		return strings.HasPrefix(s[k:], "://")
	case '%':
		return len(s)-k >= 9 && strings.EqualFold(s[k:k+9], "%3A%2F%2F") || len(s)-k >= 15 && strings.EqualFold(s[k:k+15], "%253A%252F%252F")
	}
	return false
}

// nameByte tells if c can be in a name before an =, a letter, digit, _, . or -
func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-'
}

// atLen gives back the length of the @ a string starts with, plain, %40 or %2540 in any case, or 0 when it starts with none, the collector has it alike
func atLen(s string) int {
	switch {
	case strings.HasPrefix(s, "@"):
		return 1
	case len(s) >= 3 && s[0] == '%' && s[1:3] == "40":
		return 3
	case len(s) >= 5 && strings.EqualFold(s[:5], "%2540"):
		return 5
	}
	return 0
}

// urlUserinfoAnyHost finds the same with any host after an @ inside the password, as a ' or what follows it, like the -'0' of app%3A-'Z7%40-'0'<password>@db
// so a password whose run to the real host holds what the pattern takes in no password, like a ; next to a ', is still found, the gatekeeper only tells if theres one, not where
var urlUserinfoAnyHost = workcount.MustCompile(userinfoURL + percentHost + `+(?:` + percentHostEnd + `|'|\x2527)`)

// with encoded slashes a user, which stops at a plain slash, runs on over the host and path to the next colon, like https:%2F%2Fghcr.io%2Facme%2Fshop:v1@sha256:0123
// so a match whose user holds the slash its scheme is written with, or for a token as the user whose password does, runs past the host and isnt one
// only that form, a slash inside userinfo is encoded one level deeper, like %252F in a %2F URL, so a password is never passed over for it, the collector judges them alike

// maxPassedOver is how many matches of a URL pattern one string can have passed over, each is searched again from its user, the rest are judged as they are, so a string is searched a bounded number of times
const maxPassedOver = 32

// maxPassedLen is the longest match of a URL pattern that can be passed over, an image or a redirect URL is far shorter, a longer one is judged as it is, so each search again is short
const maxPassedLen = 4096

// scpUser finds git's scp form, user@github.com:acme/shop.git, a host with a dot then a colon, so an image digest like shop@sha256: isnt one, the user is its group
var scpUser = workcount.MustCompile(`(?:^|[\s"'=,(\[])([A-Za-z0-9_.~+-]{20,})@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+:`)

// containerSchemes are the schemes whose userinfo is an Azure Blob container's name, like the shop-data of abfss://shop-data at acme.dfs.core.windows.net, not a user
var containerSchemes = map[string]bool{"abfs": true, "abfss": true, "wasb": true, "wasbs": true}

// driveSlash matches what urlPassword takes for a password when it starts with a slash, in any form slash has
var driveSlash = workcount.MustCompile(`^` + slash)

// driveURL matches a URL a drive can follow, a file URL, or one with three slashes or more after its scheme, like https:///C:/x, a one-letter user elsewhere, like the a of redis://a:/s3cret@db, has a password, the collector has them alike
var driveURL = workcount.MustCompile(`^(?:(?i:file):|[a-zA-Z][a-zA-Z0-9+.-]*:(?:` + slash + `){3})`)

// drivePath tells if a URL's user and password are a Windows drive and the path after it, a one-letter user then a password that starts with a slash,
// like the C and /app/node_modules/ of file:///C:/app/node_modules/@acme/ui/index.js, the collector has them alike
func drivePath(user, password string) bool {
	return len(user) == 1 && ('a' <= user[0] && user[0] <= 'z' || 'A' <= user[0] && user[0] <= 'Z') && driveSlash.MatchString(password)
}

// portPath matches what urlPassword takes for a password when its a port then a path, query or fragment, like 8443/acme/shop.git in https://git.acme.io:8443/acme/shop.git@v1.2.3
// only a number, a word before a slash, like the s3cret of deploy:s3cret/pass@, is a password, the slash can be escaped or encoded as slash lists, like 8443%2Facme
var portPath = workcount.MustCompile(`^\d{1,5}(?:` + slash + `|[?#])`)

// Detect is detect for the gatekeeper's own texts, like an error from ingest it is about to log
func Detect(s string) string { return detect(s) }

// detect takes one string and gives back the rule code of the first credential shape in it, empty when theres none
// it looks at the string as it is and at what each encoded piece of it holds, base64, base32 or hex, compressed or not, up to maxPeel layers, like wrangler's base64 of gzip of an object
// it has MaxInflate to inflate, and gives back inflate-limit when thats not enough, as what wasnt inflated could hold anything, and encoded-too-deep for a value still encoded past maxPeel layers
func detect(s string) string {
	// invoking newChecker for a checker of its own, its defined in budget.go
	return newChecker().detect(s)
}

// detect is detect with what the checker has left to inflate, a manifest's strings share it, invoking detectText, its defined below
func (c *checker) detect(s string) string {
	return c.detectText(s, maxPeel)
}

// detectText reads a string with layers left, as it is and every other way it writes the same text, at the top and under each encoding the same
// the string is read as it is, then with its escapes taken out, as often as they were put in, JSON's, YAML's and HTML's, so base64 wrapped with \n or holding \/ is read joined, and a key written as \u escapes is read as a key, invoking unescapedAll, its defined in budget.go
// then that with its percent escapes taken out is read for the credential shapes and its encoded pieces, as base64 percent-encoded for a URL, but not for the URLs in it, which detectPercent reads encoded
func (c *checker) detectText(s string, layers int) string {
	rule := c.detectIn(s, layers)
	// checking if its text, bytes that arent UTF-8, like base64 of base32 decoded as base64, write nothing with escapes, a top-level string always is, invoking textual, its defined below
	if !textual(s) {
		return cmp.Or(c.stopped(), rule)
	}
	u, ok := unescapedAll(s)
	if ok && rule == "" && c.stopped() == "" {
		rule = c.detectIn(u, layers)
	}
	if p, ok := unescaped(u, true); ok && rule == "" && c.stopped() == "" {
		if c.spend(len(p)); c.read >= 0 {
			// invoking detectShapes, its defined below
			if rule = detectShapes(p); rule == "" {
				rule = c.detectPieces(p, layers)
			}
		}
	}
	// checking if a budget ran out, if so the string wasnt all looked at
	if rule := c.stopped(); rule != "" {
		return rule
	}
	return rule
}

// textual tells if s is UTF-8, the only bytes escapes write text in, the collector's lookString judges the same
func textual(s string) bool { return utf8.ValidString(s) }

// detectShapes is detectPlain for the credential shapes alone, a key or a token, not the URLs, the example credentials are no shape, invoking withoutExamples, its defined below
func detectShapes(s string) string {
	s = withoutExamples(s)
	for _, f := range formats {
		if f.re.MatchString(s) {
			return f.rule
		}
	}
	return ""
}

// detectIn is detect with the layers left to look under
func (c *checker) detectIn(s string, layers int) string {
	// nothing shorter holds any of the shapes but a URL with a password, like s3://:pw@redis, which has an @, or x://u%3Apw%40h, which has it encoded
	if len(s) < 16 && !strings.Contains(s, "@") && !strings.Contains(s, "%40") {
		return ""
	}
	// counting what is read, invoking spend, its defined in budget.go
	if c.spend(len(s)); c.read < 0 {
		return ""
	}
	if rule := detectPlain(s); rule != "" {
		return rule
	}
	return c.detectPieces(s, layers)
}

// detectPieces is detectIn for the encoded pieces of s alone
func (c *checker) detectPieces(s string, layers int) string {
	// going over each encoded piece, decoding it and looking once more, at the bytes it decodes to and at what they inflate to, like a key in a ConfigMap's binaryData
	// invoking pieces and decodings, theyre defined in budget.go
	for _, p := range pieces(s) {
		for _, raw := range decodings(p.text) {
			// checking if theres no layer left, if so a piece still encoded stops the check, invoking deep, its defined in budget.go
			if layers <= 0 {
				if rule := c.deep(raw); rule != "" {
					return rule
				}
			} else {
				// read as text every way it writes the same, invoking detectText, its defined above
				if rule := c.detectText(string(raw), layers-1); rule != "" {
					return rule
				}
				// checking if its compressed, if so whats inflated is looked at too, invoking unpack, its defined in budget.go
				// invoking detectInflated, its defined below
				if out, ok := c.unpack(raw); ok {
					if rule := c.detectInflated(out, layers-1); rule != "" {
						return rule
					}
				}
			}
			// checking if the budget ran out, if so theres no use looking further
			if c.stopped() != "" {
				return ""
			}
		}
	}
	return ""
}

// detectInflated looks at what a stream inflated to with layers left, and when thats not text, at what it inflates to in turn, so gzip inside gzip is read as deep as base64 is
// with no layer left, bytes that arent text and still inflate stop the check, invoking deep, its defined in budget.go, the collector's lookInflated is the same
// it reads on only through gzip, zstd and streams that end cleanly, so the bytes inside a tarball, which seldom read as deflate for long, cost little
func (c *checker) detectInflated(out []byte, layers int) string {
	if rule := c.detectText(string(out), layers); rule != "" || readable(out) || c.stopped() != "" {
		return rule
	}
	if layers <= 0 {
		return c.deep(out)
	}
	// a weak stream thats cut short or holds a bad code, as random bytes do almost always, has what came out looked at as text and is read no further
	next := c.stream(out)
	if len(next.out) == 0 {
		return ""
	}
	if !next.strong && !next.whole {
		return c.detectText(string(next.out), layers-1)
	}
	return c.detectInflated(next.out, layers-1)
}

// examples are the credentials vendors publish in their docs as examples, AWS's two documented access key pairs, which are in many CRDs' descriptions and READMEs and grant nothing
// each is matched exactly, never by pattern, a key of the same shape that isnt one of them is still a credential, the collector's list is the same, see pkg/redact/examples.go
var examples = []string{"AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "AKIAI44QH8DHBEXAMPLE", "je7MtGbClwBF/2Zp9Utk/h3yCo8nvbEXAMPLEKEY"}

// withoutExamples gives back s with each example credential's letters and digits written as x, the same length, so no shape matches the example, and what is around it, like a password after it in a URL, is matched as before
// its used for the shapes alone, the encoded pieces are read from the string as it is, so an example inside base64 never breaks a run
func withoutExamples(s string) string {
	if !strings.Contains(s, "EXAMPLE") {
		return s
	}
	for _, e := range examples {
		if strings.Contains(s, e) {
			s = strings.ReplaceAll(s, e, xOut(e))
		}
	}
	return s
}

// xOut writes each letter and digit of s as x, keeping its other characters, like the slashes of a secret key
func xOut(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '+' {
			return r
		}
		return 'x'
	}, s)
}

// detectPlain is detect without the decoding, the example credentials are no shape, invoking withoutExamples, its defined above
func detectPlain(s string) string {
	workcount.Add(len(s))
	s = withoutExamples(s)
	for _, f := range formats {
		if f.re.MatchString(s) {
			return f.rule
		}
	}
	// checking if it holds a URL whose userinfo holds a quote, invoking quotedFind, its defined in quoted.go
	if quotedFind(s) {
		return "url-password"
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
		p, ok := unquoted(m[2], m[3])
		return ok && !reference(p) && !portPath.MatchString(p) && !(driveURL.MatchString(m[0]) && drivePath(m[2], p))
	}) {
		return "url-password"
	}
	return detectPercent(s)
}

// detectPercent takes a string and gives back url-password when it holds a URL encoded whole, encoded twice or with its userinfo alone encoded, with a password, empty when it doesnt
// it holds no plain @, so its checked whether the string has one or not, a password judged decoded, so an encoded ${PW} or 8443%2Facme isnt one, once decoded twice for a URL encoded twice
// a URL encoded twice holds %253, and one with its userinfo alone encoded :// and %3A, a string without them isnt searched for it
func detectPercent(s string) string {
	if percentFind(urlPercentPassword, s, 1) {
		return "url-password"
	}
	if strings.Contains(s, "%253") && percentFind(urlTwicePassword, s, 2) {
		return "url-password"
	}
	if strings.Contains(s, "://") && (strings.Contains(s, "%3A") || strings.Contains(s, "%3a")) && (percentFind(urlUserinfoPassword, s, 1) || percentFind(urlUserinfoAnyHost, s, 1)) {
		return "url-password"
	}
	if partShape(s) && percentFind(urlPartPassword, s, 1) {
		return "url-password"
	}
	return ""
}

// percentFind takes a pattern of an encoded URL, a string and how many times its encoded, and tells if a match holds a password once decoded that many times
// a reference, a port before a path or a Windows drive's path, like the C and %2Fx of file%3A%2F%2FC%3A%2Fx%40y, isnt one
// a match that isnt one and holds what starts another URL, its colon and slash plain or encoded, is searched again from its user, as urlFind does,
// like the second URL of https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2Chttps%3A%2F%2Fu%3A<password>%40db, whose host the first runs on over, the collector has it alike
func percentFind(re *workcount.Regexp, s string, times int) bool {
	pp := passwordPatterns[re]
	passed := 0
	// going through the matches, from where the last one ended, or from where the user of one searched again starts
	for off := 0; off <= len(s); {
		ix := re.FindStringSubmatchIndex(s[off:])
		// checking if theres no other match
		if ix == nil {
			return false
		}
		// checking if its the pattern of a URL whose userinfo alone is encoded, if so its password runs to the last @ before the URL ends, invoking userinfoLastAt, its defined above
		if re == urlUserinfoPassword || re == urlUserinfoAnyHost {
			userinfoLastAt(s[off:], ix)
		}
		whole, user, p := s[off+ix[0]:off+ix[1]], s[off+ix[2]:off+ix[3]], s[off+ix[4]:off+ix[5]]
		// checking if its a URL encoded in part whose delimiters another pattern takes, if so its judged there, invoking partMixed, its defined above
		mixed := re != urlPartPassword || partMixed(whole, user, p)
		// checking if its host ends at a %, if so that end is trimmed before decoding, so a drive's path after a stray %, like file%3A%2F%2FC%3A%2Fx%40y%Z, is still told
		if k := max(0, len(whole)-maxStrayTail); strayTail.MatchString(whole[k:]) {
			whole = whole[:k+strayTail.FindStringIndex(whole[k:])[0]]
		}
		// decoding each part as many times as its encoded, checking if it decodes, if not its judged as it is
		for range times {
			whole, user, p = unescape(whole), unescape(user), unescape(p)
		}
		if p, ok := unquoted(user, p); mixed && ok && !reference(p) && !portPath.MatchString(p) && !(driveURL.MatchString(fileScheme(whole)) && drivePath(user, p)) {
			return true
		}
		pass := passed < maxPassedOver && ix[1]-ix[0] <= maxPassedLen
		// checking if it holds what starts another URL, if so the search goes on from its user
		if pass && (nextScheme(s, off+ix[2], off+ix[1]) || encodedScheme.MatchString(s[off+ix[2]:off+ix[1]])) {
			passed++
			off += ix[2]
			continue
		}
		// checking if its judged as it is, after maxPassedOver passed over or longer than maxPassedLen, if so the search goes on from a URL inside it, invoking resumeAt, its defined below
		if !pass && pp != nil {
			off = resumeAt(pp, s, off, ix)
			continue
		}
		// going on from the % its host ends at when it ends at one, else from its end, invoking nextFrom, its defined below
		off = nextFrom(s, off+ix[0], off+ix[1])
	}
	return false
}

// strayTail matches a host's end at a %, an escape plain or with its % encoded, or a % that starts no escape, with what the end takes after it, at the end of a match
// like the %2F of db%2Fs3%3A%2F%2F or the %Fs of db%Fs3%3A%2F%2F, each taking what starts the next URL's scheme
var strayTail = workcount.MustCompile(`(?:%25|%)(?:[0-9a-fA-F]{2}|[^0-9a-fA-F]|[0-9a-fA-F](?:[^0-9a-fA-F]|$)|$)$`)

// maxStrayTail is the longest a host's end at a % can be, %25, a hex digit and a character of 4 bytes
const maxStrayTail = 8

// nextFrom takes a string and where a match of an encoded URL's pattern starts and ends, and gives back where the search goes on after it
// from the % its host ends at when it ends at one, as the end can take the first letters of the next URL's scheme, else from where it ends, the collector has it alike
func nextFrom(s string, start, stop int) int {
	from := max(start, stop-maxStrayTail)
	// checking if its host ends at a %, if so the search goes on from it
	if loc := strayTail.FindStringIndex(s[from:stop]); loc != nil {
		return max(from+loc[0], start+1)
	}
	return max(stop, start+1)
}

// unquoted takes a URL's user and password and gives back the password without the ' that start or end it, and whether it can be one
// a password that starts and ends in a ', like the 'x' of https%3A%2F%2Fapp.acme.io%3A'x'%40cache, isnt replaced by span, quotedURL replaces that URL whole, and a user that ends in one before a password that starts with one
// a quoted key and its value, like the 'redis://cache':'<address>' of a map, neither is a password, the collector has it alike
func unquoted(user, p string) (string, bool) {
	if strings.HasPrefix(p, "'") && (strings.HasSuffix(p, "'") || strings.HasSuffix(user, "'")) {
		return "", false
	}
	p = strings.Trim(p, "'")
	return p, p != ""
}

// encodedScheme matches what starts another URL with its colon encoded, once or twice, a colon then a slash plain or encoded, in any case, the collector has it alike
var encodedScheme = workcount.MustCompile(`(?i)%3a(?:/|%2f)|%253a%252f`)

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
// after maxPassedOver such matches the rest are judged as they are, and so is one longer than maxPassedLen
func urlFind(re *workcount.Regexp, s string, user int, past, ok func(m []string) bool) bool {
	pp := passwordPatterns[re]
	passed := 0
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
		// checking if its a password's pattern judged as it is, if so the search goes on from a URL inside it, invoking resumeAt, its defined below
		if !pass && pp != nil {
			off = resumeAt(pp, s, off, ix)
			continue
		}
		// going on from the match's last character, a host's first, which the pattern takes to tell an @ ends the userinfo, so a URL starting right there is still found, like the s3:// of a://u@s3://<token>@bucket
		off += max(ix[1]-1, ix[0]+1)
	}
	return false
}

// passwordPattern is a URL pattern whose last group is a password, with the same pattern anchored at the start and whether its an encoded URL's, whose colon can be encoded too
type passwordPattern struct {
	anchor  *workcount.Regexp
	encoded bool
}

// passwordPatterns are the URL patterns whose last group is a password, each searched again from a URL inside a match judged as it is (resumeAt)
var passwordPatterns = map[*workcount.Regexp]*passwordPattern{
	urlPassword:        anchored(urlPassword, false),
	urlPercentPassword: anchored(urlPercentPassword, true),
	urlTwicePassword:   anchored(urlTwicePassword, true),
	urlPartPassword:    anchored(urlPartPassword, true),
}

// anchored takes a URL pattern and whether its an encoded URL's, and gives back its passwordPattern, the anchored copy made once
func anchored(re *workcount.Regexp, encoded bool) *passwordPattern {
	return &passwordPattern{anchor: workcount.MustCompile(`^(?:` + re.String() + `)`), encoded: encoded}
}

// maxResumeTries is how many URLs that start inside a password resumeAt tries, from the last, so a password full of colons costs a bounded number of tries
const maxResumeTries = 32

// maxScheme is the longest scheme urlPassword takes after its first letter and colon, 21 bytes, a match inside a longer one starts 21 before the colon
const maxScheme = 21

// resumeAt takes a URL pattern whose last group is a password, a string, where a search started and a match of it judged as it is, after maxPassedOver passed over or longer than maxPassedLen,
// and gives back where the search goes on, so a URL that starts inside the match is still found, like the redis URL after a list of 33 like https://git.acme.io:8443/acme/shop.git,
// from the last URL that starts inside the password and makes a match there, else the first that starts inside the host, else the match's end, the collector has it alike
func resumeAt(p *passwordPattern, s string, off int, ix []int) int {
	start, end, stop := off+ix[len(ix)-2], off+ix[len(ix)-1], off+ix[1]
	// counting the password and host, the most its loops go through, for the tests that bound how work grows
	workcount.Add(stop - start)
	// going through the URLs that start inside the password, from the last, checking if one makes a match before the end
	tries := 0
	for c := end - 1; c >= start && tries < maxResumeTries; c-- {
		if !schemeColon(s, c, p.encoded) {
			continue
		}
		tries++
		if at, ok := startsMatch(p, s, start, c, stop); ok {
			return at
		}
	}
	// going through the host, checking if a URL starts in it
	for c := end; c < stop; c++ {
		if schemeColon(s, c, p.encoded) {
			return max(schemeStart(s, end, c), off+ix[0]+1)
		}
	}
	// checking if its an encoded URL's pattern, if so the search goes on from the % its host ends at when it ends at one
	if p.encoded {
		return nextFrom(s, off+ix[0], stop)
	}
	// going on from the match's last character, a host's first, as urlFind does, so a URL starting right there is still found
	return max(stop-1, off+ix[0]+1)
}

// schemeColon tells if a scheme's colon is at a place of a string, a colon then a slash in any form slash takes, or for an encoded URL's pattern a colon then a slash encoded as encodedScheme has them
func schemeColon(s string, c int, encoded bool) bool {
	if s[c] == ':' {
		return oneSlash.MatchString(s[c+1 : min(len(s), c+1+maxSlash)])
	}
	return encoded && s[c] == '%' && encodedSchemeAt.MatchString(s[c:min(len(s), c+10)])
}

// encodedSchemeAt matches what encodedScheme does at the start of a string
var encodedSchemeAt = workcount.MustCompile(`^(?:` + encodedScheme.String() + `)`)

// startsMatch takes a URL pattern whose last group is a password, a string, where the password starts, a scheme's colon inside it and where the judged match ends,
// a match from there can run up to maxPassedLen past that end, like redis://u:@<password>@cache, whose password the judged match ended inside
// and gives back where a match of the URL with that colon starts, and whether one does before that end, from the scheme's first letter, or for a scheme too long for urlPassword 21 before the colon
func startsMatch(p *passwordPattern, s string, from, colon, stop int) (int, bool) {
	i := firstLetter(s, schemeStart(s, from, colon), colon)
	if i < 0 {
		return 0, false
	}
	if p.anchor.MatchString(s[i:min(len(s), stop+maxPassedLen)]) {
		return i, true
	}
	// checking if the scheme is longer than urlPassword takes, if so a match starts 21 before the colon
	if colon-i <= maxScheme {
		return 0, false
	}
	j := firstLetter(s, colon-maxScheme, colon)
	return j, j >= 0 && p.anchor.MatchString(s[j:min(len(s), stop+maxPassedLen)])
}

// schemeStart takes a string, a place to go back no further than and a scheme's colon, and gives back where the scheme's characters before the colon start
func schemeStart(s string, from, colon int) int {
	i := colon
	for i > from && strings.IndexByte(schemeChars, s[i-1]) >= 0 {
		i--
	}
	return i
}

// schemeChars are the characters a scheme holds
const schemeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+.-"

// firstLetter gives back the place of the first ASCII letter of a string from one place to another, -1 when theres none
func firstLetter(s string, from, to int) int {
	for i := from; i < to; i++ {
		if c := s[i] | 0x20; c >= 'a' && c <= 'z' {
			return i
		}
	}
	return -1
}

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
var oneSlash = workcount.MustCompile(`^` + slash)

// maxSlash is the longest a slash in slash's forms can be, 7 backslashes then u002f
const maxSlash = 12

// sameSlash takes a slash as a scheme writes it and a string, and tells if the string holds that slash, in any case, and for one escaped by backslashes, by just as many
// a plain slash, escaped or not, is never held, a user and a token's password stop at one
func sameSlash(form, s string) bool {
	workcount.Add(len(form) + len(s))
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
var userSeparators = workcount.MustCompile(`[._~-]+`)

// tokenUser tells if a URL's user is itself a token, like Azure DevOps' https://<PAT>@dev.azure.com, rather than an account name like git, deploy or oauth2
// its a token if a format knows its shape, like ghp_, or its 20 characters or more of a token's characters and is
// hex of 16 bytes or more, or has a run of 16 or more between dots, dashes, underscores and tildes that holds a digit or both cases, with a random token's entropy and isnt a camel-case name
// an Azure DevOps PAT, 52 characters of lower-case base32, isnt read as words
// so deploy-bot-production and ServiceAccountForCiCd are kept, a 52-character Azure DevOps PAT, a 40-character hex token and a random 32-character one arent
func tokenUser(u string) bool {
	workcount.Add(len(u))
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
	workcount.Add(len(s))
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
	workcount.Add(len(s))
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
	nameGapParts = workcount.MustCompile(`(?i:k8s|v\d+|alpha\d*|beta\d*|rc\d*)|At|By|Go|In|Is|No|Of|On|Or|To|Up`)
	// credentialWords are the words that say a value is a credential, a name joined from words that holds one isnt taken for a name
	credentialWords = map[string]bool{"token": true, "tokens": true, "secret": true, "secrets": true, "password": true, "passwd": true, "key": true, "keys": true, "auth": true, "credential": true, "credentials": true}
)

// referenceForm matches a value made only of references, like ${DB_PASSWORD}, $(DB_PASSWORD), {{.password}}, <password> or %(password)s, then any more, like ${DB_USER}$DB_PASSWORD
// a value that only starts with $ or <, like $ecretPassw0rd, is a value, and so is a bare variable, like $DB_PASSWORD, as the collector has it, $uperS3cret could be a password as easily
var referenceForm = workcount.MustCompile(`^(?:\$\{[^}]*\}|\$\([^)]*\)|\{\{.*?\}\}|<[^>]*>|%\([A-Za-z0-9_.-]+\)s)(?:\$\{[^}]*\}|\$\([^)]*\)|\{\{.*?\}\}|<[^>]*>|%\([A-Za-z0-9_.-]+\)s|\$[A-Z_][A-Z0-9_]*)*$`)

// collectorRef matches the other references the collector takes for a password that names a value, like $vault:acme/shop, $__file{/run/secrets/db} or <%= ENV['DB'] %>,
// with referenceForm and the prefixes ${, $( and {{ the gatekeeper keeps what the collector keeps
var collectorRef = workcount.MustCompile(`^(?:\$[a-z][a-z0-9_-]*(?:[.:][A-Za-z0-9_-]+)+|\$__(?:file|env|vault)\{[^{}]*\}|<%.*%>)$`)

// reference tells if a URL's password or user names a value rather than being one, or is the marker
func reference(p string) bool {
	return strings.Contains(p, marker) || referenceForm.MatchString(p) || collectorRef.MatchString(p) || strings.HasPrefix(p, "${") || strings.HasPrefix(p, "$(") || strings.HasPrefix(p, "{{")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
