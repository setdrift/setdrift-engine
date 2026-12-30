// reads the fields a customer reported as secrets from ingest, the collector blanks them before a snapshot is sealed

package uplink

import (
	"context"
	"net/http"
	"sync"
	"time"

	"setdrift.io/setdrift-engine/internal/errclass"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
)

// reportedEvery is how often the agent asks ingest for the list, a snapshot in between uses the last answer
const reportedEvery = 30 * time.Second

// maxReported caps the list the agent takes
const maxReported = 10000

// reportedCache is the last list ingest gave
type reportedCache struct {
	mu    sync.Mutex
	list  agentprotocol.ReportedValues
	asked time.Time
}

// Reported asks ingest for the cluster's reported values at most every reportedEvery, keeping the last list when it cant
func (in *Ingest) Reported(ctx context.Context) agentprotocol.ReportedValues {
	in.reported.mu.Lock()
	defer in.reported.mu.Unlock()
	now := in.clock()
	// checking if the list is fresh enough or the agent isnt enrolled, if so the last one is used
	if !in.Ready() || (!in.reported.asked.IsZero() && now.Sub(in.reported.asked) < reportedEvery) {
		return in.reported.list
	}
	var ans agentprotocol.ReportedValues
	code, _, _, err := in.post(ctx, in.client(true), agentprotocol.PathReportedValues, struct{}{}, &ans)
	err = notJSON("reported values request", code, err)
	switch {
	case err != nil:
		// keeping the last list, ingest blanks the same fields on receipt
		if in.Log != nil {
			in.Log.Warn("reported values not read, using the last list", "values", len(in.reported.list.Values), "error", in.errorText(err))
		}
		return in.reported.list
	case code == http.StatusOK:
		if len(ans.Values) > maxReported {
			ans.Values = ans.Values[:maxReported]
		}
		in.reported.list = ans
	case code == http.StatusNotFound:
		// an ingest without the path has none
		in.reported.list = agentprotocol.ReportedValues{}
	}
	in.reported.asked = now
	return in.reported.list
}

// errorText gives an error's text for a log line, what a server sent cut out of it, and left out whole when HasCredential knows it as a credential
// without a credential check the text is left out too, with a sentence that says so
func (in *Ingest) errorText(err error) string {
	// invoking errclass.Replace first, so a Go error from the network is its class and host alone, its defined in internal/errclass/errclass.go
	text := CutQuoted(errclass.Replace(err, errclass.Network))
	if in.HasCredential == nil {
		return "(an error, left out because no credential check is set)"
	}
	// invoking TokenLike too, its defined in tokenlike.go
	if in.HasCredential(text) || TokenLike(text) {
		return "(an error that looked like it held a credential, left out)"
	}
	return text
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
