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
	"sync"
	"testing"
)

// gtTemp is a folder for the test binary of gt, made and removed by TestMain
var gtTemp string

// TestMain makes the folder gt is built into, runs the tests and removes it
func TestMain(m *testing.M) {
	var err error
	if gtTemp, err = os.MkdirTemp("", "gt-test-"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(gtTemp)
	os.Exit(code)
}

// gtBuilt builds gt once for the probes that read a manifest's kinds with it
var gtBuilt = sync.OnceValues(func() (string, error) {
	p := filepath.Join(gtTemp, "gt")
	out, err := exec.Command("go", "build", "-o", p, "./compare/cmd/gt").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("go build: %v\n%s", err, out)
	}
	return p, nil
})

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
disk=/subscriptions/0000-1111/resourceGroups/shop-nodes-rg/providers/Microsoft.Compute/disks/pvc-1
case $args in
  *"-o jsonpath={.spec.volumeName}"*) echo pvc-1 ;;
  *"-o jsonpath={.spec.nodeName}"*) echo aks-system-0 ;;
  *"-o jsonpath={.spec.csi.volumeHandle}"*) echo "${FAKE_HANDLE:-$disk}" ;;
  *"persistentvolumeclaim/shop -o json --ignore-not-found"*)
    # the teardown's read of the claim, Bound with its volume, still Pending with a node picked or none, gone, or a read that fails
    case ${FAKE_TD_CLAIM:-bound} in
      bound) echo '{"metadata":{"uid":"u1"},"spec":{"volumeName":"pvc-1"},"status":{"phase":"Bound"}}' ;;
      pending) echo '{"metadata":{"uid":"u1","annotations":{"volume.kubernetes.io/selected-node":"aks-system-0"}},"spec":{},"status":{"phase":"Pending"}}' ;;
      unpicked) echo '{"metadata":{"uid":"u1"},"spec":{},"status":{"phase":"Pending"}}' ;;
      gone) ;;
      *) echo "Unable to connect to the server" >&2; exit 1 ;;
    esac
    ;;
  *"get pv pvc-u1 -o json --ignore-not-found"*)
    # the volume a provision still running makes after the claim's delete, there from the second read on
    if [[ $FAKE_LATE == pv && $(grep -c 'get pv pvc-u1 ' "$FAKE_LOG") -ge 2 ]]; then
      echo "{\"metadata\":{\"name\":\"pvc-u1\"},\"spec\":{\"csi\":{\"volumeHandle\":\"$disk\"}}}"
    fi
    ;;
  *"reason=ProvisioningSucceeded -o json"*)
    if [[ $FAKE_LATE == event ]]; then echo '{"items":[{"message":"Successfully provisioned volume pvc-u1"}]}'; else echo '{"items":[]}'; fi ;;
  *"involvedObject.kind=PersistentVolumeClaim,involvedObject.name=shop,involvedObject.uid=u1 -o json"*)
    echo "{\"items\":[{\"reason\":\"${FAKE_EVENT:-WaitForFirstConsumer}\",\"involvedObject\":{\"uid\":\"${FAKE_EVENT_UID:-u1}\"}}]}" ;;
  *"reason=FailedAttachVolume -o json"*) echo "{\"items\":[{\"message\":\"${FAKE_ATTACH:-}\"}]}" ;;
  *"get persistentvolumeclaim/shop -o json"*) echo "{\"metadata\":{\"uid\":\"u1\"},\"spec\":{\"storageClassName\":\"$FAKE_CLASS\",\"volumeName\":\"${FAKE_VOLUME-pvc-1}\",\"resources\":{\"requests\":{\"storage\":\"4Gi\"}}},\"status\":{\"phase\":\"${FAKE_PHASE:-Pending}\"}}" ;;
  *"get storageclass -o json"*) echo '{"items":[{"metadata":{"name":"shop-aws"},"provisioner":"ebs.csi.aws.com","parameters":{"type":"gp3","iops":"4000"}},
    {"metadata":{"name":"shop-azure"},"provisioner":"disk.csi.azure.com","parameters":{"skuName":"PremiumV2_LRS","DiskIOPSReadWrite":"3000"}},
    {"metadata":{"name":"shop-gcp"},"provisioner":"pd.csi.storage.gke.io","parameters":{"type":"hyperdisk-balanced"}}]}' ;;
  *"get storageclass sd-gt-r1-shop-gp3 -o json"*) if [[ -n ${FAKE_CLASS_JSON:-} ]]; then echo "$FAKE_CLASS_JSON"; else echo '{"metadata":{"name":"sd-gt-r1-shop-gp3","labels":{"setdrift.io/e2e-namespace":"sd-gt-r1-shop"}},"provisioner":"disk.csi.azure.com",
    "parameters":{"skuName":"PremiumV2_LRS"},"reclaimPolicy":"Delete","volumeBindingMode":"WaitForFirstConsumer"}'; fi ;;
  *"create --dry-run=server -o json"*) echo '{"spec":{"storageClassName":"managed-csi"}}' ;;
  *"apply -f -"*) ;;
  *"get pod/sd-gt-consumer -o json"*) echo "{\"spec\":{\"nodeName\":\"aks-system-0\"},\"status\":{\"phase\":\"${FAKE_POD_PHASE:-Running}\"}}" ;;
  *"get pv pvc-1 -o json"*) echo "{\"spec\":{\"csi\":{\"driver\":\"disk.csi.azure.com\",\"volumeHandle\":\"${FAKE_HANDLE:-$disk}\"},\"persistentVolumeReclaimPolicy\":\"Delete\"}}" ;;
  *"get node aks-system-0 -o json"*) echo "{\"metadata\":{\"labels\":{\"topology.kubernetes.io/zone\":\"0\"}},\"spec\":{\"providerID\":\"${FAKE_PROVIDER:-azure:///subscriptions/0000-1111/resourceGroups/shop-nodes-rg/providers/Microsoft.Compute/virtualMachineScaleSets/aks-system-1-vmss/virtualMachines/0}\"}}" ;;
  *"vmss show"* | *"vm show --ids"*) echo "{\"storageProfile\":{\"dataDisks\":[{\"lun\":0,\"name\":\"pvc-1\",\"caching\":\"None\",\"managedDisk\":{\"id\":\"${FAKE_ATTACHED:-${FAKE_HANDLE:-$disk}}\"}}]}}" ;;
  *"disk show --ids"*)
    case ${FAKE_DISK:-there} in
      gone) echo "ERROR: (ResourceNotFound) The Resource 'Microsoft.Compute/disks/pvc-1' under resource group 'shop-nodes-rg' was not found." >&2; exit 3 ;;
      broken) echo "ERROR: The client does not have authorization" >&2; exit 1 ;;
      # not founds that arent the disk's own, a wrong subscription, a wrong group, another disk
      subgone) echo "ERROR: (SubscriptionNotFound) The subscription '0000-1111' could not be found." >&2; echo "Code: SubscriptionNotFound" >&2; exit 3 ;;
      rggone) echo "ERROR: (ResourceGroupNotFound) Resource group 'shop-nodes-rg' could not be found." >&2; echo "Code: ResourceGroupNotFound" >&2; exit 3 ;;
      otherdisk) echo "ERROR: (ResourceNotFound) The Resource 'Microsoft.Compute/disks/pvc-2' under resource group 'shop-nodes-rg' was not found." >&2; exit 3 ;;
      bare) echo "ERROR: NotFound" >&2; exit 3 ;;
      # a made-up subscription id, put together here so no scanner takes it for a real one, which the diagnostics must redact
      *) echo "{\"id\":\"/subscriptions/$(printf '%s-%s' 0a1b2c3d-0000-1111-2222 333344445555)/resourceGroups/shop-nodes-rg/providers/Microsoft.Compute/disks/pvc-1\",\"sku\":{\"name\":\"PremiumV2_LRS\"},\"diskIopsReadWrite\":3000,\"diskMBpsReadWrite\":125}" ;;
    esac
    ;;
  # the discovery the kind-served probe reads, a cluster serving BackendConfig, or with FAKE_SERVED=group none of its group, =kind its group but not it
  *"get --raw /apis/cloud.google.com/v1"*)
    if [[ ${FAKE_SERVED:-} == kind ]]; then echo '{"kind":"APIResourceList","resources":[{"name":"frontendconfigs","kind":"FrontendConfig"},{"name":"frontendconfigs/status","kind":"BackendConfig"}]}'
    else echo '{"kind":"APIResourceList","resources":[{"name":"backendconfigs","kind":"BackendConfig"}]}'; fi ;;
  *"get --raw /apis"*)
    if [[ ${FAKE_SERVED:-} == group ]]; then echo '{"kind":"APIGroupList","groups":[{"versions":[{"groupVersion":"apps/v1"}]}]}'
    else echo '{"kind":"APIGroupList","groups":[{"versions":[{"groupVersion":"apps/v1"}]},{"versions":[{"groupVersion":"cloud.google.com/v1"}]}]}'; fi ;;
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
  *"account show --query id"*) echo '"0000-1111"' ;;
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
	gt, err := gtBuilt()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// the manifest the probes are given, the kind-served probe reads its kinds
	if err := os.WriteFile(filepath.Join(dir, "m.yaml"), []byte("apiVersion: cloud.google.com/v1\nkind: BackendConfig\nmetadata:\n  name: shop\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"kubectl", "aws", "az", "gcloud", "dig"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(fakeCloud), 0o700); err != nil { //#nosec G306 -- a fake the test runs
			t.Fatal(err)
		}
	}
	src := `set -uo pipefail
source ../e2e-lib.sh
source lib/kube.sh
source lib/capture.sh
source lib/probe-` + cloud + `.sh
eval "$(sed -n '/^gt_cluster_up() {/,/^}/p;/^gt_read_caps() {/,/^}/p' run.sh)"
sleep() { :; }
gt_work=` + dir + ` gt=` + gt + `
: >"$gt_work/kc"
` + body
	log := filepath.Join(dir, "calls.log")
	cmd := exec.Command("bash", "-c", src)
	cmd.Env = append(os.Environ(), append([]string{"PATH=" + dir + ":" + os.Getenv("PATH"), "FAKE_LOG=" + log, "FIXTURE_GCP_PROJECT=shop", "E2E_RETRY_SECONDS=1"}, env...)...)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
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
` + fn + ` "$gt_work/kc" ` + ns + ` ` + object + ` "$gt_work/m.yaml"`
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

// check the storage-class probe reads the claim's events, and reads again while the claim's class is there and the cluster shows no binding for it yet
func TestStorageClassWaitsForBinding(t *testing.T) {
	for _, tc := range []struct {
		name, class, event, uid string
		ok                      bool
	}{
		{"held for a Pod", "shop-aws", "WaitForFirstConsumer", "u1", true},
		{"provisioning", "shop-aws", "ExternalProvisioning", "u1", true},
		{"nothing yet", "shop-aws", "Unrelated", "u1", false},
		// an event about another object, which the uid filter should have kept out, never says how this claim binds
		{"an event of another object", "shop-aws", "WaitForFirstConsumer", "u2", false},
		{"a class that isnt there", "gp3", "ProvisioningFailed", "u1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, errOut, ok, _ := fakeRun(t, "aws", "probe_storage_class \"$gt_work/kc\" sd-gt-r1-shop persistentvolumeclaim/shop", "FAKE_CLASS="+tc.class, "FAKE_EVENT="+tc.event,
				"FAKE_EVENT_UID="+tc.uid, "FAKE_VOLUME=")
			if ok != tc.ok || (!ok && !strings.Contains(errOut, "isnt seen yet")) || (ok && !strings.Contains(out, `"reason":"`+tc.event+`","type":null,"count":null,"uid":"u1"`)) {
				t.Errorf("ok %v, want %v: %s %s", ok, tc.ok, out, errOut)
			}
		})
	}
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
		{"a disk of another group", "sd-gt-r1-shop", "sd-gt-r1-shop-gp3", good, "/subscriptions/0000-1111/resourceGroups/shop-nodes-rg2/providers/Microsoft.Compute/disks/pvc-1", "isnt a disk of the fixture's node resource group", true},
		{"a disk of another subscription", "sd-gt-r1-shop", "sd-gt-r1-shop-gp3", good, "/subscriptions/9999-1111/resourceGroups/shop-nodes-rg/providers/Microsoft.Compute/disks/pvc-1", "isnt in the fixture's subscription", true},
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
// failing the fact when the disk stayed or couldnt be read, and taking only Azure's ResourceNotFound for the disk's own id as gone,
// never a wrong subscription's, a wrong group's, another disk's or a bare NotFound
func TestStorageProvisionEnd(t *testing.T) {
	for _, tc := range []struct{ disk, after, err string }{
		{"gone", "NotFound", ""},
		{"there", "present", "reclaim Delete didnt take it"},
		{"broken", "unread", "the disk couldnt be read after the teardown"},
		{"subgone", "unread", "the disk couldnt be read after the teardown"},
		{"rggone", "unread", "the disk couldnt be read after the teardown"},
		{"otherdisk", "unread", "the disk couldnt be read after the teardown"},
		{"bare", "unread", "the disk couldnt be read after the teardown"},
	} {
		t.Run(tc.disk, func(t *testing.T) {
			t.Parallel()
			out, errOut, ok, calls := provisionEnd(t, `{"case":"c","raw":{"claim":{}}}`, "FAKE_DISK="+tc.disk)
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

// check the teardown never reads an unknown as no disk: a claim with no volume when it starts is watched after its delete for a late volume or a
// ProvisioningSucceeded event, a claim that was Bound or provisioned with no disk id found fails, and a claim it couldnt read fails
func TestStorageProvisionEndUnknown(t *testing.T) {
	const bound = `{"case":"c","raw":{"claim":{"status":{"phase":"Bound"}}}}`
	const handle = `{"case":"c","raw":{"claim":{"status":{"phase":"Bound"},"spec":{"volumeName":"pvc-1"}},"pv":{"spec":{"csi":{"volumeHandle":"/subscriptions/0000-1111/resourceGroups/shop-nodes-rg/providers/Microsoft.Compute/disks/pvc-1"}}}}}`
	for _, tc := range []struct {
		name, fact, after, err string
		env                    []string
		lateReads              int
		readsDisk              bool
	}{
		{"a volume that comes after the claim's delete", `{"case":"c","raw":{}}`, "NotFound", "", []string{"FAKE_TD_CLAIM=pending", "FAKE_LATE=pv", "FAKE_DISK=gone"}, 2, true},
		{"a provision with no volume to read", `{"case":"c","raw":{}}`, "unread", "no disk id was found", []string{"FAKE_TD_CLAIM=pending", "FAKE_LATE=event"}, 3, false},
		{"a claim no node was picked for", `{"case":"c","raw":{}}`, "none", "", []string{"FAKE_TD_CLAIM=unpicked"}, 3, false},
		{"a claim no node was picked for that provisions late", `{"case":"c","raw":{}}`, "NotFound", "", []string{"FAKE_TD_CLAIM=unpicked", "FAKE_LATE=pv", "FAKE_DISK=gone"}, 2, true},
		{"a Bound claim gone with no disk id", bound, "unread", "no disk id was found", []string{"FAKE_TD_CLAIM=gone"}, 0, false},
		{"a Bound claim the probe read the handle of", handle, "NotFound", "", []string{"FAKE_TD_CLAIM=gone", "FAKE_DISK=gone"}, 0, true},
		{"a claim that couldnt be read", `{"case":"c","raw":{}}`, "none", "couldnt read the claim", []string{"FAKE_TD_CLAIM=broken"}, 0, false},
		{"a fact that couldnt be read", `not json`, "", "", []string{"FAKE_TD_CLAIM=unpicked"}, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, errOut, ok, calls := provisionEnd(t, tc.fact, append(tc.env, "FAKE_DEADLINE=30")...)
			// the disk reads that count are the teardown's, after the claim's delete, the diagnostics read it before
			late, disk, deleted := 0, false, false
			for _, c := range calls {
				deleted = deleted || strings.Contains(c, "delete persistentvolumeclaim/shop")
				if strings.Contains(c, "get pv pvc-u1 -o json") {
					late++
				}
				disk = disk || (deleted && strings.Contains(c, "disk show"))
			}
			if tc.fact == "not json" {
				if ok || !strings.Contains(errOut, "couldnt read the fact") && !strings.Contains(errOut, "couldnt write the teardown") {
					t.Errorf("a fact it couldnt read passed: %v %s %s", ok, out, errOut)
				}
				return
			}
			if !strings.Contains(out, `"disk_after_delete":"`+tc.after+`"`) || ok != (tc.err == "") || (tc.err != "" && !strings.Contains(out, tc.err)) ||
				late != tc.lateReads || disk != tc.readsDisk {
				t.Errorf("ok %v, %d late reads, read the disk %v, want %s %q %d %v: %s %s\n%s", ok, late, disk, tc.after, tc.err, tc.lateReads, tc.readsDisk, out, errOut, strings.Join(calls, "\n"))
			}
		})
	}
}

// provisionEnd runs gt_az_provision_end on the fake cloud with the fact given, and gives back the fact after it, the diagnostics' subscription count and files
func provisionEnd(t *testing.T, fact string, env ...string) (stdout, stderr string, ok bool, calls []string) {
	t.Helper()
	body := `gt_run=r1
gt=$gt_work/gt
printf '#!/bin/sh\necho %s\n' "${FAKE_DEADLINE:-0}" >"$gt" && chmod +x "$gt"
cat >"$gt_work/fact.json" <<'FACT'
` + fact + `
FACT
gt_az_provision_end "$gt_work/kc" sd-gt-r1-shop persistentvolumeclaim/shop 2026-12-30T00:00:00Z "$gt_work/fact.json" "$gt_work/diag"
rc=$?
cat "$gt_work/fact.json"
grep -c '0a1b2c3d' "$gt_work/diag/disk.json"
ls "$gt_work/diag" | tr '\n' ' '
exit $rc`
	return fakeRun(t, "azure", body, env...)
}

// check the storage-provision probe waits out a failed attach, as Premium SSD v2's background copy to the node's zone can cause, saying so and reading again,
// reads the disk's caching only from the VM of the Pod's node in the fixture's node resource group, and waits while that VM hasnt attached the disk
func TestStorageProvisionAttach(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		env        []string
		ok         bool
	}{
		{"a scale set instance", "", nil, true},
		{"a VM", "", []string{"FAKE_PROVIDER=azure:///subscriptions/0000-1111/resourceGroups/shop-nodes-rg/providers/Microsoft.Compute/virtualMachines/aks-system-0"}, true},
		{"an attach that failed", "its attach failed and is tried again: AttachVolume.Attach failed", []string{"FAKE_POD_PHASE=Pending", "FAKE_ATTACH=AttachVolume.Attach failed for volume pvc-1"}, false},
		{"a Pod not Running yet", "the consumer Pod isnt Running yet", []string{"FAKE_POD_PHASE=Pending"}, false},
		{"a VM of another group", "isnt a VM of the fixture's node resource group", []string{"FAKE_PROVIDER=azure:///subscriptions/0000-1111/resourceGroups/MC_other/providers/Microsoft.Compute/virtualMachines/x"}, false},
		{"a scale set instance of another subscription", "isnt in the fixture's subscription", []string{"FAKE_PROVIDER=azure:///subscriptions/9999-1111/resourceGroups/shop-nodes-rg/providers/Microsoft.Compute/virtualMachineScaleSets/aks-system-1-vmss/virtualMachines/0"}, false},
		{"a VM of another subscription", "isnt in the fixture's subscription", []string{"FAKE_PROVIDER=azure:///subscriptions/9999-1111/resourceGroups/shop-nodes-rg/providers/Microsoft.Compute/virtualMachines/aks-system-0"}, false},
		{"a disk the VM hasnt attached", "isnt attached to the consumer Pod's node yet", []string{"FAKE_ATTACHED=/subscriptions/0000-1111/resourceGroups/shop-nodes-rg/providers/Microsoft.Compute/disks/pvc-2"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := append([]string{"FAKE_CLASS=sd-gt-r1-shop-gp3", "FAKE_PHASE=Bound"}, tc.env...)
			out, errOut, ok, calls := fakeRun(t, "azure", "gt_run=r1\nprobe_storage_provision \"$gt_work/kc\" sd-gt-r1-shop persistentvolumeclaim/shop", env...)
			if ok != tc.ok || !strings.Contains(errOut, tc.want) || (ok && !strings.Contains(out, `"caching":"None"`)) {
				t.Errorf("ok %v, want %v %q: %s %s\n%s", ok, tc.ok, tc.want, out, errOut, strings.Join(calls, "\n"))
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
	// the two discovery reads come first, the dry-run third
	out, errOut, ok, _ := fakeRun(t, "aws", `probe_kind_served "$gt_work/kc" ns backendconfig/shop "$gt_work/m.yaml"`, "BREAK_AT=3", "FAKE_SAY=password="+fakeSecret)
	_, raw, found := strings.Cut(errOut, "its output is in ")
	if ok || !found {
		t.Fatalf("a dry-run that didnt run passed or named no file: %s\n%s", out, errOut)
	}
	if strings.Contains(out+errOut, fakeSecret) {
		t.Errorf("the output holds what kubectl said: %s\n%s", out, errOut)
	}
	checkRaw(t, strings.TrimSpace(raw), "")
}

// check the kind-served probe reads not served from the cluster's discovery, a group it doesnt serve or a kind its group doesnt list,
// a subresource naming the kind not counting, and runs no dry-run then, and reads served, with the dry-run, when discovery lists the kind
func TestKindServedReadsDiscovery(t *testing.T) {
	for how, want := range map[string]string{"group": `{"discovery":[{"apiVersion":"cloud.google.com/v1","kind":"BackendConfig","served":false}]}`,
		"kind": `{"discovery":[{"apiVersion":"cloud.google.com/v1","kind":"BackendConfig","served":false}]}`,
		"":     `{"discovery":[{"apiVersion":"cloud.google.com/v1","kind":"BackendConfig","served":true}],"dry_run_exit":0,"dry_run_output":""}`} {
		out, errOut, ok, calls := fakeRun(t, "gcp", `probe_kind_served "$gt_work/kc" ns backendconfig/shop "$gt_work/m.yaml"`, "FAKE_SERVED="+how)
		if !ok || strings.TrimSpace(out) != want {
			t.Errorf("FAKE_SERVED=%q gave %v %s, want %s\n%s", how, ok, out, want, errOut)
		}
		dry := strings.Contains(strings.Join(calls, "\n"), "--dry-run=server")
		if dry != (how == "") {
			t.Errorf("FAKE_SERVED=%q ran a dry-run %v, want %v", how, dry, how == "")
		}
	}
}

// check the overlay apply of a kind-served run leaves out the kinds the target doesnt serve, by discovery, and applies nothing for an empty overlay,
// while a run of another probe applies the overlay as it is
func TestOverlayLeavesOutUnservedKinds(t *testing.T) {
	body := `gt_run=abcd1234
mkdir -p "$gt_work/t"
printf 'apiVersion: cloud.google.com/v1\nkind: BackendConfig\nmetadata:\n  name: shop\n  namespace: sd-gt-abcd1234-a\n' >"$gt_work/t/o.yaml"
printf 'resources: [o.yaml]\n' >"$gt_work/t/kustomization.yaml"
kubectl() { if [[ $1 == kustomize ]]; then cat "$2/o.yaml"; else command kubectl "$@"; fi; }
gt_apply_overlay "$gt_work/kc" "$gt_work/t" sd-gt-abcd1234-a sd-gt-abcd1234-a-b "$PROBE"`
	for name, tc := range map[string]struct {
		probe, served string
		apply         bool
	}{
		"kind-served, not served": {"kind-served", "group", false},
		"kind-served, served":     {"kind-served", "", true},
		"another probe":           {"lb-exposure", "group", true},
	} {
		_, errOut, ok, calls := fakeRun(t, "gcp", body, "PROBE="+tc.probe, "FAKE_SERVED="+tc.served)
		applied := strings.Contains(strings.Join(calls, "\n"), "apply --server-side")
		if !ok || applied != tc.apply {
			t.Errorf("%s: ok %v, applied %v, want applied %v\n%s\n%s", name, ok, applied, tc.apply, strings.Join(calls, "\n"), errOut)
		}
		if !tc.apply && !strings.Contains(errOut, "nothing is applied") {
			t.Errorf("%s: it didnt say nothing is applied: %s", name, errOut)
		}
	}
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
