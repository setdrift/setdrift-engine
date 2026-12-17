// serves the agent's health as Prometheus text on the optional metrics port, off by default

package agent

import (
	"fmt"
	"net/http"
	"time"
)

// MetricsHandler takes the agent and gives back a handler for /metrics
// its written by hand, the Prometheus client library would add a dependency for five numbers
func MetricsHandler(a *Agent) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		h := a.Health()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		metric := func(name, help string, v any) {
			fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %v\n", name, help, name, name, v)
		}
		metric("setdrift_agent_buffer_bytes", "Bytes of snapshots waiting to be sent.", h.BufferBytes)
		metric("setdrift_agent_buffer_snapshots", "Snapshots waiting to be sent.", h.BufferSnapshots)
		metric("setdrift_agent_dropped_snapshots", "Snapshots dropped since the agent started, past the buffer's bounds or refused for good.", h.DroppedSnapshots)
		metric("setdrift_agent_last_snapshot_timestamp_seconds", "When the last snapshot was taken, 0 for never.", unix(h.LastSnapshotAt))
		metric("setdrift_agent_last_send_timestamp_seconds", "When a snapshot was last delivered, 0 for never.", unix(h.LastSendAt))
	})
}

// unix takes a health time and gives back its Unix seconds, 0 for never
func unix(s string) int64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0
	}
	return t.Unix()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
