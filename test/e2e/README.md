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
| [aks.sh](aks.sh) | The AKS run: a one-node AKS cluster in the resource group `setdrift-e2e-testing-rg`, the shared checks in [cloud-run.sh](cloud-run.sh), then cleanup however the run ends. See [AKS runs](#aks-runs) |
| [azure-guard.sh](azure-guard.sh) | `guard_delete`, the only way the AKS run deletes anything. It refuses anything the run didn't make |
| [azure-guard-test.sh](azure-guard-test.sh) | Tests `guard_delete` without Azure, with a stand-in `az` that deletes nothing |
| [matrix.sh](matrix.sh) | The translation matrix, `matrix.sh`: EKS, AKS and GKE up together, each populated and exported with `--cloud`, then every export translated and restored into every other cloud (six directions), the target reset before each restore. All three clusters are deleted however the run ends, GKE then AKS then EKS. Needs `AWS_PROFILE`, `AZURE_SUBSCRIPTION` and `GCP_PROJECT`; about 1½ to 2 hours and $6 to $9. Its steps are [matrix-steps.sh](matrix-steps.sh), and the results are in `~/.cache/setdrift-e2e/matrix-<time>/results.txt` |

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
- Cleanup deletes the role assignment, then the identity, then the cluster.
  It waits up to 10 minutes for AKS to remove the node resource group, and
  deletes it only if it's still there. It then warns about anything still
  tagged with the run's id.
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
