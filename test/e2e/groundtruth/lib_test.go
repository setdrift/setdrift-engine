// checks the parts of lib/kube.sh and lib/sweep.sh that decide what a run deletes, with fake kubectl and gcloud, without a cluster or a cloud

package groundtruth_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeKubectl answers a namespace list with a namespace of the run and one outside it, fails every call when KUBECTL_FAIL is set,
// and logs each call, so a test can see what was deleted
const fakeKubectl = `#!/bin/bash
echo "kubectl $*" >>"$FAKE_LOG"
[[ -n ${KUBECTL_FAIL:-} ]] && { echo "Unable to connect to the server" >&2; exit 1; }
case "$*" in
  *"get ns -l"*) echo "sd-gt-abcd1234-lb-x default" ;;
  *"get services,ingresses"*) echo '{"items":[{"kind":"Service","metadata":{"uid":"5f6e7d8c-1111-4111-8111-00000000000b"},"spec":{"type":"LoadBalancer"}},{"kind":"Ingress","metadata":{"annotations":{"ingress.kubernetes.io/url-map":"k8s2-um-shop"}}}]}' ;;
  *"get configmap"*) echo "configmap/shop" ;;
esac
exit 0
`

// fakeGcloud fails every call, like a list the account cant read
const fakeGcloud = `#!/bin/bash
echo "gcloud $*" >>"$FAKE_LOG"
echo "ERROR: (gcloud.compute.url-maps.list) PERMISSION_DENIED" >&2
exit 1
`

// runLib takes a bash body and the environment, sources e2e-lib.sh and the suite's lib files with fakes first on PATH, and gives back the output, the exit code and the fakes' log
func runLib(t *testing.T, body string, env ...string) (string, int, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the e2e scripts run on macOS and Linux")
	}
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("no /bin/bash")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{"kubectl": fakeKubectl, "gcloud": fakeGcloud} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(src), 0o700); err != nil { //#nosec G306 -- a fake the test runs
			t.Fatal(err)
		}
	}
	gtBin := filepath.Join(dir, "gt")
	if out, err := exec.Command("go", "build", "-o", gtBin, "./compare/cmd/gt").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	abs := func(p string) string {
		a, err := filepath.Abs(p)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o750); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "fake.log")
	src := "set -uo pipefail\nsource " + abs("../e2e-lib.sh") + "\n"
	for _, f := range []string{"kube.sh", "probe-aws.sh", "probe-azure.sh", "probe-gcp.sh", "sweep.sh"} {
		src += "source " + abs("lib/"+f) + "\n"
	}
	src += "gt=" + gtBin + " gt_run=abcd1234 gt_work=" + work + "\n" + body + "\n"
	script := filepath.Join(dir, "t.sh")
	if err := os.WriteFile(script, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", script)
	cmd.Env = append(os.Environ(), append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "FAKE_LOG=" + log, "E2E_RETRY_SECONDS=1", "E2E_RETRY_FIRST_PAUSE=0"}, env...)...)
	out, err := cmd.CombinedOutput()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log) //#nosec G304 -- the test's own log
	return string(out), code, string(b)
}

// check that a namespace list that cant be read fails the cleanup loudly, never reads as clean
func TestCleanupFailsOnAFailedRead(t *testing.T) {
	out, _, _ := runLib(t, `gt_cleanup_cluster kc "$gt_work/record" && echo CLEAN || echo FAILED-RC`, "KUBECTL_FAIL=1")
	if !strings.Contains(out, "FAILED-RC") || !strings.Contains(out, "couldnt list the namespaces") {
		t.Errorf("a failed read passed as clean:\n%s", out)
	}
}

// check that the cleanup deletes only the run's namespace, refuses a labeled one outside it, and records what the sweep needs first
func TestCleanupDeletesOnlyTheRun(t *testing.T) {
	out, _, log := runLib(t, `gt_cleanup_cluster kc "$gt_work/record" && echo CLEAN || echo FAILED-RC; cat "$gt_work/record"`)
	if !strings.Contains(out, "FAILED-RC") || !strings.Contains(out, "REFUSED: default") {
		t.Errorf("a labeled namespace outside the run wasnt refused:\n%s", out)
	}
	if !strings.Contains(log, "delete ns sd-gt-abcd1234-lb-x") || strings.Contains(log, "delete ns default") {
		t.Errorf("deleted the wrong namespaces:\n%s", log)
	}
	if !strings.Contains(out, "uid 5f6e7d8c-1111-4111-8111-00000000000b") || !strings.Contains(out, "name k8s2-um-shop") {
		t.Errorf("the record misses the Service's uid or the Ingress's url map:\n%s", out)
	}
	out, _, _ = runLib(t, `gt_ns_delete kc kube-system && echo DELETED || echo REFUSED-RC`)
	if !strings.Contains(out, "REFUSED-RC") {
		t.Errorf("kube-system was deleted:\n%s", out)
	}
}

// check that a listing the sweep cant read fails it, and a kind it doesnt know or an Azure leftover is refused, never deleted blind
func TestSweepRefuses(t *testing.T) {
	out, _, _ := runLib(t, `gt_sweep_list gcp && echo LISTED || echo FAILED-RC`, "FIXTURE_GCP_PROJECT=sd-gt-test-0001")
	if !strings.Contains(out, "FAILED-RC") {
		t.Errorf("a gcp listing that failed read as nothing left:\n%s", out)
	}
	out, _, _ = runLib(t, `gt_sweep_delete aws other arn:aws:iam::0:role/x && echo DELETED || echo REFUSED-RC`)
	if !strings.Contains(out, "REFUSED-RC") {
		t.Errorf("an unknown kind was deleted:\n%s", out)
	}
	out, _, _ = runLib(t, `gt_sweep_delete azure address /subscriptions/s/resourceGroups/MC_x/providers/Microsoft.Network/publicIPAddresses/ip && echo DELETED || echo STOPPED-RC`)
	if !strings.Contains(out, "STOPPED-RC") || !strings.Contains(out, "the owner deletes it") {
		t.Errorf("an Azure leftover didnt stop for the owner:\n%s", out)
	}
}

// check that a case building more load balancers on a cloud than its cap fails at once instead of waiting forever
func TestSlotsCap(t *testing.T) {
	out, _, _ := runLib(t, `gt_slots_take lb/x gcp gcp && echo TOOK || echo FAILED-RC; gt_slots_take lb/y gcp && echo TOOK-ONE; gt_slots_give lb/y; ls "$gt_work/slots/gcp" | wc -l`, "GT_MAX_LB_GCP=1")
	if !strings.Contains(out, "FAILED-RC") || !strings.Contains(out, "TOOK-ONE") || !strings.HasSuffix(strings.TrimSpace(out), "0") {
		t.Errorf("slots:\n%s", out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
