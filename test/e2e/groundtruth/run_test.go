// checks the parts of run.sh that decide where a run starts and what its cleanup deletes, with a fake hostname, without a cluster or a cloud

package groundtruth_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// runScript takes a hostname and the environment, runs run.sh with a fake hostname first on PATH, and gives back the output and the exit code
func runScript(t *testing.T, host string, env ...string) (string, int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the e2e scripts run on macOS and Linux")
	}
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("no /bin/bash")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "hostname"), []byte("#!/bin/bash\necho "+host+"\n"), 0o700); err != nil { //#nosec G306 -- a fake the test runs
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", "run.sh")
	cmd.Env = append(os.Environ(), append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "XDG_CACHE_HOME=" + filepath.Join(dir, "cache"), "E2E_NOT_STUDIO="}, env...)...)
	out, err := cmd.CombinedOutput()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cache")); err == nil {
		t.Errorf("run.sh made its folder before it refused:\n%s", out)
	}
	return string(out), code
}

// check a real run starts only on the Studio, where the locks the backstop reads are, and E2E_NOT_STUDIO=1 starts one elsewhere with a warning
func TestRunStartsOnlyOnTheStudio(t *testing.T) {
	out, code := runScript(t, "laptop")
	if code != 1 || !strings.Contains(out, "REFUSED: a ground-truth run starts only on the Studio, this is laptop") {
		t.Errorf("a run on another host wasnt refused, exit %d:\n%s", code, out)
	}
	// the next check, an unswept cluster, stops it right after, so the override is seen without a build
	out, code = runScript(t, "laptop", "E2E_NOT_STUDIO=1", "GT_KUBECONFIG_AZURE_AKS_STANDARD=/nonexistent")
	if code != 2 || !strings.Contains(out, "WARNING: a ground-truth run on laptop, not the Studio") {
		t.Errorf("E2E_NOT_STUDIO=1 didnt let the run past the Studio check with a warning, exit %d:\n%s", code, out)
	}
}

// check a run refuses the aks-standard cluster, which has no sweep yet, a per-run Automatic cluster named without its kubeconfig or the other way,
// and one whose name isnt a per-run cluster's, before it makes anything
func TestRunRefusesUnsweptClusters(t *testing.T) {
	for _, v := range []string{"GT_KUBECONFIG_AZURE_AKS_STANDARD", "GT_NAME_AZURE_AKS_STANDARD"} {
		out, code := runScript(t, "studio", v+"=/nonexistent")
		if code != 2 || !strings.Contains(out, "REFUSED: "+v+" is set, but aks-standard has no sweep yet") {
			t.Errorf("%s wasnt refused, exit %d:\n%s", v, code, out)
		}
	}
	for _, c := range []struct {
		env  []string
		want string
	}{
		{[]string{"GT_KUBECONFIG_AZURE_AKS_AUTOMATIC=/nonexistent"}, "set GT_KUBECONFIG_AZURE_AKS_AUTOMATIC and GT_NAME_AZURE_AKS_AUTOMATIC together"},
		{[]string{"GT_NAME_GCP_AUTOPILOT=sd-gcp-auto-12310130000a1b-gke"}, "set GT_KUBECONFIG_GCP_AUTOPILOT and GT_NAME_GCP_AUTOPILOT together"},
		{[]string{"GT_KUBECONFIG_AZURE_AKS_AUTOMATIC=/k", "GT_NAME_AZURE_AKS_AUTOMATIC=setdrift-fixture"}, "GT_NAME_AZURE_AKS_AUTOMATIC is setdrift-fixture, not a per-run cluster of aks.sh"},
		{[]string{"GT_KUBECONFIG_GCP_AUTOPILOT=/k", "GT_NAME_GCP_AUTOPILOT=sd-gcp-fixture-gke"}, "GT_NAME_GCP_AUTOPILOT is sd-gcp-fixture-gke, not a per-run cluster"},
	} {
		out, code := runScript(t, "studio", c.env...)
		if code != 2 || !strings.Contains(out, "REFUSED: "+c.want) {
			t.Errorf("%v wasnt refused with %q, exit %d:\n%s", c.env, c.want, code, out)
		}
	}
}

// check the cleanup deletes the run's namespaces only once the run held every lock, so a run that stopped at another run's lock
// never deletes the namespaces of a run whose id it shares
func TestCleanupWaitsForTheLocks(t *testing.T) {
	run, err := filepath.Abs("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	body := `eval "$(sed -n '/^cleanup() {/,/^}/p' ` + run + `)"
gt_lanes_stop() { :; }
gt_cap_unserve() { :; }
gt_capture_run() { :; }
e2e_cleanup_begins() { :; }
gt_cleanup_cluster() { echo "CLEANED $1"; }
used=("azure|kc-fixture") applied=0 gt_locks=()
locked=0
(cleanup) 2>&1
locked=1
(cleanup) 2>&1
echo END`
	out, _, _ := runLib(t, body)
	if strings.Count(out, "CLEANED kc-fixture") != 1 || !strings.Contains(out, "END") {
		t.Errorf("want the namespaces deleted once, only after every lock was held:\n%s", out)
	}
}

// check the cleanup sweeps no cloud whose cluster's namespaces didnt all go, their Services and claims may still own what the cloud made,
// and sweeps the others
func TestCleanupSkipsTheSweepWhileNamespacesStay(t *testing.T) {
	run, err := filepath.Abs("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	body := `eval "$(sed -n '/^cleanup() {/,/^}/p' ` + run + `)"
gt_lanes_stop() { :; }
gt_cap_unserve() { :; }
gt_capture_run() { :; }
e2e_cleanup_begins() { :; }
gt_cleanup_cluster() { [[ $1 != kc-azure ]]; }
gt_sweep() { echo "SWEPT $1"; }
gt_findings_check() { :; }
gt_kubeconfig() { :; }
used=("azure|kc-azure" "aws|kc-aws") applied=1 gt_locks=() locked=1 clouds="azure aws"
(cleanup) 2>&1
echo "EXIT $?"`
	out, _, _ := runLib(t, body)
	if strings.Contains(out, "SWEPT azure") || !strings.Contains(out, "SKIPPED: the sweep of azure") || !strings.Contains(out, "SWEPT aws") || !strings.Contains(out, "EXIT 1") {
		t.Errorf("want azure, whose namespaces stayed, left unswept and the run failed, and aws swept:\n%s", out)
	}
}

// check that a run answers its decision whether translate stops for it or finishes on its default,
// and fails when translate never asks it, with a fake setdrift and the real gt
func TestTranslateAnswersDefaultedDecisions(t *testing.T) {
	run, err := filepath.Abs("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	ask := `printf -- '- feature: ingress-exposure/ns/shop\n  options: [internal, external]\n%b' "$def" >"$d/translate-decisions.yaml"`
	for _, c := range []struct {
		name, fake, want string
		ok               bool
		answers          string
	}{
		// finishes on its default, so the case's choice is written and translate runs again
		{"default", `def='  default: internal\n'; grep -q choose "$d/translate-decisions.yaml" 2>/dev/null || ` + ask + `; exit 0`, "choose: external", true, ""},
		// stops for a choice it has no default for
		{"stop", `def=; grep -q choose "$d/translate-decisions.yaml" 2>/dev/null && exit 0; ` + ask + `; exit 1`, "choose: external", true, ""},
		// finishes asking nothing
		{"none", `exit 0`, "translate finished without asking ingress-exposure/ns/shop", false, ""},
		// the choice brings the next decision, which finishes on its default, and the case's answer for it is made too
		{"next", `f=$d/translate-decisions.yaml; grep -q 'choose: external' "$f" 2>/dev/null || { def=; ` + ask + `; exit 1; }
grep -q https-only "$f" || printf -- '- feature: https-only/Ingress/ns/shop\n  options: [leave-out, allow-plain]\n  default: leave-out\n' >>"$f"; exit 0`, "choose: allow-plain", true, `,"answers":{"https-only/Ingress/ns/shop":"allow-plain"}`},
	} {
		body := `eval "$(sed -n '/^gt_profile() {/,/^}/p;/^gt_translate() {/,/^}/p' ` + run + `)"
dir=$gt_work/case
mkdir -p "$dir/export/clusters/c/translations/t"
setdrift=$gt_work/setdrift
cat >"$setdrift" <<'FAKE'
#!/bin/bash
d=$2/clusters/c/translations/t
echo TRANSLATE >>"$d/../../../../../calls"
` + c.fake + `
FAKE
chmod +x "$setdrift"
gt_translate "$dir" '{"case":"ingress/x","target":"eks","feature":"ingress-exposure/ns/shop","choice":"external"` + c.answers + `}' '[]' && echo RESULT-OK || echo RESULT-FAILED
cat "$dir"/runs/*/calls "$dir"/runs/*/export/clusters/c/translations/t/translate-decisions.yaml 2>/dev/null`
		out, _, _ := runLib(t, body)
		if !strings.Contains(out, c.want) || strings.Contains(out, "RESULT-OK") != c.ok {
			t.Errorf("%s: want %q and ok %v:\n%s", c.name, c.want, c.ok, out)
		}
		if want := map[string]int{"default": 2, "stop": 2, "next": 3}[c.name]; c.ok && strings.Count(out, "TRANSLATE") != want {
			t.Errorf("%s: want translate run again once the choice is made:\n%s", c.name, out)
		}
	}
}

// check a case that reads the cluster's profile exports the whole cluster, so kube-system's components are in it, and every other case only its namespace
// the export of run.sh takes its scope from gt_export_scope, never the case's namespace alone, which left pr/eks-lbc-component without the controller
func TestExportScope(t *testing.T) {
	run, err := filepath.Abs("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(run) //#nosec G304 -- the script under test
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`"\$setdrift" export [^\n]*-n "\$ns"`).Match(src) || !strings.Contains(string(src), `"$setdrift" export --kubeconfig "$kc" $scope -o`) {
		t.Error("run.sh's source export doesnt take its scope from gt_export_scope")
	}
	for _, c := range []struct{ item, want string }{
		{`{"case":"pr/eks-lbc-component","probe":"components","namespace":"gt-1-a","exportFile":"cluster_profile/profile.json"}`, "WHOLE"},
		{`{"case":"pr/gke-fixture-platform","probe":"platform","namespace":"gt-1-b","exportFile":"cluster_profile/README.md"}`, "WHOLE"},
		{`{"case":"lb/x","probe":"components","namespace":"gt-1-c"}`, "WHOLE"},
		{`{"case":"lb/x","probe":"lb","namespace":"gt-1-d","exportFile":"cluster_profile/profile.json"}`, "WHOLE"},
		{`{"case":"lb/x","probe":"lb","namespace":"gt-1-e"}`, "-n gt-1-e"},
		{`{"case":"storage/pr/x","probe":"pvc","namespace":"gt-1-f","exportFile":"x/cluster_profile/a"}`, "-n gt-1-f"},
		// an item whose namespace isnt one, or that isnt json, fails rather than export the whole cluster
		{`{"case":"lb/x","probe":"lb","namespace":"a b"}`, "FAILED"},
		{`{"case":"lb/x","probe":"lb"}`, "FAILED"},
		{`not json`, "FAILED"},
	} {
		body := `eval "$(sed -n '/^gt_export_scope() {/,/^}/p' ` + run + `)"
declare -F gt_export_scope >/dev/null || { echo NO-FUNCTION; exit 0; }
if s=$(gt_export_scope '` + c.item + `' 2>/dev/null); then echo "${s:-WHOLE}"; else echo FAILED; fi`
		out, _, _ := runLib(t, body)
		if got := strings.TrimSpace(out); got != c.want {
			t.Errorf("%s: want %q, got %q", c.item, c.want, got)
		}
	}
}

// check a run's default id has 4 random hex digits after the minute, so two runs in one minute rarely share one
func TestRunIDHasTwoRandomBytes(t *testing.T) {
	out, _, _ := runLib(t, `gt_new_run`)
	if !regexp.MustCompile(`^[0-9]{8}[0-9a-f]{4}$`).MatchString(strings.TrimSpace(out)) {
		t.Errorf("run id %q, want the minute and 4 hex digits", out)
	}
	src, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "gt_run=$(gt_new_run)") {
		t.Error("run.sh doesnt take its default id from gt_new_run")
	}
}

// check a run id of digits only, which gt_new_run gives about one run in seven, still makes a namespace label YAML reads as a string
func TestNamespaceLabelOfDigitsOnlyRun(t *testing.T) {
	out, code, _ := runLib(t, `gt_run=123010011855; kubectl() { cat >&2; }; gt_ns_make kc sd-gt-123010011855-lb-x`)
	if code != 0 || !strings.Contains(out, `setdrift.io/e2e-run: "123010011855"`) || !strings.Contains(out, `name: "sd-gt-123010011855-lb-x"`) {
		t.Errorf("the namespace of a digits-only run isnt quoted, exit %d:\n%s", code, out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
