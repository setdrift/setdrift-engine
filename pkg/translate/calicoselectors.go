// reads the label keys a Calico selector names, a string like app == 'web' && has(tier), so the cloud key pass never removes a label only a Calico policy selects on
// a selector that doesnt parse still gives every word in it that could be a label key, so a label is kept rather than removed when in doubt, and the run never fails on it

package translate

import (
	"errors"
	"strings"
)

// calicoGroups are the API groups of Calico's resources, projectcalico.org through its API server and crd.projectcalico.org as stored
var calicoGroups = []string{"projectcalico.org", "crd.projectcalico.org"}

// calicoKeywords are the words of Calico's selector syntax, left out when a selector that doesnt parse is read word by word
var calicoKeywords = map[string]bool{"all": true, "global": true, "has": true, "in": true, "not": true, "contains": true, "starts": true, "ends": true, "with": true}

// calicoSelectorKeys takes part of a Calico object and the field it sits under, and calls add with each label key a string selector in it names, at any depth
// a selector is a string under a field named selector or ending in Selector, like a policy's selector, namespaceSelector and serviceAccountSelector, or a rule's notSelector
func calicoSelectorKeys(v any, field string, add func(string)) {
	switch x := v.(type) {
	case string:
		// checking if its a selector field, if so its keys are read
		if field == "selector" || strings.HasSuffix(field, "Selector") {
			for _, k := range calicoKeys(x) {
				add(k)
			}
		}
	case map[string]any:
		for k, c := range x {
			calicoSelectorKeys(c, k, add)
		}
	case []any:
		for _, c := range x {
			calicoSelectorKeys(c, field, add)
		}
	}
}

// calicoKeys takes a Calico selector and gives back the label keys it names, with the namespace and ServiceAccount label prefixes Calico adds taken off
// one that doesnt parse gives back every word outside its quoted values that isnt a keyword, since any of them could be a key
func calicoKeys(sel string) []string {
	toks, err := calicoTokens(sel)
	var keys []string
	// checking if it tokenizes, if so its parsed, a parse error falls back to the words like a token error does
	if err == nil {
		p := &calicoParser{toks: toks}
		err = p.parse()
		keys = p.keys
	}
	if err != nil {
		keys = calicoWords(sel)
	}
	for i, k := range keys {
		keys[i] = calicoLabel(k)
	}
	return keys
}

// calicoLabel takes a key as a Calico selector names it and gives back the label key it means
// Calico gives a Pod its Namespace's labels as pcns.<key> and its ServiceAccount's as pcsa.<key>
func calicoLabel(k string) string {
	for _, pre := range []string{"pcns.", "pcsa."} {
		if rest, ok := strings.CutPrefix(k, pre); ok && rest != "" {
			return rest
		}
	}
	return k
}

// calicoToken is one token of a Calico selector, its kind and its text
type calicoToken struct {
	// word for a label key or keyword, str for a quoted value, or the operator or punctuation itself, like && or (
	kind, text string
}

// calicoWordChar tells if a byte can be part of a label key or keyword
func calicoWordChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_./-", c) >= 0
}

// calicoTokens takes a selector and gives back its tokens, or an error at a character Calico's syntax doesnt have or a quote left open
func calicoTokens(sel string) ([]calicoToken, error) {
	var toks []calicoToken
	for i := 0; i < len(sel); {
		c := sel[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case strings.HasPrefix(sel[i:], "&&"), strings.HasPrefix(sel[i:], "||"), strings.HasPrefix(sel[i:], "=="), strings.HasPrefix(sel[i:], "!="):
			toks = append(toks, calicoToken{kind: sel[i : i+2]})
			i += 2
		case strings.IndexByte("!(){},", c) >= 0:
			toks = append(toks, calicoToken{kind: string(c)})
			i++
		case c == '\'' || c == '"':
			end := strings.IndexByte(sel[i+1:], c)
			if end < 0 {
				return nil, errors.New("a quote left open")
			}
			toks = append(toks, calicoToken{kind: "str", text: sel[i+1 : i+1+end]})
			i += end + 2
		case calicoWordChar(c):
			j := i
			for j < len(sel) && calicoWordChar(sel[j]) {
				j++
			}
			toks = append(toks, calicoToken{kind: "word", text: sel[i:j]})
			i = j
		default:
			return nil, errors.New("a character outside the selector syntax")
		}
	}
	return toks, nil
}

// calicoWords takes a selector that doesnt parse and gives back every word outside a closed quote that isnt a keyword
func calicoWords(sel string) []string {
	var out []string
	for i := 0; i < len(sel); {
		c := sel[i]
		switch {
		case c == '\'' || c == '"':
			// checking if the quote closes, if so its value is skipped, if not whats after it is still read
			if end := strings.IndexByte(sel[i+1:], c); end >= 0 {
				i += end + 2
			} else {
				i++
			}
		case calicoWordChar(c):
			j := i
			for j < len(sel) && calicoWordChar(sel[j]) {
				j++
			}
			if w := sel[i:j]; !calicoKeywords[w] {
				out = append(out, w)
			}
			i = j
		default:
			i++
		}
	}
	return out
}

// calicoParser reads a tokenized Calico selector by its grammar and keeps the label keys it names
type calicoParser struct {
	// the selector's tokens, and the position of the next one
	toks []calicoToken
	pos  int
	// the label keys named so far
	keys []string
}

// errCalicoSyntax is the error for a selector that doesnt follow Calico's grammar
var errCalicoSyntax = errors.New("not a Calico selector")

// peek gives back the token n places ahead, or an empty one past the end
func (p *calicoParser) peek(n int) calicoToken {
	if p.pos+n < len(p.toks) {
		return p.toks[p.pos+n]
	}
	return calicoToken{}
}

// accept takes a token kind, and the word when its a word, and moves past the next token when it matches, telling if it did
func (p *calicoParser) accept(kind, word string) bool {
	t := p.peek(0)
	if t.kind != kind || kind == "word" && t.text != word {
		return false
	}
	p.pos++
	return true
}

// parse reads the whole selector, an empty one selects everything and names no key
func (p *calicoParser) parse() error {
	if len(p.toks) == 0 {
		return nil
	}
	if err := p.or(); err != nil {
		return err
	}
	if p.pos != len(p.toks) {
		return errCalicoSyntax
	}
	return nil
}

// or reads terms joined by ||
func (p *calicoParser) or() error {
	if err := p.and(); err != nil {
		return err
	}
	for p.accept("||", "") {
		if err := p.and(); err != nil {
			return err
		}
	}
	return nil
}

// and reads terms joined by &&
func (p *calicoParser) and() error {
	if err := p.unary(); err != nil {
		return err
	}
	for p.accept("&&", "") {
		if err := p.unary(); err != nil {
			return err
		}
	}
	return nil
}

// unary reads one term: a negation, a parenthesized selector, all(), global(), has(key), or a key with its operator and value
func (p *calicoParser) unary() error {
	// checking which term starts here
	switch {
	case p.accept("!", ""):
		return p.unary()
	case p.accept("(", ""):
		if err := p.or(); err != nil {
			return err
		}
		return p.expect(")")
	case p.peek(0).kind == "word" && p.peek(1).kind == "(":
		fn := p.peek(0).text
		p.pos += 2
		// checking which function it is, all() and global() name no key, has(key) names one
		switch fn {
		case "all", "global":
			return p.expect(")")
		case "has":
			key := p.peek(0)
			if key.kind != "word" {
				return errCalicoSyntax
			}
			p.pos++
			p.keys = append(p.keys, key.text)
			return p.expect(")")
		}
		return errCalicoSyntax
	case p.peek(0).kind == "word":
		p.keys = append(p.keys, p.peek(0).text)
		p.pos++
		return p.operator()
	}
	return errCalicoSyntax
}

// operator reads what follows a key: == or != a value, in or not in a set, contains, starts with or ends with a value
func (p *calicoParser) operator() error {
	switch {
	case p.accept("==", ""), p.accept("!=", ""), p.accept("word", "contains"):
		return p.expect("str")
	case p.accept("word", "starts"), p.accept("word", "ends"):
		if !p.accept("word", "with") {
			return errCalicoSyntax
		}
		return p.expect("str")
	case p.accept("word", "not"):
		if !p.accept("word", "in") {
			return errCalicoSyntax
		}
		return p.set()
	case p.accept("word", "in"):
		return p.set()
	}
	return errCalicoSyntax
}

// set reads a set of values, {'a', 'b'}, which can be empty
func (p *calicoParser) set() error {
	if err := p.expect("{"); err != nil {
		return err
	}
	if p.accept("}", "") {
		return nil
	}
	for {
		if err := p.expect("str"); err != nil {
			return err
		}
		if p.accept("}", "") {
			return nil
		}
		if err := p.expect(","); err != nil {
			return err
		}
	}
}

// expect takes a token kind and moves past the next token when its that kind, or gives back the syntax error
func (p *calicoParser) expect(kind string) error {
	if p.peek(0).kind != kind {
		return errCalicoSyntax
	}
	p.pos++
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
