package collect

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
)

// check the user a refusal names is taken alone, never the rest of the server's message
func TestIdentityTakesTheNameAlone(t *testing.T) {
	dyn := dynfake.NewSimpleDynamicClient(runtime.NewScheme())
	got := Identity(context.Background(), dyn, errors.New(`secrets is forbidden: User "system:serviceaccount:shop:web" cannot list resource "secrets": password=hunter2-x9`))
	if got != "system:serviceaccount:shop:web" {
		t.Errorf("%q", got)
	}
	if got := Identity(context.Background(), dyn, errors.New("password=hunter2-x9")); got != "" {
		t.Errorf("%q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
