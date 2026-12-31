// renders list item names and map keys safely in paths and messages, a name or key that looks like a secret itself is shown as a fixed stand-in
// the stand-in is redacted-key, then redacted-key-2 and on for the next ones in the same object or map, it holds nothing derived from the name
// a diff numbers side B's names first (PairLabels), the side a report is made against
// ordinary names, like web or DB_PASSWORD, are shown as they are
// lookups never use the stand-in, redaction paths and diff steps keep the names as written, except a reported value's steps, which reported.go resolves

package redact

import (
	"cmp"
	"maps"
	"setdrift.io/setdrift-engine/internal/workcount"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// standIn is what a secret-looking name is shown as, the first one in an object or map
const standIn = "redacted-key"

// minLabelJudged is the length below which a name without = : or @ is never judged, no credential pattern or random token is that short
const minLabelJudged = 16

// maxLabelJudged is the longest name, key or path judged, a longer one is taken as a secret whole and hidden, as judging its runs of parts would take too long
// a Kubernetes key or name is at most 317 bytes, and a path the redactor writes is rarely over a few hundred
const maxLabelJudged = 512

// maxLabelWork is how many bytes one object's names, keys and paths can have judged in all, by Scan, Object and the other calls that judge many, labelBudget keeps the count
// judging a name takes time for each byte of each run of its parts, so a cap on each name alone doesnt bound an object of many long names
// once its spent every name left that would be judged is hidden whole, as one too long to judge is
const maxLabelWork = 4 << 20

// labelBudget is what is left of maxLabelWork for one object, the zero value has none left, newLabelBudget gives a full one
type labelBudget struct {
	left int
}

// newLabelBudget gives back a full budget, maxLabelWork bytes of judging
func newLabelBudget() *labelBudget { return &labelBudget{left: maxLabelWork} }

// spend takes a name and tells if theres budget left to judge it, taking its cost when there is, labelWork tells the cost
// a name is charged whether or not its judged already, so which names are hidden doesnt depend on what was judged before
func (b *labelBudget) spend(s string) bool {
	cost := labelWork(s)
	// checking if its more than is left, if so nothing is taken and its hidden
	if cost > b.left {
		b.left = 0
		return false
	}
	b.left -= cost
	return true
}

// labelWork takes a name and gives back how many bytes judging it takes at most, the name whole and each run of up to maxSpanParts of its parts, as secretSpans judges them
// it reads the parts as pathPart does, runs of letters and digits, without a regexp or a list
func labelWork(s string) int {
	workcount.Add(len(s))
	work := len(s)
	var starts [maxSpanParts]int
	n := 0
	// going through the bytes, each part ending adds the runs that end with it
	for i := 0; i < len(s); {
		// checking if a part starts here, if not its skipped
		if !alnum(s[i]) {
			i++
			continue
		}
		start := i
		for i < len(s) && alnum(s[i]) {
			i++
		}
		starts[n%maxSpanParts] = start
		n++
		// adding each run from one of the last maxSpanParts parts to this one
		for j := range min(n, maxSpanParts) {
			work += i - starts[j]
		}
	}
	return work
}

// alnum tells if a byte is an ASCII letter or digit, a byte pathPart takes
func alnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

// judgedBytes counts the bytes secretWhole judges, for the tests that bound the work
var judgedBytes atomic.Int64

// standInShape matches a stand-in, redacted-key or redacted-key-N
var standInShape = workcount.MustCompile(`^redacted-key(?:-([2-9]|[1-9][0-9]+))?$`)

// standInFor gives the stand-in for the nth secret-looking name, counted from 1
func standInFor(n int) string {
	// checking if its the first, if so it has no number
	if n <= 1 {
		return standIn
	}
	return standIn + "-" + strconv.Itoa(n)
}

// secretLabel tells if a name or key looks like a secret itself, whole or in any run of its parts, by the same checks judge makes on a value
// a credential joined to other text, like shop then a space and a token, is found by its part
// it judges one name with a budget of its own, use a labelBudget's secretLabel when one object has many
func secretLabel(s string) bool { return newLabelBudget().secretLabel(s) }

// secretLabel is the package's secretLabel, taking the cost of judging from the budget, a name past the budget is hidden whole
func (b *labelBudget) secretLabel(s string) bool {
	// checking if its short, assigns nothing and holds no escape, if so its never a credential, as secretWhole tells, an escape is undone and judged (keySpans)
	if len(s) < minLabelJudged && !strings.ContainsAny(s, `=:@\%&`) {
		return false
	}
	// checking if its too long to judge, or past the budget, if so its hidden whole, and never kept in plainLabels
	if len(s) > maxLabelJudged || !b.spend(s) {
		return true
	}
	// checking if its a name already judged not a secret, as the same names come up in every object
	if _, ok := plainLabels.Load(s); ok {
		return false
	}
	// invoking keySpans to judge the name whole and by its parts, its defined below, the budget paid for both
	if len(keySpans(s)) > 0 {
		return true
	}
	// keeping it, up to maxPlainLabels, only names that arent secrets are kept
	if plainCount.Load() < maxPlainLabels {
		if _, loaded := plainLabels.LoadOrStore(s, struct{}{}); !loaded {
			plainCount.Add(1)
		}
	}
	return false
}

// plainLabels holds names secretLabel judged not a secret, plainCount how many, up to maxPlainLabels
var (
	plainLabels sync.Map
	plainCount  atomic.Int64
)

// maxPlainLabels is the most names plainLabels keeps
const maxPlainLabels = 1 << 16

// secretWhole tells if a name or key, judged whole, looks like a secret, by the checks judge makes on a value, its defined in assign.go
func secretWhole(s string) bool {
	// checking if its short and assigns nothing, if so its never a credential, which keeps a diff of a large object fast
	if len(s) < minLabelJudged && !strings.ContainsAny(s, "=:@") {
		return false
	}
	judgedBytes.Add(int64(len(s)))
	// a slash, a plus or an equals sign escaped at any depth, \/, \\/, \u002f, \u002b or \u003d, as JSON may write it once or twice, is judged as the mark it is, so a key with base64's marks reads the same escaped or not
	if strings.Contains(s, `\`) {
		s = escapedMark.ReplaceAllStringFunc(s, unescapeMark)
	}
	// invoking idShape to check if its a part shaped like a key or an ID, a long run of letters with digits, hex or a UUID, and lettersToken for a random one with no digit, theyre defined below
	return s != Placeholder && (idShape(s) || lettersToken(s) || judgeAs(s, false) != "")
}

// escapedMark matches a slash, a plus or an equals sign escaped at any depth, one or more backslashes then /, u002f, u002b or u003d
var escapedMark = workcount.MustCompile(`\\+(?:/|u00(?:2[bBfF]|3[dD]))`)

// unescapeMark gives back the mark escapedMark matched
func unescapeMark(m string) string {
	switch strings.ToLower(m[len(m)-2:]) {
	case "2b":
		return "+"
	case "3d":
		return "="
	}
	return "/"
}

// minLettersToken is the shortest run lettersToken judges, and minLettersEntropy the entropy per character it needs, random letters of 24 give about 4.3, a name of words about 3.8
const (
	minLettersToken   = 24
	minLettersEntropy = 4.2
)

// lettersShape matches a run of letters and the marks base64 holds, with no digit, dot or colon
var lettersShape = workcount.MustCompile(`^[A-Za-z+/_=-]+$`)

// lettersToken tells if a run with no digit looks like a random token, like an AWS secret access key that drew no digit, one in a thousand do
// thats 24 or more letters and base64 marks, both cases mixed all through as mixedCase counts them, high entropy, and not a name of words as camelParts reads one, like AmazonEKSWorkerNodePolicy
func lettersToken(s string) bool {
	workcount.Add(len(s))
	if len(s) < minLettersToken || !lettersShape.MatchString(s) {
		return false
	}
	var upper, lower int
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case 'A' <= c && c <= 'Z':
			upper++
		case 'a' <= c && c <= 'z':
			lower++
		}
	}
	letters := upper + lower
	if upper*5 < letters || upper*5 > letters*4 || entropy(s) < minLettersEntropy {
		return false
	}
	// invoking camelParts to check if its a name of words, its defined in entropy.go, random letters hold words too, but with lower-case letters between them no name has
	_, name := camelParts(s)
	return !name
}

// longPart matches a run of 16 or more letters and digits, hexPart one of hex digits, uuidShape a UUID, each can be an API key the patterns call an ID
var (
	longPart  = workcount.MustCompile(`^[A-Za-z0-9]{16,}$`)
	hexPart   = workcount.MustCompile(`^[0-9A-Fa-f]{16,}$`)
	uuidShape = workcount.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)
)

// idShape tells if a name is shaped like a key or an ID, so its never shown in a name
// thats 16 or more hex digits with a digit in them, a UUID, or 16 or more letters and digits a sixth or more of them digits, like a short random password
// a name of words, like AmazonEKSWorkerNodePolicy or previousSnapshotSha256, isnt one
func idShape(s string) bool {
	digits := strings.Count(s, "0") + strings.Count(s, "1") + strings.Count(s, "2") + strings.Count(s, "3") + strings.Count(s, "4") +
		strings.Count(s, "5") + strings.Count(s, "6") + strings.Count(s, "7") + strings.Count(s, "8") + strings.Count(s, "9")
	switch {
	case uuidShape.MatchString(s):
		return true
	case hexPart.MatchString(s):
		return digits > 0
	case longPart.MatchString(s):
		return digits >= 3 && digits*6 >= len(s)
	}
	return false
}

// Label takes one list item name or map key and gives it back as it can be shown, the stand-in when it looks like a secret
// use a Labeler, or SiblingLabels, when more than one such name can be shown together, so two of them dont look the same
func Label(s string) string { return newLabelBudget().label(s) }

// label is Label judging with the budget
func (b *labelBudget) label(s string) string {
	// invoking secretLabel to check if the name looks like a secret, its defined above
	if b.secretLabel(s) {
		return standIn
	}
	return s
}

// Labeler numbers the secret-looking names shown for one object, the first seen is redacted-key, the next redacted-key-2, the same name the same stand-in
// the zero value is ready to use, with a labelBudget of its own for the names it judges
type Labeler struct {
	seen map[string]int
	// budget is what is left for judging names, shared with the rest of the object's judging when Scan or Object made it
	budget *labelBudget
}

// judging gives back the Labeler's budget, a full one the first time when it was made without one
func (l *Labeler) judging() *labelBudget {
	if l.budget == nil {
		l.budget = newLabelBudget()
	}
	return l.budget
}

// Label takes a name and gives it back as it can be shown, numbering a secret-looking one in the order theyre first seen
func (l *Labeler) Label(s string) string {
	// invoking secretLabel to check if the name looks like a secret, its defined above
	if !l.judging().secretLabel(s) {
		return s
	}
	// invoking hide to number it, its defined below
	return l.hide(s)
}

// pathPart matches one part of a name, key or path, a run of letters and digits, so a credential joined to other text by any other character, a dot, a space, a comma, an @ or an _, is judged on its own
var pathPart = workcount.MustCompile(`[A-Za-z0-9]+`)

// maxSpanParts is the most parts of a path judged together, a key with more dots or slashes than that is judged by its spans up to it
const maxSpanParts = 32

// hide gives the stand-in for a name, numbering it in the order names are first seen, whether or not it looks like a secret
func (l *Labeler) hide(s string) string {
	// checking if its been seen, if so it keeps its number
	if n, ok := l.seen[s]; ok {
		return standInFor(n)
	}
	// checking if the map is there
	if l.seen == nil {
		l.seen = map[string]int{}
	}
	l.seen[s] = len(l.seen) + 1
	return standInFor(l.seen[s])
}

// secretSpans takes a path or a key and gives back the byte ranges to hide, each a run of its parts that looks like a secret with no shorter run in it that does
// a key can hold dots and slashes, like a URL with a password in it, so each run of parts is judged whole as well as each part alone
// no run of parts left showing looks like a secret, as any that did would hold one of the runs given back
// its cost is taken from the budget, a path past it, or too long to judge, is hidden whole
func (b *labelBudget) secretSpans(path string) [][2]int {
	// checking if its short, assigns nothing and holds no escape, if so no run of it is a credential, as secretWhole tells
	if len(path) < minLabelJudged && !strings.ContainsAny(path, `=:@\%&`) {
		return nil
	}
	// checking if its too long to judge, or past the budget, if so its hidden whole
	if len(path) > maxLabelJudged || !b.spend(path) {
		return [][2]int{{0, len(path)}}
	}
	return keySpans(path)
}

// keySpans takes a name, a key or a path and gives back the byte ranges that look like a secret, its the one judge every name, key and path is split and judged by,
// so KeyHider, Labeler, Scan and Scrub agree on what to hide
// thats each run of its parts with no shorter run in it that does (secretRuns), and the name whole, or, for a key with a domain, like acme.com/<name>, the domain and the name each whole, when no run in it does
// a key isnt judged a slash at a time, as a secret can hold slashes, like an AWS secret access key or base64
func keySpans(s string) [][2]int {
	// invoking plainKeySpans to judge it as written, its defined below
	if spans := plainKeySpans(s); len(spans) > 0 || !strings.ContainsAny(s, `\%&`) {
		return spans
	}
	// going through each layer of its escapes undone, as Scrub reads a word (everyEncoding in unescape.go), a key that holds a secret once decoded is hidden whole
	d := s
	for range maxEscapeLayers {
		next := unescapedLayer(d)
		if next == d {
			return nil
		}
		d = next
		if len(plainKeySpans(d)) > 0 {
			return [][2]int{{0, len(s)}}
		}
	}
	// checking if a layer is left, if so what it holds cant be judged and its hidden whole, failing closed
	if unescapedLayer(d) != d {
		return [][2]int{{0, len(s)}}
	}
	return nil
}

// plainKeySpans is keySpans of a key as it is written, its escapes left as they are
func plainKeySpans(s string) [][2]int {
	workcount.Add(len(s))
	// checking if its lower-case words run together in camel case, like previousSnapshotSha256, a snapshot's own field, if so its a name
	if wordsKey.MatchString(s) {
		return nil
	}
	runs := secretRuns(s)
	out := runs
	// invoking identifierSpans for the ids, which a half is judged around, its defined in identifier.go
	ids := identifierSpans(s)
	// invoking keyHalves for the name whole or its domain and name, its defined below
	for _, h := range keyHalves(s) {
		// checking if a run in it looks like a secret already, if so its that run thats hidden, as a path shows the rest
		if slices.ContainsFunc(runs, func(r [2]int) bool { return r[0] >= h[0] && r[1] <= h[1] }) {
			continue
		}
		// invoking aroundIDs for the pieces of the half between its ids, each judged whole, its defined below
		for _, p := range aroundIDs(h, ids) {
			if secretWhole(s[p[0]:p[1]]) {
				out = append(out, p)
			}
		}
	}
	return out
}

// aroundIDs takes a range and the ids in a name, and gives back the pieces of the range between them, the range whole when it holds none
// so a half that holds a UUID, like subscriptions/<uuid>/vaults/shop, is judged by its words, never as the UUID it holds
func aroundIDs(h [2]int, ids [][2]int) [][2]int {
	var out [][2]int
	at := h[0]
	for _, d := range ids {
		if d[1] <= at || d[0] >= h[1] {
			continue
		}
		if d[0] > at {
			out = append(out, [2]int{at, d[0]})
		}
		at = max(at, d[1])
	}
	if at < h[1] {
		out = append(out, [2]int{at, h[1]})
	}
	return out
}

// keyHalves gives back the ranges of a name judged whole, the domain and the name of a key with a domain, like acme.com/<name>, or the name whole
// a domain holds dots, which no base64, hex or AWS key does, so a secret is never cut in two by it, while a domain and a name read as one, like com/PrivateIPv4Address, can look random when neither does
func keyHalves(s string) [][2]int {
	// invoking domainCut for the slash after the domain, its defined below
	if c := domainCut(s); c >= 0 {
		return [][2]int{{0, c}, {c + 1, len(s)}}
	}
	return [][2]int{{0, len(s)}}
}

// keyDomain is the shape of a key's domain, a DNS name with a dot in it
var keyDomain = workcount.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// domainCut gives back where the slash after a key's domain is, like the / of acme.com/name, or -1 when it has no domain, keyDomain is a domain's shape
func domainCut(s string) int {
	i := strings.IndexByte(s, '/')
	if i <= 0 || !keyDomain.MatchString(s[:i]) {
		return -1
	}
	return i
}

// secretRuns is secretSpans without the checks of length and budget, for a path secretLabel has paid for already
// a run never holds a part of a volume's id, like the UUID of pvc-<uuid>, nor reaches across the slash after a key's domain, see partGroups
func secretRuns(path string) [][2]int {
	locs := pathPart.FindAllStringIndex(path, -1)
	// invoking partGroups to find which parts a run can join, its defined below
	group := partGroups(path, locs)
	// secret[i][j] tells if the run from part i to part i+j looks like a secret
	secret := make([][]bool, len(locs))
	var out [][2]int
	for i := range locs {
		secret[i] = make([]bool, min(maxSpanParts, len(locs)-i))
	}
	// going through the runs shortest first, so a run that holds a shorter secret run is left out
	for n := 0; n < maxSpanParts; n++ {
		for i := 0; i+n < len(locs); i++ {
			// checking if a shorter run in it already looks like a secret, if so its that run thats hidden
			if n > 0 && (secret[i][n-1] || secret[i+1][n-1]) {
				secret[i][n] = true
				continue
			}
			// checking if the run holds a part of a volume's id or reaches across a domain's slash, if so its not judged, the runs either side are
			if group[i] < 0 || slices.ContainsFunc(group[i+1:i+n+1], func(g int) bool { return g != group[i] }) {
				continue
			}
			// invoking secretWhole to judge the run whole, its defined above
			if secretWhole(path[locs[i][0]:locs[i+n][1]]) {
				secret[i][n] = true
				out = append(out, [2]int{locs[i][0], locs[i+n][1]})
			}
		}
	}
	return out
}

// digestOf matches a hex digest behind its algorithm, sha256: or the @sha256: of an image's reference, or after a field that names a digest, like digest= or checksum:
// its groups are the character before, the algorithm, the field and the hex, digestSizes tells the lengths each can have
var digestOf = workcount.MustCompile(`(?i)(^|[^A-Za-z0-9])(?:(sha1|sha224|sha256|sha384|sha512|md5):|(digest|checksum|md5sum|md5|sha1sum|sha224sum|sha256sum|sha384sum|sha512sum)[=:])([0-9a-f]+)(?:$|[^A-Za-z0-9])`)

// digestLength is the length in hex of each algorithm's digest, by the number in its name
var digestLength = map[string]int{"1": 40, "224": 56, "256": 64, "384": 96, "512": 128}

// digestSizes are the lengths in hex a digest can have behind each algorithm or field, only md5 and checksum take md5's 32, a digest field takes a SHA's
var digestSizes = map[string][]int{
	"sha1": {40}, "sha224": {56}, "sha256": {64}, "sha384": {96}, "sha512": {128}, "md5": {32},
	"md5sum": {32}, "sha1sum": {40}, "sha224sum": {56}, "sha256sum": {64}, "sha384sum": {96}, "sha512sum": {128},
	"digest": {40, 56, 64, 96, 128}, "checksum": {32, 40, 56, 64, 96, 128},
}

// digestSpans gives back the ranges of a name that are provably a digest, the hex digestOf finds, at an exact length for its algorithm or field (digestSizes)
// the digest rule: a hex digest is public, an image's digest or a chart's checksum that restore needs, so its kept only when its shown to be one this way
// a field glued to a word by _ or -, like api_digest=, names no digest, and bare hex, or hex behind any other word, isnt provably one, every judge hides it, a key that looks like a token or an ID (idShape below)
func digestSpans(s string) [][2]int {
	workcount.Add(len(s))
	// checking if it could hold one, every one has a colon or an equals sign, which keeps the common name fast
	if !strings.ContainsAny(s, ":=") {
		return nil
	}
	var out [][2]int
	for _, m := range digestOf.FindAllStringSubmatchIndex(s, -1) {
		name := ""
		switch {
		case m[4] >= 0:
			name = s[m[4]:m[5]]
		case m[6] >= 0 && !strings.ContainsAny(s[m[2]:m[3]], "_-"):
			name = s[m[6]:m[7]]
		}
		if slices.Contains(digestSizes[strings.ToLower(name)], m[9]-m[8]) {
			out = append(out, [2]int{m[8], m[9]})
		}
	}
	return out
}

// partGroups takes a name and its parts, as pathPart finds them, and gives back the group of each part, only parts of one group are judged as a run
// a part inside an identifier (identifierSpans in identifier.go) is -1, in no group, the parts of a key's domain are 0 and of its name 1, any other name is one group
// its the one place a name, a key or a path is told apart from an id, so every judge keeps the same ids, like kubernetes.io/pvc-<uuid>, ebs.csi.aws.com/vol-<id> or an ARM ID's subscription
func partGroups(s string, locs [][]int) []int {
	workcount.Add(len(s))
	group := make([]int, len(locs))
	// invoking domainCut for the slash after a domain, its defined above
	if c := domainCut(s); c >= 0 {
		for j := range locs {
			if locs[j][0] > c {
				group[j] = 1
			}
		}
	}
	// marking the parts inside each identifier
	for _, d := range identifierSpans(s) {
		for j := range locs {
			if locs[j][0] >= d[0] && locs[j][1] <= d[1] {
				group[j] = -1
			}
		}
	}
	return group
}

// Key takes one whole key or name, like a map key that holds dots and slashes, and gives it back as it can be shown
// its the stand-in when the key, or any run of its parts, looks like a secret, so no part of a credential in a key is shown
func (l *Labeler) Key(s string) string {
	// invoking secretLabel to judge the key whole and by its parts, its defined above
	if l.judging().secretLabel(s) {
		return l.hide(s)
	}
	return s
}

// Path takes a path as the redactor writes them, like data.app.env or spec.containers[web].env[DB_PASS].value, and gives it back for showing
// each run of parts that looks like a secret is replaced with its stand-in, the rest is kept as it is, a key with dots or slashes in it is judged whole too
// use PathIn when the object the path is in is at hand, so each key is judged and hidden whole
func (l *Labeler) Path(path string) string {
	workcount.Add(len(path))
	spans := l.judging().secretSpans(path)
	// checking if theres nothing to hide
	if len(spans) == 0 {
		return path
	}
	// marking each byte to hide, runs that overlap or touch are hidden as one
	// each run is hidden on to the next bracket, quote or the end, as the rest of a key with a secret in it, like the end of a password, may not look like one alone
	// and back to where its key starts, as a secret can hold slashes and pluses and its start alone may not look like one, like the je7MtGbClwBF/ of an AWS secret access key (pathKeyStart below)
	hidden := make([]bool, len(path))
	for _, sp := range spans {
		end := len(path)
		if j := strings.IndexAny(path[sp[1]:], `[]"`); j >= 0 {
			end = sp[1] + j
		}
		for i := pathKeyStart(path, sp[0]); i < end; i++ {
			hidden[i] = true
		}
	}
	var b strings.Builder
	for i := 0; i < len(path); {
		// checking if this byte is shown
		if !hidden[i] {
			b.WriteByte(path[i])
			i++
			continue
		}
		j := i
		for j < len(path) && hidden[j] {
			j++
		}
		b.WriteString(l.hide(path[i:j]))
		i = j
	}
	return b.String()
}

// pathKeyStart takes a path and where a range to hide starts, and gives back where to hide from, the start of the key the range is in
// a quoted key, like ["acme.com/<key>"], is hidden from its quote, or from the slash after its domain when the range is in its name, as Key judges it by its domain and name (keyHalves)
// any other key is hidden from the dot or bracket before it, no base64 or hex holds a dot
func pathKeyStart(path string, at int) int {
	// checking if its inside quotes, an odd number of them before it
	if strings.Count(path[:at], `"`)%2 == 1 {
		start := strings.LastIndexByte(path[:at], '"') + 1
		key := path[start:]
		if j := strings.IndexByte(key, '"'); j >= 0 {
			key = key[:j]
		}
		// invoking domainCut for the slash after the key's domain, its defined below
		if c := domainCut(key); c >= 0 && at > start+c {
			return start + c + 1
		}
		return start
	}
	return strings.LastIndexAny(path[:at], `.[]`) + 1
}

// PathIn takes the object or value a path is in and the path, and gives it back for showing, each key and list item name found in the object judged whole by Key
// a key can hold dots, slashes and brackets, so the object tells where each key ends, the longest key that leads to the rest of the path first
// a path that doesnt lead through the object is given back as Path gives it
func (l *Labeler) PathIn(root any, path string) string {
	// invoking resolve to follow the path through the object, its defined below
	if parts, ok := resolve(root, path, true); ok {
		var b strings.Builder
		for _, p := range parts {
			// checking if its a list item's label, if so its in brackets
			switch {
			case p.item:
				b.WriteString("[" + l.Key(p.name) + "]")
			case p.top:
				b.WriteString(l.Key(p.name))
			default:
				b.WriteString("." + l.Key(p.name))
			}
		}
		return b.String()
	}
	return l.Path(path)
}

// pathStep is one key or list item label in a path, as resolve finds it
type pathStep struct {
	name      string
	item, top bool
}

// maxResolve is the most ways resolve tries to read one path, so a path that could be read many ways ends quickly
const maxResolve = 4096

// resolve takes a value, the rest of a path into it and whether its the top, and gives back the keys and list item labels the path goes through, and false when it doesnt lead through the value
func resolve(v any, rest string, top bool) ([]pathStep, bool) {
	tries := 0
	var step func(v any, rest string, top bool) ([]pathStep, bool)
	step = func(v any, rest string, top bool) ([]pathStep, bool) {
		tries++
		// checking if the path is done, or too many ways were tried
		if rest == "" {
			return nil, true
		}
		if tries > maxResolve {
			return nil, false
		}
		switch n := v.(type) {
		case map[string]any:
			r := rest
			// checking if its below the top, if so a key starts with a dot
			if !top {
				if !strings.HasPrefix(r, ".") {
					return nil, false
				}
				r = r[1:]
			}
			// going through the keys the path starts with, longest first
			keys := slices.Collect(maps.Keys(n))
			slices.SortFunc(keys, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
			for _, k := range keys {
				after, ok := strings.CutPrefix(r, k)
				if !ok || (after != "" && after[0] != '.' && after[0] != '[') {
					continue
				}
				if parts, ok := step(n[k], after, false); ok {
					return append([]pathStep{{name: k, top: top}}, parts...), true
				}
			}
		case []any:
			// going through the items, each by its index and by its name when it has one, as walk labels them
			for i, it := range n {
				labels := []string{strconv.Itoa(i)}
				if m, ok := it.(map[string]any); ok {
					if name, ok := m["name"].(string); ok {
						labels = append(labels, name)
					}
				}
				for _, lb := range labels {
					after, ok := strings.CutPrefix(rest, "["+lb+"]")
					if !ok {
						continue
					}
					if parts, ok := step(it, after, false); ok {
						return append([]pathStep{{name: lb, item: true}}, parts...), true
					}
				}
			}
		}
		return nil, false
	}
	return step(v, rest, top)
}

// SafePath takes one path and gives it back for showing, as a new Labeler's Path does
// redaction paths keep their keys as written, so lookups in the manifest still find them, and SafePath is applied only where a path is shown
func SafePath(path string) string {
	var l Labeler
	return l.Path(path)
}

// SiblingLabels takes the keys of one map, or the names of one list's items, and gives back the stand-in for each that looks like a secret
// theyre numbered in sorted order, so the same keys give the same stand-ins wherever theyre read, a diff, a report or the agent blanking it
// a name that doesnt look like a secret isnt in the result
func SiblingLabels(names []string) map[string]string {
	return siblingLabels(names, newLabelBudget())
}

// siblingLabels is SiblingLabels judging with a budget it was given
func siblingLabels(names []string, b *labelBudget) map[string]string {
	var out map[string]string
	n := 0
	// going through the names sorted, and each once
	for _, s := range sortedUnique(names) {
		// invoking secretLabel to check if the name looks like a secret, its defined above
		if !b.secretLabel(s) {
			continue
		}
		// checking if the map is there
		if out == nil {
			out = map[string]string{}
		}
		n++
		out[s] = standInFor(n)
	}
	return out
}

// PairLabels takes the keys, or item names, of one map or list on side A and side B of a diff, and gives back the stand-in for each that looks like a secret
// side B's are numbered among side B's alone, as SiblingLabels does, so a row reads as the report steps ReportedKeys gives against side B
// the ones only side A has are numbered after them, so no two rows of one map look the same
func PairLabels(a, b []string) map[string]string {
	// invoking siblingLabels to number side B's names, its defined above, one budget for both sides
	budget := newLabelBudget()
	out := siblingLabels(b, budget)
	n := len(out)
	// going through the names only side A has, sorted
	for _, s := range sortedUnique(a) {
		// checking if it doesnt look like a secret or side B has it, if so its done
		if !budget.secretLabel(s) || slices.Contains(b, s) {
			continue
		}
		// checking if the map is there
		if out == nil {
			out = map[string]string{}
		}
		n++
		out[s] = standInFor(n)
	}
	return out
}

// sortedUnique gives back names sorted, each once, without changing names
func sortedUnique(names []string) []string {
	out := append([]string(nil), names...)
	slices.Sort(out)
	n := 0
	// keeping each name once
	for i, s := range out {
		if i == 0 || s != out[n-1] {
			out[n] = s
			n++
		}
	}
	return out[:n]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
