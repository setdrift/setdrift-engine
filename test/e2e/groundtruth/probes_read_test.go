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
disk=/subscriptions/0000-1111/resourceGroups/MC_shop/providers/Microsoft.Compute/disks/pvc-1
case $args in
  *"-o jsonpath={.spec.volumeName}"*) echo pvc-1 ;;
  *"-o jsonpath={.spec.nodeName}"*) echo aks-system-0 ;;
  *"-o jsonpath={.spec.csi.volumeHandle}"*) echo "${FAKE_HANDLE:-$disk}" ;;
  *"get persistentvolumeclaim/shop -o json"*) echo "{\"spec\":{\"storageClassName\":\"$FAKE_CLASS\",\"volumeName\":\"pvc-1\",\"resources\":{\"requests\":{\"storage\":\"4Gi\"}}},\"status\":{\"phase\":\"${FAKE_PHASE:-Pending}\"}}" ;;
  *"get storageclass -o json"*) echo '{"items":[{"metadata":{"name":"shop-aws"},"provisioner":"ebs.csi.aws.com","parameters":{"type":"gp3","iops":"4000"}},
    {"metadata":{"name":"shop-azure"},"provisioner":"disk.csi.azure.com","parameters":{"skuName":"PremiumV2_LRS","DiskIOPSReadWrite":"3000"}},
    {"metadata":{"name":"shop-gcp"},"provisioner":"pd.csi.storage.gke.io","parameters":{"type":"hyperdisk-balanced"}}]}' ;;
  *"get storageclass sd-gt-r1-shop-gp3 -o json"*) if [[ -n ${FAKE_CLASS_JSON:-} ]]; then echo "$FAKE_CLASS_JSON"; else echo '{"metadata":{"name":"sd-gt-r1-shop-gp3","labels":{"setdrift.io/e2e-namespace":"sd-gt-r1-shop"}},"provisioner":"disk.csi.azure.com",
    "parameters":{"skuName":"PremiumV2_LRS"},"reclaimPolicy":"Delete","volumeBindingMode":"WaitForFirstConsumer"}'; fi ;;
  *"create --dry-run=server -o json"*) echo '{"spec":{"storageClassName":"managed-csi"}}' ;;
  *"apply -f -"*) ;;
  *"get pod/sd-gt-consumer -o json"*) echo '{"spec":{"nodeName":"aks-system-0"},"status":{"phase":"Running"}}' ;;
  *"get pv pvc-1 -o json"*) echo "{\"spec\":{\"csi\":{\"driver\":\"disk.csi.azure.com\",\"volumeHandle\":\"${FAKE_HANDLE:-$disk}\"},\"persistentVolumeReclaimPolicy\":\"Delete\"}}" ;;
  *"get node aks-system-0 -o json"*) echo '{"metadata":{"labels":{"topology.kubernetes.io/zone":"0"}}}' ;;
  *"disk show --ids"*)
    case ${FAKE_DISK:-there} in
      gone) echo "ERROR: (ResourceNotFound) The Resource 'Microsoft.Compute/disks/pvc-1' under resource group 'MC_shop' was not found." >&2; exit 3 ;;
      broken) echo "ERROR: The client does not have authorization" >&2; exit 1 ;;
      # a made-up subscription id, put together here so no scanner takes it for a real one, which the diagnostics must redact
      *) echo "{\"id\":\"/subscriptions/$(printf '%s-%s' 0a1b2c3d-0000-1111-2222 333344445555)/resourceGroups/MC_shop/providers/Microsoft.Compute/disks/pvc-1\",\"sku\":{\"name\":\"PremiumV2_LRS\"},\"diskIopsReadWrite\":3000,\"diskMBpsReadWrite\":125}" ;;
    esac
    ;;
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
		"probe_ingress_class", "probe_components", "probe_finalizer", "probe_kind_served", "probe_storage_class", "probe_storage_provision", "gt_versions"}
	for cloud, caps := range map[string]string{"aws": "gt_aws_caps", "azure": "gt_azure_caps", "gcp": "gt_gcp_caps"} {
		for _, fn := range append(probes, caps) {
			// gt_azure_caps reads nothing
			// the storage-provision probe runs on setdrift-fixture only, see checkProvisions in compare/case.go
			if fn == "gt_azure_caps" || (fn == "probe_storage_provision" && cloud != "azure") {
				continue
			}
			t.Run(cloud+"/"+fn, func(t *testing.T) {
				t.Parallel()
				object := "service/shop"
				if fn == "probe_ingress_exposure" || fn == "probe_ingress_class" {
					object = "ingress/shop"
				}
				ns := "ns"
				env := []string{"FAKE_CLASS=shop-" + cloud}
				if fn == "probe_storage_class" || fn == "probe_storage_provision" {
					object, ns = "persistentvolumeclaim/shop", "sd-gt-r1-shop"
				}
				if fn == "probe_storage_provision" {
					env = []string{"FAKE_CLASS=sd-gt-r1-shop-gp3", "FAKE_PHASE=Bound"}
				}
				body := `gt_run=r1
` + fn + ` "$gt_work/kc" ` + ns + ` ` + object + ` m.yaml`
				if fn == "gt_gcp_caps" {
					body = fn
				}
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
	// an apply whose output is dropped has only its exit to answer with
	if strings.Contains(call, "apply -f -") {
		return how == "fail" || how == "partial"
	}
	// a dry-run that succeeds is the answer, whatever it prints, but for the class it admitted a claim with, which the probe reads
	return how == "fail" || how == "partial" || !strings.Contains(call, "--dry-run=server") || fn == "probe_storage_class"
}

// check the storage-provision probe applies its consumer Pod only for a claim of the run's own translated Azure Disk class that waits and deletes,
// and reads only a disk of the fixture's node resource group
func TestStorageProvisionRefuses(t *testing.T) {
	good := `{"metadata":{"name":"sd-gt-r1-shop-gp3","labels":{"setdrift.io/e2e-namespace":"sd-gt-r1-shop"}},"provisioner":"disk.csi.azure.com","reclaimPolicy":"Delete","volumeBindingMode":"WaitForFirstConsumer"}`
	for _, tc := range []struct {
		name, ns, class, classJSON, handle, want string
		applies                                  bool
	}{
		{"the run's class", "sd-gt-r1-shop", "sd-gt-r1-shop-gp3", good, "", "", true},
		{"a namespace of another run", "sd-gt-r2-shop", "sd-gt-r1-shop-gp3", good, "", "only a claim of a namespace of run r1", false},
		{"a class of the cluster", "sd-gt-r1-shop", "managed-csi-premium-v2", good, "", "not one the run applied", false},
		{"a class that keeps its disk", "sd-gt-r1-shop", "sd-gt-r1-shop-gp3", strings.Replace(good, `"Delete"`, `"Retain"`, 1), "", "deletes its disk", false},
		{"a class that binds at once", "sd-gt-r1-shop", "sd-gt-r1-shop-gp3", strings.Replace(good, "WaitForFirstConsumer", "Immediate", 1), "", "waits for a Pod", false},
		{"a class of another namespace", "sd-gt-r1-shop", "sd-gt-r1-shop-gp3", strings.Replace(good, `"sd-gt-r1-shop"}`, `"sd-gt-r1-other"}`, 1), "", "of sd-gt-r1-shop", false},
		{"a class of another driver", "sd-gt-r1-shop", "sd-gt-r1-shop-gp3", strings.Replace(good, "disk.csi.azure.com", "file.csi.azure.com", 1), "", "Azure Disk class", false},
		{"a disk of another group", "sd-gt-r1-shop", "sd-gt-r1-shop-gp3", good, "/subscriptions/0000-1111/resourceGroups/MC_shop2/providers/Microsoft.Compute/disks/pvc-1", "isnt a disk of the fixture's node resource group", true},
		{"a disk of the fixture's own group", "sd-gt-r1-shop", "sd-gt-r1-shop-gp3", good, "/subscriptions/0000-1111/resourceGroups/setdrift-fixtures-rg/providers/Microsoft.Compute/disks/pvc-1", "isnt a disk of the fixture's node resource group", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := []string{"FAKE_CLASS=" + tc.class, "FAKE_PHASE=Bound", "FAKE_CLASS_JSON=" + strings.Replace(tc.classJSON, "sd-gt-r1-shop-gp3", tc.class, 1)}
			if tc.handle != "" {
				env = append(env, "FAKE_HANDLE="+tc.handle)
			}
			out, errOut, ok, calls := fakeRun(t, "azure", "gt_run=r1\nprobe_storage_provision \"$gt_work/kc\" "+tc.ns+" persistentvolumeclaim/shop", env...)
			applied, read := false, false
			for _, c := range calls {
				applied = applied || strings.Contains(c, "apply -f -")
				read = read || strings.Contains(c, "disk show")
			}
			if ok != (tc.want == "") || !strings.Contains(errOut, tc.want) || applied != tc.applies || (read && tc.want != "") {
				t.Errorf("ok %v, applied %v, read the disk %v, want %q: %s %s\n%s", ok, applied, read, tc.want, out, errOut, strings.Join(calls, "\n"))
			}
		})
	}
}

// check the storage-provision teardown keeps the diagnostics, redacted, deletes the Pod and the claim, and writes whether the disk went into the fact,
// failing the fact when the disk stayed or couldnt be read
func TestStorageProvisionEnd(t *testing.T) {
	for _, tc := range []struct{ disk, after, err string }{
		{"gone", "NotFound", ""},
		{"there", "present", "reclaim Delete didnt take it"},
		{"broken", "unread", "the disk couldnt be read after the teardown"},
	} {
		t.Run(tc.disk, func(t *testing.T) {
			t.Parallel()
			body := `gt_run=r1
gt=$gt_work/gt
printf '#!/bin/sh\necho 0\n' >"$gt" && chmod +x "$gt"
echo '{"case":"c","raw":{"claim":{}}}' >"$gt_work/fact.json"
gt_az_provision_end "$gt_work/kc" sd-gt-r1-shop persistentvolumeclaim/shop 2026-12-30T00:00:00Z "$gt_work/fact.json" "$gt_work/diag"
rc=$?
cat "$gt_work/fact.json"
grep -c '0a1b2c3d' "$gt_work/diag/disk.json"
ls "$gt_work/diag" | tr '\n' ' '
exit $rc`
			out, errOut, ok, calls := fakeRun(t, "azure", body, "FAKE_DISK="+tc.disk)
			joined := strings.Join(calls, "\n")
			for _, want := range []string{"delete pod/sd-gt-consumer", "delete persistentvolumeclaim/shop", "wait --for=delete pv/pvc-1", "describe pod,pvc", "get volumeattachment", "logs -l app=csi-azuredisk-controller"} {
				if !strings.Contains(joined, want) {
					t.Errorf("no %q among the calls:\n%s", want, joined)
				}
			}
			for _, want := range []string{`"disk_after_delete":"` + tc.after + `"`, "objects.yaml", "events.txt", "nodes.txt", "classes.yaml", "volumeattachments.json"} {
				if !strings.Contains(out, want) {
					t.Errorf("no %q in %s %s", want, out, errOut)
				}
			}
			if tc.disk == "there" && !strings.Contains(out, "\n0\n") {
				t.Errorf("the diagnostics kept the subscription id: %s", out)
			}
			if ok != (tc.err == "") || (tc.err != "" && !strings.Contains(out, tc.err)) {
				t.Errorf("ok %v, want the error %q: %s %s", ok, tc.err, out, errOut)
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
