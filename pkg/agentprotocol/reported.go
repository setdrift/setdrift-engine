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
}

// ReportedValues is the answer to PathReportedValues
type ReportedValues struct {
	Values []ReportedValue `json:"values"`
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
