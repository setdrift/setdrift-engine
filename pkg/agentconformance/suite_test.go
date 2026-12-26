// runs the suite against the fake, so the fake and the suite agree on what the agent expects

package agentconformance

import (
	"testing"
	"time"
)

// check the fake passes the suite it ships with
func TestFakeConforms(t *testing.T) {
	fake := New(t, "", time.Hour)
	Run(t, fake.Target())
}

// check the suite leaves out recovery when asked, for an ingest from before it
func TestFakeConformsWithoutRecovery(t *testing.T) {
	fake := New(t, "", time.Hour)
	fake.NoRecover = true
	tg := fake.Target()
	tg.NoRecovery = true
	Run(t, tg)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
