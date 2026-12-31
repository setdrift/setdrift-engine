// Package secretbar reads the fixed secret corpus in testdata/corpus/secret-bar, the v0.7.0 release bar, and builds each case's object and values
// a case file holds no secret value, each secret is a marker of its length that the value's shape replaces when a test runs, so secret scanners dont flag the corpus
// the measuring test is in cmd/setdrift/secretbar_test.go, it runs every case through export, the snapshot JSON, error text and the agent's capture
package secretbar

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"sigs.k8s.io/yaml"
)

// Wheres are the places a case can sit, in the order reports list them
var Wheres = []string{"configmap", "embedded", "env", "args", "annotation", "label", "crd", "errtext"}

// Case is one value of the corpus, where it sits, whether its a secret and where it came from
type Case struct {
	// ID names the case, it never holds a value
	ID string `json:"id"`
	// Where is one of Wheres
	Where string `json:"where"`
	// Name is the data key, env var, annotation or label key, or the field's path for crd, - when where needs none
	// a name that starts with a dot is a path from the object's root, like .metadata.generateName
	Name string `json:"name"`
	// Kind is the object the value sits on, for annotation, label and crd, ConfigMap or Widget when empty
	Kind string `json:"kind,omitempty"`
	// Binary puts a configmap value in binaryData
	Binary bool `json:"binary,omitempty"`
	// Secret says the value must be redacted, otherwise it must be kept as it is
	Secret bool `json:"secret"`
	// From says where the case came from
	From string `json:"from"`
	// Text is the value as the file writes it, markers and wrappers in it, and the value itself once Load builds it
	Text string `json:"text"`
	// Values are the shapes of the secrets in Text, and the secrets themselves once Load builds them
	Values []string `json:"values,omitempty"`
	// File is a file beside the case file holding the value, for public material too long to write inline, instead of Text
	File string `json:"file,omitempty"`
	// Source and License are the file's
	Source  string `json:"-"`
	License string `json:"-"`
}

// file is one case file
type file struct {
	Source  string `json:"source"`
	License string `json:"license"`
	Cases   []Case `json:"cases"`
}

// Load reads every .yaml case file in dir and gives back its cases built, each marker replaced by its value and each wrapper applied
// it fails on a duplicate id, an unknown where, a marker that isnt in its text or a secret with no value
func Load(dir string) ([]Case, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	var out []Case
	seen := map[string]bool{}
	for _, p := range paths {
		b, err := os.ReadFile(p) // #nosec G304 -- the corpus's own files
		if err != nil {
			return nil, err
		}
		var f file
		if err := yaml.UnmarshalStrict(b, &f); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		if f.Source == "" || f.License == "" {
			return nil, fmt.Errorf("%s: a case file names its source and license", filepath.Base(p))
		}
		for _, c := range f.Cases {
			c.Source, c.License = f.Source, f.License
			if seen[c.ID] {
				return nil, fmt.Errorf("%s: case %s is there twice", filepath.Base(p), c.ID)
			}
			seen[c.ID] = true
			// reading the value from its file, a case has one or the other, and a secret is never held in one
			if c.File != "" {
				if c.Text != "" || c.Secret || c.File != filepath.Base(c.File) {
					return nil, fmt.Errorf("%s: case %s: file is for a kept value beside the case file, without text", filepath.Base(p), c.ID)
				}
				t, err := os.ReadFile(filepath.Join(dir, c.File)) // #nosec G304 -- the corpus's own files
				if err != nil {
					return nil, fmt.Errorf("%s: case %s: %w", filepath.Base(p), c.ID, err)
				}
				c.Text = string(t)
			}
			// invoking build to put the values in, its defined below
			if err := build(&c); err != nil {
				return nil, fmt.Errorf("%s: case %s: %w", filepath.Base(p), c.ID, err)
			}
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no cases in %s", dir)
	}
	return out, nil
}

// alphabets are the characters each {X12} part of a shape is made of
var alphabets = map[string]string{
	"A": "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789",
	"B": "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/",
	"W": "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_",
	"H": "0123456789abcdef",
	"U": "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789",
	"L": "abcdefghijklmnopqrstuvwxyz0123456789",
	"D": "0123456789",
}

var (
	// randomPart matches a {A32} part of a shape, or {uuid}
	randomPart = regexp.MustCompile(`\{([A-Z])(\d+)\}|\{uuid\}`)
	// wrapper matches an innermost «b64:text» wrapper, its groups are the encoding and the text
	wrapper = regexp.MustCompile(`«(b64|gz64|hex|hex2bin|url|utf16|utf16b64):([^«»]*)»`)
	// tokens are the words a case file writes in place of text a secret scanner would read as a leak, an address after a password, or a key's header
	tokens = strings.NewReplacer("«@»", "@", "«%40»", "%40", "«%2540»", "%2540", "«pk»", "PRIVATE KEY")
)

// Marker gives the marker a case file holds for value i of n bytes, PLANTED and a letter for i, repeated and cut to n
func Marker(i, n int) string {
	return strings.Repeat("PLANTED"+string(rune('A'+i)), n/8+1)[:n]
}

// build fills in a case's values and text
func build(c *Case) error {
	if !slices.Contains(Wheres, c.Where) {
		return fmt.Errorf("where is %q, want one of %v", c.Where, Wheres)
	}
	if c.Secret != (len(c.Values) > 0) {
		return fmt.Errorf("a secret case has values and a kept one has none")
	}
	h := fnv.New64a()
	h.Write([]byte(c.ID))
	r := rand.New(rand.NewPCG(h.Sum64(), 1))
	text := c.Text
	for i, shape := range c.Values {
		// invoking value to make the secret from its shape, its defined below
		v, err := value(shape, r)
		if err != nil {
			return err
		}
		m := Marker(i, len(v))
		if !strings.Contains(text, m) {
			return fmt.Errorf("value %d is %d bytes but its marker isnt in the text", i, len(v))
		}
		text = strings.ReplaceAll(text, m, v)
		c.Values[i] = v
	}
	text = tokens.Replace(text)
	// applying the wrappers innermost first
	for wrapper.MatchString(text) {
		var err error
		text = wrapper.ReplaceAllStringFunc(text, func(s string) string {
			m := wrapper.FindStringSubmatch(s)
			out, e := wrap(m[1], m[2])
			if e != nil {
				err = e
			}
			return out
		})
		if err != nil {
			return err
		}
	}
	if strings.Contains(text, "PLANTED") {
		return fmt.Errorf("a marker is left in the text, its length or letter is off")
	}
	c.Text = text
	return nil
}

// value makes a secret from its shape, literal text with random {A32} parts, hex: the hex of its bytes reversed, rev: the value reversed
func value(shape string, r *rand.Rand) (string, error) {
	if s, ok := strings.CutPrefix(shape, "hex:"); ok {
		b, err := hex.DecodeString(s)
		if err != nil {
			return "", err
		}
		slices.Reverse(b)
		return string(b), nil
	}
	if s, ok := strings.CutPrefix(shape, "rev:"); ok {
		b := []byte(s)
		slices.Reverse(b)
		return string(b), nil
	}
	var err error
	v := randomPart.ReplaceAllStringFunc(shape, func(p string) string {
		if p == "{uuid}" {
			b := make([]byte, 16)
			for i := range b {
				b[i] = byte(r.IntN(256))
			}
			b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
			x := hex.EncodeToString(b)
			return x[:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:]
		}
		m := randomPart.FindStringSubmatch(p)
		a, ok := alphabets[m[1]]
		n, _ := strconv.Atoi(m[2])
		if !ok {
			err = fmt.Errorf("no alphabet %s", m[1])
			return ""
		}
		b := make([]byte, n)
		for i := range b {
			b[i] = a[r.IntN(len(a))]
		}
		return string(b)
	})
	return v, err
}

// wrap encodes text as a wrapper says
func wrap(enc, text string) (string, error) {
	switch enc {
	case "b64":
		return base64.StdEncoding.EncodeToString([]byte(text)), nil
	case "gz64":
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = w.Write([]byte(text))
		if err := w.Close(); err != nil {
			return "", err
		}
		return base64.StdEncoding.EncodeToString(b.Bytes()), nil
	case "hex":
		return hex.EncodeToString([]byte(text)), nil
	case "hex2bin":
		b, err := hex.DecodeString(text)
		return string(b), err
	case "url":
		return url.QueryEscape(text), nil
	case "utf16", "utf16b64":
		var b []byte
		for _, u := range utf16.Encode([]rune(text)) {
			b = append(b, byte(u), byte(u>>8))
		}
		if enc == "utf16" {
			return string(b), nil
		}
		return base64.StdEncoding.EncodeToString(b), nil
	}
	return "", fmt.Errorf("no wrapper %s", enc)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
