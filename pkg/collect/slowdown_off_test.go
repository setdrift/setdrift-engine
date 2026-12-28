//go:build !race

// sets how much longer a timed test may take under the race detector, it is off here

package collect_test

// raceSlowdown multiplies a timed test's limit, the race detector is off so its 1
const raceSlowdown = 1

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
