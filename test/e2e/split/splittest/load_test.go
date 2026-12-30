// tests that each load snapshot is as large as the contract takes and passes it

package main

import (
	"os"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// it holds hundreds of MiB, so it runs only when asked, test/e2e/split-load.sh asks
func TestLoadShapesFillTheContract(t *testing.T) {
	if os.Getenv("SPLIT_LOAD_TEST") == "" {
		t.Skip("set SPLIT_LOAD_TEST=1 to run it")
	}
	for name, object := range shapes {
		t.Run(name, func(t *testing.T) {
			raw, err := snapshot.Seal(fill(object), snapshot.Chain{Fingerprint: "0e6f0b9a-6c1d-4f57-9b3c-6a2f9d1c5e42", Sequence: 1})
			if err != nil {
				t.Fatal(err)
			}
			z, err := snapshot.Compress(raw)
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) < contract.MaxDecompressed*9/10 && name != "many" {
				t.Errorf("only %d MiB", len(raw)>>20)
			}
			s, v := contract.Check(z, time.Now())
			if v != nil {
				t.Fatalf("refused: %v", v)
			}
			t.Logf("%d objects, %.1f MiB, %.1f MiB compressed", len(s.GetResources()), float64(len(raw))/(1<<20), float64(len(z))/(1<<20))
		})
	}
}

// check the large-enterprise reference passes the contract, and holds what it says it holds
func TestLargeEnterprisePasses(t *testing.T) {
	s := enterpriseSnapshot(1)
	raw, err := snapshot.Seal(s, snapshot.Chain{Fingerprint: "0e6f0b9a-6c1d-4f57-9b3c-6a2f9d1c5e42", Sequence: 1})
	if err != nil {
		t.Fatal(err)
	}
	z, err := snapshot.Compress(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, v := contract.Check(z, time.Now()); v != nil {
		t.Fatalf("refused: %v", v)
	}
	pods := 0
	for i := range apps {
		pods += replicasOf(i)
	}
	if pods != 2500 || len(s.Resources) < 10000 {
		t.Errorf("%d Pods, %d objects", pods, len(s.Resources))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
