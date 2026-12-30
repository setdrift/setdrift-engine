// reads a value as code, the way a script in a ConfigMap reads a value rather than holding it, and finds the values the code holds, which can be secrets

package redact

import "strings"

// codeRead is what reading a value as code found
type codeRead struct {
	// code is true when the value is code, a call, a lookup, a tuple, an environment's member, or values joined by an operator like || or or
	code bool
	// literals are where each value the code holds starts and ends, a string or a word thats not code, but not a lookup's key or a call's first argument, which name what's read
	// a value written like a call thats not one, like Summer(2024), is one value, whole
	literals [][2]int
}

// codeKind is what one part of a value read as code is
type codeKind uint8

const (
	// kindLiteral is a value, a word that isnt code or a call that isnt one
	kindLiteral codeKind = iota
	// kindString is a value in quotes
	kindString
	// kindNumber is digits
	kindNumber
	// kindName is a name, a variable or a constant
	kindName
	// kindCode is a call, a lookup, a tuple, an environment's member or an operator
	kindCode
)

// codeNode is one part of a value read as code, what it is, where it is, and where the values it holds are
type codeNode struct {
	kind       codeKind
	start, end int
	literals   [][2]int
}

// held gives back where the values a part holds are, itself when its a value, else what it holds
func (n codeNode) held() [][2]int {
	if n.kind == kindLiteral || n.kind == kindString {
		return [][2]int{{n.start, n.end}}
	}
	return n.literals
}

// codeParser reads a value as code from its start
type codeParser struct {
	s string
	i int
	// depth is how deep in brackets it is, so a very deep value is given up on rather than read
	depth int
}

// maxCodeDepth is the deepest brackets are read, deeper and the value isnt code
const maxCodeDepth = 32

// mayBeCode tells, quickly, if a value could be code, it holds a bracket, an operator or an environment, so a plain value isnt read
func mayBeCode(v string) bool {
	if strings.ContainsAny(v, "([{|&?") {
		return true
	}
	// checking for an environment's member or an operator word
	return strings.Contains(v, "env.") || strings.Contains(v, " or ") || strings.Contains(v, " and ") || strings.Contains(v, " else ") || strings.Contains(v, " + ")
}

// readCode reads a value as code and gives back what it found, a value that cant be code, like hunter2 or Summer(2024), isnt
func readCode(v string) codeRead {
	// checking if it could be code, if not its not read
	if !mayBeCode(v) {
		return codeRead{}
	}
	// invoking templateDefaults for the defaults of a shell, Spring or Helm template the value holds, like the <password> of ${DB_PASSWORD:-<password>}, its defined in template.go
	defaults, templated := templateDefaults(v)
	p := &codeParser{s: v}
	n, ok := p.expr()
	var lits [][2]int
	if ok {
		// checking what follows, invoking codeTail, its defined below
		lits, ok = codeTail(p.s, p.i, n.literals)
	}
	if !ok || n.kind != kindCode {
		// a value thats a template, like ${DB_PASSWORD:-<password>} or pre-${X}, holds only its defaults
		if templated {
			return codeRead{code: true, literals: defaults}
		}
		return codeRead{}
	}
	// a string thats shaped like a name, like the "ALGO" and "pbkdf2_sha256" of getenv("ALGO", "pbkdf2_sha256"), names a setting rather than holding a secret, invoking namedSetting, its defined below
	kept := lits[:0:0]
	for _, l := range lits {
		if l[0] > 0 && strings.IndexByte("\"'\x60", v[l[0]-1]) >= 0 && namedSetting(v[l[0]:l[1]]) {
			continue
		}
		kept = append(kept, l)
	}
	return codeRead{code: true, literals: append(kept, defaults...)}
}

// codeTail takes a value and where its code ends, and judges what follows, closing brackets, a colon, comma or semicolon, a comment after a space, or nothing
// a word after a space is a value, like the Zq8x of env.X Zq8x, its added to the values, a word right after the code is part of the value, like get(x)Zq8x, so its not code
// after a ; or { comes another statement or a block, which isnt read
func codeTail(s string, i int, lits [][2]int) ([][2]int, bool) {
	rest := s[i:]
	for range 2 {
		trimmed := strings.TrimLeft(rest, " \t")
		spaced := len(trimmed) < len(rest)
		if trimmed == "" || spaced && (strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "--")) {
			return lits, true
		}
		j := 0
		for j < len(trimmed) && strings.IndexByte(")]}{:,;", trimmed[j]) >= 0 {
			j++
		}
		if j > 0 {
			if strings.ContainsAny(trimmed[:j], ";{") {
				return lits, true
			}
			rest = trimmed[j:]
			continue
		}
		if !spaced {
			return nil, false
		}
		start := len(s) - len(trimmed)
		return append(lits, [2]int{start, bareEnd(s, start)}), true
	}
	// a second run of closing brackets right after the first, then a word, like get(x)) )Zq8x, is read no further
	return nil, false
}

// space skips spaces and tabs
func (p *codeParser) space() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

// word tells if an operator word, like or, is next, a whole word after a space, and moves past it and the space after it
func (p *codeParser) word(w string) bool {
	if p.i == 0 || (p.s[p.i-1] != ' ' && p.s[p.i-1] != '\t') || !strings.HasPrefix(p.s[p.i:], w) {
		return false
	}
	j := p.i + len(w)
	if j < len(p.s) && p.s[j] != ' ' && p.s[j] != '\t' {
		return false
	}
	p.i = j
	return true
}

// binaryOp tells if an operator joining two values is next, ||, && or ?? anywhere, + or % between spaces, or or, and, if or else, and moves past it
// spaced is true when spaces are on both sides of it
func (p *codeParser) binaryOp() (found, spaced bool) {
	save := p.i
	p.space()
	before := p.i > save
	after := func(n int) bool { return p.i+n < len(p.s) && (p.s[p.i+n] == ' ' || p.s[p.i+n] == '\t') }
	for _, op := range []string{"||", "&&", "??", "?:"} {
		if strings.HasPrefix(p.s[p.i:], op) {
			spaced = before && after(len(op))
			p.i += len(op)
			return true, spaced
		}
	}
	if before && strings.IndexByte("+%", p.s[min(p.i, len(p.s)-1)]) >= 0 && after(1) {
		p.i++
		return true, true
	}
	if before {
		for _, w := range []string{"or", "and", "if", "else"} {
			if p.word(w) {
				return true, true
			}
		}
		// a ternary's ? and :, each between spaces
		if (p.s[min(p.i, len(p.s)-1)] == '?' || p.s[min(p.i, len(p.s)-1)] == ':') && after(1) {
			p.i++
			return true, true
		}
	}
	p.i = save
	return false, false
}

// expr reads values joined by operators, ok is false when the value cant be read as code
// values joined are code when one is, like getenv("X") || "<password>", or when the operators have spaces around them and one is a name, like DEFAULT or "<password>"
// values alone joined, or names joined with no spaces, like Zq8x??W2, are a value, whole, as a password can hold ??, || or &&
func (p *codeParser) expr() (codeNode, bool) {
	start := p.i
	n, ok := p.unary()
	if !ok {
		return n, false
	}
	joined, spaced := false, true
	code, named := n.kind == kindCode, n.kind == kindName
	lits := n.held()
	for {
		found, sp := p.binaryOp()
		if !found {
			break
		}
		r, ok := p.unary()
		if !ok {
			return r, false
		}
		joined, spaced = true, spaced && sp
		code, named = code || r.kind == kindCode, named || r.kind == kindName
		lits = append(lits, r.held()...)
	}
	if !joined {
		return n, true
	}
	if !code && !(spaced && named) {
		return codeNode{kind: kindLiteral, start: start, end: p.i}, true
	}
	return codeNode{kind: kindCode, start: start, end: p.i, literals: lits}, true
}

// unary reads a value with a !, not, await or new before it, then its calls, lookups and fields
func (p *codeParser) unary() (codeNode, bool) {
	p.space()
	for {
		if p.i < len(p.s) && p.s[p.i] == '!' && p.i+1 < len(p.s) && (identStart(p.s[p.i+1]) || p.s[p.i+1] == '(') {
			p.i++
			continue
		}
		if p.wordPrefix("not") || p.wordPrefix("await") || p.wordPrefix("new") {
			continue
		}
		break
	}
	n, ok := p.primary()
	if !ok {
		return n, false
	}
	return p.postfix(n)
}

// wordPrefix tells if a word before a value, like not, is next, followed by a space, and moves past both
func (p *codeParser) wordPrefix(w string) bool {
	if !strings.HasPrefix(p.s[p.i:], w+" ") {
		return false
	}
	p.i += len(w) + 1
	p.space()
	return true
}

// primary reads one value, a string, digits, a name, brackets, or a word that isnt code
func (p *codeParser) primary() (codeNode, bool) {
	p.space()
	if p.i >= len(p.s) {
		return codeNode{}, false
	}
	start := p.i
	c := p.s[p.i]
	switch {
	case c == '"' || c == '\'' || c == '`':
		// a string runs to its closing quote, a backslash escaping the character after it, or to the end when its cut short
		j := p.i + 1
		for j < len(p.s) && p.s[j] != c {
			if p.s[j] == '\\' && c != '\'' {
				j++
			}
			j++
		}
		end := min(j, len(p.s))
		p.i = min(j+1, len(p.s))
		return codeNode{kind: kindString, start: start + 1, end: end}, true
	case c >= '0' && c <= '9':
		j := p.i
		for j < len(p.s) && (p.s[j] >= '0' && p.s[j] <= '9' || p.s[j] == '.' || p.s[j] == '_') {
			j++
		}
		// digits joined to a letter or symbol, like 4dor, are a word
		if j < len(p.s) && !delimiter(p.s[j]) {
			return p.bare(start)
		}
		p.i = j
		return codeNode{kind: kindNumber, start: start, end: j}, true
	case c == '(' || c == '[':
		return p.group(start, c)
	case c == '{' && !strings.HasPrefix(p.s[p.i:], "{{"):
		return p.dict(start)
	case identStart(c):
		return p.name(start)
	}
	// anything else is a word that isnt code, like $DB or !
	if delimiter(c) {
		return codeNode{}, false
	}
	return p.bare(start)
}

// bare reads a word that isnt code from start, up to a space, a comma, a closing bracket, a semicolon, or ||, && or ??
func (p *codeParser) bare(start int) (codeNode, bool) {
	p.i = bareEnd(p.s, start)
	return codeNode{kind: kindLiteral, start: start, end: p.i}, true
}

// bareEnd gives back where a word that isnt code, starting at i, ends
func bareEnd(s string, i int) int {
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == ',' || c == ';' || c == ')' || c == ']' || c == '}' {
			break
		}
		if i+1 < len(s) && (c == '|' && s[i+1] == '|' || c == '&' && s[i+1] == '&' || c == '?' && s[i+1] == '?') {
			break
		}
		i++
	}
	return i
}

// delimiter tells if a character can follow a name in code, a space, a bracket, an operator or a separator, so a name joined to anything else is part of a word
func delimiter(c byte) bool {
	return strings.IndexByte(" \t()[]{},;:?|&.+%#=!", c) >= 0
}

// identStart tells if a character can start a name
func identStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// identByte tells if a character can be in a name
func identByte(c byte) bool {
	return identStart(c) || c >= '0' && c <= '9'
}

// name reads a name and its fields, like os.environ, a name thats not shaped like one in code, like Zq8x, is a word
// an environment's member, like os.environ.X, process.env.X or env.X, is code
func (p *codeParser) name(start int) (codeNode, bool) {
	j := start
	shaped := true
	var segs []string
	for {
		k := j
		for k < len(p.s) && identByte(p.s[k]) {
			k++
		}
		seg := p.s[j:k]
		segs = append(segs, seg)
		shaped = shaped && codeName(seg)
		j = k
		// a dot then a name goes on
		if j+1 < len(p.s) && p.s[j] == '.' && identStart(p.s[j+1]) {
			j++
			continue
		}
		break
	}
	// a name joined to a character that cant follow one, like the - of dev-default or the ! of hunter2!x, a ! thats not TypeScript's, is a word
	bang := j+1 < len(p.s) && p.s[j] == '!' && (!delimiter(p.s[j+1]) || p.s[j+1] == '=')
	if !shaped || bang || j < len(p.s) && (!delimiter(p.s[j]) || p.s[j] == '.') {
		return p.bare(start)
	}
	p.i = j
	if envMember(segs) {
		return codeNode{kind: kindCode, start: start, end: j}, true
	}
	return codeNode{kind: kindName, start: start, end: j}, true
}

// envMember tells if the parts of a dotted name are an environment's member, os.environ.X, process.env.X, import.meta.env.X or env.X
func envMember(segs []string) bool {
	for _, env := range [][]string{{"os", "environ"}, {"process", "env"}, {"import", "meta", "env"}, {"env"}, {"ENV"}} {
		if len(segs) > len(env) && strings.EqualFold(strings.Join(segs[:len(env)], "."), strings.Join(env, ".")) {
			return true
		}
	}
	return false
}

// list reads values split by commas up to the closing bracket, a name= or name: before a value is its keyword, cut is true when the value ends first
func (p *codeParser) list(closer byte) (items []codeNode, cut, ok bool) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxCodeDepth {
		return nil, false, false
	}
	p.space()
	if p.i < len(p.s) && p.s[p.i] == closer {
		p.i++
		return nil, false, true
	}
	for {
		p.space()
		if p.i >= len(p.s) {
			return items, true, true
		}
		// checking for a keyword, like default= or key:, if so the value after it is the item
		if identStart(p.s[p.i]) {
			k := p.i
			for k < len(p.s) && identByte(p.s[k]) {
				k++
			}
			if k < len(p.s) && (p.s[k] == '=' && (k+1 >= len(p.s) || p.s[k+1] != '=') || p.s[k] == ':' && closer == '}') {
				p.i = k + 1
			}
		}
		n, ok := p.expr()
		// checking if its a map's key in quotes, like the "db" of {"db": x}, if so the value after the colon is the item
		if ok && closer == '}' && n.kind == kindString {
			p.space()
			if p.i < len(p.s) && p.s[p.i] == ':' {
				p.i++
				n, ok = p.expr()
			}
		}
		if !ok {
			// a value cut short inside, like the os.environ.get( of os.environ.get(" cut at its quote
			if p.i >= len(p.s) {
				return items, true, true
			}
			return nil, false, false
		}
		items = append(items, n)
		p.space()
		if p.i >= len(p.s) {
			return items, true, true
		}
		switch p.s[p.i] {
		case ',':
			p.i++
			// a comma before the closing bracket ends it too
			p.space()
			if p.i < len(p.s) && p.s[p.i] == closer {
				p.i++
				return items, false, true
			}
		case closer:
			p.i++
			return items, false, true
		default:
			return nil, false, false
		}
	}
}

// group reads a tuple or list, (USER, PASS) or [a, b], or one value in parentheses, a tuple of names, strings and code is code, one holding a word thats not code is a value, whole
func (p *codeParser) group(start int, open byte) (codeNode, bool) {
	closer := byte(')')
	if open == '[' {
		closer = ']'
	}
	p.i++
	items, cut, ok := p.list(closer)
	if !ok {
		return codeNode{}, false
	}
	// checking if its one value in parentheses, if so its that value
	if open == '(' && len(items) == 1 && !cut {
		n := items[0]
		n.start, n.end = start, p.i
		if n.kind == kindLiteral || n.kind == kindString {
			n.start, n.end = items[0].start, items[0].end
		}
		return n, true
	}
	var lits [][2]int
	for _, it := range items {
		if it.kind == kindLiteral {
			return codeNode{kind: kindLiteral, start: start, end: p.i}, true
		}
		lits = append(lits, it.held()...)
	}
	// a list of one name, like [hunter2], is a value, whole, but a list of one string or code, like ["<password>"], is code holding it
	if len(items) < 2 && !cut && (len(items) == 0 || items[0].kind == kindName || open == '(') {
		return codeNode{kind: kindLiteral, start: start, end: p.i}, true
	}
	return codeNode{kind: kindCode, start: start, end: p.i, literals: lits}, true
}

// dict reads a map, {"db": "<password>"} or {db: x}, its keys name what's held and its values are values, a map is code
func (p *codeParser) dict(start int) (codeNode, bool) {
	p.i++
	items, _, ok := p.list('}')
	if !ok {
		return codeNode{}, false
	}
	var lits [][2]int
	for _, it := range items {
		if it.kind == kindLiteral {
			return codeNode{kind: kindLiteral, start: start, end: p.i}, true
		}
		lits = append(lits, it.held()...)
	}
	return codeNode{kind: kindCode, start: start, end: p.i, literals: lits}, true
}

// postfix reads what follows a value, a call's arguments, a lookup's key, a field, a ! or a block, a call is code when its name is a name and its arguments are names, strings or code
// a call with only digits in it, or a word thats not code, like Summer(2024) or Spring2024(!), is a value, whole
func (p *codeParser) postfix(n codeNode) (codeNode, bool) {
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '(' || c == '[':
			// a call or lookup on a value that isnt a name or code, like a string, isnt read
			if n.kind != kindName && n.kind != kindCode {
				return n, true
			}
			p.i++
			closer := byte(')')
			if c == '[' {
				closer = ']'
			}
			items, cut, ok := p.list(closer)
			if !ok {
				return codeNode{}, false
			}
			var lits [][2]int
			value, digitsOnly := false, len(items) > 0
			for k, it := range items {
				digitsOnly = digitsOnly && it.kind == kindNumber
				if it.kind == kindLiteral {
					value = true
				}
				// the first argument and a lookup's key name what's read when shaped like a name, the rest are values, invoking lookupKey, its defined below
				if k > 0 || it.kind != kindString || !lookupKey(p.s[it.start:it.end]) {
					lits = append(lits, it.held()...)
				}
			}
			// a call or lookup with only digits on a name, like Summer(2024), is a value, but on code, like split(" ")[1], its code
			if value || digitsOnly && n.kind != kindCode {
				return codeNode{kind: kindLiteral, start: n.start, end: p.i}, true
			}
			lits = append(n.literals, lits...)
			n = codeNode{kind: kindCode, start: n.start, end: p.i, literals: lits}
			if cut {
				return n, true
			}
		case c == '.' || c == '?' && p.i+1 < len(p.s) && p.s[p.i+1] == '.':
			if c == '?' {
				p.i++
			}
			k := p.i + 1
			if k >= len(p.s) || !identStart(p.s[k]) {
				return n, true
			}
			for k < len(p.s) && identByte(p.s[k]) {
				k++
			}
			if !codeName(p.s[p.i+1:k]) || n.kind != kindCode && n.kind != kindName {
				return codeNode{}, false
			}
			p.i = k
			n.end = k
		case c == '!' && (p.i+1 >= len(p.s) || delimiter(p.s[p.i+1]) && p.s[p.i+1] != '='):
			// a TypeScript ! after a value
			p.i++
		case c == '{' && n.kind == kindCode:
			// a block after a call, like Ruby's ENV.fetch("X") { "default" }, its values are values
			p.i++
			if p.i < len(p.s) && p.s[p.i] == '|' {
				// a block's parameters, like |k|, are names
				if k := strings.IndexByte(p.s[p.i+1:], '|'); k >= 0 {
					p.i += k + 2
				}
			}
			items, _, ok := p.list('}')
			if !ok {
				return codeNode{}, false
			}
			for _, it := range items {
				n.literals = append(n.literals, it.held()...)
			}
			n.end = p.i
		case (c == ' ' || c == '\t') && n.kind == kindCode:
			// a space then a block after a call, the space is passed over
			j := p.i
			for j < len(p.s) && (p.s[j] == ' ' || p.s[j] == '\t') {
				j++
			}
			if j >= len(p.s) || p.s[j] != '{' {
				return n, true
			}
			p.i = j
		default:
			return n, true
		}
	}
	return n, true
}

// codeName tells if one part of a dotted name is shaped like a name in code, like getenv, b64decode, GetString, DB_PASS1 or K8S, not a password, like Zq8x, zq8X, Tr0ub or ssw0rd
// split at underscores, each part is lower case and digits with no 0 between letters, upper case and digits, or camel case, where a word after digits starts with a capital and isnt one capital alone
func codeName(seg string) bool {
	for part := range strings.SplitSeq(seg, "_") {
		if !codePart(part) {
			return false
		}
	}
	return true
}

// codePart is codeName for a part between underscores
func codePart(s string) bool {
	if s == "" {
		return true
	}
	lower, upper := strings.ToLower(s), strings.ToUpper(s)
	switch s {
	case upper:
		return true
	case lower:
		// a 0 between letters is a password's o, like ssw0rd
		for i := 1; i+1 < len(s); i++ {
			if s[i] == '0' && isLetter(s[i-1]) && isLetter(s[i+1]) {
				return false
			}
		}
		return true
	}
	// going through the words of a camel-case name, a word of lower case letters only first
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			// the word after digits isnt one capital alone, and lower case letters there end the loop below
			if i < len(s) && (i+1 == len(s) || s[i+1] >= '0' && s[i+1] <= '9') {
				return false
			}
		case isLower(c):
			if i > 0 {
				return false
			}
			for i < len(s) && isLower(s[i]) {
				i++
			}
		default:
			// a capital and lower case letters, or capitals, the last before lower case letters starting the next word
			j := i + 1
			for j < len(s) && !isLower(s[j]) && !(s[j] >= '0' && s[j] <= '9') {
				j++
			}
			if j < len(s) && isLower(s[j]) {
				if j-i > 1 {
					j--
				}
				for j < len(s) && isLower(s[j]) {
					j++
				}
			}
			i = j
		}
	}
	return true
}

// lookupKey tells if a call's first argument or a lookup's key in quotes names what's read, like DB_PASSWORD, db.password, secret/db or Authorization, or is a prompt, like "Password: "
// its parts, split at . _ - / and :, are each lower case and digits with no 0 between letters, upper case and digits, or letters in camel case, so Summer2024 or Zq8xW2 isnt one
func lookupKey(s string) bool {
	if s == "" || strings.ContainsAny(s, " \t") {
		return true
	}
	for part := range strings.FieldsFuncSeq(s, func(r rune) bool { return strings.ContainsRune("._-/:", r) }) {
		if !keyPart(part) {
			return false
		}
	}
	return true
}

// keyPart is lookupKey for one part, lower case and digits like pbkdf2, upper case and digits like K8S, or letters only like ContentType
func keyPart(s string) bool {
	if s == strings.ToLower(s) || s == strings.ToUpper(s) {
		return codePart(s)
	}
	for i := 0; i < len(s); i++ {
		if !isLetter(s[i]) {
			return false
		}
	}
	return codePart(s)
}

// namedSetting tells if a string a value holds, not its first argument, names a setting rather than holding a secret, like ALGO, HS256, pbkdf2_sha256, db.password or password
// its upper case words with digits only at their ends, two or more lower case words joined by _ or ., a word a secret is named by, or an encoding or hash
func namedSetting(s string) bool {
	switch strings.ToLower(s) {
	case "password", "passwd", "pwd", "secret", "token", "api_key", "apikey", "access_key", "secret_key", "private_key", "client_secret",
		// an encoding or a hash, like the base64 of Buffer.from(x, "base64")
		"base64", "base64url", "hex", "utf8", "utf-8", "ascii", "latin1", "binary", "md5", "sha1", "sha256", "sha384", "sha512",
		// a password hasher, like the argon2 of getenv("HASHER", "argon2"), a single word a hasher is named by is never its secret
		"argon2", "argon2id", "argon2i", "argon2d", "bcrypt", "scrypt", "pbkdf2":
		return true
	}
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '_' || r == '.' })
	if len(parts) == 0 || len(parts) != strings.Count(s, "_")+strings.Count(s, ".")+1 {
		return false
	}
	upper := s == strings.ToUpper(s)
	if !upper && len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		i := 0
		for i < len(part) && (upper && part[i] >= 'A' && part[i] <= 'Z' || !upper && isLower(part[i])) {
			i++
		}
		if i == 0 {
			return false
		}
		for i < len(part) && part[i] >= '0' && part[i] <= '9' {
			i++
		}
		if i < len(part) {
			return false
		}
	}
	return true
}

// isLetter tells if a character is a letter, isLower if its a lower case one
func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isLower(c byte) bool  { return c >= 'a' && c <= 'z' }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
