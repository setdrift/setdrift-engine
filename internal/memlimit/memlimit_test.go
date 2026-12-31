// tests the soft memory limit taken from the container's limit

package memlimit

import (
	"math"
	"runtime/debug"
	"testing"
)

// check that the soft limit is 90% of the container's, that GOMEMLIMIT wins and that anything but a positive number of bytes sets nothing
func TestSet(t *testing.T) {
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(-1))
	for _, c := range []struct {
		name, gomemlimit, limit string
		want                    int64
	}{
		{"the container's limit", "", "536870912", 483183821},
		{"GOMEMLIMIT wins", "400MiB", "536870912", 0},
		{"no limit", "", "", 0},
		{"not bytes", "", "512Mi", 0},
		{"zero", "", "0", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			debug.SetMemoryLimit(math.MaxInt64)
			env := map[string]string{"GOMEMLIMIT": c.gomemlimit, Env: c.limit}
			got := Set(func(k string) string { return env[k] })
			if got != c.want {
				t.Fatalf("Set gave %d, want %d", got, c.want)
			}
			want := int64(math.MaxInt64)
			if c.want > 0 {
				want = c.want
			}
			if now := debug.SetMemoryLimit(-1); now != want {
				t.Fatalf("soft limit %d, want %d", now, want)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
