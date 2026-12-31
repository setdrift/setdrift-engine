//go:build race

// tells testguard the race detector is on, the tests run about ten times slower

package testguard

// race is true when the tests run with the race detector
const race = true

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
