# End-to-end tests

Cloud e2e runs on one standing fixture cluster per cloud, enrolled in the
SetDrift fixture org, with [fixture.sh](fixture.sh). See
[Fixture runs](#fixture-runs). Runs that need a fresh cluster, like Automatic
clusters, translations and the matrix, still make and delete one per run:
[aks.sh](aks.sh), [gke.sh](gke.sh) and the disposable EKS Auto Mode cluster
of [cluster.sh](cluster.sh), torn down automatically after two hours without
use.

| File | What it is |
|---|---|
| [fixture.sh](fixture.sh) | The cloud e2e, `fixture.sh azure\|aws\|gcp`: up, test, clean up, verify and down on the cloud's standing fixture cluster, however the run ends. `--per-run` (or `E2E_PER_RUN=1`) runs the old per-run path instead. See [Fixture runs](#fixture-runs) |
| [fixture-lib.sh](fixture-lib.sh) | What a fixture run needs: the fixtures' names from `FIXTURE_` variables, the run's id, its namespaces and label, applying only over its own objects, the in-cluster cleanup and check, and the fixture org findings check |
| [fixture-cloud.sh](fixture-cloud.sh) | The cloud sweep of a fixture run: finds, deletes and lists again the load balancers, addresses, disks and snapshots the cluster made for the run, by the run's tags |
| [fixture-azure.sh](fixture-azure.sh), [fixture-aws.sh](fixture-aws.sh), [fixture-gcp.sh](fixture-gcp.sh) | Each cloud's steps of a fixture run: sign-in, the test identity `--cloud` reads, its checks and its removal |
| [fixture-test.sh](fixture-test.sh) | Tests fixture-lib.sh and fixture-cloud.sh without a cluster or a cloud |
| [footprint-watch.sh](footprint-watch.sh), [footprint-watch.py](footprint-watch.py), [footprint-kind.sh](footprint-kind.sh) | SetDrift's footprint over a fixture or kind.sh run, and what its CronJobs leave behind. See [Release checks](#release-checks) |
| [footprint-watch-test.sh](footprint-watch-test.sh) | Tests footprint-watch.sh and footprint-watch.py with a stand-in `kubectl` |
| [values-cloud.sh](values-cloud.sh), [values-cloud-test.sh](values-cloud-test.sh) | The bad target profile values on a fixture run, and their test with a stand-in `kubectl` |
| [eks-cluster.yaml](eks-cluster.yaml) | The cluster stack: VPC, cluster and node roles, metrics-server, and access entries for an admin, a cluster-wide reader and a one-namespace reader, plus a Pod Identity role for External Secrets Operator |
| [reaper.yaml](reaper.yaml) | Deployed once per account and region. A Lambda that runs every 15 minutes, deletes cluster stacks idle past `IdleMinutes`, and cleans up what the cluster's controllers left outside CloudFormation (load balancers, security groups, network interfaces, EBS volumes, test secrets) |
| [cluster.sh](cluster.sh) | Creates, waits for, keeps alive and tears down the cluster |
| [restore.sh](restore.sh) | The restore experiment: exports the cluster and follows the RESTORE.md it writes into a second e2e cluster, then checks the result (`make e2e-restore`) |
| [populate.sh](populate.sh) | Installs Argo CD, Flux and External Secrets Operator with real apps, a Helm release and the [fixtures](fixtures) |
| [translate.sh](translate.sh) | A translation run in one line, `translate.sh <path-to-export> --to <eks\|aks\|gke>`: creates a fresh target cluster, translates the export for it, follows the translation's RESTORE.md, runs verify and `diff --translation-dir` against the export's snapshot, and deletes the cluster however the run ends. The export can come from a cluster that's gone, like the one `aks.sh` or `gke.sh` keeps. Its steps are [translate-steps.sh](translate-steps.sh) |
| [aks.sh](aks.sh) | The per-run AKS run: a two-node Standard tier AKS cluster in the resource group `setdrift-e2e-testing-rg`, the shared checks in [cloud-run.sh](cloud-run.sh), then cleanup however the run ends. See [AKS runs](#aks-runs) |
| [gke.sh](gke.sh) | The per-run GKE run: a two-node zonal GKE Standard cluster named for the run, the shared checks, then cleanup however the run ends |
| [e2e-lib.sh](e2e-lib.sh) | What every script shares: retries by call class, the readiness gates, phases, diagnostics on failure, the teardown steps and the pinned inputs. See [How a run works](#how-a-run-works) |
| [e2e-lib-test.sh](e2e-lib-test.sh) | Tests the library without a cluster or a cloud |
| [footprint.sh](footprint.sh) | SetDrift's footprint on the run's cluster, `footprint.sh begin\|mark\|end`: its pods, containers, Jobs and CronJobs, requests and limits, CPU and memory used (from each node's kubelet cAdvisor every 5 seconds and once before teardown, p50, p90, p95, p99 and max per container with its percent of its limit, a warning over 80%; metrics-server's average only as a fallback), image sizes read from each registry's manifest, RBAC, other objects (Secrets only counted), where it sends data, and that it makes no cloud resources. `end` writes `footprint.json`, `footprint-diff.json` against the last run on the same cloud, and a table in `report.md`, and fails the run on an item over [footprint-budget.yaml](footprint-budget.yaml) or with nothing measuring it, an OOMKilled container, an RBAC wildcard or write, a pod with egress not limited, or anything an uninstall left in its namespace or on the cluster, warning at 80%; a measurement or check that fails fails the run too, with its reason. Only a session that installs SetDrift is measured, the split steps, the agent step on GKE, or `E2E_FOOTPRINT=1` for an install by hand, and such a session with no footprint begun fails. aks.sh, gke.sh and split-cloud.sh begin it once the cluster is ready and end it in their cleanup, the agent and split steps mark the inventory after install, and on EKS `make e2e-ready` begins it and `make e2e-down` ends it. The math is in [footprint.py](footprint.py) |
| [footprint-test.sh](footprint-test.sh) | The footprint on a one-node kind cluster, `footprint-test.sh`: metrics-server, the Guarded install from the released images by digest against a stand-in ingest, four minutes of sampling, then checks of `footprint.json`. The cluster is deleted however the run ends |
| [footprint-unit-test.sh](footprint-unit-test.sh) | Tests footprint.sh and its budget without a cluster, with a stand-in `kubectl` |
| [preflight.sh](preflight.sh) | The free checks before any run spends anything, `preflight.sh aks\|gke\|eks\|all` |
| [sizing.sh](sizing.sh) | The chart's limits on a one-node kind cluster, `sizing.sh`: the 10k mix of [sizing/mix.py](sizing/mix.py), the collector and gatekeeper (or `SIZING_TOPOLOGY=single`, the agent alone) under each `SIZING_CONFIGS` limit, 3 fresh snapshots each, with time to send, peak memory and CPU throttling. The method and the last results are in [sizing/README.md](sizing/README.md). No cloud is called, and the cluster is deleted however the run ends |
| [selfcheck.sh](selfcheck.sh) | The agent's permission self-check on a one-node kind cluster: the chart's RBAC passes, and a Role granting one Secret by name or a binding to update Deployments is refused |
| [helm-postrender.sh](helm-postrender.sh) | The Helm post-renderer on a one-node kind cluster, `HELM3=<helm 3 binary> helm-postrender.sh`: Helm 3 runs `postrender.sh`, Helm 4 the plugin from its folder and from its archive, and every object of a small chart must carry `setdrift.io/chart-repo`. Each Helm gets its own plugin folder, and the cluster is deleted however the run ends |
| [inject-webhooks.sh](inject-webhooks.sh) | The cloud identity webhooks on a one-node kind cluster, `inject-webhooks.sh`: the real amazon-eks-pod-identity-webhook (IRSA, EKS Pod Identity and its workload identity socket) and the azure-workload-identity webhook mutate bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install`, and each Pod's export must have none of what they added, keep what the user set, and carry its info finding. It writes which field manager owns each field to `managers.txt` in the run's folder. `AZWI_VERSION` picks the Azure chart (default 1.5.1, what AKS runs). No cloud is called, and the cluster is deleted however the run ends |
| [inject-vault.sh](inject-vault.sh) | The Vault agent injector on a one-node kind cluster, `inject-vault.sh`: Vault in dev mode and vault-k8s from the official chart mutate bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install`, plus Pods with pre-populate-only, init-first, shareProcessNamespace, a second secret path, the persistent cache and a container mounting the secrets volume itself. Each Pod's export must have none of what the injector added, keep what the user set and carry its info finding, and the exported Pods are created again and must be injected the same way. It writes which field manager owns each field to `managers.txt` in the run's folder. `VAULT_CHART_VERSION` picks the chart (default 0.35.0, vault-k8s 1.8.0) and `SETDRIFT` another build. No cloud is called, and the cluster is deleted however the run ends |
| [inject-dapr.sh](inject-dapr.sh) | Dapr's sidecar injector on a one-node kind cluster, `inject-dapr.sh`: Dapr from the official chart mutates bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install` as a deployer service account the injector allows (it injects a bare Pod only for system:masters, a workload controller or an allowed service account), plus Pods with the app's Unix domain socket, a native sidecar, a pluggable component and a container mounting the socket volume itself. Each Pod's export must have none of what the injector added, keep what the user set and carry its info finding, and the exported Pods are created again and must be injected the same way. It writes which field manager owns each field to `managers.txt` in the run's folder. `DAPR_CHART_VERSION` picks the chart (default 1.19.3) and `SETDRIFT` another build. No cloud is called, and the cluster is deleted however the run ends |
| [inject-otel.sh](inject-otel.sh) | The OpenTelemetry Operator on a one-node kind cluster, `inject-otel.sh`: cert-manager and the operator from its official chart, with an Instrumentation and a sidecar OpenTelemetryCollector, mutate bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install`, for Java, Node.js, Python, .NET, Go, Apache HTTPD, nginx, the SDK alone, two Java containers, a container with its own `JAVA_TOOL_OPTIONS`, `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES`, the collector sidecar, and Pods in a checkout namespace whose Namespace annotation asks for Java, one turning it off with its own and one asking for Python as well. Each Pod's export must have none of what the operator added, keep what the user set and carry its info finding, and the exported Pods are created again and must be injected the same way. It writes which field manager owns each field to `managers.txt` in the run's folder. `OTEL_CHART_VERSION` picks the chart (default 0.132.0, operator 0.165.0) and `SETDRIFT` another build. No telemetry leaves the cluster, and the cluster is deleted however the run ends |
| [inject-datadog.sh](inject-datadog.sh) | The Datadog admission controller on a one-node kind cluster, `inject-datadog.sh`: the Cluster Agent alone from the official chart, with a placeholder API key in a Secret and egress from its namespace blocked by a NetworkPolicy (checked before the install), mutates bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install` with config injection, standard tags and Python library injection, plus Pods in hostip mode, with a socket volume each, a library for one of two containers, tracer configs and debug, the user's own Datadog env vars, the library's init container and volume already set, and the admission controller turned off. Library injection's `csi` and `image_volume` modes, config injection's service mode, `<language>-lib.config.v1` annotations and a single step instrumentation target each get three Pods made the same three ways, and so does the agent sidecar as on EKS Fargate, plus two Pods it skips, one with no library. The Datadog CSI driver isn't installed, so the `csi` Pods never start, and only their admission is checked. Each Pod's export must have none of what the webhooks added, keep what the user set and carry its info finding, and the exported Pods are created again and must be injected the same way. It writes which field manager owns each field to `managers.txt` in the run's folder. `DATADOG_CHART_VERSION` picks the chart (default 3.293.1), `CLUSTER_AGENT_TAG` the Cluster Agent (default 7.87.0) and `SETDRIFT` another build. Nothing is sent outside the cluster, and the cluster is deleted however the run ends |
| [inject-multus.sh](inject-multus.sh) | The thick Multus plugin on a one-node kind cluster, `inject-multus.sh`: Multus v4.3.2 from its thick daemonset manifest, checked against its digest, with a NetworkAttachmentDefinition on kind's own ptp plugin, attaches a second network to bare Pods made by `kubectl create`, `kubectl apply --server-side` and `helm install`, one asking in the JSON form and one applied with a network status already set. Multus adds no container, volume or field of its own; its daemon writes only the `k8s.v1.cni.cncf.io/network-status` annotation, through the status subresource as `multus-daemon`. Each Pod's export must keep its `k8s.v1.cni.cncf.io/networks` request and drop the network status, and the exported Pods are created again and must get the same networks. It writes which field manager owns each field to `managers.txt` in the run's folder. `HELM3` adds a Helm 3 release and `SETDRIFT` another build. No cloud is called, and the cluster is deleted however the run ends |
| [kind-dns-operators.sh](kind-dns-operators.sh) | ExternalDNS and Config Connector on a one-node kind cluster, `kind-dns-operators.sh`: ExternalDNS from its official chart with the in-memory provider and its crd registry, and Config Connector from its operator bundle in cluster mode with a key made up for the run, so each call to Google Cloud fails inside the pod, and a NetworkPolicy blocks egress from `cnrm-system` to anything outside the cluster, which a probe shows before Config Connector starts. A DNSEndpoint, a Service with ExternalDNS's hostname annotation, and Config Connector zones, record sets and Artifact Registry repositories made by `kubectl create`, `kubectl apply --server-side` and `helm install`, plus a zone with the finalizers of a reconciled one. ExternalDNS writes only the DNSEndpoint's status and its own DNSRecords; Config Connector's controller writes only status, and its webhook fills in the project and policy annotations. Each Config Connector object's export must be in `cloud-resources/` with its annotations and spec and without status or finalizers, Config Connector's own `ConfigConnector` and `ControllerResource` must be exported with the rest, and the profile must find ExternalDNS and its domain. Then RESTORE.md's cloud resources step runs with the cluster as source and target, and the DNSEndpoint is created again from its export. It writes which field manager owns each field to `managers.txt` and the provenance of what the controllers write themselves to `provenance.txt`. `HELM3` adds a Helm 3 release and `SETDRIFT` another build. `EXTERNALDNS_CHART_VERSION` or `KCC_VERSION` downloads another version, and only that file skips its digest check. No cloud is called, and the cluster is deleted however the run ends |
| [kind.sh](kind.sh) | The free local stage: the same run on a two-node kind cluster, `E2E_CHAOS=1` pauses its control plane three times, `E2E_RESTORE=1` restores the export onto a second, fresh kind cluster and verifies it there, `E2E_FIXTURE=1` runs it as a fixture run beside a stand-in fixture and checks the cleanup leaves the stand-in alone |
| [kind-restore-steps.sh](kind-restore-steps.sh) | The steps of `E2E_RESTORE=1`. It follows the export's RESTORE.md into the second cluster with Secrets copied from the source, checks the workloads come up and the copied Secrets match, then counts `setdrift verify`. The restore-kind workflow runs it on every pull request |
| [inputs.sha256](inputs.sha256) | The digests of the Argo CD and Flux manifests and the External Secrets Operator chart populate.sh installs |
| [azure-guard.sh](azure-guard.sh) | `guard_delete`, the only way an Azure run deletes anything. It refuses anything the run didn't make. `guard_aks_op` refuses any `az aks` call on the fixture but a read |
| [azure-guard-test.sh](azure-guard-test.sh) | Tests `guard_delete` without Azure, with a stand-in `az` that deletes nothing |
| [matrix.sh](matrix.sh) | The translation matrix, `matrix.sh`: EKS, AKS and GKE up together, each populated and exported with `--cloud`, then every export translated and restored into every other cloud (six directions), the target reset before each restore. All three clusters are deleted however the run ends, GKE then AKS then EKS. Needs `AWS_PROFILE`, `AZURE_SUBSCRIPTION` and `GCP_PROJECT`; about 1½ to 2 hours and $6 to $9. Its steps are [matrix-steps.sh](matrix-steps.sh), and the results are in `~/.cache/setdrift-e2e/matrix-<time>/results.txt` |
| [testclusters.sh](testclusters.sh) | Turns the standing clusters on and off and empties them, `up\|empty\|down azure\|aws\|gcp fixture` (and `std\|auto` on Azure), `status` and `backstop`. See [Test clusters](#test-clusters) |
| [testclusters-test.sh](testclusters-test.sh) | Tests testclusters.sh without a cloud, with a stand-in `az`, `aws`, `gcloud` and `kubectl` |

## Fixture runs

```sh
test/e2e/fixture.sh azure    # setdrift-fixture in setdrift-fixtures-rg, always on
test/e2e/fixture.sh aws      # sd-aws-fixture-eks in us-east-2
test/e2e/fixture.sh gcp      # sd-gcp-fixture-gke in us-central1-a, needs FIXTURE_GCP_PROJECT
```

A fixture stays between runs and runs other things too: the fixture org's
agent, acme/shop and, on Azure, CI runners. So a run works only in what it
makes, and finds that only by its own id, never by a broad name pattern.

1. **Up**: on AWS and GCP, `testclusters.sh up <cloud> fixture` scales the
   node group or pool from 0 to `FIXTURE_NODES` (3) and waits for Ready. The
   Azure fixture always runs; a run only checks that it does.
2. **Test**: the same populate, export with `--cloud`, verify and diff as
   the per-run path, with three differences. The fixtures' namespaces are
   `sd-e2e-<run>-<name>`, like `sd-e2e-12291530ab12-apps`. Every other object
   the run applies carries the label `setdrift.io/e2e-run=<run>`. Nothing is
   applied over an object that exists without that label, so a tool the
   fixture runs itself, like the Azure fixture's Argo CD and External
   Secrets Operator, is left alone, with the fixtures that need it (listed in
   `skipped.txt`).
3. **Clean up**: the run's Flux and Argo CD objects, then its namespaces,
   then its cluster-wide objects, its CRDs last, then any volume a claim of
   the run left, when it carries the run's label or a provisioner made it
   for a claim of the run. Then the test identity in the cloud, then each cloud
   resource the cluster made for the run that is still there after 5
   minutes, found by the tags the cloud put on it for the run's namespaces
   or Services: load balancers, target groups, security groups, volumes and
   snapshots on AWS; forwarding rules, target pools, backend services,
   health checks, firewall rules, addresses, disks and snapshots on GCP;
   public IPs, disks, snapshots, load balancer rules, frontends and probes,
   and security rules in the fixture's own node resource group on Azure,
   only those new since the run's start list (see below).
4. **Verify**: both lists again; anything of the run still there fails the
   run with its name. On Azure the node resource group must also match its
   start list. Then the run waits for the fixture's agent to send a
   snapshot taken after the cleanup, and for no finding of the run to be
   open in the fixture org.
5. **Down**: on AWS and GCP the node group or pool goes to 0 at once, then
   `testclusters.sh backstop <cloud>` downs any other idle cluster of the
   cloud. The Azure fixture stays on.

Steps 3 to 5 run from the trap, so a failed, stopped or crashed run still
cleans up and turns its nodes off. What the run made is recorded in
`made.txt` in its folder; `E2E_FIXTURE_RUN=<run> E2E_FIXTURE_RECORD=<made.txt>
testclusters.sh empty <cloud> fixture` cleans up after a run by hand. It
starts only on the Studio and holds the fixture's lock while it works.

On Azure the run makes its test identity in `setdrift-e2e-testing-rg`, tagged
with the run, with its Reader role scoped to the identity itself, so it
writes nothing in the fixture's group.

The run leaves the fixture's node resource group (read from the cluster's
`nodeResourceGroup`, never a pattern) as it found it:

- Before it makes anything, the run lists every resource there, every load
  balancer frontend, rule and probe, and every security rule, in
  `made.azure-start.jsonl` in its folder. Nothing on that list is ever
  deleted or changed by the run.
- A run won't start while the group holds what looks like an earlier run
  left: a resource AKS tagged for an `sd-e2e-` namespace. It names each one
  and the `testclusters.sh empty azure fixture` command that cleans that
  run. `E2E_FIXTURE_ACCEPT_LEFTOVERS=1` keeps them on the start list
  instead, with a warning, and the run then leaves them as they are.
- Cleanup goes through Kubernetes: deleting the run's Services and claims
  lets the cloud controller and the disk driver remove what they made.
- The sweep is only a backstop. It deletes what is new since the start list
  and tied to the run: a load balancer part named `a` and the first 31 hex
  of the uid of a Service the run recorded, a public IP, disk or snapshot
  AKS tagged for the run's namespaces alone, or a disk named for a volume
  the run recorded. Something new that can't be tied to the run is never
  deleted.
- A security rule is tied by the addresses the run's Services had, which it
  records. AKS names a rule `k8s-azure-lb_<access>_<IPv4 or IPv6>_<hash>` and
  shares it between Services, so the sweep takes only the run's addresses out
  of a new rule and deletes the rule only when none is left. A rule on the
  start list that gained an address of the run is left and fails the run.
- The run passes only when the group matches the start list again. Anything
  missing, changed or new fails the run with its name.

Every delete goes through `guard_delete`, which checks the same rules, and
refuses what is on the start list, the fixture, its group and its node
resource group. `guard_aks_op` refuses any `az aks` call on the fixture but
a read.

| Setting | Default | What it is |
|---|---|---|
| `FIXTURE_AZURE_CLUSTER`, `FIXTURE_AZURE_RESOURCE_GROUP` | `setdrift-fixture`, `setdrift-fixtures-rg` | The Azure fixture, any other value is refused |
| `FIXTURE_AZURE_SUBSCRIPTION` | `setdrift-mfs-sub` | The subscription, by name or id, read with `AZURE_CONFIG_DIR` (`~/.azure-mfs`) |
| `FIXTURE_AWS_CLUSTER`, `FIXTURE_AWS_NODEGROUP`, `FIXTURE_AWS_REGION` | `sd-aws-fixture-eks`, `sd-aws-fixture-ng`, `us-east-2` | The AWS fixture |
| `FIXTURE_AWS_PROFILE` | `setdrift` | Empty uses the AWS CLI's own chain, like a headless run's environment keys |
| `FIXTURE_GCP_CLUSTER`, `FIXTURE_GCP_POOL`, `FIXTURE_GCP_ZONE` | `sd-gcp-fixture-gke`, `sd-gcp-fixture-pool`, `us-central1-a` | The GCP fixture |
| `FIXTURE_GCP_PROJECT` | none, required | The project id, never in the repository (`TESTCLUSTERS_GCP_PROJECT` also works) |
| `FIXTURE_NODES` | 3 | Nodes up scales AWS and GCP to, 1 to 3 |
| `FIXTURE_ORG_CLUSTER` | `azure-fixture` on Azure | The fixture's cluster name in the fixture org |
| `SETDRIFT_TOKEN` | none | A findings API token of the fixture org, made in its Settings under API tokens, sent only in a header read from stdin |
| `E2E_FINDINGS` | `auto` | `auto` runs the findings check when the token and cluster name are set and notes it skipped otherwise, `require` fails a run that can't check, `off` skips it |
| `E2E_FINDINGS_SECONDS` | 1800 | The findings check's one deadline, for the agent to send its snapshot of the cleaned cluster and for the findings to close. On AWS and GCP the nodes go down once the snapshot is sent |
| `E2E_AGENT_QUIET` | 360 | Seconds after the run's objects are gone before the agent's newest snapshot counts, 5 settle times and a minute for its capture |
| `FIXTURE_AGENT_NAMESPACE` | `setdrift` | Where the fixture's agent runs. The check pairs its snapshot and sent lines by snapshot id, and a send with a note (quarantined) or a dropped one fails it at once |

## Release checks

Three checks run on every fixture run, so on all three clouds.

- **Footprint.** From the fixture being ready until the cleanup, SetDrift's pods are sampled every 30 seconds, `E2E_FOOTPRINT_EVERY`. `footprint.json` in the run's folder and a table in its output give, per SetDrift container, CPU and memory (median and peak), requests, limits and image size, and per namespace its pod count and total use. It measures, and fails a run only when a container is missing a CPU or memory request or limit, goes over a limit, is OOMKilled or couldn't be measured. Usage comes from metrics-server, else the kubelet's stats. `E2E_FOOTPRINT=off` skips it.
- **CronJob leftovers.** Part of the check that nothing of a run is left. Nothing a CronJob made stays in the run's namespaces, and SetDrift's own CronJobs keep no more Jobs than their history limits, none past its TTL, and no Pod or ConfigMap that outlived its Job. `deploy/agent/jobs_test.go` holds the chart to the limits and TTL with no cluster.
- **Bad user values.** See [groundtruth/README.md](groundtruth/README.md#bad-user-values). `E2E_VALUES=off` skips them.

`kind.sh` measures the footprint too: after its export it builds the agent's image, installs the chart writing to a directory in the pod, and checks the uninstall leaves none of its Jobs or Pods.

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
2. **Create** (per-run) or **up** (fixture): the same shape on every cloud, two nodes of 2 vCPUs and 8 GiB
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
5. **Teardown**, however the run ends (a fixture run's is in
   [Fixture runs](#fixture-runs)): diagnostics if a phase failed, the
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
Git. Runs start from the Studio by default, and fixture runs only from the
Studio (see [Test clusters](#test-clusters)).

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

Every kind cluster a test makes goes through `e2e_kind_create` in
[e2e-lib.sh](e2e-lib.sh). It caps each node container's CPU and memory and
takes a slot first. The host has 3 slots (`E2E_KIND_SLOTS`) of 1.2 CPUs and
4.5 GiB each, which fit the Studio's Colima bound beside its standing
clusters. On the Studio that's 2 for v0.7.1 gate lanes and 1 for
foundation work. A two-node cluster splits its slot into a control plane at
0.7 CPU and 2 GiB and a worker at 0.5 CPU and 2.5 GiB. A one-node cluster
gets the whole slot. Each node's kubelet reserves memory so its pods end
512 MiB (`E2E_KIND_NODE_RESERVE`) under the node's cap. A restore run takes both of its slots at once
(`E2E_KIND_RUN_SLOTS`). A run with no free slot waits up to
`E2E_KIND_ROOM_SECONDS` (1800). A slot frees once its run has ended and its
cluster is gone. `E2E_KIND_CP_CPUS`, `E2E_KIND_CP_MEMORY`,
`E2E_KIND_WORKER_CPUS` and `E2E_KIND_WORKER_MEMORY` change the caps for a
run. Each install of the agent chart adds [capped-values.yaml](capped-values.yaml),
so every SetDrift container's request equals its limit. `caps_test.go` flags
a `kind create cluster` outside the wrapper (behind any wrapper too), a
`docker run` without caps in a script or a workflow, and an agent install
without the capped values. Until v0.7.1 tags these are warnings, and
`E2E_CAPS_STRICT=1` makes them failures, in the scripts and in `caps_test.go`.

## AKS runs

These are the per-run AKS runs, `aks.sh` or `fixture.sh azure --per-run`.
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

The standing clusters are made by OpenTofu in SetDrift's infrastructure repo.
`testclusters.sh` only turns them on and off and empties them.

- `fixture` on every cloud: the clusters of [Fixture runs](#fixture-runs).
  `up azure fixture` checks `setdrift-fixture` runs and writes
  `~/.kube/setdrift-fixture`; it never starts it, and `down azure fixture`
  leaves it on. `up aws|gcp fixture` scales `sd-aws-fixture-ng` or
  `sd-gcp-fixture-pool` to 3 nodes and writes `~/.kube/<cluster>`; `down`
  scales it to 0 and waits until no instance of the node group's own Auto
  Scaling group (on GCP, the pool's instance groups) still bills, for up to
  `TESTCLUSTERS_DOWN_WAIT` seconds (1800). On AWS `shutting-down` counts as
  gone. Their control planes stay on.
  `empty <cloud> fixture` deletes only what the run in `E2E_FIXTURE_RUN` made.
- `std` and `auto` on Azure: the fixtures v2 clusters `setdrift-test-std`
  (AKS Free tier, 3 x `Standard_D2as_v7`) and `setdrift-test-auto` (AKS
  Automatic) in `setdrift-testclusters-rg`.

```sh
test/e2e/testclusters.sh up azure std      # start, wait for 3 Ready nodes, write ~/.kube/setdrift-test-std
KUBECONFIG=~/.kube/setdrift-test-std ...   # the usual test
test/e2e/testclusters.sh empty azure std   # delete the test namespaces, check no load balancer, claim, volume or loose disk is left
test/e2e/testclusters.sh down azure std    # az aks stop
test/e2e/testclusters.sh status            # every cloud's clusters, their power state and how long they've been up
test/e2e/testclusters.sh backstop --dry-run
```

- Azure calls sign in with `AZURE_CONFIG_DIR=~/.azure-mfs`, name
  `setdrift-mfs-sub` and the cluster's group on every `az aks` call, and refuse
  any other group. `empty azure std` also lists unattached disks in the
  cluster's node group, a read.
- AKS Automatic can't be pinned to three nodes of one size, and AKS refuses
  `az aks stop` on it. `up azure auto` opens a NodePool of `Standard_D2as_v7`
  only, capped at 6 vCPU, so at most three nodes, and caps AKS's default pool
  at 0. `down azure auto` caps it at 0 and waits for its nodes to go. Its
  control plane and the system nodes AKS runs for it stay on.
- AWS calls use the profile `setdrift` (`FIXTURE_AWS_PROFILE`), GCP calls only
  the project `FIXTURE_GCP_PROJECT` names. `FIXTURE_NODES` must be 1 to 3.
- A test holds the lock `testcluster-<cloud>-<mode>` (`e2e_lock` in
  e2e-lib.sh) while it runs. `status` reads every cloud; a cloud whose login
  fails reads `unknown`, and so does GCP when no project is set. So does any
  read that isn't clean: an empty or `None` state, a count that isn't a whole
  number, or a group or instance list that can't be read. Each cluster is read
  on its own, so one bad read never stops the others. A fixture is up while
  its node group or pool wants nodes or any of its instances still bills. A
  cluster that doesn't exist reads `missing`.
- `backstop [--dry-run] [cloud]` downs any cluster up past
  `TESTCLUSTERS_IDLE_MINUTES` (60) whose lock no live process holds, a
  cluster up for a time not known counting as past it. It never downs the
  Azure fixture or a cluster whose state can't be read. It fails when it
  can't read a cluster, can't confirm one off, or reads fewer than all five
  (`std`, `auto` and `fixture` on Azure, `fixture` on AWS and GCP). A missing
  fixture fails, since the fixtures always exist; a missing `std` or `auto`
  doesn't. It also lists, read-only, the clusters of
  `setdrift-testclusters-rg`, `setdrift-fixtures-rg` and
  `setdrift-e2e-testing-rg`, the EKS clusters of every region, the GKE
  clusters of the fixture's project and of the e2e project
  (`TESTCLUSTERS_GCP_E2E_PROJECT`, required) in every
  location, and the node groups or pools of `std` and each fixture. It fails
  on any one not in the inventory, on a list that can't be read or that some
  locations didn't answer, and on a list that leaves out one status found. A
  cluster is the inventory's by its name and where it lives (its group on
  Azure, the fixture's region on AWS, its project and zone on GCP), so a
  fixture's name anywhere else fails. A cluster younger than the idle time,
  at most 120 minutes, is noted as a test's; a creation time ahead of the
  clock fails. A cloud it can't sign in to when it lists fails too, even when
  `status` read it. Out of scope: `auto`'s node pools (its nodes come from
  NAP NodePools, which `status` reads). Each failure
  line starts `FAILED: <cloud> <mode>:` or `FAILED: <cloud> extra:`. One
  cluster's down can take up to about 65 minutes (settle, scale, wait), one
  after another; launchd never starts a run while the last one runs. A launchd job on the
  Studio runs a backstop every 15 minutes, and `fixture.sh` runs
  `backstop <cloud>` as its last step. It reads each lock again and takes it
  while it downs a cluster, so a test that started since keeps its cluster.
  A lock with no pid yet counts as held for its first 60 seconds, by
  `e2e_lock` and `backstop` alike.
- A run claims the cluster it makes (`e2e_claim`: its run id, the cluster's
  name and a heartbeat every minute). Past the idle time, `backstop` leaves a
  claimed cluster unreported only while the run lives and the heartbeat is
  younger than the idle time (at most 120 minutes). A claim covers only its
  own cluster, on the host the run is on. The backstop needs
  `TESTCLUSTERS_GCP_E2E_PROJECT` in its `backstop.env`.
- `down` by hand refuses while a test holds the cluster's lock.
- Fixture runs start only from the Studio. The locks and `.up` stamps are
  files on the host a run starts from, so the Studio's backstop can't see a
  run from another host and would down its cluster mid-run. `fixture.sh`,
  `testclusters.sh up` and `backstop` (not `--dry-run`) refuse on any host
  whose `hostname -s` isn't `studio`. `E2E_NOT_STUDIO=1` starts one anyway,
  with a warning; stop the Studio's backstop job for as long as it runs.
