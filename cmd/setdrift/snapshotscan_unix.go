//go:build unix

// the flag readCapped opens with so a link swapped in after its look is refused, not followed

package main

import "syscall"

// noFollow fails the open of a path thats a link, so readCapped opens only the regular file it looked at
const noFollow = syscall.O_NOFOLLOW

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
