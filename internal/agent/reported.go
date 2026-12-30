// blanks the fields a customer reported as secrets before a snapshot is sealed, with the list ingest gives on each contact

package agent

import (
	"context"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// ReportedSource is a destination that knows the values to blank, ingest does and a bucket doesnt
type ReportedSource interface {
	// Reported gives back the values to blank, the last known list when ingest cant be asked
	Reported(ctx context.Context) []agentprotocol.ReportedValue
}

// blankReported blanks the destination's reported values in s, when it has any
func (a *Agent) blankReported(ctx context.Context, s *snapshotv1alpha1.Snapshot) {
	src, ok := a.Dest.(ReportedSource)
	if !ok {
		return
	}
	values := src.Reported(ctx)
	if len(values) == 0 {
		return
	}
	// invoking redact.BlankReportedWidened so a stand-in or index step blanks every secret-looking sibling, the way the platform's rewrite blanks, its defined in pkg/redact/widen.go
	n, err := redact.BlankReportedWidened(s, values)
	// logging counts only, never a field's value
	if err != nil {
		a.Log.Warn("a reported value could not be blanked", "error", errorText(err))
	}
	if n > 0 {
		a.Log.Info("reported values blanked", "fields", n)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
