//go:build !unix

// readCapped's open flag on systems with no O_NOFOLLOW, its check of the open handle refuses a special file there

package main

// noFollow is 0, the system has no flag to refuse a link when opening
const noFollow = 0

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
