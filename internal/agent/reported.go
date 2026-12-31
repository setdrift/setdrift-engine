// blanks the fields a customer reported as secrets before a snapshot is sealed, with the list ingest gives on each contact

package agent

import (
	"context"
	"log/slog"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// ReportedSource is a destination that knows the values to blank, ingest does and a bucket doesnt
type ReportedSource interface {
	// Reported gives back the values to blank and the cluster's mark key, the last known list when ingest cant be asked
	Reported(ctx context.Context) agentprotocol.ReportedValues
}

// blankReported blanks the destination's reported values in s, when it has any
func (a *Agent) blankReported(ctx context.Context, s *snapshotv1alpha1.Snapshot) {
	src, ok := a.Dest.(ReportedSource)
	if !ok {
		return
	}
	list := src.Reported(ctx)
	if len(list.Values) == 0 {
		return
	}
	// invoking redact.BlankFound so a value is found again by its mark wherever it moved, and a container it cant be found in is blanked, the way the platform blanks, its defined in pkg/redact/found.go
	found, err := redact.BlankFound(s, list.Values, list.MarkKey)
	// logging counts and paths only, never a field's value, a path's secret-looking names are stand-ins already
	if err != nil {
		a.Log.Warn("a reported value could not be blanked", "error", errorText(err))
	}
	if found.Fields > 0 {
		a.Log.Info("reported values blanked", "fields", found.Fields)
	}
	// invoking logFallbacks, its defined below
	logFallbacks(a.Log, found.Fallbacks)
}

// logFallbacks logs each container blanked whole, or left, because a value couldnt be found in it, so the gap shows, an object's names as shown gives them
func logFallbacks(log *slog.Logger, fallbacks []redact.Fallback) {
	for _, fb := range fallbacks {
		log.Warn("a reported value wasnt found where it was reported", "kind", shown(fb.Kind), "namespace", shown(fb.Namespace), "name", shown(fb.Name),
			"container", fb.Path, "reason", fb.Reason, "fields", fb.Fields)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
