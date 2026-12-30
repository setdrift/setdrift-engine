package platform

import (
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// check the note for nodes that couldnt be read says the failure's class, never what the API server sent, the value made up
func TestShortErrorNoText(t *testing.T) {
	err := &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: 500, Reason: metav1.StatusReasonInternalError,
		Message: `failed calling webhook "audit.acme.io": token=made-up-p1`}}
	if got := shortError(err); got != "webhook failed (HTTP 500 InternalError; webhook audit.acme.io)" || strings.Contains(got, "made-up") {
		t.Errorf("shortError = %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
