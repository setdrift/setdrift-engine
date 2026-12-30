// checks what an access check that ends late keeps

package collect

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

// passed is a context whose deadline has passed and whose timer hasnt fired, so its Err is still nil
type passed struct{ context.Context }

func (passed) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

// check that once the deadline passed, a namespace told as unreadable ends the check with it, and all readable is kept
func TestLateNamespaceCheck(t *testing.T) {
	ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "shop"}}}
	for _, allowed := range []bool{true, false} {
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{namespacesGVR: "NamespaceList"}, ns)
		dyn.PrependReactor("create", "selfsubjectaccessreviews", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"allowed": allowed}}}, nil
		})
		readable, _, err := readableNamespaces(passed{context.Background()}, dyn)
		if allowed && (err != nil || len(readable) != 1) {
			t.Errorf("all readable: got %v, %v", readable, err)
		}
		if !allowed && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("unreadable: got %v, want the deadline", err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
