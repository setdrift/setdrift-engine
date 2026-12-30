// tests snapshot scan on the largest objects a real cluster holds and on hostile files, each under a hard memory ceiling

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/racebuild"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// ceilingChild names the test a child process runs under its ceiling
const ceilingChild = "SETDRIFT_TEST_UNDER_CEILING"

// held is the memory the process holds now, what Go has from the system and hasnt given back
func held() uint64 {
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64() - s[1].Value.Uint64()
}

// underCeiling runs body in a process of its own that ends the moment it holds more than ceiling MiB
// so a bound that stops holding fails in seconds, and never takes the machine's memory with it
// with the race detector each is skipped, invoking skipUnderRace, its defined below
func underCeiling(t *testing.T, ceiling uint64, body func(t *testing.T)) {
	t.Helper()
	skipUnderRace(t)
	if os.Getenv(ceilingChild) != t.Name() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), ceilingChild+"="+t.Name())
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("under %d MiB: %v\n%s", ceiling, err, out)
		}
		for line := range strings.Lines(string(out)) {
			if strings.HasPrefix(line, "peak ") {
				t.Log(strings.TrimSpace(line))
			}
		}
		return
	}
	var peak atomic.Uint64
	look := func() {
		n := held()
		if n > peak.Load() {
			peak.Store(n)
		}
		if n > ceiling<<20 {
			fmt.Printf("held %d MiB, over the ceiling of %d MiB\n", n>>20, ceiling)
			os.Exit(3)
		}
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
				look()
			}
		}
	}()
	body(t)
	look()
	close(done)
	runtime.Gosched()
	fmt.Printf("peak %d MiB of %d\n", peak.Load()>>20, ceiling)
}

// skipUnderRace skips a test that reads megabytes, or many files, through scan when the race detector is on
// scan runs in one goroutine, so the race detector finds nothing there, and its slowdown of 10 to 30 times would take the package past its timeout, make test runs each one
func skipUnderRace(t *testing.T) {
	t.Helper()
	if racebuild.On {
		t.Skip("reads megabytes in one goroutine, run without the race detector, as make test does")
	}
}

// maxObject is the largest object a real cluster holds, etcd's default request limit of 1.5 MiB, which GKE gives as its single resource size
// https://etcd.io/docs/v3.5/dev-guide/limit/ and https://docs.cloud.google.com/kubernetes-engine/quotas
const maxObject = 3 << 19

// etcdQuotas are the most a whole cluster holds, in bytes, each cloud's documented etcd storage limit
// GKE 6 GB, https://docs.cloud.google.com/kubernetes-engine/quotas
// AKS 8 GB, https://learn.microsoft.com/azure/aks/best-practices-performance-scale-large
// EKS 8 GB in standard mode and up to 24 GB provisioned, https://docs.aws.amazon.com/eks/latest/userguide/eks-provisioned-control-plane.html
var etcdQuotas = map[string]int64{"gke": 6 << 30, "aks": 8 << 30, "eks": 8 << 30, "eks-provisioned": 24 << 30}

// check that an object of the largest size a cluster holds is parsed whole, its value listed by its path
func TestSnapshotScanLargestRealObject(t *testing.T) {
	underCeiling(t, 256, func(t *testing.T) {
		tail := `","password":"Hunter2Hunter2"}}`
		head := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"pad":"`
		object := head + strings.Repeat("a", maxObject-len(head)-len(tail)) + tail
		zst, err := snapshot.Compress(protoSnapshot(t, &snapshotv1alpha1.Resource{ManifestJson: object}))
		if err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string][]byte{"cm.json": []byte(object), "s.pb.zst": zst} {
			stdout, stderr, err := scanBytes(t, name, body)
			wantExit1(t, name, err)
			if !strings.Contains(stdout, "data.password") || strings.Contains(stderr, "not read whole") {
				t.Errorf("%s: stdout = %q, stderr = %.300s", name, stdout, stderr)
			}
		}
	})
}

// check that a file over what scan reads is refused by name, unread, and that a whole cluster's etcd is over it
// the caps are lowered so no file here is large, scan's own cap is far below each quota, so a cluster that fills its quota isnt scanned whole and is told so
func TestSnapshotScanEtcdQuotaRefused(t *testing.T) {
	underCeiling(t, 128, func(t *testing.T) {
		for cloud, size := range etcdQuotas {
			if size <= snapshotCap {
				t.Errorf("%s: its quota is under the cap, so it needs a case of its own", cloud)
			}
		}
		lowerCap(t, &snapshotCap, 2<<20)
		lowerCap(t, &textCap, 1<<20)
		for _, file := range []string{"s.pb.zst", "s.pb", "dump.yaml", "dump.txt"} {
			dir := t.TempDir()
			sparse(t, filepath.Join(dir, file), snapshotCap+1)
			_, stderr, err := runCmd(t, "snapshot", "scan", "--strict", dir)
			if err == nil || !strings.Contains(stderr, file+" (over 2 MiB)") {
				t.Errorf("%s: err = %v, stderr = %.300s", file, err, stderr)
			}
		}
	})
}

// check that a .pb.zst that decompresses past the cap is refused by name without being held decompressed
// one is a frame header alone, saying it holds 1 TiB, the other holds twice a cap lowered to 1 MiB, neither is ever large
func TestSnapshotScanZstdOverRefused(t *testing.T) {
	underCeiling(t, 256, func(t *testing.T) {
		lowerCap(t, &snapshotCap, 1<<20)
		// the magic number, a single segment frame with an 8 byte content size, the size, then an empty last block
		header := []byte{0x28, 0xb5, 0x2f, 0xfd, 0xe0, 0, 0, 0, 0, 0, 1, 0, 0, 1, 0, 0}
		over, err := snapshot.Compress(make([]byte, 2<<20))
		if err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string][]byte{"header": header, "twice the cap": over} {
			_, stderr, err := scanBytes(t, "s.pb.zst", body)
			if err == nil || !strings.Contains(stderr+err.Error(), "over 1 MiB once decompressed") || strings.Contains(stderr, "no value looks like") {
				t.Errorf("%s: err = %v, stderr = %.300s", name, err, stderr)
			}
		}
	})
}

// check that hostile text, aliases of aliases, deep nesting, a value that inflates past what is read and comment marks by the thousand, is read or refused fast and never called clean
// each is small, just enough to cross its limit
func TestSnapshotScanHostileRefused(t *testing.T) {
	underCeiling(t, 256, func(t *testing.T) {
		var alias strings.Builder
		alias.WriteString("a: &a [x, x, x, x, x, x, x, x, x]\n")
		for c := 'b'; c <= 'd'; c++ {
			p := string(c - 1)
			fmt.Fprintf(&alias, "%c: &%c [%s]\n", c, c, strings.TrimSuffix(strings.Repeat("*"+p+", ", 9), ", "))
		}
		gz, err := json.Marshal(gz64(strings.Repeat("\x00", 2<<20)))
		if err != nil {
			t.Fatal(err)
		}
		deep := strings.Repeat("[", 20_000) + strings.Repeat("]", 20_000)
		for name, body := range map[string]string{
			"alias.yaml": "kind: ConfigMap\ndata: {password: Hunter2Hunter2}\n---\n" + alias.String(),
			"deep.yaml":  "kind: ConfigMap\ndata: {password: Hunter2Hunter2}\nx: " + deep + "\n",
			"deep.json":  `{"password":"Hunter2Hunter2","x":` + deep + "}",
			"gzip.json":  `{"kind":"ConfigMap","data":{"password":"Hunter2Hunter2","blob":` + string(gz) + "}}",
			"marks.yaml": "a: \"x #y\" " + strings.Repeat("# ", 30_000) + "# password: Hunter2Hunter2\n",
		} {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{name: body})
			start := time.Now()
			stdout, stderr, err := runCmd(t, "snapshot", "scan", "--strict", dir)
			switch {
			case err == nil || strings.Contains(stderr, "no value looks like"):
				t.Errorf("%s: called clean, stderr = %.300s", name, stderr)
			case strings.Contains(stdout+stderr+err.Error(), "Hunter2"):
				t.Errorf("%s: a value was printed", name)
			case time.Since(start) > time.Minute:
				t.Errorf("%s: took %s", name, time.Since(start))
			}
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
