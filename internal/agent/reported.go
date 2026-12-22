// blanks the fields a customer reported as secrets before a snapshot is sealed, with the list ingest gives on each contact

package agent

import (
	"context"
	"net/http"
	"sync"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// reportedEvery is how often the agent asks ingest for the list, a snapshot in between uses the last answer
const reportedEvery = 30 * time.Second

// maxReported caps the list the agent takes
const maxReported = 10000

// ReportedSource is a destination that knows the values to blank, ingest does and a bucket doesnt
type ReportedSource interface {
	// Reported gives back the values to blank, the last known list when ingest cant be asked
	Reported(ctx context.Context) []agentprotocol.ReportedValue
}

// reportedCache is the last list ingest gave
type reportedCache struct {
	mu     sync.Mutex
	values []agentprotocol.ReportedValue
	asked  time.Time
}

// Reported asks ingest for the cluster's reported values at most every reportedEvery, keeping the last list when it cant
func (in *Ingest) Reported(ctx context.Context) []agentprotocol.ReportedValue {
	in.reported.mu.Lock()
	defer in.reported.mu.Unlock()
	now := in.clock()
	// checking if the list is fresh enough or the agent isnt enrolled, if so the last one is used
	if !in.Ready() || (!in.reported.asked.IsZero() && now.Sub(in.reported.asked) < reportedEvery) {
		return in.reported.values
	}
	var ans agentprotocol.ReportedValues
	code, _, _, err := in.post(ctx, in.client(true), agentprotocol.PathReportedValues, struct{}{}, &ans)
	switch {
	case err != nil:
		// keeping the last list, ingest blanks the same fields on receipt
		if in.Log != nil {
			in.Log.Warn("reported values not read, using the last list", "values", len(in.reported.values), "error", err)
		}
		return in.reported.values
	case code == http.StatusOK:
		if len(ans.Values) > maxReported {
			ans.Values = ans.Values[:maxReported]
		}
		in.reported.values = ans.Values
	case code == http.StatusNotFound:
		// an ingest without the path has none
		in.reported.values = nil
	}
	in.reported.asked = now
	return in.reported.values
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
	n, err := redact.BlankReported(s, values)
	// logging counts only, never a field's value
	if err != nil {
		a.Log.Warn("a reported value could not be blanked", "error", err)
	}
	if n > 0 {
		a.Log.Info("reported values blanked", "fields", n)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
