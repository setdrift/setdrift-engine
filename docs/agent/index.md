# Agent

The SetDrift agent runs in your cluster and keeps a signed snapshot of it at one destination, SetDrift or your own S3 bucket, so you have a record of every change without running `setdrift export` yourself.

## What it does

- **Captures the cluster** with the same pipeline as [`export`](../cli/commands/export.md), when it starts, after a change, every hour, and when someone asks for one in SetDrift. [Schedule](topologies.md#schedule) has the details.
- **Signs each snapshot** with a key it makes in the cluster, and sends it to the one destination you set.
- **Keeps snapshots in a buffer** while the destination can't take them, up to 200 MiB or 24 hours. Past either, the oldest are dropped first.
- **Checks its own permissions** when it starts and before every snapshot, and stops if it can read Secrets or reach them another way ([Permissions](permissions.md)).

It's a Helm chart, `oci://ghcr.io/setdrift/charts/setdrift-agent`, running the image `ghcr.io/setdrift/agent` for linux/amd64 and linux/arm64. Run one agent per cluster, in a dedicated namespace of its own, like `setdrift`. The chart fails in `kube-system`, `default`, `kube-public` and `kube-node-lease`, since its admission policy refuses any binding to every ServiceAccount in the agent's namespace, which other workloads there may need.

## Choose an install

There are two installs, the guarded install and the agent install. You can install either from the SetDrift app, which sends snapshots to SetDrift, or without it, keeping snapshots in your own bucket.

| Install | Where snapshots go | What runs in the cluster | Requirements |
|---|---|---|---|
| [Guarded install from the SetDrift app](install.md#guarded-install-from-the-setdrift-app) | SetDrift | Two pods. A collector reads the cluster and can't reach the internet. A gatekeeper doesn't read the cluster, checks every snapshot and is the only pod that reaches SetDrift | A SetDrift beta invitation, and a network plugin that enforces NetworkPolicy |
| [Agent install from the SetDrift app](install.md#agent-install-from-the-setdrift-app) | SetDrift | One pod that reads the cluster and sends to SetDrift | A SetDrift beta invitation |
| [Guarded install with your own bucket](install.md#guarded-install-with-your-own-bucket) | Your S3 bucket | One pod, pinned by digest, with a ClusterRole you apply from a file and an admission policy that refuses any other image and any other binding that names the agent | A bucket and an identity that can write to it, Kubernetes 1.30 or later, and `cosign` |
| [Agent install with your own bucket](install.md#agent-install-with-your-own-bucket) | Your S3 bucket | One pod | A bucket and an identity that can write to it |

In the chart, the guarded install from the SetDrift app is `topology=split`, and the other three are `topology=single`, the default.

## Why guarded first

Use a guarded install unless your cluster can't run one. The agent already removes recognized credentials before a snapshot leaves the cluster. A guarded install adds a second check that doesn't depend on the first.

- **With SetDrift**, the gatekeeper is that check. It's a separate pod with its own small image, released apart from the agent and far less often, so the code that decides what may leave the cluster changes rarely and is easy to review. It checks every snapshot against a fixed contract before it goes out. A snapshot that holds a Secret, a value in a credential format or a field the contract doesn't know stops at the gatekeeper, and snapshots stay in the cluster until you look. The collector, which reads your cluster, can't reach the internet at all.
- **With your own bucket**, the gatekeeper isn't available yet, since it forwards to SetDrift only. The guarded install with your own bucket puts the check in your hands instead. You run the exact image you verified, the agent's ClusterRole comes from a file you read, and the API server refuses any other image in the namespace and any binding that names the agent other than its own.

The agent installs exist for clusters a guarded install can't run on. The guarded install from the SetDrift app needs a network plugin that enforces NetworkPolicy, and the guarded install with your own bucket needs Kubernetes 1.30 for its admission policy.

## Requirements

| Requirement | Installs from the SetDrift app | Installs with your own bucket |
|---|---|---|
| Kubernetes | 1.30 or later | 1.30 or later |
| Helm | 3.14 or later, or Helm 4. Every upgrade uses `--reset-then-reuse-values`, which came in Helm 3.14 | The same for the agent install. The guarded install installs the chart by digest, which needs Helm 3.17 or later, or Helm 4 |
| Who installs | Someone who can create a namespace, a Secret, a ClusterRole and its binding, and ValidatingAdmissionPolicies. A cluster admin can | The same |
| Images | The nodes pull from `ghcr.io`, or a [mirror](topologies.md#private-registry-and-air-gapped) | The same |
| Network out | HTTPS to `ingest.setdrift.io` on port 443, from the gatekeeper or the agent | HTTPS to S3 in the bucket's region, and to AWS STS for the pod's identity |
| Network plugin | One that enforces NetworkPolicy for the guarded install from the SetDrift app, like Cilium, Calico, GKE Dataplane V2, or EKS with its network policy controller turned on | Optional. The chart's NetworkPolicy only applies where it's enforced |
| CPU and memory | The agent requests 100m CPU and 96Mi, with limits of 300m and 960Mi. The gatekeeper requests 50m and 32Mi, with limits of 150m and 576Mi. They fit about 6,000 objects and were tested at 10,000 on v0.7.0. See [Sizing](install.md#sizing) | The agent's alone |
| Storage | A 314Mi PersistentVolumeClaim on the default StorageClass, for the key and the buffer | None, an `emptyDir` |

> **To revisit:** TODO add the measured footprint (pods, CPU and memory at peak, images, RBAC objects) from docs/agent/footprint.md once #525 merges.

## What a snapshot holds

The same as an export's snapshot (see [Snapshots](../cli/snapshots.md)), every resource normalized and redacted, who manages each one, every finding, and the inventory without the cloud settings of `export --cloud`, with no Secrets. The inventory lists the Secrets the objects name, and the keys they name, so a restore knows what to supply (see [Handle secrets](../cli/secrets.md) for what else is redacted). Like every snapshot, it records when it was taken and what took it, here `setdrift-agent` and its version. The agent's snapshots use schema `setdrift.snapshot.v1alpha2`, which adds what ties each one to its cluster and to the one before it.

| Field | What it holds |
|---|---|
| Cluster fingerprint | The UID of the cluster's `kube-system` namespace, which stays the same for the cluster's life |
| Sequence | The snapshot's number, from 1 |
| Previous snapshot | The SHA-256 of the snapshot before it, so a missing or changed one shows |
| Object hashes | A SHA-256 of each object's manifest |
| Cluster and org | The IDs SetDrift enrolled the agent as, with SetDrift only |
| Opted in | The resources in `rbac.extraApiResources` the agent was started with, each a group and resource, an empty list when there are none. Unset in a snapshot from an earlier agent, so unknown |

Each snapshot is protobuf, compressed with zstd (`.pb.zst`). The agent signs the SHA-256 of the uncompressed protobuf with Ed25519. In a bucket, the `.sig` beside it holds the hash, the public key and the signature, and SetDrift gets the signature with the snapshot. The key is made by the agent and never leaves the cluster. It's kept in a file on the agent's volume, with the certificate and the sequence, readable only by the agent. With SetDrift the volume is a PersistentVolumeClaim and outlasts the pod. With S3 it's an `emptyDir`, which outlasts a restart of the container but not a new pod.

[`setdrift diff`](../cli/commands/diff.md) and [`setdrift snapshot json`](../cli/commands/snapshot-json.md) read a `.pb.zst`. They check each object's hash, and when the `.sig` is beside it, the signature, and name the key that signed it. A snapshot that changed after it was signed is an error. The check proves which key signed it, not whose key that is, so compare the key with the one your agent's earlier snapshots name.

## Data and privacy

The agent sends data to the one destination you set and nowhere else. It talks to the Kubernetes API and that destination, and with S3 to AWS for its credentials. It doesn't write to the cluster, and opens no port unless you turn metrics on. In the guarded install from the SetDrift app, the gatekeeper listens on port 8080 for the collector's snapshots, and 8081, a canary the collector's NetworkPolicy blocks.

| What leaves the cluster | When | To |
|---|---|---|
| Snapshots, as described above | Each snapshot | SetDrift or your bucket |
| A health report, its version, what its buffer holds, when it last took and sent a snapshot, its last error and how many snapshots it dropped | Every minute | SetDrift only |
| Its public key and certificate requests | At enrollment, and when the certificate or key is renewed | SetDrift only |

| What never leaves | Why |
|---|---|
| Secret values | The agent has no permission on Secrets and stops if it gets one |
| A value in a recognized credential format, like a private key, an AWS access key or a GitHub token, or under a secret-like name like `DB_PASSWORD` | The agent removes it before the snapshot is signed. In a guarded install with SetDrift, the gatekeeper refuses a snapshot that still holds one |
| Pod logs, exec sessions, node or pod proxies | The agent has no permission on them |
| The signing key | It's made in the cluster and stays on the agent's volume |

A random credential under a neutral key name in a ConfigMap isn't recognized, and is sent as it is and stored with the snapshot. Keep credentials in Secrets, or set [`configMaps`](settings.md#configmaps) to `keys` to drop every ConfigMap value. [Handle secrets](../cli/secrets.md) lists what is redacted, and the [security policy](../../SECURITY.md) says how to report an issue.

> **To revisit:** link setdrift.io's Security and data page (/docs/security/) here once it leaves draft.

## Pages

- [Install](install.md), one command block per install
- [Topologies](topologies.md), many clusters, destinations, the schedule, private registries and air-gapped clusters
- [Permissions](permissions.md), what the agent can read, what it must not do, and how to apply its RBAC yourself
- [Upgrade](upgrade.md), [Rollback](rollback.md) and [Uninstall](uninstall.md)
- [Settings](settings.md), every chart value
- [Troubleshooting](troubleshooting.md), every finding and error the agent raises, and the fix
