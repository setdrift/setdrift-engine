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
	// PathRecoverChallenge gives a one-time nonce for PathRecover, over server TLS
	PathRecoverChallenge = "/v1/recover/challenge"
	// PathRecover gives an enrolled cluster whose certificate expired a new one for the nonce signed by its key, over server TLS, so no token is needed
	PathRecover = "/v1/recover"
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

// RecoverChallengeRequest is the body of PathRecoverChallenge
type RecoverChallengeRequest struct {
	ClusterID string `json:"cluster_id"`
}

// RecoverChallenge is the answer to a 200 challenge, ingest answers an unknown cluster the same way so ids cant be probed
type RecoverChallenge struct {
	// opaque to the agent, signed as given
	Nonce string `json:"nonce"`
	// RFC 3339, about 5 minutes on
	ExpiresAt string `json:"expires_at"`
}

// RecoverRequest is the body of PathRecover, a 200 answers with Enrolled and anything else refuses with 401
type RecoverRequest struct {
	ClusterID string `json:"cluster_id"`
	// the enrolled key, in EnrollRequest's encoding
	PublicKey string `json:"public_key"`
	Nonce     string `json:"nonce"`
	// standard base64 of the Ed25519 signature over RecoverMessage
	Signature string `json:"signature"`
}

// RecoverMessage gives the bytes the agent signs for PathRecover, a fixed prefix keeps the signature from meaning anything else
func RecoverMessage(clusterID, nonce string) []byte {
	return []byte("setdrift-recover-v1\n" + clusterID + "\n" + nonce)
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
	// the agent's last check of its own permissions, absent from an agent that doesn't check
	Permissions *Permissions `json:"permissions,omitempty"`
	// how the agent is installed, TopologySingle or TopologySplit, absent from an agent older than the field
	// with TopologySplit the report is the gatekeeper's, and AgentVersion is the gatekeeper's version; each snapshot's producer version is the collector's
	Topology string `json:"topology,omitempty"`
	// SnapshotOnRequest says the agent takes a snapshot when a HealthReply asks, absent from an agent older than the field
	SnapshotOnRequest bool `json:"snapshot_on_request,omitempty"`
}

// HealthReply is the body of a 200 answer to PathHealth, a 204 asks for nothing
// an agent older than it reads neither, so ingest may send it to any agent
type HealthReply struct {
	// SnapshotNow asks for one more snapshot now, read-only, signed and chained like every other, the only thing ingest can ask for
	SnapshotNow bool `json:"snapshot_now,omitempty"`
}

// the Health topologies, the chart's topology value
const (
	// TopologySingle is one pod that reads the cluster and sends snapshots
	TopologySingle = "single"
	// TopologySplit is a collector that reads the cluster and a gatekeeper that checks and sends what it read
	TopologySplit = "split"
)

// the Permissions statuses
const (
	// PermissionsOK is an agent that can only read what it captures
	PermissionsOK = "ok"
	// PermissionsRefused is an agent that found more than it needs, like a binding that lets it read Secrets, and stopped
	PermissionsRefused = "refused"
)

// Permissions is the agent's check of its own permissions, on start and before every capture
type Permissions struct {
	// PermissionsOK or PermissionsRefused
	Status string `json:"status"`
	// when it was checked, RFC 3339
	CheckedAt string `json:"checked_at"`
	// each permission past what the agent needs, empty with PermissionsOK
	Excess []ExcessPermission `json:"excess,omitempty"`
	// each API group the cluster serves that the agent can't list, Secrets and the groups it never reads aside, absent from an agent older than the field
	Unread []UnreadGroup `json:"unread,omitempty"`
}

// UnreadGroup is an API group the cluster serves and the agent can't list, so its objects aren't in the snapshots
type UnreadGroup struct {
	Group string `json:"group"`
	// the kinds of the group the agent can't list, sorted, empty when discovery of the whole group was refused
	Kinds []string `json:"kinds,omitempty"`
}

// ExcessPermission is one permission the agent found it holds and never needs
type ExcessPermission struct {
	Verb string `json:"verb"`
	// the API group, empty for the core group
	Group string `json:"group,omitempty"`
	// the resource, with its subresource, like secrets or pods/exec
	Resource string `json:"resource"`
	// the namespace it holds it in, empty for every namespace
	Namespace string `json:"namespace,omitempty"`
	// what the API server said grants it, like ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin"
	GrantedBy string `json:"granted_by,omitempty"`
}

// ErrorBody is the JSON an ingest may answer a failure with, the agent never logs or keeps its text, only the status and the call it answered
type ErrorBody struct {
	Error string `json:"error"`
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
