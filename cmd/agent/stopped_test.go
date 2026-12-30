package main

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// check why the agent stopped reaches its log and termination message as its class and status, never a made-up credential an API server's error quotes
func TestStoppedNoErrorText(t *testing.T) {
	var logs bytes.Buffer
	file := filepath.Join(t.TempDir(), "termination-log")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := fmt.Errorf("permissions: %w", apierrors.NewInternalError(errors.New(`failed calling webhook "audit.acme.io": token=made-up-stop-1`)))
	stopped(slog.New(slog.NewJSONHandler(&logs, nil)), file, err)
	msg, _ := os.ReadFile(file)
	want := "permissions: webhook failed (HTTP 500 InternalError; webhook audit.acme.io)"
	if strings.Contains(logs.String()+string(msg), "made-up-stop") || string(msg) != want || !strings.Contains(logs.String(), want) {
		t.Errorf("logged %q, termination message %q, want %q", logs.String(), msg, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
