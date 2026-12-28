// tests that the bytes aliases add are counted across every read of a build, so files each under the budget cant add past it between them

package kbuild

import (
	"errors"
	"testing"

	"sigs.k8s.io/kustomize/kyaml/filesys"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// check that reads of a file whose aliases add 100 MiB pass until the total passes collect.MaxBuildAliasBytes, then the read is refused naming only the path
func TestReadFileAliasBytesBudget(t *testing.T) {
	fSys := filesys.MakeFsInMemory()
	path := "/from-dir/shop.yaml"
	if err := fSys.WriteFile(path, []byte("kind: Shop\n")); err != nil {
		t.Fatal(err)
	}
	rec := &recordingFS{FileSystem: fSys, read: map[string]bool{}, aliases: &aliasCount{added: map[string]collect.Added{path: {Bytes: 100 << 20}}}}
	reads := 0
	for ; reads < 10; reads++ {
		if _, err := rec.ReadFile(path); err != nil {
			var aerr *collect.AliasError
			if !errors.As(err, &aerr) || aerr.Path != path {
				t.Fatalf("got %v, want an alias refusal naming %s", err, path)
			}
			break
		}
	}
	if want := int(collect.MaxBuildAliasBytes / (100 << 20)); reads != want {
		t.Errorf("refused after %d reads, want %d", reads, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
