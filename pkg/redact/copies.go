// finds what an annotation holds under its encodings, so a copy of an object kept by an apply tool is judged as the object it is
// kubectl, kapp and wrangler (Rancher and k3s) each keep the object they applied in an annotation, plain JSON or base64 of gzip of it, and a copy can hold every value the object had
// the rule goes by what the value decodes to, never by the annotation's name, so a tool that does the same under another name is handled alike
// an annotation whose value is a copy of an object is dropped like last-applied, one holding other JSON or encoded text is judged by names and patterns once decoded

package redact

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// maxLayers is the most encodings taken off one value, counting the strings inside it, so a value cant be made to decode for ever
// wrangler's copy is two, base64 then gzip, a deeper one is still judged up to this
const maxLayers = 8

// peel takes a value and gives back the JSON it holds under up to layers encodings, base64, base32 or hex, gzipped or not, and JSON text of a string
// it gives back the text it got to and how many encodings it took off, and false when that text isnt JSON
func peel(s string, layers int) (doc any, text string, took int, ok bool) {
	// going through the encodings, one each time round, until the text is JSON or doesnt decode
	for took = 0; ; took++ {
		t := strings.TrimSpace(s)
		// checking if its JSON text of an object, a list or a string, if so its parsed
		if len(t) >= 2 && len(t) <= maxJSON && (t[0] == '{' || t[0] == '[' || t[0] == '"') {
			var v any
			if json.Unmarshal([]byte(t), &v) == nil {
				// checking if its JSON of a string, if so thats one more encoding to take off
				inner, isString := v.(string)
				if !isString {
					return v, s, took, true
				}
				if took >= layers {
					return nil, s, took, false
				}
				s = inner
				continue
			}
		}
		// checking if theres no encoding left to take off
		if took >= layers {
			return nil, s, took, false
		}
		// invoking decodedText to take off one encoding, without the line breaks base64 can be wrapped at, as the gatekeeper reads it, its defined in decode.go
		next, _, decoded := decodedText(strings.NewReplacer("\n", "", "\r", "").Replace(t))
		if !decoded {
			return nil, s, took, false
		}
		s = next
	}
}

// objectCopy tells if decoded JSON is a Kubernetes object, a map naming its apiVersion and kind
func objectCopy(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	av, _ := m["apiVersion"].(string)
	kind, _ := m["kind"].(string)
	return av != "" && kind != ""
}

// dropCopies takes an object and drops each annotation whose value is a copy of an object, plain or encoded, as last-applied is dropped
// a copy can hold every value the object had, and on a Secret all of them, so its never kept, a Secret's records the removal as a redaction
func dropCopies(o *resource.Object, isSecret bool) {
	ann := o.GetAnnotations()
	// checking if theres any annotation
	if len(ann) == 0 {
		return
	}
	dropped := false
	// going through the annotations in sorted order, so the redactions come out the same every run
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		// invoking peel and objectCopy and checking if the value is a copy of an object, theyre defined above
		doc, _, _, ok := peel(ann[k], maxLayers)
		if !ok || !objectCopy(doc) {
			continue
		}
		delete(ann, k)
		dropped = true
		// checking if its a Secret, if so the removal is recorded as last-applied's is
		if isSecret {
			o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{
				Path:   "metadata.annotations." + k,
				Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_LAST_APPLIED_CONFIGURATION,
			})
		}
	}
	// checking if any was dropped, if so the annotations are set again
	if dropped {
		o.SetAnnotations(ann)
	}
}

// decodedSecret takes a value and how many more encodings can be taken off, and gives back what takes its place when it holds a secret once decoded, why, and true
// JSON it holds is judged by names and patterns (decodedDoc below), and a copy of an object inside it is redacted as that object
// JSON that wasnt encoded is given back without the secret, anything encoded is given back as Placeholder, as it cant be told where the secret is in it
// text that isnt JSON is judged once decoded, by the patterns and assignments decodedWhyIn uses
func decodedSecret(s string, layers int) (out, why string, ok bool) {
	// invoking peel to take off the encodings, its defined above
	doc, text, took, isJSON := peel(s, layers)
	// checking if it holds JSON
	if isJSON {
		// invoking decodedDoc to judge it, its defined below
		doc, why = decodedDoc(doc, layers-took)
		if why == "" {
			return s, "", false
		}
		// checking if it was encoded, if so its replaced whole
		if took > 0 {
			return Placeholder, why + " in an encoded value", true
		}
		b, err := json.Marshal(doc)
		if err != nil {
			return Placeholder, why, true
		}
		return string(b), why, true
	}
	// checking if it was encoded, if so the text its of is judged, invoking decodedWhyIn, its defined in decode.go
	if took > 0 {
		if why := decodedWhyIn(nil, text, "an encoded value"); why != "" {
			return Placeholder, why, true
		}
	}
	return s, "", false
}

// decodedDoc takes JSON an annotation held and how many more encodings can be taken off, and gives it back with its secret values replaced and why the first was one
// a copy of an object in it is redacted as that object, a Secret's values and all, a value under a secret-like name or that matches a credential pattern is replaced
// a string that holds more JSON or encoded text is judged the same way, and a value with no name to go on is judged by patterns only
// an annotation is configuration a tool wrote, a random-looking ID in it is usual, so its not judged by how random it looks
func decodedDoc(v any, layers int) (any, string) {
	why := ""
	// note keeps the first reason found
	note := func(w string) {
		if why == "" {
			why = w
		}
	}
	var each func(v any) any
	each = func(v any) any {
		switch n := v.(type) {
		case map[string]any:
			// checking if its a copy of an object, if so its redacted as one, invoking redactCopy, its defined below
			if objectCopy(n) {
				out, w := redactCopy(n, layers)
				if w != "" {
					note(w)
				}
				return out
			}
			// checking if its a name/value pair, like an env var, if so the name judges the value, invoking namedSecret, its defined in names.go
			if name, ok := n["name"].(string); ok {
				if val, ok := n["value"].(string); ok && val != Placeholder && namedSecret(name, val) {
					n["value"] = Placeholder
					note("secret-like name " + Label(name))
				}
			}
			// going through the keys in sorted order, a string under a secret-like key is replaced, anything else is judged further
			for _, k := range slices.Sorted(maps.Keys(n)) {
				if s, ok := n[k].(string); ok && s != Placeholder && namedSecret(k, s) {
					n[k] = Placeholder
					note("secret-like key " + Label(k))
					continue
				}
				n[k] = each(n[k])
			}
		case []any:
			for i := range n {
				n[i] = each(n[i])
			}
		case string:
			// invoking matchValue to check the credential patterns, its defined in patterns.go
			if w := matchValue(n); w != "" {
				note(w)
				return scrub(n)
			}
			// checking if theres an encoding left to take off, if so the string is judged decoded, invoking decodedSecret, its defined above
			if layers > 0 {
				if out, w, ok := decodedSecret(n, layers-1); ok {
					note(w)
					return out
				}
			}
		}
		return v
	}
	return each(v), why
}

// redactCopy takes a copy of an object found inside an annotation and how many more encodings can be taken off, and redacts it as the object it is, giving it back and why, empty when nothing in it was a secret
// a Secret's values are all replaced, as on any Secret
// the copy's own annotations are judged with what is left of the encodings, not afresh, so copies held inside copies end
func redactCopy(m map[string]any, layers int) (map[string]any, string) {
	meta, _ := m["metadata"].(map[string]any)
	var held any
	// checking if it has annotations, if so theyre held out of the redaction and judged below
	if meta != nil {
		held = meta["annotations"]
		delete(meta, "annotations")
	}
	o := resource.New(&unstructured.Unstructured{Object: m})
	// invoking redactObject to redact it, its defined in redact.go
	redactObject(o)
	why := ""
	// checking if anything in it was redacted
	if len(o.Redactions) > 0 {
		why = "a secret value in a copy of " + o.GetKind()
	}
	// checking if it had annotations, if so theyre judged as decoded JSON is, invoking decodedDoc, its defined above
	if held != nil {
		out, w := decodedDoc(held, layers)
		if why == "" {
			why = w
		}
		if meta, ok := o.Object["metadata"].(map[string]any); ok {
			meta["annotations"] = out
		}
	}
	return o.Object, why
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
