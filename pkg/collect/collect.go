// Package collect reads objects from a source, a live cluster or a directory of manifests, for the rest of the pipeline
// the cluster reader is in cluster.go, the directory reader in files.go, the access checks in access.go
package collect

import (
	"context"
	"time"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Collector is anything that reads objects from a source, ClusterCollector and FileSource both are one
type Collector interface {
	// Collect reads the source and gives back what it found, or a terminal error when the source cant be read
	Collect(ctx context.Context) (*Result, error)
}

// Result is what a collection gives back, the objects plus anything that went wrong reading them
type Result struct {
	// everything collected, Partial objects included, the pipeline hands this to redact
	Objects []*resource.Object
	// problems with the collection itself, like LIST_FAILED when a type is forbidden
	Findings []*snapshotv1alpha1.Finding
	// the server's kubernetes version, empty for directories
	KubernetesVersion string
	// ServerTime is the API server's time from its responses' Date header, read after the lists, zero for directories or when the server gave none
	ServerTime time.Time
	// Live tells that the objects were read from a cluster, not a directory, so the server's time, or that it wasnt read, is what ages are measured to
	Live bool
	// Scope is what was read, the full cluster or which namespaces, and which ones the credentials couldnt read
	Scope *snapshotv1alpha1.ReadScope
}

// warn adds a warning finding with the code and message, a warning and not a terminal error so the collection carries on
// invoking redact.Message on the message, its defined in pkg/redact/message.go, so no credential text from outside quotes enters the snapshot, a message with an error goes through warnError instead, its defined below
func (r *Result) warn(code, msg string) {
	r.Findings = append(r.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING,
		Code:     code,
		Message:  redact.Message(msg),
	})
}

// warnError adds a warning finding whose message ends with an error an API server, a webhook or the network gave, as redact.ErrorText gives it, its class and structure and never its text
// the wording before it, like the type that failed, goes through redact.Message on its own, so a name ending in key or token never takes the class after it
// invoking redact.ErrorText and redact.Message, theyre defined in pkg/redact/errtext.go and pkg/redact/message.go
func (r *Result) warnError(code, prefix string, err error) {
	msg := redact.ErrorText(err)
	// checking if theres wording before the error
	if prefix != "" {
		msg = redact.Message(prefix) + ": " + msg
	}
	r.Findings = append(r.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING,
		Code:     code,
		Message:  msg,
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
