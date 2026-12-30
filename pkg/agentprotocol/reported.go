// names the values a customer reported as secrets, which ingest gives the agent so it blanks them in the cluster before it sends

package agentprotocol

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
}

// MarkKey is a cluster's key for its marks, only that cluster's ingest and agent hold it
// it never prints, a log line or an error that formats it shows a stand-in
type MarkKey []byte

// String hides the key
func (MarkKey) String() string { return "(mark key)" }

// GoString hides the key from %#v too
func (MarkKey) GoString() string { return "(mark key)" }

// ReportedValues is the answer to PathReportedValues
type ReportedValues struct {
	Values []ReportedValue `json:"values"`
	// MarkKey is the cluster's key for the values' marks, base64, empty when none is marked
	MarkKey MarkKey `json:"mark_key,omitempty"`
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
