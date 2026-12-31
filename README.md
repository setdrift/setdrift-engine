# SetDrift

Kubernetes should make infrastructure as portable as containers made code. Today, SetDrift transforms live clusters into a clear, versioned record of what's actually running, so teams can plan disaster recovery, migrate between regions and platforms, and measure drift over time to codify it or clean it up.

## setdrift-engine

This repository is SetDrift's open-source engine and its CLI, `setdrift`. The engine, in `pkg/`, reads a cluster and turns it into a secure, verifiable set of files you can keep in Git: cluster-specific details are stripped, and each top-level object is listed with who manages it. Secret values are read through the Kubernetes API, held in memory only, and replaced before anything is written. Other values that look like credentials are replaced on a best-effort basis.

The CLI puts the engine to work:

- **Export** a running cluster, or a folder of manifests, into a repository you can apply.
- **Translate** an export for another cloud.
- **Verify** an export or a rebuild against a running cluster.
- **Diff** two clusters, or a cluster against its own earlier snapshot, showing only meaningful differences.

It's tested on Amazon EKS, Azure AKS and Google GKE, and on local clusters like kind.

## Quick start

Get started with a few commands:
```sh
brew install setdrift/tap/setdrift
setdrift diff east west           # what differs between two clusters (kubeconfig contexts), no setup needed
setdrift export                   # the current kubeconfig context, into ./setdrift-export
setdrift verify setdrift-export   # dry-run the export against the cluster
```
Open `setdrift-export/clusters/<cluster>/README.md` for what the export
found, and RESTORE.md for recreating the cluster. Each export also saves a
snapshot of everything it read to `setdrift-export/snapshots/`, kept out of
Git, so you can see later what changed: `setdrift diff setdrift-export/snapshots/<time>-<cluster>.pb <context>`.

Export reads with your kubeconfig credentials and is read-only. It needs
get and list on every type it exports. The built-in `view` ClusterRole isn't
enough. It has no cluster-scoped types (StorageClasses, CRDs, PersistentVolumes),
no Nodes, no Secrets or RBAC objects, and custom resources only where an operator
adds them to it. The [setdrift-export](deploy/permissions/kubernetes/setdrift-export.yaml)
template grants get and list on everything, Secret values included.
Verify also needs patch, for its dry-run, which the API server checks and then
discards. RBAC can't limit patch to dry runs, so a role that lets verify run
lets its holder change those objects for real. [Permissions](https://setdrift.io/docs/cli/permissions/kubernetes/#choosing-a-role)
compares the options, from least to most access.

For other install environments, see [Install](https://setdrift.io/docs/cli/install/)


## Try it with me

SetDrift is built by one developer, and I'm looking for platform teams to try it and tell me where it falls short.

- **A 20-minute research call -** I ask how you run your clusters today, what goes wrong when you move or rebuild one, and what you still check by hand. No screen share, no demo unless you ask for one, and no sales follow-up.
- **Try it first on kind or staging -** [Sample output](docs/cli/sample-output.md) builds two kind clusters on your laptop and shows what each command prints on them, so you can see it before running anything. On staging, the [setdrift-export](deploy/permissions/kubernetes/setdrift-export.yaml) role covers `export` and `diff`.

What the CLI does on your machine, with where to check each one in the code.

- It talks to your cluster's API server with your kubeconfig credentials. Your kubeconfig's own credential plugin, like `aws eks get-token`, runs as it does for kubectl.
- It calls your cloud's API only from `export`, and only when you pass `--cloud` or a `--cloud-*` flag, which turns it on ([cmd/setdrift/cloud.go](cmd/setdrift/cloud.go)). `diff` and `verify` never call a cloud.
- There's no telemetry and no update check. `go list -deps ./cmd/setdrift` shows every package the CLI is built from.
- Secret values reach your machine, as the Secrets are listed through the API. They're held in memory only and replaced before any other step sees them and before anything is written ([pkg/pipeline/pipeline.go](pkg/pipeline/pipeline.go), [pkg/redact](pkg/redact)). The key names are kept, and for Helm's release Secrets, the chart's metadata, never the release's values.
- `export` and `diff` only read, and write only to your local output folder. `verify` asks the API server for a dry-run, which it checks and then discards.
- Every release publishes `checksums.txt`, and GitHub attests where each archive was built, so `gh attestation verify <archive> --repo setdrift/setdrift-engine` checks a download ([.goreleaser.yaml](.goreleaser.yaml)). Homebrew checks the checksum itself. The curl script checks the checksum. From v0.7.1 it checks the attestation too, as the PowerShell script already does, when `gh` is installed and signed in ([scripts/install.sh](scripts/install.sh)).

To set up a call, write to me through the [contact form](https://setdrift.io/company/contact/) with "Research call" as the subject, which stays private. To tell me in public what it got wrong, open a [Try it with me](https://github.com/setdrift/setdrift-engine/issues/new?template=try-it.yml) issue.

## Key features

- **A clear record of what's running** - `setdrift export` turns the
  resources you and your tools created in a live cluster into a repository
  you can apply: CRDs first, then cluster-scoped
  objects, then each namespace, with the server's defaults, status and
  controller state stripped, so it applies cleanly to another cluster or
  under Argo CD or Flux. What the platform creates in every cluster (EKS,
  AKS, GKE or kind) is left out, and so are runtime state and the data in
  volumes ([what export leaves out](https://setdrift.io/docs/cli/output/#what-export-leaves-out)).
  Each export also saves a snapshot, kept out of Git, to compare against later.
- **What isn't in Git** - Every object is classified by who manages it: Argo
  CD, Flux, Helm, an operator, the platform, or nobody. The summary and the
  export's README list what was applied by hand, namespace by namespace:
  the drift to adopt into Git (`--unmanaged-only`).
- **Secret values are never written** - Export lists Secrets through the
  Kubernetes API, so their values reach your machine. Each one is held in
  memory and replaced with a placeholder as the list arrives, before anything
  else sees it, and only the key names are kept. Outside Secrets, a value in a
  known credential format or under a name like `password` is replaced too.
  That check is best effort, so keep credentials in Secrets. Secrets are
  saved with their values removed and are never applied. For each one, the
  export writes an ExternalSecret, so External Secrets Operator can rebuild
  it in the new cluster from your secret manager, where you store the values
  yourself.
- **Disaster recovery: a rebuild checklist** - RESTORE.md is the checklist
  for recreating the cluster's configuration, with the commands filled in: CRDs to create
  first, Helm releases to install with their chart versions, webhooks to
  wait for, secrets to supply and volumes to bring over. With `--cloud`, it
  adds the cloud's side on EKS, AKS and GKE: the cluster's settings, node
  pools and add-ons, and what each workload's cloud identity may do, in
  plain words. SetDrift doesn't copy volume data. For that, RESTORE.md points
  to a backup tool like Velero, which backs up and restores volumes, or to
  the app's own tools.
- **Migration: translate for another cloud** - `setdrift translate --to
  eks|aks|gke` rewrites an export for another platform: storage classes,
  load balancers and node placement, plus an IAM policy, Azure custom role
  or Google custom role for each workload identity, granting no more than
  the source did. What has no one-to-one equivalent becomes a decision for
  you in `translate-decisions.yaml`.
- **Check it applied** - `setdrift verify` dry-runs the export against the
  cluster and reports how much would change, none if the export is
  applied. It compares only the fields the export holds, so it can't see a
  field the export left out, and it doesn't check that Pods run or that the
  cloud built what was asked. Differences are grouped by cause, with the cluster's and the
  export's values and who set them (`kubectl edit`, a scale, a deploy), and
  each run writes a report to `setdrift-export/verify/`. It also fails where
  a network policy would apply without anything enforcing it.
- **Drift: cluster diff** - `setdrift diff` compares across locations or
  across time: two clusters now (`setdrift diff east west`: how do they
  differ?), or one cluster with its own earlier snapshot (what changed since
  Monday, and who changed it?). It reads both clusters directly, with no
  export or setup needed, and shows only meaningful differences: server
  defaults, status, controller state, replicas an autoscaler sets and
  Secret values don't show up. A value that differs only in each cluster's
  name, region or account is set apart, so the same ECR image in us-east-1
  and us-west-2 matches, while `app:v1.4.2` against `app:v1.4.3` is
  flagged. Images are compared by tag, not digest, so one tag pushed twice
  with different contents still matches. Field by field, with who manages each resource on each side and
  the Helm chart versions.

> **Status: early (v0.x).** Export and verify are tested end to end on real
> EKS, AKS and GKE clusters (standard clusters for v0.7.0, not EKS Auto
> Mode, AKS Automatic or GKE Autopilot), with Argo CD, Flux, External
> Secrets Operator and Helm releases, including a full delete-and-restore
> into a second cluster on EKS ([test/e2e](test/e2e)), and on kind.
> Translate is tested on real clusters from time to time, not on every
> release. Those runs check that a translation applies, not yet how each
> cloud then behaves. The output is generic, for any conformant cluster.

## Install

One command for each tool, for Intel/AMD and ARM:

| Tool | Command |
|---|---|
| Homebrew (macOS, Linux) | `brew install setdrift/tap/setdrift` |
| curl (macOS, Linux, WSL) | `curl -fsSL https://setdrift.io/install.sh \| sh` |
| PowerShell (Windows) | `irm https://setdrift.io/install.ps1 \| iex` |
| Go 1.27+ (any OS) | `go install setdrift.io/setdrift-engine/cmd/setdrift@latest` |

Where each one installs, installing a given version or by hand, checking a
release, and running as `kubectl setdrift`: see [Install](https://setdrift.io/docs/cli/install/).

Check it works with `setdrift version`


## Usage

```sh

# using the default config and default context, export all namespaces into ./setdrift-export
setdrift export

# Using the kubeconfig ~/.kube/prod-clusters, use context prod, export namespaces payments and checkout only, into ./out
setdrift export --kubeconfig ~/.kube/prod-clusters --context prod -n payments -n checkout -o ./out

# Choose where the snapshot goes: a named file, or a directory 
# default format: ./setdrift-export/snapshots/<time>-<cluster>.pb and .json --no-snapshot for none)
setdrift export --snapshot ~/snapshots/ --snapshot-json prod.json

# Only export the resources that are not identified as being managed, e.g. no helm indicators
# Resolve false positives from CI/CD pipelines by stamping the setdrift.io/source-*
# annotations on what each pipeline deploys: see
# https://setdrift.io/docs/cli/pipeline-integration/source-annotations/, e.g. setdrift.io/source-repo: github.com/setdrift/setdrift-engine
setdrift export -o ./out --unmanaged-only

# Choose the secret manager the ExternalSecrets read from (auto, generic, aws-secrets-manager, aws-parameter-store or none), the store's name and the remote key names: see https://setdrift.io/docs/cli/secrets/#secret-managers. On Azure Key Vault or Google Secret Manager, set a key template without slashes
setdrift export -o ./out --external-secrets aws-parameter-store \
  --secret-store params --secret-key-template '/prod/{{.Namespace}}/{{.Name}}'

# On EKS, also read the settings held in AWS (Pod Identity, IRSA role trust, access entries, add-ons, EBS volume details) for RESTORE.md; read-only
setdrift export -o ./out --cloud

# Offline Mode: read manifests from a directory instead of a cluster
setdrift export --from-dir ./manifests --cluster-name test -o ./out

# Check the export: its platform set on a cluster of the same platform, else
# the generic set (--set generic|platform to choose). Writes a Markdown and
# JSON report to ./out/verify/ (-o for another directory, --no-report for none)
setdrift verify ./out
setdrift verify ./out -o ./verify-reports --threshold 100

# Compare two clusters, can be two context names for default kubeconfig. two directories 
# ./staging ./prod, or two snapshots *-prod.pb *-staging.pb
setdrift diff staging prod

# Compare a cluster with an earlier snapshot of itself 
setdrift diff ./out/snapshots/2026-11-16T090000Z-prod-000-7c1a.pb prod   # what changed since Monday

# what differs, who manages it on each side 
setdrift diff staging prod --map-namespace shop-staging=shop --exit-code

# differences in a cluster's own values
setdrift diff prod prod --map-namespace shop=shop-canary   # two namespaces of one cluster

# Inspect a snapshot (the .json beside each .pb is the same, written by export)
setdrift snapshot json ./out/snapshots/2026-11-16T090000Z-prod-000-7c1a.pb
```

## Further reading

- **Sample output.** What `export`, `verify`, `translate` and `diff` print on a small example, from real runs. See [Sample output](docs/cli/sample-output.md).
- **Which comparison?** When to compare a cluster with its own snapshot, two clusters with each other, or an export with a cluster. See [Choose a comparison](https://setdrift.io/docs/cli/which-comparison/).
- **What `diff A B` Reads.** How `diff` tells a kubeconfig context from a snapshot file or a directory, and what it does when a name is both. See [setdrift diff](https://setdrift.io/docs/cli/commands/diff/#inputs).
- **Snapshots.** What each export saves to `snapshots/`, why it stays out of Git, and how to compare against it later. See [Snapshots](https://setdrift.io/docs/cli/snapshots/).
- **Output.** The layout of an export, platform identification, CRDs, Helm, storage, and exporting again. See [Output](https://setdrift.io/docs/cli/output/).
- **Secrets.** How every Secret value is dropped right after it is read, what else is redacted, and the secret managers the ExternalSecrets can read from. See [Secrets](https://setdrift.io/docs/cli/secrets/).
- **Permissions.** Every permission each command uses, down to each Kubernetes verb and cloud action, with a page each for [Kubernetes](https://setdrift.io/docs/cli/permissions/kubernetes/), [AWS](https://setdrift.io/docs/cli/permissions/aws/), [Azure](https://setdrift.io/docs/cli/permissions/azure/) and [Google Cloud](https://setdrift.io/docs/cli/permissions/gcp/), templates to apply in [deploy/permissions](https://github.com/setdrift/setdrift-engine/tree/main/deploy/permissions), and what happens with limited access. See [Permissions](https://setdrift.io/docs/cli/permissions/).
- **Source annotations.** The annotations a CI/CD pipeline stamps so its resources are not taken for ones applied by hand. See [Source annotations](https://setdrift.io/docs/cli/pipeline-integration/source-annotations/).
- **How it works.** The pipeline from collect to emit, and what each package does. See [How it works](https://setdrift.io/docs/cli/how-it-works/).
- **Contributing.** Reporting a bug, setting up, building and testing, and what a pull request needs. See [CONTRIBUTING.md](CONTRIBUTING.md), and [docs/contributing](docs/contributing) for development, releasing and the Go import path.
- **Compatibility.** The Kubernetes versions and platforms SetDrift is built and tested against. See [Compatibility](https://setdrift.io/docs/cli/compatibility/).
- **Security.** See [SECURITY.md](.github/SECURITY.md) to report a vulnerability. A secret value stored, printed or sent anywhere is one.
- **License.** [Apache-2.0](LICENSE)
