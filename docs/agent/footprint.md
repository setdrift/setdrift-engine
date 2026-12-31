# Footprint

This page shows what the SetDrift agent runs on your cluster, what it asks the scheduler for, what it uses and what else it creates, so you can plan for it and check it yourself.

## What runs on your cluster

| Install | Pods | What each one does |
|---|---|---|
| Standard (`topology: single`, the default) | 1 | The agent reads the cluster and sends snapshots to your destination |
| Guarded (`topology: split`) | 2 | The collector reads the cluster and reaches only the API server and the gatekeeper. The gatekeeper reads none of the cluster, checks each snapshot and is the only pod that reaches ingest |

Neither install runs a DaemonSet, a CronJob or a Job, and neither adds a CRD or a webhook. On Kubernetes 1.30 or later each adds two admission policies with their bindings, `<release>-tokens` and `<release>-exec`, which keep SetDrift's credentials and pods to SetDrift (see [Permissions](permissions.md)). Neither creates cloud resources, no load balancer, ingress or cloud operator object. With persistence on, the default with ingest, its buffer is a PersistentVolumeClaim, and on EKS, AKS and GKE the cluster's storage class backs that claim with a cloud disk.

## Typical footprint

Measured on kind, a one-node cluster running Kubernetes 1.37 with a few Deployments in a `shop` namespace, for the Guarded install with the v0.7.0 images, sampled every 15 seconds for 4 minutes, twice. A cluster with more objects uses more agent memory, since the agent holds what it reads while it builds a snapshot.

| Item | Guarded install on kind |
|---|---|
| Pods | 2, one container each |
| CPU requested | 150m (agent or collector 100m, gatekeeper 50m) |
| Memory requested | 128 MiB (96 MiB and 32 MiB) |
| Limits | 450m of CPU (300m and 150m) and 1536 MiB of memory (960 MiB and 576 MiB) |
| CPU used | 11m to 19m at peak |
| Memory used | 66 MiB at peak (collector 59 MiB, gatekeeper 8 MiB), about 59 MiB at the median |
| Images | 2, 15.9 MiB compressed for arm64 |
| RBAC | 1 ClusterRole with 2 rules, read only, and 1 ClusterRoleBinding. The rules name 31 built-in resources and groups, plus one group for each CRD group in the cluster |
| ServiceAccounts | 1 |
| NetworkPolicies | 2 |
| PersistentVolumeClaims | 1 of 314 MiB, the buffer |
| Secrets | 1, the enrollment token you create, plus Helm's record of each release revision |
| ConfigMaps | 2, the gatekeeper's signing keys and the ingest CA |
| Services | 1, the gatekeeper's |
| Admission policies | 2 with their bindings, on Kubernetes 1.30 or later |
| Cloud resources | None |

The Standard install is the collector's row alone, one pod asking for 100m of CPU and 96 MiB of memory, with limits of 300m and 960 MiB.

Every e2e run that installs SetDrift measures this footprint on its cluster and fails when an item grows past its budget in [`test/e2e/footprint-budget.yaml`](https://github.com/setdrift/setdrift-engine/blob/main/test/e2e/footprint-budget.yaml). It also fails when the measurement or the check stops with an error, when anything it reads can't be read, or comes back empty where no cluster's is, and when a budget item every run must measure has nothing measuring it, or a usage item has nothing measuring it on a run that read usage. Usage on a cloud whose budget doesn't set it yet only warns. It fails when a SetDrift container has no CPU or memory limit, or is OOMKilled during the run. It fails when SetDrift's RBAC holds any wildcard or any write, counting every role bound to its ServiceAccounts, including through `system:serviceaccounts` and `system:authenticated`. It fails when a running SetDrift pod has no NetworkPolicy limiting its egress, or one that lets it reach any address. And it fails when an uninstall leaves anything in its namespace, or anything of SetDrift's elsewhere on the cluster.

## Sizing

Every e2e run checks each container's CPU and memory requests and limits against what it uses. A container's request should cover its median use, so the scheduler places it where it fits. Its peak should stay at or below 80% of its memory limit, so a busy snapshot doesn't end in an OOMKill. Each run warns when a container misses either one. These become failures once load tests at each platform's limits set the requests and limits, since a small cluster alone can't size them.

Each run reads every SetDrift container's CPU and memory from the kubelet every 5 seconds, init containers and Job pods included, and once more before teardown. It records each container's median, 90th, 95th and 99th percentile and peak use, memory as its working set, which leaves out page cache the kernel can take back, plus its restarts and why it last stopped, and how often the kernel throttled its CPU. A change that moves a number past its budget fails its runs until the budget, or the requests and limits, change with it.

The numbers above come from a small cluster. These measurements come next.

- Memory against cluster size, from clusters of 1,000, 10,000 and 50,000 objects and clusters with many CRDs
- GKE Autopilot, small nodes, a namespace with a LimitRange, and EKS on Fargate
- The rate of requests the agent sends the Kubernetes API server

## Measure your own

These commands assume the release `setdrift-agent` in the namespace `setdrift`, as in [Install](index.md#install). Each one only reads.

List what the release made in its namespace.

```sh
kubectl get deployments,pods,services,serviceaccounts,configmaps,networkpolicies,persistentvolumeclaims -n setdrift
```

List its Secrets by name and type. The table `kubectl get` prints shows no values.

```sh
kubectl get secrets -n setdrift
```

Show each container's requests and limits.

```sh
kubectl get pods -n setdrift -o custom-columns='POD:.metadata.name,CONTAINER:.spec.containers[*].name,CPU:.spec.containers[*].resources.requests.cpu,MEMORY:.spec.containers[*].resources.requests.memory,LIMIT:.spec.containers[*].resources.limits.memory'
```

Show what each container uses now. This needs metrics-server, which EKS, AKS and GKE run.

```sh
kubectl top pods -n setdrift --containers
```

Show the cluster-wide objects and the rules the agent holds.

```sh
kubectl get clusterroles,clusterrolebindings,priorityclasses -l app.kubernetes.io/name=setdrift-agent
kubectl describe clusterrole setdrift-agent
```

Check the cluster has no CRD, webhook or admission policy of SetDrift's. The command finds no resources.

```sh
kubectl get crds,validatingwebhookconfigurations,mutatingwebhookconfigurations,validatingadmissionpolicies -l app.kubernetes.io/name=setdrift-agent
```

Read an image's compressed size from its registry without pulling it.

```sh
crane manifest --platform linux/amd64 ghcr.io/setdrift/agent:v0.7.0 | jq '[.layers[].size] | add'
```
