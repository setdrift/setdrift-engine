// checks the parts of lib/kube.sh and lib/sweep.sh that decide what a run deletes, with fake kubectl and gcloud, without a cluster or a cloud

package groundtruth_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeKubectl answers a namespace list with a namespace of the run and one outside it, fails every call when KUBECTL_FAIL is set,
// and logs each call, so a test can see what was deleted, a failure says KUBECTL_SAY too, as kubectl can echo an object's values
const fakeKubectl = `#!/bin/bash
echo "kubectl $*" >>"$FAKE_LOG"
[[ -n ${KUBECTL_FAIL:-} ]] && { echo "Unable to connect to the server ${KUBECTL_SAY:-}" >&2; exit 1; }
case "$*" in
  *"delete ns"*) [[ -n ${DELETE_FAIL:-} ]] && { echo "Error from server ${KUBECTL_SAY:-}" >&2; exit 1; } ;;
  *"get ns -l"*"-o name"*) [[ -n ${NS_LEFT:-} ]] && echo "namespace/sd-gt-abcd1234-lb-x" ;;
  *"get ns -l"*) if [[ -n ${NS_ONLY_RUN:-} ]]; then echo "sd-gt-abcd1234-lb-x"; else echo "sd-gt-abcd1234-lb-x default"; fi ;;
  *"--ignore-not-found -o name"*) [[ -n ${NS_LEFT:-} ]] && echo "namespace/sd-gt-abcd1234-lb-x" ;;
  *"get services,ingresses"*) [[ -n ${RECORD_FAIL:-} ]] && { echo "Unable to connect to the server ${KUBECTL_SAY:-}" >&2; exit 1; }; echo '{"items":[{"kind":"Service","metadata":{"uid":"5f6e7d8c-1111-4111-8111-00000000000b"},"spec":{"type":"LoadBalancer"},"status":{"loadBalancer":{"ingress":[{"ip":"10.224.0.7"}]}}},{"kind":"Ingress","metadata":{"annotations":{"ingress.kubernetes.io/url-map":"k8s2-um-shop","ingress.kubernetes.io/static-ip":"shop-reserved"}}}]}' ;;
  *"get configmap"*) echo '{"items":[{"metadata":{"name":"shop","finalizers":["service.k8s.aws/resources"]}},{"metadata":{"name":"kube-root-ca.crt"}}]}' ;;
  *" logs "*"--previous"*) exit 1 ;;
  *" logs "*) printf '%s\n' "${AGENT_LOG:-}" ;;
esac
exit 0
`

// fakeCurl writes the headers and body CURL_MODE asks for to the files of -D and -o, never reading the token it gets on stdin
const fakeCurl = `#!/bin/bash
cat >/dev/null
while (($#)); do
  case $1 in -D) h=$2; shift 2 ;; -o) o=$2; shift 2 ;; *) shift ;; esac
done
ct="text/csv; charset=utf-8" extra="" body='api_group,kind,namespace,name,api_version,first_seen_at,last_changed_at,last_writer,present
,Service,sd-gt-abcd1234-lb-x,shop,v1,t,t,w,true
,Service,default,web,v1,t,t,w,true
,ConfigMap,sd-gt-abcd1234-lb-x,gone,v1,t,t,w,false'
case $CURL_MODE in
  html) ct="text/html" body="<html>sign in</html>" ;;
  noheader) body="" ;;
  truncated) extra="X-Export-Truncated: true" ;;
  clean) body='api_group,kind,namespace,name,api_version,first_seen_at,last_changed_at,last_writer,present
,Service,default,web,v1,t,t,w,true' ;;
esac
printf 'HTTP/2 200\r\nContent-Type: %s\r\n%s\r\n\r\n' "$ct" "$extra" >"$h"
printf '%s\n' "$body" >"$o"
`

// fakeGcloud fails every call, like a list the account cant read
const fakeGcloud = `#!/bin/bash
echo "gcloud $*" >>"$FAKE_LOG"
` + fakeHang + `
echo "ERROR: (gcloud.compute.url-maps.list) PERMISSION_DENIED" >&2
exit 1
`

// fakeAz logs and fails every call, so a test can see the Azure guard refused before it asked Azure anything
const fakeAz = `#!/bin/bash
echo "az $*" >>"$FAKE_LOG"
` + fakeHang + `
exit 1
`

// fakeAws logs and fails every call
const fakeAws = `#!/bin/bash
echo "aws $*" >>"$FAKE_LOG"
` + fakeHang + `
exit 1
`

// fakeHang makes a fake cloud CLI hang when FAKE_HANG is set, with a child that hangs too, as a CLI's helper would
const fakeHang = `if [[ -n ${FAKE_HANG:-} ]]; then sleep 300 & sleep 300; fi`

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
	for name, src := range map[string]string{"kubectl": fakeKubectl, "gcloud": fakeGcloud, "curl": fakeCurl, "az": fakeAz, "aws": fakeAws} {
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
	for _, f := range []string{"kube.sh", "probe-aws.sh", "probe-azure.sh", "probe-gcp.sh", "sweep.sh", "findings.sh", "capture.sh"} {
		src += "source " + abs("lib/"+f) + "\n"
	}
	src += "gt=" + gtBin + " gt_run=abcd1234 gt_work=" + work + "\n" + body + "\n"
	script := filepath.Join(dir, "t.sh")
	if err := os.WriteFile(script, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", script)
	cmd.Env = append(os.Environ(), append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "FAKE_LOG=" + log, "XDG_CACHE_HOME=" + filepath.Join(dir, "cache"), "E2E_RETRY_SECONDS=1", "E2E_RETRY_FIRST_PAUSE=0"}, env...)...)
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

// check that a hung cloud call of each probe is cut by its deadline and fails, so a hung call never holds the run
func TestProbeCallsHaveADeadline(t *testing.T) {
	for _, call := range []string{"gt_aws ec2 describe-vpcs", "gt_aws_profile=shop gt_aws ec2 describe-vpcs", "FIXTURE_GCP_PROJECT=shop gt_gcp_project=shop gt_gcloud compute forwarding-rules list", "gt_az network lb list"} {
		start := time.Now()
		out, _, _ := runLib(t, call+` && echo ANSWERED || echo CUT`, "FAKE_HANG=1", "E2E_CLI_DEADLINE=2")
		if !strings.Contains(out, "CUT") || !strings.Contains(out, "took over 2s and was stopped") || time.Since(start) > 30*time.Second {
			t.Errorf("%s wasnt cut by its deadline in %s:\n%s", call, time.Since(start), out)
		}
	}
}

// check that a namespace list that cant be read fails the cleanup loudly, never reads as clean
func TestCleanupFailsOnAFailedRead(t *testing.T) {
	out, _, _ := runLib(t, `gt_cleanup_cluster kc "$gt_work/record" && echo CLEAN || echo FAILED-RC`, "KUBECTL_FAIL=1")
	if !strings.Contains(out, "FAILED-RC") || !strings.Contains(out, "couldnt list the namespaces") {
		t.Errorf("a failed read passed as clean:\n%s", out)
	}
}

// fakeSecret stands for a value kubectl can echo from an object, no output of the suite may carry it
const fakeSecret = "FAKEVALUE-sd-gt-7f3a"

// check what kubectl says on a failed cleanup read, record or delete stays in a raw file only the user can read, which the output names, never prints
func TestCleanupKeepsKubectlTextInRawFiles(t *testing.T) {
	for name, env := range map[string][]string{
		"a failed list":   {"KUBECTL_FAIL=1"},
		"a failed record": {"RECORD_FAIL=1", "NS_ONLY_RUN=1"},
		"a failed delete": {"DELETE_FAIL=1", "NS_ONLY_RUN=1"},
	} {
		out, _, _ := runLib(t, `gt_cleanup_cluster kc "$gt_work/record" && echo CLEAN || echo FAILED-RC
for f in "$gt_work"/raw/*; do [[ -f $f ]] && grep -q `+fakeSecret+` "$f" && echo "KEPT $(stat -c %a "$f" 2>/dev/null || stat -f %Lp "$f")"; done`, append(env, "KUBECTL_SAY=password="+fakeSecret)...)
		printed, _, _ := strings.Cut(out, "KEPT")
		if !strings.Contains(out, "FAILED-RC") || !strings.Contains(out, "output is in ") {
			t.Errorf("%s didnt fail naming the raw file:\n%s", name, out)
		}
		if strings.Contains(printed, fakeSecret) {
			t.Errorf("%s printed what kubectl said:\n%s", name, out)
		}
		if !strings.Contains(out, "KEPT 600") {
			t.Errorf("%s kept kubectl's output in no file only the user can read:\n%s", name, out)
		}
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
	// only a ConfigMap holding a finalizer is patched, kube-root-ca.crt, which has none, is left alone
	if !strings.Contains(log, "patch configmap/shop") || strings.Contains(log, "kube-root-ca.crt") {
		t.Errorf("patched the wrong ConfigMaps:\n%s", log)
	}
	if !strings.Contains(out, "uid 5f6e7d8c-1111-4111-8111-00000000000b") || !strings.Contains(out, "ip 10.224.0.7") || !strings.Contains(out, "name url-map k8s2-um-shop") {
		t.Errorf("the record misses the Service's uid or address or the Ingress's url map:\n%s", out)
	}
	if strings.Contains(out, "shop-reserved") {
		t.Errorf("the record took the Ingress's static ip, which can be the user's own address:\n%s", out)
	}
	out, _, _ = runLib(t, `gt_ns_delete kc kube-system && echo DELETED || echo REFUSED-RC`)
	if !strings.Contains(out, "REFUSED-RC") {
		t.Errorf("kube-system was deleted:\n%s", out)
	}
}

// check that a namespace whose Services and Ingresses cant be recorded isnt deleted, the sweep finds the cloud's resources by that record
func TestCleanupKeepsAnUnrecordedNamespace(t *testing.T) {
	out, _, log := runLib(t, `gt_cleanup_cluster kc "$gt_work/record" && echo CLEAN || echo FAILED-RC`, "NS_ONLY_RUN=1", "RECORD_FAIL=1")
	if !strings.Contains(out, "FAILED-RC") || !strings.Contains(out, "couldnt record namespace sd-gt-abcd1234-lb-x, so it isnt deleted") {
		t.Errorf("a namespace that couldnt be recorded didnt fail the cleanup:\n%s", out)
	}
	if strings.Contains(log, "delete ns") {
		t.Errorf("a namespace that couldnt be recorded was deleted:\n%s", log)
	}
}

// check that a namespace is gone only when a read that succeeds says so, and the cleanup lists the run's namespaces again at its end
func TestCleanupChecksGone(t *testing.T) {
	out, _, _ := runLib(t, `gt_cleanup_cluster kc "$gt_work/record" && echo CLEAN || echo FAILED-RC`, "NS_ONLY_RUN=1")
	if !strings.Contains(out, "CLEAN") {
		t.Errorf("a cleanup whose namespaces went didnt pass:\n%s", out)
	}
	out, _, _ = runLib(t, `gt_cleanup_cluster kc "$gt_work/record" && echo CLEAN || echo FAILED-RC`, "NS_ONLY_RUN=1", "NS_LEFT=1")
	if !strings.Contains(out, "FAILED-RC") || !strings.Contains(out, "is still there") || !strings.Contains(out, "still has") {
		t.Errorf("a namespace still there passed as gone:\n%s", out)
	}
}

// check the findings check reads only a CSV export with its header, refuses a cut one, and prints only the run's open findings
func TestFindingsExport(t *testing.T) {
	body := `gt_findings_open azure && echo READ || echo FAILED-RC`
	for mode, want := range map[string]string{"html": "not CSV", "noheader": "has no", "truncated": "was cut"} {
		out, _, _ := runLib(t, body, "SETDRIFT_TOKEN=x", "CURL_MODE="+mode)
		if !strings.Contains(out, "FAILED-RC") || !strings.Contains(out, want) {
			t.Errorf("%s export was read:\n%s", mode, out)
		}
	}
	out, _, _ := runLib(t, body, "SETDRIFT_TOKEN=x", "CURL_MODE=open")
	if !strings.Contains(out, "Service sd-gt-abcd1234-lb-x/shop") || strings.Contains(out, "default/web") || strings.Contains(out, "gone") || !strings.Contains(out, "READ") {
		t.Errorf("the run's open findings:\n%s", out)
	}
	out, _, _ = runLib(t, `[[ -z $(gt_findings_open azure) ]] && echo CLEAN-RC`, "SETDRIFT_TOKEN=x", "CURL_MODE=clean")
	if !strings.Contains(out, "CLEAN-RC") {
		t.Errorf("an export with no finding of the run wasnt clean:\n%s", out)
	}
}

// check the findings check judges the fixture agent's newest snapshot by its id, so a send quarantined for review fails it at once,
// a snapshot from before the cleanup never counts, and only a snapshot sent with no note goes on to the findings, with the one deadline of the check
func TestFindingsCheckPairsSnapshotAndSent(t *testing.T) {
	snap := `{"time":"2026-12-01T21:09:00Z","level":"INFO","msg":"snapshot","id":"b","seq":5}`
	// QUICK, asked of the cases with the long deadline, is an answer well inside the check's deadline, half of it, so it holds on a loaded machine
	body := `s=$(date +%s); gt_findings_check azure kc "$BEGUN" 0 && echo PASSED || echo FAILED-RC; (( $(date +%s) - s < GT_FINDINGS_SECONDS / 2 )) && echo QUICK`
	for name, c := range map[string]struct{ log, want string }{
		"quarantined":        {snap + "\n" + `{"time":"2026-12-01T21:09:01Z","level":"WARN","msg":"sent","id":"b","seq":5,"note":"held by policy shop-7"}`, "FAILED-RC"},
		"older sent":         {`{"time":"2026-12-01T21:08:00Z","level":"INFO","msg":"snapshot","id":"a","seq":4}` + "\n" + `{"time":"2026-12-01T21:08:01Z","level":"INFO","msg":"sent","id":"a","seq":4}` + "\n" + snap, "FAILED-RC"},
		"sent":               {snap + "\n" + `{"time":"2026-12-01T21:09:01Z","level":"INFO","msg":"sent","id":"b","seq":5,"to":"ingest"}`, "PASSED"},
		"before the cleanup": {`{"time":"2026-11-30T21:09:00Z","level":"INFO","msg":"snapshot","id":"p","seq":5}` + "\n" + `{"time":"2026-11-30T21:09:01Z","level":"INFO","msg":"sent","id":"p","seq":5}`, "FAILED-RC"},
	} {
		limit, begun := "600", "0"
		switch name {
		case "older sent":
			limit = "4"
		case "before the cleanup":
			limit, begun = "4", "1796126400"
		}
		out, _, _ := runLib(t, body, "SETDRIFT_TOKEN=x", "CURL_MODE=clean", "E2E_AGENT_QUIET=0", "E2E_AGENT_POLL=1", "GT_FINDINGS_SECONDS="+limit,
			"BEGUN="+begun, "AGENT_LOG="+c.log)
		if !strings.Contains(out, c.want) || (limit == "600" && !strings.Contains(out, "QUICK")) || strings.Contains(out, "shop-7") {
			t.Errorf("%s: want %s, quick, no note text:\n%s", name, c.want, out)
		}
	}
}

// check a sweep listing that answers JSON that isnt a list, an object or a tagging answer with no ResourceTagMappingList, fails the sweep,
// never reads as nothing of the run left, on AWS and GCP
func TestSweepListUnknownIsntClean(t *testing.T) {
	fake := `#!/bin/bash
echo "$(basename "$0") $*" >>"$FAKE_LOG"
echo "$FAKE_ANSWER"
`
	run := func(t *testing.T, cloud, answer string) string {
		bin := t.TempDir()
		for _, n := range []string{"aws", "gcloud"} {
			if err := os.WriteFile(filepath.Join(bin, n), []byte(fake), 0o700); err != nil { //#nosec G306 -- a fake the test runs
				t.Fatal(err)
			}
		}
		out, _, _ := runLib(t, `PATH=`+bin+`:$PATH; gt_sweep_list `+cloud+` && echo LISTED || echo FAILED-RC`,
			"FIXTURE_GCP_PROJECT=sd-gt-test-0001", "FIXTURE_AWS_PROFILE=shop", "FAKE_ANSWER="+answer)
		return out
	}
	for _, tc := range []struct{ cloud, answer string }{
		{"aws", `{}`}, {"aws", `{"ResourceTagMappingList":null}`}, {"aws", `{"ResourceTagMappingList":{}}`},
		{"gcp", `{}`}, {"gcp", `{"items":[]}`}, {"gcp", `null`},
	} {
		if out := run(t, tc.cloud, tc.answer); !strings.Contains(out, "FAILED-RC") {
			t.Errorf("the %s listing %s read as clean:\n%s", tc.cloud, tc.answer, out)
		}
	}
	// and a list that is a list, empty, reads as clean, so the check above isnt one that fails every listing
	for cloud, answer := range map[string]string{"gcp": `[]`, "aws": `{"ResourceTagMappingList":[]}`} {
		if out := run(t, cloud, answer); !strings.Contains(out, "LISTED") {
			t.Errorf("an empty %s list didnt read as clean:\n%s", cloud, out)
		}
	}
}

// check that a listing the sweep cant read fails it, a kind it doesnt know is refused, and an Azure leftover goes to the guard,
// which refuses it without the fixture's lock before asking Azure anything, and a refusal stops the run naming the resource
func TestSweepRefuses(t *testing.T) {
	out, _, _ := runLib(t, `gt_sweep_list gcp && echo LISTED || echo FAILED-RC`, "FIXTURE_GCP_PROJECT=sd-gt-test-0001")
	if !strings.Contains(out, "FAILED-RC") {
		t.Errorf("a gcp listing that failed read as nothing left:\n%s", out)
	}
	out, _, _ = runLib(t, `gt_sweep_delete aws other arn:aws:iam::0:role/x && echo DELETED || echo REFUSED-RC`)
	if !strings.Contains(out, "REFUSED-RC") {
		t.Errorf("an unknown kind was deleted:\n%s", out)
	}
	ip := "/subscriptions/s/resourceGroups/MC_x/providers/Microsoft.Network/publicIPAddresses/ip"
	out, _, log := runLib(t, `gt_az_kubeconfig=kc gt_sweep_delete azure address `+ip+` && echo DELETED || echo STOPPED-RC; cat "$gt_work/azure-guard.log"`)
	if !strings.Contains(out, "STOPPED-RC") || !strings.Contains(out, "the guard refused address "+ip) || !strings.Contains(out, "REFUSED run abcd1234 doesnt hold the lock") || strings.Contains(log, "az ") {
		t.Errorf("an Azure leftover without the fixture's lock wasnt refused before any az call, logged and stopped:\n%s\n%s", out, log)
	}
	out, _, log = runLib(t, `gt_sweep azure && echo SWEPT || echo STOPPED-RC`)
	if !strings.Contains(out, "STOPPED-RC") || !strings.Contains(out, "doesnt hold the lock testcluster-azure-fixture") || strings.Contains(log, "az ") {
		t.Errorf("the Azure sweep ran without the fixture's lock:\n%s\n%s", out, log)
	}
	out, _, log = runLib(t, `gt_sweep_delete aws sg-rule "sg-node|sg-run" && echo DELETED || echo STOPPED-RC`)
	if !strings.Contains(out, "STOPPED-RC") || !strings.Contains(out, "the owner deletes the rule") || strings.Contains(log, "revoke") {
		t.Errorf("a rule in a shared security group didnt stop for the owner:\n%s", out)
	}
}

// check the Azure sweep leaves setdrift-fixture's node resource group as the run found it: it picks only what is new since the start
// inventory, and the run stops for the owner when anything there at the start is missing or changed, or something new is left
func TestSweepAzureStartInventory(t *testing.T) {
	n := "/subscriptions/s/resourcegroups/mc_x/providers"
	start := `{"key":"resource|` + n + `/microsoft.network/publicipaddresses/ip-left","props":{"tags":{}}}
{"key":"rule|` + n + `/microsoft.network/loadbalancers/kubernetes|a5f6e7d8c11114111811100000000000-TCP-8080","props":{"port":8080}}
{"key":"nsg-rule|` + n + `/microsoft.network/networksecuritygroups/nsg|k8s-azure-lb_allow_IPv4_before","props":{"destinations":["10.224.0.20"]}}`
	setup := "printf '%s\\n' '" + start + "' >\"$gt_work/azure-start.jsonl\"\n"
	// a pre-existing address and rule that look like the run's, and a pre-existing shared security rule, are never picked, the run's new address is
	out, _, _ := runLib(t, setup+`printf '%s\n' "address `+n+`/Microsoft.Network/publicIPAddresses/ip-left" "address `+n+`/Microsoft.Network/publicIPAddresses/ip-run" \
  "lb-rule `+n+`/Microsoft.Network/loadBalancers/kubernetes|rule|a5f6e7d8c11114111811100000000000-TCP-8080" \
  "lb-rule `+n+`/Microsoft.Network/loadBalancers/kubernetes|rule|a5f6e7d8c11114111811100000000000-TCP-80" \
  "nsg-rule `+n+`/Microsoft.Network/networkSecurityGroups/nsg|rule|k8s-azure-lb_allow_IPv4_before" | gt_az_new`)
	want := "address " + n + "/Microsoft.Network/publicIPAddresses/ip-run\nlb-rule " + n + "/Microsoft.Network/loadBalancers/kubernetes|rule|a5f6e7d8c11114111811100000000000-TCP-80"
	if strings.TrimSpace(out) != want {
		t.Errorf("the sweep picked something there at the start, or missed the run's:\n%s", out)
	}
	// the shared rule there at the start is picked once it holds an address of the run it didnt hold then, so the guard takes it back out,
	// and not while it holds only its start destinations, an address of the run among them
	nsgs := func(d string) string {
		return `[{"id": "` + n + `/Microsoft.Network/networkSecurityGroups/nsg", "securityRules": [{"name": "k8s-azure-lb_allow_IPv4_before", "destinationAddressPrefixes": [` + d + `]}]}]`
	}
	line := "nsg-rule " + n + "/Microsoft.Network/networkSecurityGroups/nsg|rule|k8s-azure-lb_allow_IPv4_before"
	rec := `printf 'ip 10.224.0.20\nip 10.224.0.7\n' >"$gt_work/record-azure"` + "\n"
	out, _, _ = runLib(t, setup+rec+`gt_az_new '`+nsgs(`"10.224.0.20", "10.224.0.7"`)+`' <<<'`+line+`'`)
	if strings.TrimSpace(out) != line {
		t.Errorf("the sweep didnt pick the shared rule there at the start that gained an address of the run:\n%s", out)
	}
	out, _, _ = runLib(t, setup+rec+`gt_az_new '`+nsgs(`"10.224.0.20"`)+`' <<<'`+line+`'`)
	if strings.TrimSpace(out) != "" {
		t.Errorf("the sweep picked a shared rule there at the start holding only its start destinations:\n%s", out)
	}
	// the group as it was passes, a missing, changed or new item stops the run and is named in azure-left.txt
	out, _, _ = runLib(t, setup+`gt_az_inventory() { cat "$gt_work/azure-start.jsonl"; }; gt_az_verify && echo MATCHED || echo STOPPED-RC`, "GT_AZ_VERIFY_SECONDS=0")
	if !strings.Contains(out, "MATCHED") {
		t.Errorf("a group as the run found it didnt pass:\n%s", out)
	}
	now := `{"key":"rule|` + n + `/microsoft.network/loadbalancers/kubernetes|a5f6e7d8c11114111811100000000000-TCP-8080","props":{"port":8081}}
{"key":"nsg-rule|` + n + `/microsoft.network/networksecuritygroups/nsg|k8s-azure-lb_allow_IPv4_before","props":{"destinations":["10.224.0.20"]}}
{"key":"resource|` + n + `/microsoft.network/publicipaddresses/mystery","props":{"tags":{}}}`
	out, _, _ = runLib(t, setup+"gt_az_inventory() { printf '%s\\n' '"+now+"'; }; gt_az_verify && echo MATCHED || echo STOPPED-RC; cat \"$gt_work/azure-left.txt\"", "GT_AZ_VERIFY_SECONDS=0")
	for _, w := range []string{"STOPPED-RC", "missing resource|" + n + "/microsoft.network/publicipaddresses/ip-left", "changed rule|" + n, "new resource|" + n + "/microsoft.network/publicipaddresses/mystery"} {
		if !strings.Contains(out, w) {
			t.Errorf("the end check missed %q:\n%s", w, out)
		}
	}
	// without the start inventory nothing passes
	out, _, _ = runLib(t, `gt_az_inventory() { echo; }; gt_az_verify && echo MATCHED || echo STOPPED-RC`, "GT_AZ_VERIFY_SECONDS=0")
	if !strings.Contains(out, "STOPPED-RC") || !strings.Contains(out, "no start inventory") {
		t.Errorf("a run with no start inventory passed:\n%s", out)
	}
}

// check a run wont start on a node resource group holding what an earlier fixture or ground-truth run left, which it would keep as the fixture's own,
// and E2E_FIXTURE_ACCEPT_LEFTOVERS=1 keeps them on the start list instead, with a warning
func TestAzStartRefusesLeftovers(t *testing.T) {
	n := "/subscriptions/s/resourcegroups/mc_x/providers"
	inv := `{"kind":"resource","key":"resource|` + n + `/microsoft.network/publicipaddresses/shop","id":"` + n + `/microsoft.network/publicipaddresses/shop","props":{"tags":{"k8s-azure-service":"shop/front"}}}
{"kind":"resource","key":"resource|` + n + `/microsoft.network/publicipaddresses/old","id":"` + n + `/microsoft.network/publicipaddresses/old","props":{"tags":{"k8s-azure-service":"shop/front, sd-gt-0000beef-lb-x/shop"}}}
{"kind":"resource","key":"resource|` + n + `/microsoft.compute/disks/olddisk","id":"` + n + `/microsoft.compute/disks/olddisk","props":{"tags":{"kubernetes.io-created-for-pvc-namespace":"sd-e2e-0101abcd-apps"}}}
{"kind":"rule","key":"rule|` + n + `/microsoft.network/loadbalancers/kubernetes|a9999888877776666555544443333222-TCP-81","name":"a9999888877776666555544443333222-TCP-81","props":{}}
{"kind":"frontend-ip","key":"frontend-ip|` + n + `/microsoft.network/loadbalancers/kubernetes|a1111222233334444555566667777888","name":"a1111222233334444555566667777888","props":{}}`
	// the fixture's live Service has the uid the frontend a1111... is named for, the rule a9999... is of a Service that is gone
	stub := "gt_az_inventory() { printf '%s\\n' '" + inv + "'; }\n" +
		`guard_gt_services() { echo '{"items": [{"metadata": {"namespace": "shop", "name": "internal", "uid": "11112222-3333-4444-5555-666677778888"}}]}'; }` + "\n"
	out, _, _ := runLib(t, stub+`gt_az_start && echo STARTED || echo REFUSED-RC; ls "$gt_work"`)
	for _, w := range []string{"REFUSED-RC", "publicipaddresses/old sd-gt-0000beef-lb-x/shop", "disks/olddisk sd-e2e-0101abcd-apps", "ground-truth run 0000beef left these",
		"E2E_FIXTURE_RUN=0101abcd E2E_FIXTURE_RECORD=", "testclusters.sh empty azure fixture", "E2E_FIXTURE_ACCEPT_LEFTOVERS=1",
		"a9999888877776666555544443333222-TCP-81 orphan"} {
		if !strings.Contains(out, w) {
			t.Errorf("the start on leftovers missed %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "azure-start.jsonl") || strings.Contains(out, "publicipaddresses/shop ") || strings.Contains(out, "a1111") {
		t.Errorf("a refused start wrote its list, or named the fixture's own address:\n%s", out)
	}
	out, _, _ = runLib(t, stub+`gt_az_start && echo STARTED || echo REFUSED-RC; grep -c . "$gt_work/azure-start.jsonl"`, "E2E_FIXTURE_ACCEPT_LEFTOVERS=1")
	if !strings.Contains(out, "STARTED") || !strings.Contains(out, "WARNING: E2E_FIXTURE_ACCEPT_LEFTOVERS=1") || !strings.HasSuffix(strings.TrimSpace(out), "5") {
		t.Errorf("E2E_FIXTURE_ACCEPT_LEFTOVERS=1 didnt keep the leftovers on the start list with a warning:\n%s", out)
	}
}

// check that a case building more load balancers on a cloud than its cap fails at once instead of waiting forever
func TestSlotsCap(t *testing.T) {
	out, _, _ := runLib(t, `gt_slots_take lb/x gcp gcp && echo TOOK || echo FAILED-RC; gt_slots_take lb/y gcp && echo TOOK-ONE; gt_slots_give lb/y; ls "$gt_work/slots/gcp" | wc -l`, "GT_MAX_LB_GCP=1")
	if !strings.Contains(out, "FAILED-RC") || !strings.Contains(out, "TOOK-ONE") || !strings.HasSuffix(strings.TrimSpace(out), "0") {
		t.Errorf("slots:\n%s", out)
	}
	out, _, _ = runLib(t, `gt_slots_take lb/x gcp && echo TOOK; gt_slots_take lb/y gcp && echo TOOK-TWO || echo WAITED-RC`, "GT_MAX_LB_GCP=1", "GT_SLOT_WAIT=1")
	if !strings.Contains(out, "WAITED-RC") || !strings.Contains(out, "waited 1 seconds") {
		t.Errorf("a slot wait had no deadline:\n%s", out)
	}
	for _, bad := range []string{"0", "-1", "ten", "1.5"} {
		out, _, _ = runLib(t, `gt_slots_take lb/x gcp && echo TOOK || echo REFUSED-RC`, "GT_MAX_LB_GCP="+bad)
		if !strings.Contains(out, "REFUSED-RC") || !strings.Contains(out, "positive whole number") {
			t.Errorf("a cap of %s was taken:\n%s", bad, out)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
