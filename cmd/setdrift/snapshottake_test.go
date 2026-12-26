// tests that setdrift snapshot take writes the snapshot export would, and nothing else, and that diff reads it against the cluster later

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// readSnap takes a snapshot file and gives back the snapshot in it, its random id cleared so two captures of the same thing compare equal
func readSnap(t *testing.T, path string) *snapshotv1alpha1.Snapshot {
	t.Helper()
	b, err := os.ReadFile(path) // #nosec G304 -- a file the test's own command wrote
	if err != nil {
		t.Fatal(err)
	}
	s, err := snapshot.Parse(b)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	s.Id = ""
	return s
}

// check that the snapshot take writes is the one export writes for the same source, protobuf and json, apart from its random id
func TestSnapshotTakeMatchesExport(t *testing.T) {
	dir := t.TempDir()
	// invoking setClock so both are stamped with the same time, its defined in cmd_test.go
	setClock(t, time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
	ePB, eJS := filepath.Join(dir, "export.pb"), filepath.Join(dir, "export.json")
	tPB, tJS := filepath.Join(dir, "take.pb"), filepath.Join(dir, "take.json")
	if err := exportProd(t, "-o", filepath.Join(dir, "out"), "--snapshot", ePB, "--snapshot-json", eJS); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runCmd(t, "snapshot", "take", "--from-dir", corpusInput, "--cluster-name", "prod",
		"--snapshot", tPB, "--snapshot-json", tJS); err != nil {
		t.Fatalf("take: %v\n%s", err, stderr)
	}
	exp, took := readSnap(t, ePB), readSnap(t, tPB)
	if len(exp.GetResources()) == 0 {
		t.Fatal("the export's snapshot holds no resources")
	}
	// checking the protobuf snapshots match field for field
	if !proto.Equal(exp, took) {
		t.Error("snapshot take's .pb differs from export's")
	}
	// checking the json files match too, once each is read back with its id cleared
	if !proto.Equal(readSnap(t, eJS), readSnap(t, tJS)) {
		t.Error("snapshot take's .json differs from export's")
	}
}

// check that a taken snapshot diffs clean against the source it was taken from, and shows a change made since
func TestSnapshotTakeThenDiff(t *testing.T) {
	// invoking copyCorpus for a directory named prod, so both sides are the cluster prod, its defined in diff_test.go
	live := copyCorpus(t, "prod")
	pb := filepath.Join(t.TempDir(), "before.pb")
	if _, stderr, err := runCmd(t, "snapshot", "take", "--from-dir", live, "--cluster-name", "prod",
		"--snapshot", pb, "--snapshot-json", filepath.Join(filepath.Dir(pb), "before.json")); err != nil {
		t.Fatalf("take: %v\n%s", err, stderr)
	}
	// diff the snapshot with the same source read now, as before an upgrade
	out, err := runDiff(t, pb, live)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Comparing prod snapshot ") || !strings.Contains(out, "No differences.") {
		t.Errorf("snapshot against the same source:\n%s", out)
	}
	// a change after the snapshot, a ConfigMap added, shows up
	extra := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: after-upgrade, namespace: shop}\ndata: {x: \"1\"}\n"
	if err := os.WriteFile(filepath.Join(live, "after.yaml"), []byte(extra), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runDiff(t, pb, live)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "after-upgrade") {
		t.Errorf("the change since the snapshot is missing:\n%s", out)
	}
}

// check that by default take writes the .pb and .json to ./snapshots/, private, and no .gitignore or export
func TestSnapshotTakeDefaults(t *testing.T) {
	in, err := filepath.Abs(corpusInput)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	setClock(t, time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
	stdout, stderr, err := runCmd(t, "snapshot", "take", "--from-dir", in, "--cluster-name", "prod")
	if err != nil {
		t.Fatalf("take: %v\n%s", err, stderr)
	}
	want := []string{"2026-11-20T090000Z-prod.json", "2026-11-20T090000Z-prod.pb"}
	// invoking snapshotNames to list what was written, its defined in export_test.go
	if got := snapshotNames(t, filepath.Join(dir, "snapshots")); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("snapshots = %v, want %v", got, want)
	}
	// checking nothing else was written beside snapshots/
	if got := snapshotNames(t, dir); len(got) != 1 {
		t.Errorf("take wrote more than snapshots/: %v", got)
	}
	// checking the output names the files and how to compare them later
	pb := filepath.Join("snapshots", want[1])
	if !strings.Contains(stdout, pb) || !strings.Contains(stdout, "setdrift diff "+pb) {
		t.Errorf("output:\n%s", stdout)
	}
	// checking both files are 0600, as export's are
	if runtime.GOOS != "windows" {
		for _, f := range want {
			fi, err := os.Stat(filepath.Join(dir, "snapshots", f))
			if err != nil {
				t.Fatal(err)
			}
			if got := fi.Mode().Perm(); got != 0o600 {
				t.Errorf("%s: mode %o, want 600", f, got)
			}
		}
	}
}

// check that take's flags are checked before anything is read, as export's are
func TestSnapshotTakeFlags(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing.pb")
	if err := os.WriteFile(existing, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"an existing file", []string{"--snapshot", existing}, "the file exists; pass --force"},
		{"the same file twice", []string{"--snapshot", filepath.Join(dir, "x"), "--snapshot-json", filepath.Join(dir, "x")}, "both name"},
		{"a cluster flag with --from-dir", []string{"--context", "prod"}, "cannot be used with --from-dir"},
	} {
		_, _, err := runCmd(t, append([]string{"snapshot", "take", "--from-dir", corpusInput, "--cluster-name", "prod"}, c.args...)...)
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.wantErr)
		}
	}
	// checking --force replaces the existing file with a snapshot
	if _, stderr, err := runCmd(t, "snapshot", "take", "--from-dir", corpusInput, "--snapshot", existing, "--snapshot-json", filepath.Join(dir, "z.json"), "--force"); err != nil {
		t.Fatalf("--force: %v\n%s", err, stderr)
	}
	readSnap(t, existing)
}

// check that the hint names the same cluster read the same way, a context with context:, --kubeconfig and each -n carried, and every word shell-quoted
func TestDiffHint(t *testing.T) {
	for _, c := range []struct {
		name, fromDir, context, kubeconfig string
		namespaces                         []string
		want                               string
	}{
		{"a context", "", "prod", "", nil, "setdrift diff snapshots/a.pb context:prod"},
		{"--kubeconfig and -n", "", "prod", "/home/me/kube/prod.yaml", []string{"shop", "checkout"},
			"setdrift diff snapshots/a.pb context:prod --kubeconfig /home/me/kube/prod.yaml -n shop -n checkout"},
		{"an EKS ARN", "", "arn:aws:eks:us-east-1:111111111111:cluster/prod", "", nil,
			"setdrift diff snapshots/a.pb context:arn:aws:eks:us-east-1:111111111111:cluster/prod"},
		{"a directory with a space", "my manifests/prod", "", "", nil, "setdrift diff snapshots/a.pb 'my manifests/prod'"},
		{"a bare directory name", "manifests", "", "", nil, "setdrift diff snapshots/a.pb ./manifests"},
	} {
		if got := diffHint("snapshots/a.pb", c.fromDir, c.context, c.kubeconfig, c.namespaces); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
	// a snapshot file named with no slash gets ./ and quotes too
	if got := diffHint("my snap.pb", "", "prod", "", nil); got != "setdrift diff './my snap.pb' context:prod" {
		t.Errorf("a snapshot file with a space: %s", got)
	}
}

// check that take prints the hint quoted for a directory whose name has a space, and that diff reads that directory
func TestSnapshotTakeHintQuotesPath(t *testing.T) {
	in, err := filepath.Abs(corpusInput)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	// the corpus copied into a directory named with a space
	if err := os.CopyFS("my manifests", os.DirFS(in)); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runCmd(t, "snapshot", "take", "--from-dir", "my manifests", "--cluster-name", "my manifests")
	if err != nil {
		t.Fatalf("take: %v\n%s", err, stderr)
	}
	if !strings.Contains(stdout, " './my manifests'\n") {
		t.Errorf("the hint does not quote the directory:\n%s", stdout)
	}
	pbs, _ := filepath.Glob(filepath.Join("snapshots", "*.pb"))
	if len(pbs) != 1 {
		t.Fatalf("snapshots: %v", pbs)
	}
	// running the diff the hint names, the directory as ./my manifests
	out, err := runDiff(t, pbs[0], "./my manifests")
	if err != nil || !strings.Contains(out, "No differences.") {
		t.Errorf("diff as the hint says: %v\n%s", err, out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
