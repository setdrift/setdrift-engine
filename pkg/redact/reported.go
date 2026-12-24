// blanks the fields a customer reported as secrets, the same way in the agent before it sends and in the platform when it rewrites what it stored
// both sides run this one function on the same manifest, so a field blanked in an old stored copy and in a new capture give the same bytes and the same hash

package redact

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// limits on a reported field, ingest refuses one past them
const (
	MaxReportedKeys   = 64
	MaxReportedKeyLen = 316
)

// errReportedDecode says a manifest couldnt be read as JSON, so nothing in it was blanked
var errReportedDecode = errors.New("reported value: manifest is not JSON")

// ValidReportedKeys tells if keys are steps BlankReported can follow, each f:<key>, n:<name> or i:<index>
func ValidReportedKeys(keys []string) bool {
	// checking the count, an empty path would blank the whole object
	if len(keys) == 0 || len(keys) > MaxReportedKeys {
		return false
	}
	// checking each step's prefix and length
	for _, k := range keys {
		if len(k) < 3 || len(k) > MaxReportedKeyLen {
			return false
		}
		switch k[:2] {
		case "f:", "n:":
		case "i:":
			// checking the index is a plain non-negative number
			if n, err := strconv.Atoi(k[2:]); err != nil || n < 0 || strconv.Itoa(n) != k[2:] {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// BlankReported takes a snapshot and the reported values, blanks each one found, and gives back how many fields it blanked
// an object whose recorded hash is set gets it recomputed, so a stored snapshot stays one whose objects match their hashes
func BlankReported(s *snapshotv1alpha1.Snapshot, values []agentprotocol.ReportedValue) (int, error) {
	// checking if theres anything to blank
	if len(values) == 0 {
		return 0, nil
	}
	n := 0
	var firstErr error
	// going through the objects, an object can match more than one value
	for _, r := range s.GetResources() {
		for _, v := range values {
			// checking if the value is about this object
			if !ReportedMatches(v, r) {
				continue
			}
			ok, err := BlankResource(r, v.Keys, v.Path)
			// keeping the first error and going on, one bad manifest doesnt keep the rest from being blanked
			if err != nil && firstErr == nil {
				firstErr = err
			}
			if ok {
				n++
			}
		}
	}
	return n, firstErr
}

// ReportedMatches tells if a reported value is about the object, by kind, namespace and name, and by API group when the value names one
func ReportedMatches(v agentprotocol.ReportedValue, r *snapshotv1alpha1.Resource) bool {
	if v.Kind != r.GetKind() || v.Namespace != r.GetNamespace() || v.Name != r.GetName() {
		return false
	}
	return v.Group == nil || *v.Group == APIGroup(r.GetApiVersion())
}

// APIGroup gives back the group of an apiVersion, apps for apps/v1 and empty for the core v1
func APIGroup(apiVersion string) string {
	if i := strings.LastIndexByte(apiVersion, '/'); i >= 0 {
		return apiVersion[:i]
	}
	return ""
}

// BlankResource takes one object and a reported field, puts the placeholder there, records a redaction and gives back if anything changed
// a field already blanked, or not in the object, changes nothing
func BlankResource(r *snapshotv1alpha1.Resource, keys []string, path string) (bool, error) {
	// checking the steps, a bad path blanks nothing
	if !ValidReportedKeys(keys) {
		return false, nil
	}
	dec := json.NewDecoder(strings.NewReader(r.GetManifestJson()))
	// keeping numbers as written, so only the blanked field changes
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return false, errReportedDecode
	}
	stand := Placeholder
	// a ConfigMap's binaryData holds base64, so the placeholder goes in as base64 too
	if keys[0] == "f:binaryData" {
		stand = base64.StdEncoding.EncodeToString([]byte(Placeholder))
	}
	// invoking setReported to put the placeholder at the field, its defined below
	if !setReported(root, keys, stand) {
		return false, nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// writing it the way pkg/snapshot writes every manifest, without HTML escaping and without the newline Encode adds
	enc.SetEscapeHTML(false)
	if err := enc.Encode(root); err != nil {
		return false, err
	}
	r.ManifestJson = string(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
	// checking if the object records a hash, if so its recomputed the way pkg/snapshot.ObjectSHA256 does
	if r.GetSha256() != "" {
		sum := sha256.Sum256([]byte(r.GetManifestJson()))
		r.Sha256 = hex.EncodeToString(sum[:])
	}
	// recording the redaction once per path
	for _, red := range r.GetRedactions() {
		if red.GetPath() == path && red.GetReason() == snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE {
			return true, nil
		}
	}
	r.Redactions = append(r.Redactions, &snapshotv1alpha1.Redaction{Path: path, Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE})
	return true, nil
}

// setReported follows keys from v and replaces what the last one names with stand, giving back if it changed anything
// the field can hold any value, a map or a list is replaced whole
func setReported(v any, keys []string, stand string) bool {
	// going down every step but the last
	for _, k := range keys[:len(keys)-1] {
		next, ok := child(v, k)
		if !ok {
			return false
		}
		v = next
	}
	last := keys[len(keys)-1]
	switch c := v.(type) {
	case map[string]any:
		// checking the step names a map key there
		if last[:2] != "f:" {
			return false
		}
		old, ok := c[last[2:]]
		if !ok || old == stand {
			return false
		}
		c[last[2:]] = stand
		return true
	case []any:
		i := index(c, last)
		if i < 0 || c[i] == stand {
			return false
		}
		c[i] = stand
		return true
	}
	return false
}

// child gives back the value one step k below v
func child(v any, k string) (any, bool) {
	switch c := v.(type) {
	case map[string]any:
		// checking the step names a map key
		if k[:2] != "f:" {
			return nil, false
		}
		x, ok := c[k[2:]]
		return x, ok
	case []any:
		i := index(c, k)
		if i < 0 {
			return nil, false
		}
		return c[i], true
	}
	return nil, false
}

// index gives back the position in l a list step names, n:<name> by the item's name and i:<index> by position, or -1
func index(l []any, k string) int {
	switch k[:2] {
	case "i:":
		i, err := strconv.Atoi(k[2:])
		if err != nil || i < 0 || i >= len(l) {
			return -1
		}
		return i
	case "n:":
		// finding the item whose name is the step's
		for i, it := range l {
			if m, ok := it.(map[string]any); ok && m["name"] == k[2:] {
				return i
			}
		}
	}
	return -1
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
