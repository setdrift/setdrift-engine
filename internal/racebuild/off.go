//go:build !race

// Package racebuild tells tests if the race detector is on, it slows code 10 to 30 times, so a test that times code or reads megabytes in one goroutine skips with it
// the race detector finds nothing in code that runs in one goroutine, so those run in make test, without it
package racebuild

// On is true when the build has the race detector
const On = false

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
