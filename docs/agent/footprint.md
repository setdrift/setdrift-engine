# Footprint

This page shows what the SetDrift agent runs on your cluster, what it asks the scheduler for, what it uses and what else it creates, so you can plan for it and check it yourself.

## What runs on your cluster

| Install | Pods | What each one does |
|---|---|---|
| Standard (`topology: single`, the default) | 1 | The agent reads the cluster and sends snapshots to your destination |
| Guarded (`topology: split`) | 2 | The collector reads the cluster and reaches only the API server and the gatekeeper. The gatekeeper reads none of the cluster, checks each snapshot and is the only pod that reaches ingest |

Neither install runs a DaemonSet, and neither adds a CRD, a webhook or an admission policy. The Guarded install may also run the role-sync CronJob, which keeps the collector's read-only ClusterRole in step with the API groups the cluster serves. It runs once at install and then about once an hour, and each run is a short Job. It creates no cloud resources, no load balancer, ingress or cloud operator object. With persistence on, the default with ingest, its buffer is a PersistentVolumeClaim, and on EKS, AKS and GKE the cluster's storage class backs that claim with a cloud disk.

## Typical footprint

Measured on kind, a one-node cluster running Kubernetes 1.37 with a few Deployments in a `shop` namespace, for the Guarded install with the v0.6.0 images, sampled every 15 seconds for 4 minutes. A cluster with more objects uses more agent memory, since the agent holds what it reads while it builds a snapshot.

| Item | Guarded install on kind |
|---|---|
| Pods | 2, one container each |
| CPU requested | 70m (agent or collector 50m, gatekeeper 20m) |
| Memory requested | 192 MiB (128 MiB and 64 MiB) |
| Memory limit | 1024 MiB (512 MiB each), no CPU limit |
| CPU used | 12m to 18m at peak, about 7m on average |
| Memory used | 238 MiB at peak (collector 132 MiB, gatekeeper 106 MiB), about 175 MiB on average |
| Images | 2, 14.7 MiB compressed for arm64 and 16.4 MiB for amd64 |
| RBAC | 1 ClusterRole with 2 rules, read only, and 1 ClusterRoleBinding. The rules name 31 built-in resources and groups, plus one group for each CRD group in the cluster |
| ServiceAccounts | 2 |
| NetworkPolicies | 2 |
| PersistentVolumeClaims | 1 of 314 MiB, the buffer |
| Secrets | 1, the enrollment token you create, plus Helm's record of each release revision |
| ConfigMaps | 2, the gatekeeper's signing keys and the ingest CA |
| Services | 1, the gatekeeper's |
| Cloud resources | None |

The Standard install is the collector's row alone, one pod asking for 50m of CPU and 128 MiB of memory, with a 512 MiB limit.

Every e2e run of SetDrift measures this footprint on its cluster and fails when an item grows past its budget in [`test/e2e/footprint-budget.yaml`](https://github.com/setdrift/setdrift-engine/blob/main/test/e2e/footprint-budget.yaml).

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
crane manifest --platform linux/amd64 ghcr.io/setdrift/agent:v0.6.1 | jq '[.layers[].size] | add'
```
