// Package agentprotocol names what the SetDrift agent and ingest exchange, protocol v1alpha1: the paths, headers, media type and JSON bodies
// the agent builds its requests from these, so an ingest written against them reads what the agent sends
// how the agent reads each answer is in pkg/agentconformance, whose suite checks an ingest against it
package agentprotocol

// the paths the agent posts to, all under the ingest base URL
const (
	// PathEnroll trades a one-time token for a certificate, over server TLS
	PathEnroll = "/v1/enroll"
	// PathRenew gives a new certificate for the current key or a new one, over mutual TLS
	PathRenew = "/v1/renew"
	// PathSnapshots takes one signed snapshot, over mutual TLS
	PathSnapshots = "/v1/snapshots"
	// PathHealth takes the agent's health, over mutual TLS
	PathHealth = "/v1/health"
)

// the snapshot upload's headers and media type
const (
	// ContentType is the snapshot body's media type, the protobuf of schema v1alpha2
	ContentType = "application/vnd.setdrift.snapshot.v1alpha2+protobuf"
	// ContentEncoding is the snapshot body's encoding, the agent always sends zstd
	ContentEncoding = "zstd"
	// HeaderSnapshotID carries the snapshot's UUIDv7, the same as the body's id
	HeaderSnapshotID = "X-SetDrift-Snapshot-Id"
	// HeaderSignature carries the base64 Ed25519 signature over the SHA-256 of the uncompressed protobuf
	HeaderSignature = "X-SetDrift-Signature"
)

// EnrollRequest is the body of PathEnroll
type EnrollRequest struct {
	// the one-time token from the token Secret
	Token string `json:"token"`
	// standard base64 of the raw 32-byte Ed25519 public key
	PublicKey string `json:"public_key"`
	// the kube-system namespace's UID
	Fingerprint  string `json:"fingerprint"`
	AgentVersion string `json:"agent_version"`
}

// Enrolled is the answer to a 200 enrollment
type Enrolled struct {
	ClusterID string `json:"cluster_id"`
	OrgID     string `json:"org_id"`
	// the client certificate for the agent's key, PEM
	Certificate string `json:"certificate"`
	// the issuing CA certificate, PEM, which the agent saves but doesnt use to check ingest
	CA string `json:"ca"`
}

// RenewRequest is the body of PathRenew
type RenewRequest struct {
	// the current key, or a new one during rotation, in EnrollRequest's encoding
	PublicKey string `json:"public_key"`
}

// Renewed is the answer to a 200 renewal
type Renewed struct {
	// PEM
	Certificate string `json:"certificate"`
}

// Health is the body of PathHealth, what the agent reports about itself
type Health struct {
	AgentVersion     string `json:"agent_version"`
	BufferBytes      int64  `json:"buffer_bytes"`
	BufferSnapshots  int    `json:"buffer_snapshots"`
	LastSnapshotAt   string `json:"last_snapshot_at"`
	LastSendAt       string `json:"last_send_at"`
	LastError        string `json:"last_error"`
	DroppedSnapshots int    `json:"dropped_snapshots"`
}

// ErrorBody is the JSON an ingest may answer a failure with, the agent logs only its error field, cut short and with credentials left out
type ErrorBody struct {
	Error string `json:"error"`
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
