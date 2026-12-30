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
    *) echo "Unable to connect to the server" >&2; exit 1 ;;
  esac
fi
lb=arn:aws:elasticloadbalancing:us-east-2:111122223333:loadbalancer/net/shop/1
sa=https://www.googleapis.com/compute/v1/projects/shop/regions/us-central1/serviceAttachments/shop
disk=/subscriptions/0000-1111/resourceGroups/setdrift-e2e-testing-rg/providers/Microsoft.Compute/disks/sd-gt-r1-shop
case $args in
  *"get persistentvolumeclaim/shop -o json"*) echo "{\"spec\":{\"storageClassName\":\"$FAKE_CLASS\",\"resources\":{\"requests\":{\"storage\":\"4Gi\"}}},\"status\":{\"phase\":\"Pending\"}}" ;;
  *"get storageclass -o json"*) echo '{"items":[{"metadata":{"name":"shop-aws"},"provisioner":"ebs.csi.aws.com","parameters":{"type":"gp3","iops":"4000"}},
    {"metadata":{"name":"shop-azure"},"provisioner":"disk.csi.azure.com","parameters":{"skuName":"PremiumV2_LRS","DiskIOPSReadWrite":"3000"}},
    {"metadata":{"name":"shop-gcp"},"provisioner":"pd.csi.storage.gke.io","parameters":{"type":"hyperdisk-balanced"}}]}' ;;
  *"create --dry-run=server -o json"*) echo '{"spec":{"storageClassName":"managed-csi"}}' ;;
  *describe-availability-zones*) echo '{"AvailabilityZones":[{"ZoneName":"us-east-2a"}]}' ;;
  *create-volume*) echo '{"VolumeId":"vol-1"}' ;;
  *"describe-volumes --volume-ids"*) echo '{"Volumes":[{"VolumeId":"vol-1","State":"available","VolumeType":"gp3","Iops":4000,"Throughput":125}]}' ;;
  *"describe-volumes --filters"*) if [[ -n ${FAKE_VOLUMES:-} ]]; then echo "$FAKE_VOLUMES"; else echo '{"Volumes":[{"VolumeId":"vol-1","Tags":[{"Key":"setdrift.io/e2e-namespace","Value":"sd-gt-r1-shop"}],"Attachments":[]}]}'; fi ;;
  *"--query location"*) echo '"eastus"' ;;
  *"disk show"*) echo "{\"id\":\"$disk\",\"sku\":{\"name\":\"PremiumV2_LRS\"},\"diskIopsReadWrite\":3000,\"diskMBpsReadWrite\":125,\"tags\":{\"setdrift.io-e2e-run\":\"r1\"},\"diskState\":\"Unattached\"}" ;;
  *"disks describe"*) echo '{"type":"https://www.googleapis.com/compute/v1/projects/shop/zones/us-central1-a/diskTypes/hyperdisk-balanced","provisionedIops":"3000","provisionedThroughput":"140"}' ;;
  *"disks list"*) if [[ -n ${FAKE_DISKS:-} ]]; then echo "$FAKE_DISKS"; else echo '[{"name":"sd-gt-r1-shop","description":"{\"setdrift.io/e2e-namespace\":\"sd-gt-r1-shop\"}"}]'; fi ;;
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
  *"--query nodeResourceGroup"*) echo '"MC_shop"' ;;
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
		"probe_ingress_class", "probe_components", "probe_finalizer", "probe_kind_served", "probe_storage_class", "probe_disk_baseline", "gt_versions"}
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
				ns := "ns"
				if fn == "probe_storage_class" || fn == "probe_disk_baseline" {
					object, ns = "persistentvolumeclaim/shop", "sd-gt-r1-shop"
				}
				body := `gt_run=r1
` + fn + ` "$gt_work/kc" ` + ns + ` ` + object + ` m.yaml`
				if fn == "gt_gcp_caps" {
					body = fn
				}
				env := []string{"FAKE_CLASS=shop-" + cloud}
				out, errOut, ok, calls := fakeRun(t, cloud, body, env...)
				if !ok || !json.Valid([]byte(out)) {
					t.Fatalf("%s %s with every read working: ok %v, %q, %s", cloud, fn, ok, out, errOut)
				}
				for i, call := range calls {
					for _, how := range []string{"fail", "partial", "empty", "garbage"} {
						if !readsAnswer(fn, call, how) {
							continue
						}
						name := fmt.Sprintf("%s %s, %s of %q", cloud, fn, how, call)
						out, errOut, ok, _ := fakeRun(t, cloud, body, append(env, "BREAK_AT="+strconv.Itoa(i+1), "BREAK_HOW="+how)...)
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
	// a make or delete whose output is dropped has only its exit to answer with
	for _, w := range []string{"disk create", "disks create", "disk delete", "disks delete", "delete-volume"} {
		if strings.Contains(call, w) {
			return how == "fail" || how == "partial"
		}
	}
	// a dry-run that succeeds is the answer, whatever it prints, but for the class it admitted a claim with, which the probe reads
	return how == "fail" || how == "partial" || !strings.Contains(call, "--dry-run=server") || fn == "probe_storage_class"
}

// check the AWS and GCP deletes of the disk-baseline probe's throwaway disk refuse one that isnt the run's or is attached, and delete nothing then
func TestDiskDeleteGuards(t *testing.T) {
	vol := func(ns, attached string) string {
		return `{"Volumes":[{"VolumeId":"vol-1","Tags":[{"Key":"setdrift.io/e2e-namespace","Value":"` + ns + `"}],"Attachments":[` + attached + `]}]}`
	}
	disk := func(desc, users string) string {
		b, _ := json.Marshal([]map[string]any{{"name": "sd-gt-r1-shop", "description": desc, "users": json.RawMessage(users)}})
		return string(b)
	}
	for _, tc := range []struct {
		name, cloud, body, env, want string
		deletes                      bool
	}{
		{"aws, the run's", "aws", `gt_aws_volumes_delete sd-gt-r1-shop`, "FAKE_VOLUMES=" + vol("sd-gt-r1-shop", ""), "", true},
		{"aws, another run", "aws", `gt_aws_volumes_delete sd-gt-r2-shop`, "FAKE_VOLUMES=" + vol("sd-gt-r2-shop", ""), "isnt a namespace of run r1", false},
		{"aws, not a namespace", "aws", `gt_aws_volumes_delete sd-gt-r1-`, "FAKE_VOLUMES=" + vol("sd-gt-r1-", ""), "isnt a namespace of run r1", false},
		{"aws, tagged for another", "aws", `gt_aws_volumes_delete sd-gt-r1-shop`, "FAKE_VOLUMES=" + vol("sd-gt-r1-other", ""), "", false},
		{"aws, attached", "aws", `gt_aws_volumes_delete sd-gt-r1-shop`, "FAKE_VOLUMES=" + vol("sd-gt-r1-shop", `{"InstanceId":"i-1"}`), "is attached", false},
		{"gcp, the run's", "gcp", `gt_gcp_disk_delete sd-gt-r1-shop`, "FAKE_DISKS=" + disk(`{"setdrift.io/e2e-namespace":"sd-gt-r1-shop"}`, "[]"), "", true},
		{"gcp, gone", "gcp", `gt_gcp_disk_delete sd-gt-r1-shop`, "FAKE_DISKS=[]", "", false},
		{"gcp, another run", "gcp", `gt_gcp_disk_delete sd-gt-r2-shop`, "FAKE_DISKS=" + disk(`{"setdrift.io/e2e-namespace":"sd-gt-r2-shop"}`, "[]"), "isnt a namespace of run r1", false},
		{"gcp, undescribed", "gcp", `gt_gcp_disk_delete sd-gt-r1-shop`, "FAKE_DISKS=" + disk("", "[]"), "isnt described with the run's namespace", false},
		{"gcp, used", "gcp", `gt_gcp_disk_delete sd-gt-r1-shop`, "FAKE_DISKS=" + disk(`{"setdrift.io/e2e-namespace":"sd-gt-r1-shop"}`, `["instances/vm"]`), "used by a VM", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, errOut, ok, calls := fakeRun(t, tc.cloud, "gt_run=r1\n"+tc.body, tc.env)
			deleted := false
			for _, c := range calls {
				deleted = deleted || strings.Contains(c, "delete")
			}
			if deleted != tc.deletes || ok != (tc.want == "") || !strings.Contains(errOut, tc.want) {
				t.Errorf("ok %v, deleted %v, want deleted %v and %q: %s\n%s", ok, deleted, tc.deletes, tc.want, errOut, strings.Join(calls, "\n"))
			}
		})
	}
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

// check the deadline's fact names what the probe couldnt read
func TestProbeFactNamesTheCause(t *testing.T) {
	out, errOut, _, _ := fakeRun(t, "gcp", `gt_lib=lib gt=true
gt_probe gcp private-link "$gt_work/kc" ns service/shop 0 "$gt_work/f.json" lb/a source "" m.yaml
cat "$gt_work/f.json"`, "BREAK_AT=5")
	if !strings.Contains(out, `"error"`) || !strings.Contains(out, "couldnt read") {
		t.Errorf("the fact names no cause: %s\n%s", out, errOut)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
