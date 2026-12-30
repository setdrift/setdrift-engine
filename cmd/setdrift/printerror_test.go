package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// check a terminal error keeps SetDrift's own wording and only the class and status of an API server's or a webhook's error in it, never a made-up credential it quotes
func TestPrintErrorNoText(t *testing.T) {
	var out bytes.Buffer
	err := fmt.Errorf("export: listing namespaces: %w", apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, "", errors.New(`password: made-up-main-1`)))
	printError(&out, err)
	if got := out.String(); strings.Contains(got, "made-up-main") || got != "error: export: listing namespaces: forbidden (HTTP 403 Forbidden; namespaces)\n" {
		t.Errorf("printed %q", got)
	}
	// checking both of exit's paths print it the same way, one with a status the command picked and one without
	for _, e := range []error{err, &exitError{code: 3, err: err}} {
		out.Reset()
		code := exit(&out, e)
		if strings.Contains(out.String(), "made-up-main") || !strings.Contains(out.String(), "forbidden (HTTP 403 Forbidden; namespaces)") || code == 0 {
			t.Errorf("exit printed %q, status %d", out.String(), code)
		}
	}
	// checking an error of SetDrift's own is printed as it is
	out.Reset()
	printError(&out, errors.New("--from-dir and --context can't be used together"))
	if out.String() != "error: --from-dir and --context can't be used together\n" {
		t.Errorf("printed %q", out.String())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
