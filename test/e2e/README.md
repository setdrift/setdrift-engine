# End-to-end tests on EKS

A disposable EKS Auto Mode cluster to run `setdrift export` and `verify`
against real clusters. It is created on demand and torn down automatically
after two hours without use.

| File | What it is |
|---|---|
| [eks-cluster.yaml](eks-cluster.yaml) | The cluster stack: VPC, cluster and node roles, metrics-server, and access entries for an admin, a cluster-wide reader and a one-namespace reader, plus a Pod Identity role for External Secrets Operator |
| [reaper.yaml](reaper.yaml) | Deployed once per account and region. A Lambda that runs every 15 minutes, deletes cluster stacks idle past `IdleMinutes`, and cleans up what the cluster's controllers left outside CloudFormation (load balancers, security groups, network interfaces, EBS volumes, test secrets) |
| [cluster.sh](cluster.sh) | Creates, waits for, keeps alive and tears down the cluster |
| [restore.sh](restore.sh) | The restore experiment: exports the cluster and follows the RESTORE.md it writes into a second e2e cluster, then checks the result (`make e2e-restore`) |
| [populate.sh](populate.sh) | Installs Argo CD, Flux and External Secrets Operator with real apps, a Helm release and the [fixtures](fixtures) |
| [translate.sh](translate.sh) | A translation run in one line, `translate.sh <path-to-export> --to <eks\|aks\|gke>`: creates a fresh target cluster, translates the export for it, follows the translation's RESTORE.md, runs verify and `diff --translation-dir` against the export's snapshot, and deletes the cluster however the run ends. The export can come from a cluster that's gone, like the one `aks.sh` or `gke.sh` keeps. Its steps are [translate-steps.sh](translate-steps.sh) |
| [aks.sh](aks.sh) | The AKS run: a two-node Standard tier AKS cluster in the resource group `setdrift-e2e-testing-rg`, the shared checks in [cloud-run.sh](cloud-run.sh), then cleanup however the run ends. See [AKS runs](#aks-runs) |
| [gke.sh](gke.sh) | The GKE run: a two-node zonal GKE Standard cluster named for the run, the shared checks, then cleanup however the run ends |
| [e2e-lib.sh](e2e-lib.sh) | What every script shares: retries by call class, the readiness gates, phases, diagnostics on failure, the teardown steps and the pinned inputs. See [How a run works](#how-a-run-works) |
| [e2e-lib-test.sh](e2e-lib-test.sh) | Tests the library without a cluster or a cloud |
| [footprint.sh](footprint.sh) | SetDrift's footprint on the run's cluster, `footprint.sh begin\|mark\|end`: its pods, containers, Jobs and CronJobs, requests and limits, CPU and memory used (from metrics-server, sampled through the run), image sizes read from each registry's manifest, RBAC, other objects (Secrets only counted), where it sends data, and that it makes no cloud resources. `end` writes `footprint.json`, `footprint-diff.json` against the last run on the same cloud, and a table in `report.md`, and fails the run on an item over [footprint-budget.yaml](footprint-budget.yaml) or with nothing measuring it, an OOMKilled container, an RBAC wildcard or write, a pod with egress not limited, or anything an uninstall left in its namespace or on the cluster, warning at 80%; a measurement that fails is only a warning. aks.sh, gke.sh and split-cloud.sh begin it once the cluster is ready and end it in their cleanup, the agent and split steps mark the inventory after install, and on EKS `make e2e-ready` begins it and `make e2e-down` ends it. The math is in [footprint.py](footprint.py) |
| [footprint-test.sh](footprint-test.sh) | The footprint on a one-node kind cluster, `footprint-test.sh`: metrics-server, the Guarded install from the released images by digest against a stand-in ingest, four minutes of sampling, then checks of `footprint.json`. The cluster is deleted however the run ends |
| [footprint-unit-test.sh](footprint-unit-test.sh) | Tests footprint.sh and its budget without a cluster, with a stand-in `kubectl` |
| [preflight.sh](preflight.sh) | The free checks before any run spends anything, `preflight.sh aks\|gke\|eks\|all` |
| [selfcheck.sh](selfcheck.sh) | The agent's permission self-check on a one-node kind cluster: the chart's RBAC passes, and a Role granting one Secret by name or a binding to update Deployments is refused |
| [helm-postrender.sh](helm-postrender.sh) | The Helm post-renderer on a one-node kind cluster, `HELM3=<helm 3 binary> helm-postrender.sh`: Helm 3 runs `postrender.sh`, Helm 4 the plugin from its folder and from its archive, and every object of a small chart must carry `setdrift.io/chart-repo`. Each Helm gets its own plugin folder, and the cluster is deleted however the run ends |
| [inject-webhooks.sh](inject-webhooks.sh) | The cloud identity webhooks on a one-node kind cluster, `inject-webhooks.sh`: the real amazon-eks-pod-identity-webhook (IRSA, EKS Pod Identity and its workload identity socket) and the azure-workload-identity webhook mutate bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install`, and each Pod's export must have none of what they added, keep what the user set, and carry its info finding. It writes which field manager owns each field to `managers.txt` in the run's folder. `AZWI_VERSION` picks the Azure chart (default 1.5.1, what AKS runs). No cloud is called, and the cluster is deleted however the run ends |
| [inject-vault.sh](inject-vault.sh) | The Vault agent injector on a one-node kind cluster, `inject-vault.sh`: Vault in dev mode and vault-k8s from the official chart mutate bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install`, plus Pods with pre-populate-only, init-first, shareProcessNamespace, a second secret path, the persistent cache and a container mounting the secrets volume itself. Each Pod's export must have none of what the injector added, keep what the user set and carry its info finding, and the exported Pods are created again and must be injected the same way. It writes which field manager owns each field to `managers.txt` in the run's folder. `VAULT_CHART_VERSION` picks the chart (default 0.35.0, vault-k8s 1.8.0) and `SETDRIFT` another build. No cloud is called, and the cluster is deleted however the run ends |
| [inject-dapr.sh](inject-dapr.sh) | Dapr's sidecar injector on a one-node kind cluster, `inject-dapr.sh`: Dapr from the official chart mutates bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install` as a deployer service account the injector allows (it injects a bare Pod only for system:masters, a workload controller or an allowed service account), plus Pods with the app's Unix domain socket, a native sidecar, a pluggable component and a container mounting the socket volume itself. Each Pod's export must have none of what the injector added, keep what the user set and carry its info finding, and the exported Pods are created again and must be injected the same way. It writes which field manager owns each field to `managers.txt` in the run's folder. `DAPR_CHART_VERSION` picks the chart (default 1.19.3) and `SETDRIFT` another build. No cloud is called, and the cluster is deleted however the run ends |
| [inject-otel.sh](inject-otel.sh) | The OpenTelemetry Operator on a one-node kind cluster, `inject-otel.sh`: cert-manager and the operator from its official chart, with an Instrumentation and a sidecar OpenTelemetryCollector, mutate bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install`, for Java, Node.js, Python, .NET, Go, Apache HTTPD, nginx, the SDK alone, two Java containers, a container with its own `JAVA_TOOL_OPTIONS`, `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES`, the collector sidecar, and Pods in a checkout namespace whose Namespace annotation asks for Java, one turning it off with its own and one asking for Python as well. Each Pod's export must have none of what the operator added, keep what the user set and carry its info finding, and the exported Pods are created again and must be injected the same way. It writes which field manager owns each field to `managers.txt` in the run's folder. `OTEL_CHART_VERSION` picks the chart (default 0.132.0, operator 0.165.0) and `SETDRIFT` another build. No telemetry leaves the cluster, and the cluster is deleted however the run ends |
| [inject-datadog.sh](inject-datadog.sh) | The Datadog admission controller on a one-node kind cluster, `inject-datadog.sh`: the Cluster Agent alone from the official chart, with a placeholder API key in a Secret and egress from its namespace blocked by a NetworkPolicy (checked before the install), mutates bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install` with config injection, standard tags and Python library injection, plus Pods in hostip mode, with a socket volume each, a library for one of two containers, tracer configs and debug, the user's own Datadog env vars, the library's init container and volume already set, and the admission controller turned off. Library injection's `csi` and `image_volume` modes, config injection's service mode, `<language>-lib.config.v1` annotations and a single step instrumentation target each get three Pods made the same three ways, and so does the agent sidecar as on EKS Fargate, plus two Pods it skips, one with no library. The Datadog CSI driver isn't installed, so the `csi` Pods never start, and only their admission is checked. Each Pod's export must have none of what the webhooks added, keep what the user set and carry its info finding, and the exported Pods are created again and must be injected the same way. It writes which field manager owns each field to `managers.txt` in the run's folder. `DATADOG_CHART_VERSION` picks the chart (default 3.293.1), `CLUSTER_AGENT_TAG` the Cluster Agent (default 7.87.0) and `SETDRIFT` another build. Nothing is sent outside the cluster, and the cluster is deleted however the run ends |
| [inject-multus.sh](inject-multus.sh) | The thick Multus plugin on a one-node kind cluster, `inject-multus.sh`: Multus v4.3.2 from its thick daemonset manifest, checked against its digest, with a NetworkAttachmentDefinition on kind's own ptp plugin, attaches a second network to bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install`, one asking in the JSON form and one applied with a network status already set. Multus adds no container, volume or field of its own; its daemon writes only the `k8s.v1.cni.cncf.io/network-status` annotation, through the status subresource as `multus-daemon`. Each Pod's export must keep its `k8s.v1.cni.cncf.io/networks` request and drop the network status, and the exported Pods are created again and must get the same networks. It writes which field manager owns each field to `managers.txt` in the run's folder. `HELM3` adds a Helm 3 release and `SETDRIFT` another build. No cloud is called, and the cluster is deleted however the run ends |
| [kind-dns-operators.sh](kind-dns-operators.sh) | ExternalDNS and Config Connector on a one-node kind cluster, `kind-dns-operators.sh`: ExternalDNS from its official chart with the in-memory provider and its crd registry, and Config Connector from its operator bundle in cluster mode with a key made up for the run, so each call to Google Cloud fails inside the pod, and a NetworkPolicy blocks egress from `cnrm-system` to anything outside the cluster, which a probe shows before Config Connector starts. A DNSEndpoint, a Service with ExternalDNS's hostname annotation, and Config Connector zones, record sets and Artifact Registry repositories made by `kubectl create`, `kubectl apply --server-side` and `helm install`, plus a zone with the finalizers of a reconciled one. ExternalDNS writes only the DNSEndpoint's status and its own DNSRecords; Config Connector's controller writes only status, and its webhook fills in the project and policy annotations. Each Config Connector object's export must be in `cloud-resources/` with its annotations and spec and without status or finalizers, Config Connector's own `ConfigConnector` and `ControllerResource` must be exported with the rest, and the profile must find ExternalDNS and its domain. Then RESTORE.md's cloud resources step runs with the cluster as source and target, and the DNSEndpoint is created again from its export. It writes which field manager owns each field to `managers.txt` and the provenance of what the controllers write themselves to `provenance.txt`. `HELM3` adds a Helm 3 release and `SETDRIFT` another build. `EXTERNALDNS_CHART_VERSION` or `KCC_VERSION` downloads another version, and only that file skips its digest check. No cloud is called, and the cluster is deleted however the run ends |
| [kind.sh](kind.sh) | The free local stage: the same run on a two-node kind cluster, `E2E_CHAOS=1` pauses its control plane three times, `E2E_RESTORE=1` restores the export onto a second, fresh kind cluster and verifies it there |
| [kind-restore-steps.sh](kind-restore-steps.sh) | The steps of `E2E_RESTORE=1`. It follows the export's RESTORE.md into the second cluster with Secrets copied from the source, checks the workloads come up and the copied Secrets match, then counts `setdrift verify`. The restore-kind workflow runs it on every pull request |
| [inputs.sha256](inputs.sha256) | The digests of the Argo CD and Flux manifests and the External Secrets Operator chart populate.sh installs |
| [azure-guard.sh](azure-guard.sh) | `guard_delete`, the only way the AKS run deletes anything. It refuses anything the run didn't make |
| [azure-guard-test.sh](azure-guard-test.sh) | Tests `guard_delete` without Azure, with a stand-in `az` that deletes nothing |
| [matrix.sh](matrix.sh) | The translation matrix, `matrix.sh`: EKS, AKS and GKE up together, each populated and exported with `--cloud`, then every export translated and restored into every other cloud (six directions), the target reset before each restore. All three clusters are deleted however the run ends, GKE then AKS then EKS. Needs `AWS_PROFILE`, `AZURE_SUBSCRIPTION` and `GCP_PROJECT`; about 1½ to 2 hours and $6 to $9. Its steps are [matrix-steps.sh](matrix-steps.sh), and the results are in `~/.cache/setdrift-e2e/matrix-<time>/results.txt` |
| [testclusters.sh](testclusters.sh) | Turns the standing test clusters of fixtures v2 on and off and empties them, `up\|empty\|down azure\|aws\|gcp std\|auto` and `status`. See [Test clusters](#test-clusters) |
| [testclusters-test.sh](testclusters-test.sh) | Tests testclusters.sh without a cloud, with a stand-in `az`, `aws`, `gcloud` and `kubectl` |

## How a run works

Every run goes through the same phases, so a run passes on its first try or
fails with its cause written down:

1. **Preflight** ([preflight.sh](preflight.sh)), free and read-only: tools,
   shellcheck and the library tests, the build naming the commit, the pinned
   inputs downloaded and checked, logins and how long they last, provider
   registrations, the subscription's VM size policy, quota (and the GCP trial's
   8 running vCPUs), leftovers of earlier runs, and the Mac on AC power. A
   problem stops the run before anything is created. A lock per cloud keeps
   two runs apart.
2. **Create**: the same shape on every cloud, two nodes of 2 vCPUs and 8 GiB
   (AKS `Standard_D2as_v7`, GKE `e2-standard-2`) on the paid control plane tier
   where one exists, with upgrades held for the run. EKS Auto Mode picks its own
   nodes; the run records which. A failed create isn't retried.
3. **Readiness gates**: the API name resolves, `/readyz` answers 12 times in a
   row, the nodes are Ready, every kube-system Deployment is available, and a
   short Pod resolves in-cluster names and github.com, then is deleted.
4. **Identity**, then **populate** and **export**, with a light API and
   webhook gate after the heavy CRD applies and again before the export.
   Identity grants are made first and waited on until the cloud's reads show
   them.
5. **Teardown**, however the run ends: diagnostics if a phase failed, the
   15-minute minimum after ready (skipped on ctrl-c or a cluster that never
   showed ready), a snapshot, a drain of claims and load balancers (GKE), the
   deletes with retries after any running operation, and a check by id that
   nothing is left. Ctrl-c is ignored once the deletes start.

Calls retry only on the transient errors of their class (`kube`, `helm`,
`az`, `gcloud`, `aws`), backing off 5, 10, 20 then 30 seconds to a deadline.
Quota, policy, stockout and auth errors fail at once. Only short calls retry;
waits are polls with their own deadlines.

On a failure, `diag/<phase>/` in the run's folder holds nodes, pods, the
describe of every Pod not Ready, events, Helm releases by name, webhooks and
their endpoints, node use, the API probes and the cloud's view. It never holds
a Secret or Helm values, and restore.sh's work folder is never copied into it.

Each run keeps its folder in `~/.cache/setdrift-e2e/<cloud>-<time>/`, never in
Git. Runs start from the Studio by default.

## Use

```sh
export AWS_PROFILE=setdrift      # credentials with admin rights in the test account
make e2e-setup                   # once: deploy the reaper
make e2e-populate                # create the cluster if needed (~15 min), wait, populate
setdrift export --context setdrift-e2e-137-admin --cluster-name setdrift-e2e-137 -o out
setdrift verify --context setdrift-e2e-137-admin out
make e2e-status                  # state and time until teardown
make e2e-down                    # tear down now, then delete its unattached claim volumes
```

`make e2e-up` starts creating the cluster in the background and returns at
once, so it can be started before it is needed.

## The restore experiment

`make e2e-restore` checks that RESTORE.md works: it exports the e2e
cluster with `--cloud`, creates a second cluster (`<cluster>-restore`), runs
the playbook's commands there in order, and checks that Argo CD, Flux and
External Secrets Operator run, that both volumes kept their data (a marker
written on the source before the snapshot), that no Pod is failing, and
that `setdrift verify` passes and notes the different cluster. It fails on
any command that fails, other than "already exists" for settings the
target's own stack made.

Right after the export it checks the least-privilege IAM policy in
[docs/cli/permissions/aws.md](../../docs/cli/permissions/aws.md): IAM's policy simulator must
allow every call `export --cloud` makes on the source cluster's real resources
(the cluster, its access entries, Pod Identity associations, add-ons and their
roles), and must not allow `iam:GetRole` on another account's role. Nothing is
created; the credentials running the test need `iam:SimulateCustomPolicy`.

Where the playbook offers a choice it follows the platform's playbooks
(platform/aws/eks, platform/aws) and applies the EKS set, restores Secrets
through External Secrets Operator (option C: the test runs the playbook's
create-secret commands by hand, filling each value from the source's fixture
Secret without writing it to disk, as SetDrift never copies values itself, and
the restored Secrets must match the source's by hash), copies other objects holding secret values from the
source (option A), and copies volumes from snapshots. It skips the IRSA
trust update (the fixture's role is in an account no one can read), and the
options that need real secret values typed in. The fixture's local Helm chart has
no repository, so it is generated again. Afterwards the source's volumes
get their reclaim policy back, the snapshots and test secrets are deleted and
the target is torn down (`E2E_KEEP=1` keeps it). About half an hour, mostly creating the
second cluster. Run it before releases.

## Idle teardown

"Use" is recorded in the SSM parameter `/setdrift-e2e/<cluster>/last-used`
by every `cluster.sh` command except `status`, and by `populate.sh`.
`kubectl` and `setdrift` alone do not record use: run
`test/e2e/cluster.sh touch` during long manual sessions. The reaper deletes
the stack once the parameter is older than `IdleMinutes` (default 120), at
most 15 minutes late. Deleting the stack ends all cost except the reaper's,
which is a few Lambda invocations an hour.

The cluster stack is created and deleted with the reaper's CloudFormation
service role, so a deletion the reaper starts has the permissions to finish.
If a deletion fails (usually on a security group a load balancer controller
left in the VPC), the next run removes what is left in the VPC and retries.

Deleting a cluster leaves its dynamically provisioned EBS volumes; the reaper
deletes them (and their data) on its next run once no stack of that name
exists. To keep data across a teardown, snapshot the volumes first, as
RESTORE.md's source-side step does.

## Before a cloud run

```sh
test/e2e/e2e-lib-test.sh         # the library, a few seconds
test/e2e/kind.sh                 # the whole run on kind, about 10 minutes
E2E_CHAOS=1 test/e2e/kind.sh     # again, with the control plane paused three times
E2E_RESTORE=1 test/e2e/kind.sh   # then restored onto a second kind cluster and verified, about 8 minutes
test/e2e/preflight.sh aks        # or gke, eks, all
```

## AKS runs

The SetDrift platform runs in the same Azure subscription as the AKS e2e,
so a run works only inside the resource group `setdrift-e2e-testing-rg`
and never touches anything else in the subscription. The group stays
between runs; only what a run makes in it comes and goes.

- Each run has an id. The cluster and the test's managed identity have the
  id in their names and carry the tags `setdrift-e2e-run=<id>`,
  `created-at` and `ttl-hours=1`.
- The cluster's node resource group is `setdrift-e2e-node-<id>`, in place
  of AKS's `MC_...` default. The test identity's Reader role is scoped to
  the cluster.
- Cleanup deletes the role assignment, then the identity, then the cluster,
  once any operation on it has ended. Only when the cluster is confirmed gone
  does it wait up to 10 minutes for AKS to remove the node resource group,
  deleting it only if it's still there. It then reads each id the run made
  and warns about any still there.
- Every delete goes through `guard_delete` in [azure-guard.sh](azure-guard.sh).
  It refuses anything that isn't in `setdrift-e2e-testing-rg` with this
  run's tag (or a role assignment scoped to such a resource), or the node
  resource group of this run's cluster. It never deletes the group itself.
  `test/e2e/azure-guard-test.sh` checks those refusals without Azure.

The group must exist and be tagged `setdrift-e2e-rg=true` (see
[guardrails/README.md](guardrails/README.md#azure)); a run stops before
creating anything otherwise. After a run, nothing tagged `setdrift-e2e-run`
should be left in the group, and no `setdrift-e2e-node-*` group should
exist.

## Settings

`E2E_VERSION` (1.37; also 1.36 and 1.35 for EKS n-2), `E2E_CLUSTER`
(`setdrift-e2e-<version>`), `E2E_REGION` (`AWS_REGION`, else us-east-2),
`E2E_ADMIN_ARN` (the caller), `E2E_IDLE_MINUTES` (120; applied by
`make e2e-setup`). Cluster stack names must start with `setdrift-e2e-`: only
those are reaped.

## Cost

While a cluster exists: the EKS control plane, the Auto Mode nodes the
workloads need, a NAT gateway and the EBS volumes, a few dollars a day.

## Test clusters

Fixtures v2 keeps two test clusters per cloud standing, made by OpenTofu in
SetDrift's infrastructure repo, and turns them on only for a test. On Azure they're `setdrift-test-std` (AKS Free tier,
3 x `Standard_D2as_v7`) and `setdrift-test-auto` (AKS Automatic) in
`setdrift-testclusters-rg`.

```sh
test/e2e/testclusters.sh up azure std      # start, wait for 3 Ready nodes, write ~/.kube/setdrift-test-std
KUBECONFIG=~/.kube/setdrift-test-std ...   # the usual test
test/e2e/testclusters.sh empty azure std   # delete the test namespaces, check no load balancer, claim, volume or loose disk is left
test/e2e/testclusters.sh down azure std    # az aks stop
test/e2e/testclusters.sh status
```

- It signs in with `AZURE_CONFIG_DIR=~/.azure-mfs`, names `setdrift-mfs-sub`
  and `setdrift-testclusters-rg` on every `az aks` call and refuses any other
  group. `empty` also lists unattached disks in the cluster's node group, a
  read.
- AKS Automatic can't be pinned to three nodes of one size, and AKS refuses
  `az aks stop` on it. `up azure auto` opens a NodePool of `Standard_D2as_v7`
  only, capped at 6 vCPU, so at most three nodes, and caps AKS's default pool
  at 0. `down azure auto` caps it at 0 and waits for its nodes to go. Its
  control plane and the system nodes AKS runs for it stay on.
- On AWS and GCP only `setdrift-test-std` stands: EKS in `us-east-2`, node
  group `std` of `m6a.large`, and zonal GKE Standard in `us-central1-a`, node
  pool `std` of `e2-standard-2`. `up aws|gcp std` scales it to 3 nodes
  (`TESTCLUSTERS_STD_NODES`) and writes `~/.kube/setdrift-test-<cloud>-std`.
  `down` scales it to 0 and waits for the nodes to go. Their control planes
  stay on. AWS calls use the profile `setdrift`, GCP calls only the project
  `TESTCLUSTERS_GCP_PROJECT` names. `TESTCLUSTERS_STD_NODES` must be 1 to 3.
  `status` and the backstop read Azure only so far.
- A test holds the lock `testcluster-<cloud>-<mode>` (`e2e_lock` in
  e2e-lib.sh) while it runs. A launchd job on the Studio runs every 15
  minutes and downs any test cluster up over an hour whose lock no live
  process holds, and logs it.
