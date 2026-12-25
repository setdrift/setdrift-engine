// tests that export --from-dir infers the source cloud from what the manifests name, and that target-profile then needs no --platform

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// corpusSets holds the sample sets of the test corpus, test/corpus/testdata/sample/sets
var corpusSets = filepath.Join("..", "..", "test", "corpus", "testdata", "sample", "sets")

// check that each shop sample set exports into its cloud's platform set, and its target profile names that platform without --platform
func TestFromDirInfersCloud(t *testing.T) {
	// going over each sample set and the platform its manifests name
	for set, dir := range map[string]string{"shop-aws-small": "aws/eks", "shop-azure-small": "azure/aks", "shop-gcp-small": "gcp/gke"} {
		out := t.TempDir()
		// invoking runCmd to export the set, its defined in cmd_test.go
		if _, stderr, err := runCmd(t, "export", "--from-dir", filepath.Join(corpusSets, set), "-o", out); err != nil {
			t.Fatalf("%s: export: %v\n%s", set, err, stderr)
		}
		cluster := filepath.Join(out, "clusters", "local")
		// checking the export has the platform set of the cloud the manifests name
		if _, err := os.Stat(filepath.Join(cluster, "platform", filepath.FromSlash(dir))); err != nil {
			t.Errorf("%s: no platform/%s: %v", set, dir, err)
		}
		// invoking runTargetProfile without --platform, its defined in targetprofile_test.go
		prof, err := runTargetProfile(cluster)
		if want := "platform: " + filepath.Base(dir); err != nil || !strings.Contains(prof, want) {
			t.Errorf("%s: target-profile = %v, want %q in\n%s", set, err, want, prof)
		}
	}
}

// check that a directory naming two clouds infers neither, writes no platform set, and the snapshot says why
func TestFromDirMixedCloudsInfersNone(t *testing.T) {
	in := t.TempDir()
	// copying the AWS and Google Cloud sets into one directory, with the Google Cloud one in its own namespace so the ids dont collide
	for set, ns := range map[string]string{"shop-aws-small": "shop", "shop-gcp-small": "shop-gcp"} {
		b, err := os.ReadFile(filepath.Join(corpusSets, set, "manifests.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		s := strings.ReplaceAll(string(b), "namespace: shop\n", "namespace: "+ns+"\n")
		s = strings.Replace(s, "  name: shop\n", "  name: "+ns+"\n", 1)
		if err := os.WriteFile(filepath.Join(in, set+".yaml"), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := t.TempDir()
	// invoking runCmd to export the mixed directory, its defined in cmd_test.go
	if _, stderr, err := runCmd(t, "export", "--from-dir", in, "-o", out); err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	// checking no platform set was written
	if _, err := os.Stat(filepath.Join(out, "clusters", "local", "platform")); err == nil {
		t.Error("a platform set was written for a directory naming two clouds")
	}
	snaps, _ := filepath.Glob(filepath.Join(out, "snapshots", "*.json"))
	// checking the snapshot says the manifests named two clouds
	if len(snaps) != 1 {
		t.Fatalf("snapshots = %v", snaps)
	}
	b, err := os.ReadFile(snaps[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "the manifests name more than one cloud (AWS, Google Cloud)") {
		t.Error("the snapshot doesn't say the manifests named two clouds")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
