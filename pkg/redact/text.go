// tells if bytes a token decodes to are text people write, so base64 of a greeting in Russian or Chinese is kept as text is, while random bytes that decode by chance are still judged
// random bytes rarely decode as UTF-8 at all, and when they do, their letters are a mix of scripts with symbols between them, text has the letters of one script with spaces and punctuation

package redact

import (
	"unicode"
	"unicode/utf16"
)

// the limits text must pass, measured in text_test.go
const (
	// minScriptLetters is how many letters beyond ASCII text in one script needs, Vietnamese's or Polish's count, fewer and its mostly ASCII, which mostlyASCII judges
	minScriptLetters = 2
	// minUTF16Units is the fewest UTF-16 units judged, shorter ones are too likely to be random bytes by chance
	minUTF16Units = 8
)

// scriptGroups puts the scripts written together in one group, Japanese mixes kanji, hiragana and katakana, Korean hangul and hanja, and every script is Latin's partner too, as text mixes in English words
var scriptGroups = map[string]string{"Han": "CJK", "Hiragana": "CJK", "Katakana": "CJK", "Hangul": "CJK", "Bopomofo": "CJK"}

// readsAsText takes decoded text and tells if its text people write, mostly ASCII, or the letters of one script with spaces, punctuation and digits, as Chinese, Russian, Greek or Hebrew text is
func readsAsText(text string) bool { return mostlyASCII(text) || oneScript(text, true) }

// mostlyASCII tells if three quarters of text's bytes or more are ASCII, as text people write in a config is, random bytes that decode as UTF-8 by chance are mostly beyond it
func mostlyASCII(text string) bool {
	n := 0
	// counting the ASCII bytes
	for i := 0; i < len(text); i++ {
		if text[i] < 0x80 {
			n++
		}
	}
	return n*4 >= len(text)*3
}

// oneScript tells if text's letters are of one script, besides Latin, with minScriptLetters or more beyond ASCII, half its characters or more are letters, and no more than one in eight is a symbol, like $, ¤ or an emoji
// cjk is false for UTF-16, where a random unit is a CJK character about half the time, so CJK text in UTF-16 isnt judged text
func oneScript(text string, cjk bool) bool {
	group, letters, beyond, odd, n := "", 0, 0, 0, 0
	// going through the runes, a letter is counted by its script, a mark, a space, a digit or punctuation is what text holds between letters, anything else is odd
	for _, r := range text {
		n++
		switch {
		case r < 0x80 && unicode.IsLetter(r):
			letters++
		case unicode.IsLetter(r):
			// invoking scriptOf, its defined below
			s := scriptOf(r)
			if s == "" || s == "CJK" && !cjk || group != "" && s != group && s != "Latin" && s != "Common" && s != "Inherited" {
				return false
			}
			// a letter of Common or Inherited, like the long vowel mark ー of katakana, is written in every script
			if s != "Latin" && s != "Common" && s != "Inherited" {
				group = s
			}
			letters, beyond = letters+1, beyond+1
		case unicode.IsMark(r) || unicode.IsSpace(r) || unicode.IsDigit(r) || unicode.IsPunct(r):
		default:
			odd++
		}
	}
	return beyond >= minScriptLetters && letters*2 >= n && odd*8 <= n
}

// scriptOf gives back the script of a letter, or its group in scriptGroups, or "" when its in none
func scriptOf(r rune) string {
	if unicode.Is(unicode.Latin, r) {
		return "Latin"
	}
	// going through the scripts, they dont overlap, so the order doesnt matter
	for name, t := range unicode.Scripts {
		if unicode.Is(t, r) {
			if g, ok := scriptGroups[name]; ok {
				return g
			}
			return name
		}
	}
	return ""
}

// utf16Text takes a token and tells if it decodes, in one of the encodings decodedText tries, to text in UTF-16, little or big endian, as Windows writes it, like the base64 of a PowerShell command
// UTF-16 of ASCII has a zero in every other byte, which decodedText takes for binary
func utf16Text(v string) bool {
	if len(v) < minDecoded || !encodedShape(v) {
		return false
	}
	// trying each encoding, then each byte order
	for _, d := range decoders {
		b, ok := d.decode(v)
		if !ok || len(b) < 2*minUTF16Units {
			continue
		}
		for _, big := range []bool{false, true} {
			// invoking utf16Units, its defined below
			if s, ok := utf16Units(b, big); ok && (mostlyASCII(s) || oneScript(s, false)) {
				return true
			}
		}
	}
	return false
}

// utf16Units decodes b as UTF-16, an odd last byte left off, and gives back the text and true when every unit is printable, no unpaired surrogate and no control character but a tab or a line break
func utf16Units(b []byte, big bool) (string, bool) {
	u := make([]uint16, len(b)/2)
	// joining each pair of bytes in the byte order
	for i := range u {
		lo, hi := uint16(b[2*i]), uint16(b[2*i+1])
		if big {
			lo, hi = hi, lo
		}
		u[i] = hi<<8 | lo
	}
	rs := utf16.Decode(u)
	// checking each rune, an unpaired surrogate decodes to the replacement character
	for _, r := range rs {
		if r == unicode.ReplacementChar || unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return "", false
		}
	}
	return string(rs), true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
