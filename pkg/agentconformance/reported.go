// answers PathReportedValues as ingest does, with the fake's Reported list

package agentconformance

import (
	"encoding/json"
	"net/http"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
)

// reportedValues answers an enrolled agent with the values it must blank
func (in *Ingest) reportedValues(w http.ResponseWriter, r *http.Request) {
	in.Mu.Lock()
	defer in.Mu.Unlock()
	// checking the agent presented its certificate, as for every mutual TLS path
	if peer(r) == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(agentprotocol.ReportedValues{Values: append([]agentprotocol.ReportedValue{}, in.Reported...), MarkKey: in.MarkKey})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
