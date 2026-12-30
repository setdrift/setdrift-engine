// checks a discovery that failed only for the metrics APIs isnt taken as an incomplete export, as they hold nothing an export writes

package collect

import (
	"errors"
	"testing"

	"setdrift.io/setdrift-engine/internal/discover"
)

// check that metricsOnly is true only when every failed group version is a metrics API
func TestMetricsOnly(t *testing.T) {
	down := errors.New("the server is currently unable to handle the request")
	for _, c := range []struct {
		failed []string
		want   bool
	}{
		{[]string{"metrics.k8s.io/v1beta1"}, true},
		{[]string{"metrics.k8s.io/v1beta1", "custom.metrics.k8s.io/v1beta2"}, true},
		{[]string{"metrics.k8s.io/v1beta1", "acme.io/v1"}, false},
		{[]string{"acme.io/v1"}, false},
		{nil, false},
	} {
		p := &discover.PartialError{Failed: map[string]error{}}
		for _, gv := range c.failed {
			p.Failed[gv] = down
		}
		if got := metricsOnly(p); got != c.want {
			t.Errorf("metricsOnly(%v) = %v, want %v", c.failed, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
