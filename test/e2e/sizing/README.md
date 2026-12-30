# Sizing the chart's limits

The chart's CPU and memory limits are sized for about 10,000 objects an
organization owns in one cluster. That's an estimate of a high-use, multi-team
enterprise cluster, not a measurement of a real one. This folder holds what
the numbers come from, so anyone can run them again.

- [mix.py](mix.py) makes the cluster's objects. There are 200 team namespaces
  of 47 or 48 objects each (Deployments, Services, ConfigMaps, RBAC, Ingresses,
  HPAs, PDBs, NetworkPolicies, CronJobs, a StatefulSet, a PVC, a quota and a
  custom resource), 100 Grafana dashboards of 10 to 70 kB, and 400
  cluster-scoped objects (Namespaces, CRDs, ClusterRoles and their bindings,
  PriorityClasses, StorageClasses). Every object carries CI's annotations and
  a client-side apply's `last-applied-configuration`. The workloads' 2,600
  Pods stay Pending, and the agent reads them with their ReplicaSets.
- [../sizing.sh](../sizing.sh) runs the mix on a one-node kind cluster, under
  each limit given, and prints the table.
- [report.py](report.py) turns the raw results into the table.

## Method

```sh
test/e2e/sizing.sh                                                    # split, none@1Gi 500m@1Gi 750m@1Gi 1@1Gi 1500m@1Gi
SIZING_CONFIGS="1@768Mi@500m@448Mi 1@768Mi@750m@448Mi" test/e2e/sizing.sh
SIZING_TOPOLOGY=single SIZING_CONFIGS="none@1Gi 500m@1Gi 750m@1Gi 1@1Gi 1@768Mi" test/e2e/sizing.sh
```

Each config runs 3 times, with fresh pods each time, so every peak is from
one snapshot alone. A run's time is from the snapshot's start (its UUIDv7) to
the collector's `sent`, which includes the gatekeeper's check. Memory is the
higher of the process's peak RSS (VmHWM) and its cgroup's `memory.peak`. The
memory sweep runs at 1Gi, where the Go soft limit (90%, 922 MiB) never binds.
Throttling is the cgroup's `nr_throttled` of `nr_periods`.

The rules are the owner's:

- CPU: the smallest limit whose time stays within about 1.5 times the time
  with no CPU limit.
- Memory: at least 25% over the highest peak measured. The Go soft limit,
  90% of the limit, stays above that peak.

Measured on 2026-12-30 on the Mac Studio (Apple silicon, arm64), with kind
v0.33 under Colima (8 CPUs, 32 GiB), the node capped at 8 GiB. Other kind
clusters ran on the same VM (load average 18 to 41), so times are rough to
about ±20%. The snapshot held 10,061 objects, 853 kB compressed.

## Results

Time is from the snapshot's start to `sent`, and the third column is the
mean against the same install with no CPU limit. Peaks are in MiB, and
throttling is throttled periods of all periods. Limits read agent CPU and
memory, then the gatekeeper's.

| Install | Limits | Time to sent, s | Times no limit | Agent peak | Agent throttled | Gatekeeper peak | Gatekeeper throttled |
|---|---|---|---|---|---|---|---|
| Split | none, 1Gi; none, 1Gi | 10.9, 10.8, 11.1 | 1.00 | 460, 435, 426 | 0 | 108, 112, 111 | 0 |
| Split | 500m, 1Gi; 500m, 1Gi | 26.0, 24.3, 23.5 | 2.25 | 484, 474, 490 | 164/174, 144/171, 137/157 | 105, 105, 103 | 51/86, 60/76, 68/83 |
| Split | 750m, 1Gi; 750m, 1Gi | 18.2, 16.9, 16.1 | 1.56 | 453, 529, 452 | 98/126, 90/117, 86/112 | 104, 104, 108 | 42/57, 43/55, 41/55 |
| Split | 1, 1Gi; 1, 1Gi | 12.4, 13.4, 14.1 | 1.22 | 477, 465, 503 | 56/80, 65/100, 69/109 | 109, 110, 101 | 7/42, 8/40, 12/44 |
| Split | 1500m, 1Gi; 1500m, 1Gi | 16.4, 13.0, 12.4 | 1.27 | 538, 513, 498 | 24/129, 42/118, 30/94 | 107, 100, 105 | 0/62, 0/49, 0/46 |
| Split | 1, 768Mi; 500m, 448Mi | 16.8, 15.8, 15.7 | 1.47 | 496, 489, 498 | 59/81, 60/78, 61/79 | 108, 98, 104 | 66/75, 56/68, 60/68 |
| Split | 1, 768Mi; 750m, 448Mi | 14.2, 14.6, 14.3 | 1.31 | 459, 481, 473 | 56/81, 52/85, 62/87 | 109, 104, 111 | 39/53, 41/54, 41/51 |
| Single | none, 1Gi | 4.0, 3.8, 3.9 | 1.00 | 432, 442, 430 | 0 | - | - |
| Single | 500m, 1Gi | 12.8, 12.3, 11.3 | 3.11 | 489, 473, 442 | 139/150, 118/142, 124/132 | - | - |
| Single | 750m, 1Gi | 7.4, 8.5, 8.8 | 2.11 | 494, 538, 482 | 81/89, 91/100, 96/106 | - | - |
| Single | 1, 1Gi | 6.5, 6.4, 6.5 | 1.66 | 481, 502, 535 | 63/81, 58/81, 67/79 | - | - |
| Single | 1, 768Mi | 5.5, 6.3, 6.2 | 1.54 | 490, 461, 515 | 50/70, 59/84, 62/79 | - | - |

With no CPU limit the agent's busiest 3 seconds used 1.6 to 2.1 CPU and the
gatekeeper's about 1 CPU. Nothing was OOMKilled or restarted.

The gatekeeper must also take the largest snapshot its contract allows,
64 MiB decompressed. With `split-load.sh` from #556 at 1Gi, 3 runs each:

| Snapshot | Gatekeeper peak MiB |
|---|---|
| The collector's, of 66 ConfigMaps of encoded text | 235, 234, 234 |
| 37 objects of encoded text | 255, 257, 250 |
| 40 objects of plain text | 251, 259, 251 |
| 250,000 tiny objects | 362, 371, 381 |

Once more at the chart's gatekeeper limits, 500m and 480Mi: nothing was
OOMKilled, the peak was 375 MiB, and the slowest, the collector's encoded
snapshot, took 52 seconds to send.

## What the chart takes from it

| Limit | Value | Why |
|---|---|---|
| Agent CPU | `1` | The smallest whose split time stays inside 1.5 times: 1.22, or 1.47 with the gatekeeper at 500m. 750m was 1.56. Alone, the agent's 4-second snapshot took 1.5 to 1.7 times as long, about 2.5 seconds more |
| Agent memory | `768Mi` | 43% over the highest peak, 538 MiB. The Go soft limit is 691 MiB |
| Gatekeeper CPU | `500m` | At 500m the split time was 1.47 times with the agent at 1 CPU. The slowest contract snapshot took 52 seconds at 500m, of the 10 minutes a send may take |
| Gatekeeper memory | `480Mi` | 26% over the largest contract snapshot, 381 MiB. The 10k peak alone, 112 MiB, would allow far less, but a limit under the contract's worst case would OOMKill on a snapshot the contract accepts. The Go soft limit is 432 MiB |

## What wasn't measured here

- The gatekeeper on the largest snapshot its contract takes (64 MiB
  decompressed) comes from `test/e2e/split-load.sh` (#556).
- No managed cloud cluster. EKS, AKS and GKE nodes are x86 or Arm with other
  CPUs, so times there will differ.
