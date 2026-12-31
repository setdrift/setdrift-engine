# Ground-truth e2e

This suite proves each load balancer and Ingress exposure rule against what the real cloud builds. It never grades SetDrift by its own tables. The comparer in `compare/` doesn't import or read SetDrift's capability tables, and `oracle_guard_test.go` fails the build if it does.

## Merge order

This branch carries PR #507, whose `testclusters.sh` never stops a fixture while a test holds its lock `testcluster-<cloud>-fixture`: it reads the lock again and takes it around a down, so a lane never loses its cluster in the middle of a case. `testclusters-test.sh` checks that, and CI runs it.

## How a case runs

1. The source manifest goes on the source cluster, in a namespace `sd-gt-<run>-<case>` labeled `setdrift.io/e2e-run=<run>`.
2. A read-only probe asks the cloud what it built, like the NLB's scheme or the forwarding rule's load balancing scheme. The case's evidence pins the docs page or upstream source line that says why.
3. `setdrift export -n` and `setdrift translate` run for each target, and for each option of the case's decision.
4. The translation goes on the target cluster in its own namespace, and the same probe reads what that cloud built.
5. `gt judge` compares the two facts against the case's meaning, `same`, `expected`, `declared-loss` or `source-only`.

Every probe field declares where it comes from in `compare/probes.go`: the cloud's API, a controller, a node, the cluster, what the run applied, or the harness. Only the first four can judge a target. A field the run applied or the harness fills in is recorded, not judged, and a field with no declared source fails every case's loading.

A case covers its ids only when every run key it expands to passed or was a declared loss. A family, an id with a `/`, counts only when the case's translation reads it: `reads.yaml` lists what each case reads, `make test` fails when it's stale, and `go test ./pkg/translate -run 'TestGroundTruthReads$' -groundtruth.reads` rewrites it. A skipped or missing run covers nothing, and at a release nothing may be skipped. A family pending.yaml lists that a case's translation reads fails `make test`, so it moves to that case's covers. Every decision a case's translation asks is answered by the case, in `decisions` with a run per option or in `answers` with one option on every run, so no default decides for a case with nobody choosing.

A probe that can't read the cluster or the cloud fails the case and names what it couldn't read. A cluster the run can't read at all stops the run.

A source manifest may hold only kinds the suite knows are namespaced, and names no namespace. A translated overlay is refused if it holds anything outside the case's namespace. An Ingress with `tls`, a pre-shared certificate or a managed certificate is refused too, since the sweep doesn't list SSL certificates, and a pre-shared one is the user's.

A claim may be applied, but a case's manifest and a translated overlay never mount one. A Pod, Deployment, DaemonSet or Job in either that mounts a claim is refused. Before any apply, a server-side dry-run gives each claim the class the cluster would, and the apply is refused when that class binds at once. A translated StorageClass is the one cluster-scoped kind an overlay may hold. It's applied as `<case namespace>-<name>`, never marked default, and must wait for a consumer and delete its disk with its claim (`reclaimPolicy: Delete` or unset). The case's cleanup deletes it by its `setdrift.io/e2e-namespace` label.

Each storage fact says what it rests on in its `proof` field, which `results.tsv` prints.

- **Checked by dry-run, not built live.** The `storage-class` probe reads a claim and the cluster's classes with `kubectl get`, and dry-runs a claim naming no class to see what the DefaultStorageClass admission gives it. A class's dry-run checks its schema only, never what the driver makes of its parameters. The cases on EKS read this way only, inside a release run that has the EKS fixture up anyway.
- **Provisioned.** The `storage-provision` probe runs only as a target probe on `setdrift-fixture`. The runner applies one Pod of its own, `sd-gt-consumer`, in the case's namespace: the pause image, 10m CPU and 16Mi, no grace period. It mounts the translated claim, and only one whose class is the run's own, an Azure Disk class of that namespace that waits for a Pod and deletes its disk. The fixture's own CSI driver builds the disk through the translated class, with the fixture's own identity, in the fixture's own `MC_` group, so no new cloud right is needed. The probe reads the disk read-only with `az disk show --ids` on the volume's handle, refused outside that group, and reads its SKU, IOPS, MB/s and zones. It reads the host caching from the node's VM, `az vmss show --instance-id` or `az vm show`, the data disk of the disk's own id, never from the volume's `cachingMode`, which only echoes the translated class. A Pod that waits on a failed attach is read again until the volume deadline, since the attach-detach controller retries it, as a Premium SSD v2 disk's background copy to the node's zone can need.
- **Teardown.** After the probe, passed or not, `gt_az_provision_end` keeps the diagnostics first, redacted, in `<fact>.diagnostics/`: the Pod, claim and volume as YAML and described, the namespace's and the volume's events, the VolumeAttachment, the nodes' zone labels, the applied class, the CSI driver's logs since the case started, and the disk as Azure shows it. It then deletes the Pod and the claim, waits for the volume to go, and reads the disk again, expecting NotFound, and only Azure's ResourceNotFound for that disk's own id counts as gone. A claim with no volume yet is watched after its delete for a late volume, `pvc-<claim uid>`, or a ProvisioningSucceeded event, and a claim that was Bound, or provisioned, with no disk id ever found fails the case. A disk that stays fails the case, and the node resource group's inventory check at the end of the run still lists it.

## Commands

| Command | What it does | Cost |
|---|---|---|
| `make groundtruth-gate` | The unit tests, the completeness gate and a dry-run plan with its estimate, in a folder it removes after (`GT_WORK` keeps one) | None, no cloud calls |
| `test/e2e/groundtruth/fake.sh` | The whole run on three kind clusters, one per cloud, with `fake/cloud.py` standing in for `az`, `aws`, `gcloud`, `dig` and `curl`, then checks the capture | None, no cloud calls |
| `make e2e-groundtruth-catalog` | Instance types, permission actions and CLI flags against the clouds' catalogs | None, read-only, needs `GT_OWNER_OK=1` |
| `make e2e-groundtruth CLOUD=aws PHASE=1` | The cases on the standing fixtures | Bills, needs `GT_OWNER_OK=1` |

`CASE='lb/eks-*'` picks cases by id. `RELEASE=1` with `GT_RELEASE=vX.Y.Z` runs the gate in strict mode and the catalog checks, and fails on any skip.

Each source cloud is a lane that runs `GT_LANE_WORKERS` cases at once, 3 by default. Each cloud holds at most `GT_MAX_LB_<CLOUD>` of the run's load balancers at once, 10 by default. Each case deletes its namespaces when it ends.

GCP's trial runs at most 8 vCPUs. The run counts what's already running, Autopilot's own nodes too, and cases that need extra GCP nodes take turns for what's left. Autopilot sizes its own nodes, so a case with Autopilot work holds every free vCPU and runs alone on GCP. A case that can't fit even alone is skipped.

## Clusters

The suite runs on the standing fixtures and never creates, scales, stops or deletes them. A fixture without Ready nodes counts as down, and its cases are skipped.

| Cloud | Cluster | Set |
|---|---|---|
| AWS | `sd-aws-fixture-eks` in us-east-2 | `FIXTURE_AWS_PROFILE`, required, never the root user, and `FIXTURE_AWS_REGION` |
| Azure | `setdrift-fixture` in `setdrift-fixtures-rg` | `FIXTURE_AZURE_SUBSCRIPTION` |
| GCP | `sd-gcp-fixture-gke` in us-central1-a | `FIXTURE_GCP_PROJECT`, required |

A per-run cluster, like EKS Auto Mode, GKE Autopilot or AKS Automatic, is made and deleted by the caller. `GT_KUBECONFIG_<CLOUD>_<CLUSTER>` and `GT_NAME_<CLOUD>_<CLUSTER>` name it, like `GT_KUBECONFIG_AWS_AUTO_MODE`, and without them its cases are skipped. Its name must be a per-run one. On AWS that's `sd-gt-<run>-` or `setdrift-e2e-auto-<run>` from `eks-auto.sh`, since the sweep picks everything with that cluster's tag. On GCP it's `sd-gt-<run>-` or `sd-gcp-auto-<run>-gke` from `gke.sh`, in the GCP fixture's project. On Azure it's `sd-azure-auto-<run>-aks` from `aks.sh`, whose node resource group AKS deletes with the cluster, so that deletion is its sweep. A run refuses any other name. The `aks-standard` cluster is refused until a sweep exists for it.

The 6-way release run holds the three Automatic clusters with `E2E_HOLD`, see `e2e_hold` in `cloud-run.sh`, and sources the env files it writes. With an Automatic cluster up, each case's run on a fixture target is run again on its cloud's Automatic cluster (`Siblings` in `compare/expand.go`), with the case's own meaning. One the Automatic cluster can't host is skipped with the reason (`AutomaticSkip`), listed in the plan and `results.tsv`, and never fails a release. One that runs and fails counts like any other run.

A real run starts only on the Studio, since the locks the backstop reads are files on the host a run starts from. `E2E_NOT_STUDIO=1` starts one elsewhere, with a warning. A dry run starts anywhere.

Every CLI runs without prompts, and each lane's stdin is `/dev/null`, so a question fails at once instead of hanging the lane.

Run `fake.sh` before every real run. It runs every step for real against kind, so a harness bug shows up for free. Its facts are shapes for the harness to read, never evidence. A case judged on it proves the harness ran, not that a rule holds. `run.sh` refuses `GT_FAKE=1` unless each cloud CLI on `PATH` is the fake and each kubeconfig points at a cluster on this host.

## Capture

Nothing of a failed run is deleted before it's captured, into the run folder's `capture/`.

- **A failed case**, in `gt_case_end` before its namespaces go: its source manifest, export, translations, overlays, logs, facts and step timings, and all of each of its namespaces on each cluster. That's every object, the events, `describe` and every container's logs.
- **The run**, in the trap before any namespace is deleted or a cloud swept: the env names, flags, commit and tool versions, the plan, each cluster's nodes and controller logs, what's left in the run's namespaces, and each cloud's resources of the run, by the sweep's own listing, with the activity log of the run's time.

`capture/manifest.json` lists every item, read or not, with why. No secret value is written, and no raw read is ever on disk. Each kubectl, cloud CLI or log read is piped straight into `capture-redact send`, which streams it to the run's one redactor, `capture-redact serve`. Only the redactor writes, and only what it redacted, into a new file it renames into place. A read killed midway, by SIGKILL too, never reaches its end, so the redactor drops it, and the redactor ends when `run.sh` does, however it ends. The redactor is `test/e2e/redactor`, and it judges every read with `pkg/redact`, the redaction the CLI uses. YAML and JSON are redacted as documents, text line by line and word by word, and every file is also judged as raw text, so a secret in a comment, after a document's end or under an earlier duplicate key never stays. A file that can't be parsed or judged is kept only as a placeholder that says why. A Secret is read as its name, type and key names, and env values aren't read at all.

The run's own Secret values are never read back from a cluster. The redactor learns them from each manifest the run applies, and from the values the run planted, handed to it on an inherited descriptor, never in env or an argument. It holds them only in memory, as HMACs under a key made for the run, and finds them in any shape, inside a longer word, with markdown or punctuation around them, ANSI-colored, in hex or base64 of any depth, escaped, or split across lines, `--timestamps` prefixes and all. A value any rule takes out once is hidden in every later document, line and file of the run, and when the run ends the redactor hides it again in every file it wrote before. At its start a run removes the `capture-raw/` folder and `.raw` files an earlier harness left in any run folder under `~/.cache/setdrift-e2e` that holds a `.setdrift-e2e-run` marker.

`fake.sh` makes its planted values fresh for each run, 12 random characters or more each, and checks that. It plants them in every namespace of its run in every shape above, one the run never hands the redactor too, which the log shows first as a password. It fails if one shows up anywhere in the run folder or `run.sh`'s output, as is, in base64 once or twice, hex or URL-encoded, or as a half of a split one.

`../rescrub.sh <run folder>` redacts a run folder already written again, in place, and lists what it changed. It rewrites only a folder inside `~/.cache/setdrift-e2e` that holds `.setdrift-e2e-run`, the marker `run.sh` writes in each run folder. A run folder another tool wrote, or one copied from an older run, can be rescrubbed by adding the marker by hand, `touch <run folder>/.setdrift-e2e-run`, once you've checked the folder holds only that run. It never touches `.git`, and fails when it finds no file. `GT_CAPTURE_SECONDS` bounds the run's capture, 600 by default, and `GT_CAPTURE_CASE_SECONDS` each case's, 180.

## Cleanup

The trap stops every lane first, with everything each lane started, then deletes the run's namespaces left on every cluster. It deletes them only once the run held every lock, so a run that stops at a lock another run holds never touches that run's namespaces. A run's id is the minute and 4 random hex digits, so two runs rarely share one.

`lib/sweep.sh` then waits for the clouds to delete what they built, and deletes anything left. It finds a resource by the tags and descriptions the clouds wrote for the run's namespaces, by the uids of the run's Services and the names its Ingresses recorded, and on a per-run Auto Mode cluster by that cluster's `eks:eks-cluster-name` tag. A listing it can't read fails the sweep. On Azure every delete goes through `guard_gt_delete` in `azure-guard.sh`, below, and a refusal stops the run and names the resource.

Before a namespace goes, the run records the uid and addresses of each load balancer Service, and the url map, target proxy and forwarding rule names GKE wrote on each Ingress. A recorded name matches only a resource of its own kind. The `static-ip` annotation isn't recorded, since it can name an address the user reserved, and the sweep never deletes an address by its name.

Some rules live in a security group the cluster shares with other Services.

- **Azure.** `cloud-provider-azure` names a Service's NSG rules by a hash of protocol, sources and ports, not by its uid, so one rule can serve several Services. A `k8s-azure-lb_` rule whose destination is an address of the run's Services is picked, and the guard takes only the run's addresses out of it.
- **AWS.** A rule in another group, like the nodes' group, that lets in a security group of the run is listed for the owner and never deleted. The run's group waits for that rule, so it isn't tried.

Disks of a claim or StatefulSet are found by the namespace each cloud tags or describes them with, and service attachments by the ServiceAttachment they name.

## Azure deletes

On `setdrift-fixture` the run leaves the node resource group as it found it. Before any lane applies anything, `gt_az_start` lists every resource there, every load balancer frontend, rule and probe, and every security rule, in `azure-start.jsonl` in the run's folder. The sweep picks only what is new since that list, and the run passes only when the group matches it again after the sweep. Anything missing, changed or new, like something new the sweep can't tie to the run, stops the run for the owner, listed in `azure-left.txt`.

A run won't start while the group holds what looks like an earlier run left, a resource AKS tagged for an `sd-gt-` or `sd-e2e-` namespace, since it would keep them on its start list as the fixture's own. It names each one and how to clean it. `E2E_FIXTURE_ACCEPT_LEFTOVERS=1` keeps them on the start list instead, with a warning. `fixture.sh` makes the same check, `azure_leftovers_check` in `azure-guard.sh`.

The sweep deletes only through `guard_gt_delete` in `azure-guard.sh`. It reads each target again just before it acts, and refuses anything it can't show is the run's.

1. **Exact node resource group.** The guard reads the node resource group from `setdrift-fixture` itself with `az aks show`, for every delete. It refuses an answer that isn't that cluster, a group whose `managedBy` isn't that cluster (whatever the group's name), the cluster's own group, the e2e group, and any id outside that one group. Ids are compared whole and without case, so a group whose name only starts the same is refused.
2. **Ownership at delete time.** For an address, Private Link service, disk or snapshot it reads the tags again just before the delete. Every Service its `k8s-azure-service` or `k8s-azure-owner-service` tag names, and every claim namespace, must be in an `sd-gt-<run>-` namespace of this run. A resource with none of those tags is refused, and so is one whose type isn't the kind the sweep picked.
3. **Load balancer parts.** It deletes only rules, probes and frontends named `a<uid31>` or `a<uid31>-...` for a uid the run recorded, and only when no live Service on the cluster has that name. It never deletes a load balancer itself. The name is `a` and the uid without dashes, cut to 32 characters, from `DefaultLoadBalancerName` in `k8s.io/cloud-provider@v0.37.4 cloud.go:89-98`, which `cloud-provider-azure@v1.37.7` returns from `GetLoadBalancerName` (`azure_loadbalancer.go:534-536`). Frontends add `-<subnet>` (`azure_loadbalancer.go:5210-5229`), rules add `-<subnet>-<protocol>-<port>` (`azure_standard.go:286-303`), dual stack adds `-IPv6` (`azure_utils.go:499-504`), and a probe takes its rule's name (`azure_loadbalancer_healthprobe.go:199`).
4. **NSG rules.** It removes the run's recorded addresses from a `k8s-azure-lb_` rule and keeps every other destination. It deletes the rule only when no other destination is left. An address a live Service holds again, or a pending one asks for in `spec.loadBalancerIP` or its `azure-load-balancer-ipv4` or `-ipv6` annotation, stays, and is refused for the owner. It reads the Services only through the kubeconfig's current context, which must be named `setdrift-fixture` and point at the API server `az aks show` names for it, a server of `https://<host>`, a port and a slash at most, with no `user@`. The fixture sweep's guard changes a rule the same way, both through `guard_nsg_strip`.
5. **The start list.** It refuses anything on the run's start list, `azure-start.jsonl`, however much it looks like the run's, and refuses everything when that list is missing or can't be read. So a rule shared with the fixture's own Services at the start is never changed, the cloud controller takes the run's addresses out of it.
6. **Refusals.** A Private Link service with a private endpoint connection, and a frontend a Private Link service still uses, are refused for the owner.
7. **Tests.** `azure-guard-test.sh` has a test for each refusal and each allowed delete, with a fake `az` and `kubectl` on `PATH`, so no test reaches a cloud.
8. **Lock and log.** `run.sh` holds `testcluster-azure-fixture` from before its lanes until after the findings check. The sweep and every delete check this run still holds it. Every delete, update and refusal is logged in the run's folder, in `azure-guard.log`.

## Fixture org findings

Last, `lib/findings.sh` waits for each fixture's agent to send a snapshot taken after the cleanup, then for every finding in a namespace of the run to close. It needs `SETDRIFT_TOKEN`, a read-only findings token of the fixture org, and each fixture's cluster name there in `GT_ORG_CLUSTER_AZURE` (`azure-fixture` by default), `GT_ORG_CLUSTER_AWS` and `GT_ORG_CLUSTER_GCP`.

A run that applies on `setdrift-fixture` without the check is refused before it applies anything. On AWS and GCP the check runs when it's set, and a release needs it on every fixture.

## Bad user values

`values/` holds what a user could write into a target profile that the target cloud refuses, or takes and reads another way. The property is that none of them leaves translate without a refusal, a question or a warning naming it, and a value that weakens security is stopped on, or refused with the source's exposure written instead, not only warned of. A load balancer value the cloud misreads may build it public, so translate has to stop on it too. A case is one field on one cloud, its variants are the forms a wrong value takes, like case, spaces, units, out of range and the wrong type, beside at least one control translate must take.

`values_test.go` runs setdrift on each case's own manifests, so it needs no cluster and runs with `go test`. A variant marked `xfail` is one SetDrift doesn't catch yet. The test fails once it does, so the mark is removed then.

On a fixture run `values-cloud.sh` gives each value, as written, straight to the fixture's cloud and records what it did in `values-cloud.tsv`. `cloud: refuses` and `cloud: misreads` come from the upstream source the case names and fail the run when the cloud does otherwise. `cloud: record` isn't proven either way, so the run only records it. A load balancer in these cases allows only a documentation range in, so one made public by mistake lets nobody in.

These cases are apart from `cases/`, since they expect a refusal where those compare two clouds, and `run.sh` doesn't run them.

## Files

| Path | What it holds |
|---|---|
| `cases/` | One folder per case, `case.yaml` and its `source.yaml` |
| `values/` | The bad user values, one folder per field and cloud |
| `inventory.yaml` | The design's inventory ids, by phase |
| `pending.yaml` | The families no case covers yet, by phase |
| `reads.yaml` | The families each case's translation reads, generated by `pkg/translate`'s test |
| `waivers.yaml` | Families no cloud can build, each with dated evidence |
| `catalog/` | Phase 0's catalog checks |
| `compare/` | The comparer, `gt`, which reads only the cases and the clouds' answers |
| `lib/` | The cluster, probe, lane, sweep, findings and capture steps of `run.sh` |
| `fake/` | `fake.sh`'s stand-in clouds and what each kind cluster needs to look like its fixture |
