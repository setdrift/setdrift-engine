// holds GCP's work under the trial's cap of 8 running vCPUs, the count of what runs and the turns cases take, with a fake gcloud

package groundtruth_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// vcpuRun takes a fake gcloud's instance list and a bash body, sources the libs with the fake first on PATH and gives back the output and whether it succeeded
func vcpuRun(t *testing.T, instances, body string) (string, bool) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the e2e scripts run on macOS and Linux")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vms.json"), []byte(instances), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte("#!/bin/bash\ncat \""+dir+"/vms.json\"\n"), 0o700); err != nil { //#nosec G306 -- a fake the test runs
		t.Fatal(err)
	}
	src := "set -uo pipefail\nsource ../e2e-lib.sh\nsource lib/kube.sh\nsource lib/probe-gcp.sh\ngt_work=" + dir + "\n" + body
	cmd := exec.Command("bash", "-c", src)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE_GCP_PROJECT=shop")
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// check the running vCPUs over each form of machine type, stopped VMs left out, Autopilot's counted, and one it cant size failing
func TestGCPRunningVCPUs(t *testing.T) {
	vm := func(name, status, machine string) string {
		return fmt.Sprintf(`{"name":%q,"status":%q,"machineType":"https://www.googleapis.com/compute/v1/projects/shop/zones/z/machineTypes/%s"}`, name, status, machine)
	}
	for _, c := range []struct {
		vms, want string
	}{
		{"", "0"},
		{vm("a", "RUNNING", "e2-standard-2") + "," + vm("b", "RUNNING", "e2-standard-2") + "," + vm("c", "STAGING", "e2-standard-2"), "6"},
		{vm("a", "TERMINATED", "e2-standard-8"), "0"},
		{vm("gk3-shop-pool-1", "RUNNING", "e2-standard-4"), "4"},
		{vm("gk3-shop-pool-2", "RUNNING", "ek-standard-8"), "8"},
		{vm("a", "RUNNING", "e2-medium"), "2"},
		{vm("a", "RUNNING", "e2-micro"), "2"},
		{vm("a", "RUNNING", "g1-small"), "1"},
		{vm("a", "RUNNING", "n4-highmem-4"), "4"},
		{vm("a", "RUNNING", "c3-standard-4-lssd"), "4"},
		{vm("a", "RUNNING", "custom-6-8192"), "6"},
		{vm("a", "RUNNING", "n2-custom-4-8192-ext"), "4"},
		{vm("a", "RUNNING", "e2-custom-medium-4096"), "2"},
		{vm("a", "RUNNING", "a3-highgpu-8g"), ""},
		{`{"name":"a","status":"RUNNING"}`, ""},
	} {
		out, ok := vcpuRun(t, "["+c.vms+"]", "gt_gcp_vcpus")
		if c.want == "" {
			if ok || !strings.Contains(out, "couldnt read the vCPUs") {
				t.Errorf("%s: want a failure that says so, got %v %s", c.vms, ok, out)
			}
		} else if !ok || strings.TrimSpace(out) != c.want {
			t.Errorf("%s: %v %q, want %s", c.vms, ok, out, c.want)
		}
	}
	if out, ok := vcpuRun(t, "", "gt_gcp_vcpus"); ok {
		t.Errorf("no answer counted as %s", out)
	}
	// an answer that is JSON but not a list is unknown, never no VMs and every vCPU free, and the same for the proxy-only subnets
	for _, answer := range []string{`{}`, `{"items":[]}`, `"none"`} {
		if out, ok := vcpuRun(t, answer, "gt_gcp_vcpus"); ok {
			t.Errorf("the answer %s counted as %s vCPUs", answer, out)
		}
		if out, ok := vcpuRun(t, answer, "gt_gcp_caps"); ok {
			t.Errorf("the answer %s read as the capabilities %s", answer, out)
		}
	}
}

// check that cases over the free vCPUs take turns, ones that fit run together, and one that cant fit alone fails at once,
// through run.sh's gt_case and its end
func TestGCPWorkTakesTurns(t *testing.T) {
	for _, c := range []struct {
		free, vcpus, most int
		ok                bool
		autopilot         bool
	}{
		// Autopilot work holds every free vCPU, so it runs alone though 4 are free
		{4, 2, 1, true, true},
		{2, 2, 1, true, false},
		{3, 2, 1, true, false},
		{4, 2, 2, true, false},
		{2, 0, 3, true, false},
		{0, 2, 0, false, false},
		{1, 2, 0, false, false},
	} {
		body := `eval "$(sed -n '/^gt_case() {/,/^}/p;/^gt_case_end() {/,/^}/p' run.sh)"
sleep() { /bin/sleep 0.2; }
gt=true GT_SLOT_WAIT=30 gcp_free=` + fmt.Sprint(c.free) + `
# each case waits, 10 seconds at most, until as many have started as may run at once, then holds its turn a second,
# so cases that may run together overlap however slow a loaded machine starts them, and one let in too many still shows
gt_case_body() {
  local n=0
  echo "start $(jq -r .case <<<"$1")" >>"$gt_work/order"
  until (($(grep -c '^start' "$gt_work/order") >= ` + fmt.Sprint(c.most) + `)) || ((++n > 100)); do /bin/sleep 0.1; done
  /bin/sleep 1
  echo end >>"$gt_work/order"
}
pids=()
for n in a b d; do
  gt_case "{\"case\":\"lb/$n\",\"cloud\":\"aws\",\"gcpExtraVCPUs\":` + fmt.Sprint(c.vcpus) + `,\"gcpAutopilot\":` + fmt.Sprint(c.autopilot) + `}" & pids+=($!)
done
fail=0
for p in "${pids[@]}"; do wait "$p" || fail=1; done
cat "$gt_work/order" 2>/dev/null
ls "$gt_work/vcpu" 2>/dev/null | sed 's/^/LEFT /'
exit $fail`
		out, ok := vcpuRun(t, "[]", body)
		most, now := 0, 0
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "start ") {
				now++
				most = max(most, now)
			} else if l == "end" {
				now--
			}
		}
		if ok != c.ok || most != c.most || strings.Contains(out, "LEFT") {
			t.Errorf("%d free, %d a case: ok %v with %d at once, want %v with %d\n%s", c.free, c.vcpus, ok, most, c.ok, c.most, out)
		}
		if !c.ok && !strings.Contains(out, "only "+fmt.Sprint(c.free)+" are free") {
			t.Errorf("%d free: the failure doesnt say why:\n%s", c.free, out)
		}
	}
}

// check that a count that fails, or that isnt a number, fails the take at once and never leaves the lock behind, for the vCPUs and the slots alike,
// and that a give while another case takes never breaks the count
func TestTakesGiveTheLockBack(t *testing.T) {
	for _, bad := range []string{`gt_count() { return 1; }`, `gt_count() { echo 'x+'; }`} {
		for _, take := range []string{`gt_vcpu_take lb/a 2 4`, `gt_slots_take lb/a gcp`} {
			out, _ := vcpuRun(t, "[]", bad+"\nGT_SLOT_WAIT=30\n"+take+` && echo TOOK || echo FAILED-RC
ls -a "$gt_work/vcpu" "$gt_work/slots" 2>/dev/null | grep -x .lock && echo LOCK-LEFT
true`)
			if !strings.Contains(out, "FAILED-RC") || strings.Contains(out, "LOCK-LEFT") || strings.Contains(out, "waited") {
				t.Errorf("%s with %s: want a failure at once with the lock given back:\n%s", take, bad, out)
			}
		}
	}
	out, ok := vcpuRun(t, "[]", `GT_SLOT_WAIT=30
sleep() { /bin/sleep 0.05; }
for i in 1 2 3 4 5 6 7 8; do
  (gt_vcpu_take lb/a$i 1 2 || echo FAILED-$i; /bin/sleep 0.1; gt_vcpu_give lb/a$i) &
done
wait
ls "$gt_work/vcpu" | sed 's/^/LEFT /'
ls -a "$gt_work/vcpu" | grep -x .lock && echo LOCK-LEFT
true`)
	if !ok || strings.Contains(out, "FAILED") || strings.Contains(out, "LEFT") {
		t.Errorf("takes and gives at once broke the count or left a lock:\n%s", out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
