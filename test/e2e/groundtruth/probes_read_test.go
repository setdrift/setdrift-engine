// holds every probe to one rule, a read that fails or answers nothing fails the probe and says what it couldnt read, never becomes a value,
// by breaking each cloud call a probe makes in turn, with fake CLIs, without a cluster or a cloud

package groundtruth_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// fakeCloud stands in for kubectl, the three cloud CLIs and dig, it answers each call as a healthy cloud would
// and breaks call number BREAK_AT, by failing it, or with BREAK_HOW empty or garbage by answering that with exit 0,
// or partial by answering as a healthy cloud would and exiting 1
const fakeCloud = `#!/bin/bash
args="$(basename "$0") $*"
echo "$args" >>"$FAKE_LOG"
rc=0
if [[ $(wc -l <"$FAKE_LOG") -eq ${BREAK_AT:-0} ]]; then
  case $BREAK_HOW in
    empty) exit 0 ;;
    garbage) echo '<html>sign in</html>'; exit 0 ;;
    partial) rc=1 ;;
    *) echo "Unable to connect to the server ${FAKE_SAY:-}" >&2; exit 1 ;;
  esac
fi
lb=arn:aws:elasticloadbalancing:us-east-2:111122223333:loadbalancer/net/shop/1
sa=https://www.googleapis.com/compute/v1/projects/shop/regions/us-central1/serviceAttachments/shop
case $args in
  *" version -o json"*) echo '{"serverVersion":{"gitVersion":"v1.33.0"}}' ;;
  *"get deploy -A"*) echo '{"items":[{"spec":{"template":{"spec":{"containers":[{"image":"eks/aws-load-balancer-controller:v3.8.0"}]}}}}]}' ;;
  *"get nodes"*) echo '{"items":[{"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}' ;;
  *"get ingressclass"*) echo '{"items":[]}' ;;
  *"--ignore-not-found -o name"*) ;;
  *" get "*"-o json"*) echo '{"metadata":{"name":"shop","uid":"9a8b","annotations":{"ingress.kubernetes.io/forwarding-rule":"fr"}},"status":{"loadBalancer":{"ingress":[{"hostname":"shop.example","ip":"203.0.113.7"}]}}}' ;;
  dig*) echo 203.0.113.7 ;;
  *get-resources*) echo "{\"ResourceTagMappingList\":[{\"ResourceARN\":\"$lb\",\"Tags\":[]}]}" ;;
  *describe-load-balancers*) echo "{\"LoadBalancers\":[{\"DNSName\":\"shop.example\",\"LoadBalancerArn\":\"$lb\"}]}" ;;
  *describe-listeners*) echo '{"Listeners":[{"Protocol":"TCP","ListenerArn":"l"}]}' ;;
  *describe-listener-attributes*) echo '{"Attributes":[]}' ;;
  *describe-vpc-endpoint-service-configurations*) echo '{"ServiceConfigurations":[]}' ;;
  *"eks describe-cluster"*) echo '{"cluster":{"resourcesVpcConfig":{"vpcId":"vpc-1"}}}' ;;
  *describe-subnets*) echo '{"Subnets":[{}]}' ;;
  *"--query {id: id, nodeResourceGroup: nodeResourceGroup}"*) echo '{"id":"/subscriptions/0000/resourcegroups/setdrift-fixtures-rg/providers/Microsoft.ContainerService/managedClusters/setdrift-fixture","nodeResourceGroup":"shop-nodes-rg"}' ;;
  *"group show --subscription 0000 -n shop-nodes-rg --query {managedBy: managedBy} -o json"*) echo "{\"managedBy\":${FAKE_MANAGED_BY-\"/subscriptions/0000/resourceGroups/setdrift-fixtures-rg/providers/Microsoft.ContainerService/managedClusters/setdrift-fixture\"}}" ;;
  *"aks show"*) echo '{"networkProfile":{}}' ;;
  *"network lb list"* | *private-link-service*) echo '[]' ;;
  *"forwarding-rules list"* | *"subnets list"*) echo '[]' ;;
  *"service-attachments list"*) echo "[{\"selfLink\":\"$sa\"}]" ;;
  *"service-attachments describe"*) echo "{\"selfLink\":\"$sa\",\"targetService\":\"projects/shop/regions/us-central1/forwardingRules/fr\"}" ;;
  *"container clusters describe"*) echo '{"name":"shop"}' ;;
esac
exit $rc
`

// fakeRun takes a bash body and the environment, sources the libs of one cloud and run.sh's cluster reads with the fake CLIs first on PATH,
// and gives back stdout, stderr, whether the body succeeded and the calls made
func fakeRun(t *testing.T, cloud, body string, env ...string) (stdout, stderr string, ok bool, calls []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the e2e scripts run on macOS and Linux")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	dir := t.TempDir()
	for _, n := range []string{"kubectl", "aws", "az", "gcloud", "dig"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(fakeCloud), 0o700); err != nil { //#nosec G306 -- a fake the test runs
			t.Fatal(err)
		}
	}
	src := `set -uo pipefail
source ../e2e-lib.sh
source lib/kube.sh
source lib/probe-` + cloud + `.sh
eval "$(sed -n '/^gt_cluster_up() {/,/^}/p;/^gt_read_caps() {/,/^}/p' run.sh)"
sleep() { :; }
gt_work=` + dir + `
: >"$gt_work/kc"
` + body
	log := filepath.Join(dir, "calls.log")
	cmd := exec.Command("bash", "-c", src)
	cmd.Env = append(os.Environ(), append([]string{"PATH=" + dir + ":" + os.Getenv("PATH"), "FAKE_LOG=" + log, "FIXTURE_GCP_PROJECT=shop", "E2E_RETRY_SECONDS=1"}, env...)...)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	b, _ := os.ReadFile(log) //#nosec G304 -- the test's own log
	return out.String(), errOut.String(), err == nil, strings.Split(strings.TrimSpace(string(b)), "\n")
}

// check every probe of every cloud, each capability read and the versions read, with each of their calls failing, answering nothing
// and answering what isnt JSON, one call at a time
func TestEveryFailedReadFailsItsProbe(t *testing.T) {
	probes := []string{"probe_lb_exposure", "probe_idle_timeout", "probe_private_link", "probe_ingress_exposure", "probe_cluster_platform",
		"probe_ingress_class", "probe_components", "probe_finalizer", "probe_kind_served", "gt_versions"}
	for cloud, caps := range map[string]string{"aws": "gt_aws_caps", "azure": "gt_azure_caps", "gcp": "gt_gcp_caps"} {
		for _, fn := range append(probes, caps) {
			// gt_azure_caps reads nothing
			if fn == "gt_azure_caps" {
				continue
			}
			t.Run(cloud+"/"+fn, func(t *testing.T) {
				t.Parallel()
				object := "service/shop"
				if fn == "probe_ingress_exposure" || fn == "probe_ingress_class" {
					object = "ingress/shop"
				}
				body := fn + ` "$gt_work/kc" ns ` + object + ` m.yaml`
				if fn == "gt_gcp_caps" {
					body = fn
				}
				out, errOut, ok, calls := fakeRun(t, cloud, body)
				if !ok || !json.Valid([]byte(out)) {
					t.Fatalf("%s %s with every read working: ok %v, %q, %s", cloud, fn, ok, out, errOut)
				}
				for i, call := range calls {
					for _, how := range []string{"fail", "partial", "empty", "garbage"} {
						if !readsAnswer(fn, call, how) {
							continue
						}
						name := fmt.Sprintf("%s %s, %s of %q", cloud, fn, how, call)
						out, errOut, ok, _ := fakeRun(t, cloud, body, "BREAK_AT="+strconv.Itoa(i+1), "BREAK_HOW="+how)
						if ok {
							t.Errorf("%s: the probe passed with %s", name, out)
						} else if !strings.Contains(errOut, "couldnt ") && !strings.Contains(errOut, " yet") {
							t.Errorf("%s: it failed without saying what it couldnt read: %s", name, errOut)
						}
					}
				}
			})
		}
	}
}

// readsAnswer says whether breaking a call this way must fail the probe, a failed call always must, but for taking finalizers off after the answer is read,
// and an empty or odd answer must only where the probe reads the call's output
func readsAnswer(fn, call, how string) bool {
	if fn == "probe_finalizer" {
		return !strings.Contains(call, " patch ") && (how == "fail" || how == "partial" || strings.Contains(call, " version ") || strings.Contains(call, "get deploy"))
	}
	// a dry-run that succeeds is the answer, whatever it prints
	return how == "fail" || how == "partial" || !strings.Contains(call, "--dry-run=server")
}

// check that reading the clusters stops the run on a cluster or a capability it cant read, never takes it for down or without it
func TestClusterReadsFailTheRun(t *testing.T) {
	body := `gt_kubeconfig() { [[ $1 == CLOUD && $2 == fixture ]] && echo "$gt_work/kc" || true; }
gt_caps='{}' used=()
gt_read_caps && printf '%s\n' "$gt_caps"`
	for _, cloud := range []string{"aws", "azure", "gcp"} {
		b := strings.Replace(body, "CLOUD", cloud, 1)
		out, errOut, ok, calls := fakeRun(t, cloud, b)
		if !ok || !strings.Contains(out, `"`+cloud+`":{"fixture":[`) {
			t.Fatalf("%s with every read working: %v %q %s", cloud, ok, out, errOut)
		}
		for i, call := range calls {
			for _, how := range []string{"fail", "partial", "empty", "garbage"} {
				out, errOut, ok, _ := fakeRun(t, cloud, b, "BREAK_AT="+strconv.Itoa(i+1), "BREAK_HOW="+how)
				if ok || !strings.Contains(errOut, "FAILED: couldnt read") {
					t.Errorf("%s, %s of %q: ok %v %q %s", cloud, how, call, ok, out, errOut)
				}
			}
		}
	}
}

// check the Azure node resource group is taken only when AKS manages it for the fixture, by managedBy and not by its name
func TestNodeGroupOwner(t *testing.T) {
	out, errOut, ok, _ := fakeRun(t, "azure", `gt_az_node_rg`)
	if !ok || strings.TrimSpace(out) != "shop-nodes-rg" {
		t.Fatalf("a custom-named group the fixture manages, in other case, wasnt taken: %v %q %s", ok, out, errOut)
	}
	for what, by := range map[string]string{
		"another cluster": `"/subscriptions/0000/resourceGroups/setdrift-platform-rg/providers/Microsoft.ContainerService/managedClusters/platform"`,
		"nothing":         `null`,
		"an empty owner":  `""`,
		"a fixture child": `"/subscriptions/0000/resourceGroups/setdrift-fixtures-rg/providers/Microsoft.ContainerService/managedClusters/setdrift-fixture/agentPools/nodes"`,
	} {
		out, errOut, ok, _ := fakeRun(t, "azure", `gt_az_node_rg`, "FAKE_MANAGED_BY="+by)
		if ok || out != "" || !strings.Contains(errOut, "REFUSED") {
			t.Errorf("a group managed by %s was taken: %v %q %s", what, ok, out, errOut)
		}
	}
}

// check the deadline's fact names the raw file that says what the probe couldnt read, and neither the fact nor the output holds what kubectl said
func TestProbeFactNamesTheCause(t *testing.T) {
	out, errOut, _, _ := fakeRun(t, "gcp", `gt_lib=lib gt=true
gt_probe gcp private-link "$gt_work/kc" ns service/shop 0 "$gt_work/f.json" lb/a source "" m.yaml
cat "$gt_work/f.json"`, "BREAK_AT=5", "FAKE_SAY=password="+fakeSecret)
	var f struct{ Error string }
	if err := json.Unmarshal([]byte(out), &f); err != nil {
		t.Fatalf("the fact isnt JSON: %v\n%s", err, out)
	}
	_, raw, found := strings.Cut(f.Error, "the last try's output is in ")
	raw, _, _ = strings.Cut(raw, ",")
	if !found || !strings.Contains(raw, "/raw/") {
		t.Fatalf("the fact names no raw file: %s\n%s", out, errOut)
	}
	if strings.Contains(out+errOut, fakeSecret) {
		t.Errorf("the fact or the output holds what kubectl said: %s\n%s", out, errOut)
	}
	checkRaw(t, raw, "couldnt read")
}

// check a dry-run that didnt run keeps kubectl's output in a raw file it names, never prints it
func TestKindServedKeepsKubectlText(t *testing.T) {
	out, errOut, ok, _ := fakeRun(t, "aws", `probe_kind_served "$gt_work/kc" ns service/shop m.yaml`, "BREAK_AT=1", "FAKE_SAY=password="+fakeSecret)
	_, raw, found := strings.Cut(errOut, "its output is in ")
	if ok || !found {
		t.Fatalf("a dry-run that didnt run passed or named no file: %s\n%s", out, errOut)
	}
	if strings.Contains(out+errOut, fakeSecret) {
		t.Errorf("the output holds what kubectl said: %s\n%s", out, errOut)
	}
	checkRaw(t, strings.TrimSpace(raw), "")
}

// checkRaw takes a raw file and words it holds, and checks it holds them and the fake value, readable by the user alone
func checkRaw(t *testing.T, p, words string) {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("%s is %v, not readable by the user alone", p, st.Mode().Perm())
	}
	b, err := os.ReadFile(p) //#nosec G304 -- the test's own raw file
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), words) || !strings.Contains(string(b), fakeSecret) {
		t.Errorf("%s doesnt hold %q and what kubectl said:\n%s", p, words, b)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
