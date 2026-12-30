// finds the defaults a shell, Spring or Helm template in a value falls back to, which can be secrets, like the <password> of ${DB_PASSWORD:-<password>} or {{ .Values.db.password | default "<password>" }}

package redact

import "strings"

// templateDefaults takes a value and gives back where each default its templates hold is, and if it holds a template at all
// a shell or Spring expansion's default follows :-, -, :=, =, or :, like ${DB_PASSWORD:-<password>} or ${db.password:<password>}, and can hold another expansion
// a Helm, Go or Jinja template's default is a string after default, d, coalesce or or, like {{ .Values.x | default "<password>" }} or {{ x | default('<password>') }}
// an expansion that holds no default, like ${DB_PASSWORD}, or one that changes the value, like ${X#prefix}, gives none
func templateDefaults(v string) (defaults [][2]int, templated bool) {
	return templateDefaultsAt(v, 0)
}

// templateDefaultsAt is templateDefaults inside depth expansions, deeper than maxCodeDepth and its not read
func templateDefaultsAt(v string, depth int) (defaults [][2]int, templated bool) {
	if !strings.Contains(v, "${") && !strings.Contains(v, "{{") {
		return nil, false
	}
	for i := 0; i+1 < len(v); {
		switch {
		case v[i] == '$' && v[i+1] == '{':
			// invoking expansion to read it, its defined below
			ds, end, ok := expansion(v, i, depth)
			if !ok {
				return defaults, templated
			}
			templated = true
			defaults = append(defaults, ds...)
			i = end
		case v[i] == '{' && v[i+1] == '{':
			end := strings.Index(v[i+2:], "}}")
			if end < 0 {
				return defaults, templated
			}
			templated = true
			// invoking actionDefaults to read the action, its defined below
			defaults = append(defaults, actionDefaults(v, i+2, i+2+end)...)
			i = i + 2 + end + 2
		default:
			i++
		}
	}
	return defaults, templated
}

// expansion takes a value and where a ${ starts in it, and gives back where the defaults it holds are and where it ends, ok is false when it doesnt close
func expansion(v string, i, depth int) (defaults [][2]int, end int, ok bool) {
	if depth > maxCodeDepth {
		return nil, 0, false
	}
	j := i + 2
	// a name, a shell one like DB_PASSWORD or a Spring one like spring.datasource.password, where a - is part of a dotted name
	dotted := false
	for j < len(v) && (identByte(v[j]) || v[j] == '.' || v[j] == '-' && dotted) {
		dotted = dotted || v[j] == '.'
		j++
	}
	named := j > i+2
	// the operator, a default is after :-, :=, -, = or a Spring :
	def := false
	switch {
	case !named:
	case strings.HasPrefix(v[j:], ":-") || strings.HasPrefix(v[j:], ":="):
		def, j = true, j+2
	case strings.HasPrefix(v[j:], ":?") || strings.HasPrefix(v[j:], ":+"):
		j += 2
	case j < len(v) && (v[j] == '-' || v[j] == '='):
		def, j = true, j+1
	case j < len(v) && v[j] == ':':
		def, j = true, j+1
	}
	start := j
	// going to the closing brace, past nested expansions and braces
	open := 1
scan:
	for j < len(v) {
		switch v[j] {
		case '\\':
			j++
		case '{':
			open++
		case '}':
			open--
		case '\n':
			return nil, 0, false
		}
		if open == 0 {
			break scan
		}
		j++
	}
	if open != 0 {
		return nil, 0, false
	}
	if !def || start == j {
		return nil, j + 1, true
	}
	d := v[start:j]
	// a default holding a template, like ${A:-${B:-<password>}}, holds that template's defaults
	if strings.Contains(d, "${") || strings.Contains(d, "{{") {
		inner, _ := templateDefaultsAt(d, depth+1)
		for _, s := range inner {
			defaults = append(defaults, [2]int{start + s[0], start + s[1]})
		}
		return defaults, j + 1, true
	}
	// a default in quotes is what they hold
	if len(d) >= 2 && (d[0] == '"' || d[0] == '\'') && d[len(d)-1] == d[0] {
		start, j = start+1, j-1
		return [][2]int{{start, j}}, j + 2, true
	}
	return [][2]int{{start, j}}, j + 1, true
}

// actionDefaults takes a value and where a template action's text starts and ends, and gives back where the strings after default, d, coalesce or or are
// a string after another function, like required "a message" or index .Values "password", isnt one
func actionDefaults(v string, start, end int) [][2]int {
	var defaults [][2]int
	fn := ""
	for i := start; i < end; {
		c := v[i]
		switch {
		case c == '"' || c == '\'' || c == '`':
			j := i + 1
			for j < end && v[j] != c {
				if v[j] == '\\' && c != '`' {
					j++
				}
				j++
			}
			if j >= end {
				return defaults
			}
			switch fn {
			case "default", "d", "coalesce", "or":
				defaults = append(defaults, [2]int{i + 1, j})
			}
			i = j + 1
		case identStart(c):
			j := i
			for j < end && (identByte(v[j]) || v[j] == '.') {
				j++
			}
			fn = v[i:j]
			i = j
		case c == '.' || c == '$':
			// a field or variable, like .Values.x or $x, is an argument, not a function
			j := i + 1
			for j < end && (identByte(v[j]) || v[j] == '.') {
				j++
			}
			i = j
		case c == '|':
			fn = ""
			i++
		default:
			i++
		}
	}
	return defaults
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
