// names the values a customer reported as secrets, which ingest gives the agent so it blanks them in the cluster before it sends

package agentprotocol

import (
	"encoding/json"
	"fmt"
	"log/slog"
)

// PathReportedValues gives the cluster's reported values, over mutual TLS, the agent posts an empty JSON object and a 200 answers with ReportedValues
// an ingest without it answers 404, which the agent takes as none
const PathReportedValues = "/v1/reported-values"

// ReportedValue is one field a customer reported as a secret, by object and field, never the value
type ReportedValue struct {
	// Group is the kind's API group, like apps, and empty for the core group
	// an ingest that leaves it out has the field blanked in every group's kind of that name
	Group     *string `json:"group,omitempty"`
	Kind      string  `json:"kind"`
	Namespace string  `json:"namespace"`
	Name      string  `json:"name"`
	// Keys are the field's steps as managedFields names them, "f:data" for a map key, "n:web" for the item named web of a list, "i:0" for an index
	Keys []string `json:"keys"`
	// Path is the same field written for people, like data.DB_URL, it goes in the redaction record
	Path string `json:"path"`
	// Mark finds the value again once the object has changed around it, keyed hashes only, never the value, nil for a value not marked yet
	Mark *ReportedMark `json:"mark,omitempty"`
}

// ReportedMark is what finds a reported value again after the object drifted, by what it is and what is beside it, not where it was
// each hash is HMAC-SHA256 under the cluster's MarkKey, so a short value cant be guessed from a hash without the key
type ReportedMark struct {
	// Sum is the keyed hash of the value, hex, empty when the value isnt a string
	Sum string `json:"sum,omitempty"`
	// Anchors are one per step, the keyed hash of what names the step's item apart from its position, like the flag before an arg, an item's name or a key, hex
	// empty for a step that cant drift, or one whose item has nothing stable beside it
	Anchors []string `json:"anchors,omitempty"`
	// Inner are the keyed hashes of the second and second last parts of a value split at = : @ and /, hex, set for a value of more than six parts with no whitespace
	// they find a long value in the middle of a longer run of parts, like a long base64 key in a URL path, without hashing every span of the run
	Inner []string `json:"inner,omitempty"`
	// Check is the keyed hash of nothing, hex, so a side can tell the mark was made under the key it holds before it matches anything by it
	// a mark whose check fails, or that has none, is never matched, its drifting steps blank their container
	Check string `json:"check,omitempty"`
}

// MarkKey is a cluster's key for its marks, only that cluster's ingest and agent hold it
// it never prints, a log line, an error or a JSON encoding of it alone shows a stand-in, only ReportedValues carries it, for the agent
type MarkKey []byte

// markKeyShown is what a MarkKey prints as
const markKeyShown = "(mark key)"

// String hides the key
func (MarkKey) String() string { return markKeyShown }

// GoString hides the key from %#v too
func (MarkKey) GoString() string { return markKeyShown }

// Format hides the key from every verb, %x and %d too
func (MarkKey) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(markKeyShown)) }

// LogValue hides the key from slog
func (MarkKey) LogValue() slog.Value { return slog.StringValue(markKeyShown) }

// MarshalText hides the key from encoding/json and every text encoding
func (MarkKey) MarshalText() ([]byte, error) { return []byte(markKeyShown), nil }

// ReportedValues is the answer to PathReportedValues
type ReportedValues struct {
	Values []ReportedValue `json:"values"`
	// MarkKey is the cluster's key for the values' marks, base64, empty when none is marked
	MarkKey MarkKey `json:"mark_key,omitempty"`
}

// reportedWire is ReportedValues as it goes over the wire, the key as base64 bytes
type reportedWire struct {
	Values  []ReportedValue `json:"values"`
	MarkKey []byte          `json:"mark_key,omitempty"`
}

// MarshalJSON writes the answer with its key, the one encoding that carries it
func (r ReportedValues) MarshalJSON() ([]byte, error) {
	return json.Marshal(reportedWire{Values: r.Values, MarkKey: r.MarkKey})
}

// UnmarshalJSON reads the answer with its key
func (r *ReportedValues) UnmarshalJSON(b []byte) error {
	var w reportedWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	r.Values, r.MarkKey = w.Values, w.MarkKey
	return nil
}

// LogValue shows how many values there are, never the key
func (r ReportedValues) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("values", len(r.Values)), slog.Bool("mark_key", len(r.MarkKey) > 0))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
