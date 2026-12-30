//go:build !race

// tells testguard the race detector is off

package testguard

// race is true when the tests run with the race detector
const race = false

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
