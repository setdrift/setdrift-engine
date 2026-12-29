# Ground-truth e2e

This suite proves each load balancer and Ingress exposure rule against what the real cloud builds. It never grades SetDrift by its own tables. The comparer in `compare/` doesn't import or read SetDrift's capability tables, and `oracle_guard_test.go` fails the build if it does.

## How a case runs

1. The source manifest goes on the source cluster, in a namespace `sd-gt-<run>-<case>` labeled `setdrift.io/e2e-run=<run>`.
2. A read-only probe asks the cloud what it built, like the NLB's scheme or the forwarding rule's load balancing scheme. The case's evidence pins the docs page or upstream source line that says why.
3. `setdrift export -n` and `setdrift translate` run for each target, and for each option of the case's decision.
4. The translation goes on the target cluster in its own namespace, and the same probe reads what that cloud built.
5. `gt judge` compares the two facts against the case's meaning, `same`, `expected`, `declared-loss` or `source-only`.

A case covers its ids only when every run key it expands to passed or was a declared loss. A skipped or missing run covers nothing, and at a release nothing may be skipped.

A source manifest may hold only kinds the suite knows are namespaced, and names no namespace. A translated overlay is refused if it holds anything outside the case's namespace.

## Commands

| Command | What it does | Cost |
|---|---|---|
| `make groundtruth-gate` | The unit tests, the completeness gate and a dry-run plan with its estimate | None, no cloud calls |
| `make e2e-groundtruth-catalog` | Instance types, permission actions and CLI flags against the clouds' catalogs | None, read-only, needs `GT_OWNER_OK=1` |
| `make e2e-groundtruth CLOUD=aws PHASE=1` | The cases on the standing fixtures | Bills, needs `GT_OWNER_OK=1` |

`CASE='lb/eks-*'` picks cases by id. `RELEASE=1` with `GT_RELEASE=vX.Y.Z` runs the gate in strict mode and the catalog checks, and fails on any skip.

Each source cloud is a lane that runs `GT_LANE_WORKERS` cases at once, 3 by default. Each cloud holds at most `GT_MAX_LB_<CLOUD>` of the run's load balancers at once, 10 by default. Each case deletes its namespaces when it ends.

## Clusters

The suite runs on the standing fixtures and never creates, scales, stops or deletes them. A fixture without Ready nodes counts as down, and its cases are skipped.

| Cloud | Cluster | Set |
|---|---|---|
| AWS | `sd-aws-fixture-eks` in us-east-2 | `FIXTURE_AWS_PROFILE`, `setdrift` by default, and `FIXTURE_AWS_REGION` |
| Azure | `setdrift-fixture` in `setdrift-fixtures-rg` | `FIXTURE_AZURE_SUBSCRIPTION` |
| GCP | `sd-gcp-fixture-gke` in us-central1-a | `FIXTURE_GCP_PROJECT`, required |

A per-run cluster, like EKS Auto Mode or GKE Autopilot, is made and deleted by the caller. `GT_KUBECONFIG_AWS_AUTO_MODE` and `GT_NAME_AWS_AUTO_MODE` name it, and without them its cases are skipped.

## Cleanup

The trap stops every lane first, with everything each lane started, then deletes the run's namespaces left on every cluster.

`lib/sweep.sh` then waits for the clouds to delete what they built, and deletes anything left. It finds a resource by the tags and descriptions the clouds wrote for the run's namespaces, by the uids of the run's Services and the names its Ingresses recorded, and on a per-run Auto Mode cluster by that cluster's `eks:eks-cluster-name` tag. A listing it can't read fails the sweep. On Azure a leftover stops the run for the owner, since `azure-guard.sh` doesn't know `sd-gt-` namespaces yet.

## Fixture org findings

Last, `lib/findings.sh` waits for each fixture's agent to send a snapshot taken after the cleanup, then for every finding in a namespace of the run to close. It needs `SETDRIFT_TOKEN`, a read-only findings token of the fixture org, and each fixture's cluster name there in `GT_ORG_CLUSTER_AZURE` (`azure-fixture` by default), `GT_ORG_CLUSTER_AWS` and `GT_ORG_CLUSTER_GCP`.

A run that applies on `setdrift-fixture` without the check is refused before it applies anything. On AWS and GCP the check runs when it's set, and a release needs it on every fixture.

## Files

| Path | What it holds |
|---|---|
| `cases/` | One folder per case, `case.yaml` and its `source.yaml` |
| `inventory.yaml` | The design's inventory ids, by phase |
| `pending.yaml` | The families no case covers yet, by phase |
| `waivers.yaml` | Families no cloud can build, each with dated evidence |
| `catalog/` | Phase 0's catalog checks |
| `compare/` | The comparer, `gt`, which reads only the cases and the clouds' answers |
| `lib/` | The cluster, probe, lane, sweep and findings steps of `run.sh` |
