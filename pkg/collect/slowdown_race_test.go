//go:build race

// sets how much longer a timed test may take under the race detector, which slows yaml parsing about twentyfold

package collect_test

// raceSlowdown multiplies a timed test's limit, the race detector is on
const raceSlowdown = 10

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
