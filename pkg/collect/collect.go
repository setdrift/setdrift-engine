// Package collect reads objects from a source, a live cluster or a directory of manifests, for the rest of the pipeline
// the cluster reader is in cluster.go, the directory reader in files.go, the access checks in access.go
package collect

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"setdrift.io/setdrift-engine/pkg/finding"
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
	// Scope is what was read, the full cluster or which namespaces, and which ones the credentials couldnt read
	Scope *snapshotv1alpha1.ReadScope
}

// warn adds a warning finding with the code and message, a warning and not a terminal error so the collection carries on
// invoking redact.Message on the message, its defined in pkg/redact/message.go, so no credential an error quotes enters the snapshot, a message with an error passes it through errText first, its defined below
func (r *Result) warn(code, msg string) {
	r.Findings = append(r.Findings, &snapshotv1alpha1.Finding{
		Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING,
		Code:     code,
		Message:  redact.Message(msg),
	})
}

// errText takes an error an API server, a webhook or the network gave and gives back its text with each credential redacted, by redact.Message
// when redacting took part of it, the API status code and reason, and the class finding.Reason reads from the whole text, go before it, so what kind of failure it was is kept
func errText(err error) string {
	raw := err.Error()
	t := redact.Message(raw)
	// checking if nothing was redacted, if so its the text as it was
	if t == raw {
		return t
	}
	var keep []string
	var st apierrors.APIStatus
	// checking if its an API status, if so its code and reason are kept
	if errors.As(err, &st) {
		s := st.Status()
		keep = append(keep, fmt.Sprintf("status %d %s", s.Code, s.Reason))
	}
	// invoking finding.Reason for the class, its defined in pkg/finding/finding.go, kept when the redacted text no longer reads as it
	if c := finding.Reason(raw); c != "other" && finding.Reason(t) != c {
		keep = append(keep, c)
	}
	// checking if theres nothing to keep
	if len(keep) == 0 {
		return t
	}
	// putting them first, so redacting the message again, as warn does, cant take them with the rest of the line
	return "(" + strings.Join(keep, ", ") + ") " + t
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
