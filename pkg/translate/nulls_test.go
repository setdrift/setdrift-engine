// tests that a null item in a list of a Pod spec is skipped, not a panic

package translate

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that null preferred node affinities and null containers translate between every pair of platforms without a panic
func TestNullItems(t *testing.T) {
	docs := map[string]string{
		"null preference": `
apiVersion: apps/v1
kind: Deployment
metadata: {name: worker, namespace: shop}
spec:
  template:
    spec:
      nodeSelector: {eks.amazonaws.com/capacityType: SPOT}
      affinity:
        nodeAffinity:
          preferredDuringSchedulingIgnoredDuringExecution: [null]
      containers: [{name: w, image: w}]`,
		"null container": `
apiVersion: apps/v1
kind: Deployment
metadata: {name: worker, namespace: shop}
spec:
  template:
    spec:
      containers: [null]
      initContainers: [null]`,
	}
	clouds := []platform.Distribution{platform.EKS, platform.AKS, platform.GKE}
	// going through each document and each move between two platforms
	for name, doc := range docs {
		for _, from := range clouds {
			for _, to := range clouds {
				if from == to {
					continue
				}
				t.Run(name+" "+string(from)+" to "+string(to), func(t *testing.T) {
					defer func() {
						// checking if it panicked
						if x := recover(); x != nil {
							t.Fatalf("panic: %v", x)
						}
					}()
					if _, err := Translate([]*unstructured.Unstructured{u(t, doc)}, from, to, load(t), nil, Source{}); err != nil {
						t.Fatal(err)
					}
				})
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
