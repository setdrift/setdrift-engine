// checks a discovery read that ends late keeps a complete result, and drops a partial one

package discover

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// passed is a context whose deadline has passed and whose timer hasnt fired, so its Err is still nil
type passed struct{ context.Context }

func (passed) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

// oneGroup serves one group version, failing its read with err
type oneGroup struct {
	Interface
	err error
}

func (oneGroup) ServerGroupsWithContext(context.Context) (*metav1.APIGroupList, error) {
	return &metav1.APIGroupList{Groups: []metav1.APIGroup{{Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "v1", Version: "v1"}}}}}, nil
}

func (o oneGroup) ServerResourcesForGroupVersionWithContext(context.Context, string) (*metav1.APIResourceList, error) {
	if o.err != nil {
		return nil, o.err
	}
	return &metav1.APIResourceList{GroupVersion: "v1"}, nil
}

// check that once the deadline passed, a failed group version ends the read with it, and a read with none failed is kept
func TestLateDiscovery(t *testing.T) {
	ctx := passed{context.Background()}
	_, lists, err := groupResources(ctx, oneGroup{})
	if err != nil || len(lists) != 1 {
		t.Errorf("complete read: %d lists, %v", len(lists), err)
	}
	_, _, err = groupResources(ctx, oneGroup{err: errors.New("broken")})
	if !errors.Is(err, context.DeadlineExceeded) || IsPartial(err) {
		t.Errorf("partial read: got %v, want the deadline", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
