package verify

import (
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// check an apply's error is explained in fixed words, never its own
func TestExplainApplyErrorTakesNoText(t *testing.T) {
	err := apierrors.NewInvalid(schema.GroupKind{Kind: "Pod"}, "web", field.ErrorList{field.Forbidden(field.NewPath("spec"), "pod updates may not change hunter2-x9")})
	got := explainApplyError(schema.GroupVersionKind{Kind: "Pod"}, err)
	if got == "" || strings.Contains(got, "hunter2") {
		t.Errorf("%q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
