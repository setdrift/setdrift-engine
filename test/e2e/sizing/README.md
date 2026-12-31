# Sizing the chart's limits

The chart's CPU and memory requests and limits come from the runs in this
folder. The mix is an estimate of a heavy, high-use, multi-team enterprise
cluster, not a measurement of a real one. A lab run on kind is a best case, so
every limit takes headroom and a variance margin on top of what was measured.

- [mix.py](mix.py) makes the cluster's objects, 10,000 at 200 namespaces:
  - 200 team namespaces of 47 or 48 objects each: Deployments, Services,
    ConfigMaps, RBAC, Ingresses, HPAs, PDBs, NetworkPolicies, CronJobs, a
    StatefulSet, 2 bare Pods, a PVC, a quota and a custom resource. 80 of them
    also hold a 50 to 300 kB data ConfigMap.
  - 100 Grafana dashboards of 10 to 70 kB and 20 alert-rule ConfigMaps of 100
    to 300 kB.
  - 400 cluster-scoped objects, among them 40 CRDs whose schemas run from
    100 kB to about 900 kB, like the big operators'.
  - Every object carries CI's annotations, the Deployments a 3 kB change
    note, and objects under 100 kB a client-side apply's
    `last-applied-configuration`.
  - 4,400 Pods, 22 a namespace, Pending on a node pool that doesn't exist.
    The agent reads them with their ReplicaSets.
  - Everything is plain text. The snapshot came to 1.46 MB compressed, well
    under the gatekeeper's 64 MiB.
- [../sizing.sh](../sizing.sh) runs the mix on a one-node kind cluster under
  each limit given and prints the tables.
- [report.py](report.py) turns the raw results into the tables.

## Method

```sh
test/e2e/sizing.sh       # split, the agent's CPU swept with the gatekeeper at 750m, all at 2Gi
RQ="--set resources.requests.cpu=100m --set gatekeeper.resources.requests.cpu=50m"
for n in 200 100 50; do
  SIZING_SET="$RQ" SIZING_NAMESPACES=$n SIZING_CONFIGS="none@2Gi@none@2Gi 300m@2Gi@150m@2Gi 300m@960Mi@150m@576Mi" test/e2e/sizing.sh
done
for n in 200 100; do
  SIZING_SET="--set resources.requests.cpu=100m" SIZING_NAMESPACES=$n SIZING_TOPOLOGY=single SIZING_CONFIGS="none@2Gi 300m@2Gi 300m@960Mi" test/e2e/sizing.sh
done
```

- Each config runs 3 times with fresh pods, so every peak is from one
  snapshot alone.
- A run's time is from the snapshot's start (its UUIDv7) to the collector's
  `sent`, which includes the gatekeeper's check.
- A sampler reads each container's cgroup once a second. CPU is its rate over
  that second. The working set is `memory.current` less inactive file pages,
  as `kubectl top` counts it. Percentiles are over every sample from the pods'
  start to 10 seconds after the send, across the 3 runs.
- Peak is the higher of the process's peak RSS (VmHWM) and the cgroup's
  `memory.peak`.
- At 2Gi the Go soft limit (90%) never holds memory down, so those runs show
  what the pods use on their own.
- 5 minutes after the last run of a cluster, the working set is read once
  more. That's what a pod holds between hourly snapshots.

Measured on 2026-12-30 on the Mac Studio (Apple silicon, arm64), kind v0.33
under Colima (8 CPUs, 32 GiB), the node capped at 8 GiB. Other lanes' kind
clusters ran on the same VM as usual (load average 18 to 41), so times vary by
about ±20%.

## The rules

| | Request | Limit |
|---|---|---|
| Memory | The p90 working set over an hour, rounded up to 32Mi | p99 working set × 1.25 headroom × 1.15 variance, rounded up to 32Mi, kept under 1 GiB |
| CPU | Set with the limit | Small enough to look right beside a cluster's own add-ons, with a 10k snapshot well inside its deadline, the 10-minute send alone or the collector's 45-minute wait for the gatekeeper. A CPU limit only slows a snapshot, it never fails one |

A snapshot runs once an hour and takes under 2 minutes, so most of an hour a
pod sits at its settled working set, and that's the hour's p90. The chart
sets the Go soft limit (`GOMEMLIMIT`) to 90% of each container's memory limit,
from the limit itself, so it follows any limit you set.

## Results

Seconds are from the snapshot's start to `sent`, 3 runs. Limits read agent
CPU and memory, then the gatekeeper's. The snapshot held 10,061 objects at
200 namespaces, 5,221 at 100 and 2,801 at 50.

### Time

| Install | Objects | No CPU limit | At 300m and 150m | Share of the deadline |
|---|---|---|---|---|
| Split | 10,061 | 19.9, 19.3, 19.3 | 95.7, 92.9, 107.4 | 4% |
| Split | 5,221 | 16.0, 15.4, 15.4 | 69.5, 70.0, 70.8 | 3% |
| Split | 2,801 | 16.8, 16.8, 18.0 | 53.6, 50.8, 47.2 | 2% |
| Single | 10,053 | 6.3, 6.9, 7.3 | 34.7, 35.4, 36.1 | 6% |
| Single | 5,213 | 4.2, 4.2, 4.5 | 14.2, 14.4, 13.4 | 2% |

The deadline is the 10-minute send for the single install and the collector's
45-minute wait for the gatekeeper for the split one. At 960Mi instead of 2Gi
the times were the same within the run-to-run spread.
The split install spends most of its time in the gatekeeper at 150m, which
checks every object.

The CPU sweep at 10k, split, gatekeeper at 750m, all at 2Gi, 3 runs:

| Agent CPU | Seconds | Times no limit |
|---|---|---|
| None (gatekeeper none too) | 19.9, 19.3, 19.3 | 1.00 |
| 500m | 37.7, 38.7, 33.1 | 1.88 |
| 750m | 31.4, 31.4, 28.8 | 1.57 |
| 1 | 26.6, 25.4, 25.4 | 1.32 |
| 1500m | 24.8, 23.7, 24.4 | 1.25 |

### CPU and memory

CPU in millicores per second, working set in MiB, p50 / p90 / p95 / p99 /
max over the runs' samples. Peak is the highest VmHWM or `memory.peak`.

| Install | Objects | Limits | Container | CPU | Working set | Peak |
|---|---|---|---|---|---|---|
| Split | 10,061 | 300m, 2Gi; 150m, 2Gi | agent | 0 / 298 / 306 / 318 / 321 | 897 / 1043 / 1043 / 1043 / 1043 | 1064 |
| Split | 10,061 | 300m, 2Gi; 150m, 2Gi | gatekeeper | 145 / 151 / 158 / 161 / 162 | 127 / 187 / 189 / 190 / 194 | 198 |
| Split | 10,061 | 300m, 960Mi; 150m, 576Mi | agent | 0 / 298 / 307 / 316 / 321 | 575 / 609 / 799 / 824 / 860 | 880 |
| Split | 10,061 | 300m, 960Mi; 150m, 576Mi | gatekeeper | 145 / 154 / 159 / 162 / 164 | 125 / 186 / 188 / 190 / 193 | 201 |
| Single | 10,053 | none, 2Gi | agent | 0 / 1756 / 3388 / 3787 / 3787 | 682 / 811 / 848 / 848 / 848 | 869 |
| Single | 10,053 | 300m, 2Gi | agent | 295 / 308 / 311 / 318 / 321 | 614 / 1029 / 1075 / 1075 / 1075 | 1096 |
| Single | 10,053 | 300m, 960Mi | agent | 296 / 308 / 311 / 320 / 321 | 559 / 817 / 824 / 855 / 861 | 882 |
| Split | 5,221 | 300m, 2Gi; 150m, 2Gi | agent | 0 / 296 / 308 / 320 / 322 | 406 / 545 / 545 / 545 / 566 | 600 |
| Split | 5,221 | 300m, 2Gi; 150m, 2Gi | gatekeeper | 145 / 154 / 158 / 162 / 163 | 84 / 118 / 122 / 126 / 133 | 142 |
| Single | 5,213 | 300m, 2Gi | agent | 293 / 305 / 308 / 314 / 314 | 420 / 540 / 540 / 583 / 583 | 617 |
| Split | 2,801 | 300m, 2Gi; 150m, 2Gi | agent | 0 / 294 / 297 / 318 / 318 | 214 / 234 / 243 / 259 / 300 | 322 |
| Split | 2,801 | 300m, 2Gi; 150m, 2Gi | gatekeeper | 144 / 153 / 157 / 161 / 161 | 64 / 89 / 94 / 102 / 107 | 115 |

With no CPU limit the agent's busiest second reached 2.4 to 3.8 CPU and the
gatekeeper's about 1 CPU. Nothing was OOMKilled or restarted in any run.

Five minutes after the last snapshot, the agent's working set was 72 MiB
(split, 5k), 77 MiB (single, 5k) and 53 MiB (split, 2.8k). The gatekeeper's
was 10 MiB.

### Memory by object count

| Objects | Highest p99 working set | Limit by the rule |
|---|---|---|
| 2,801 | 259 MiB | 384Mi |
| 5,221 | 583 MiB | 864Mi |
| 10,061 | 1,075 MiB | 1568Mi |

That's about 0.11 MiB per object of this mix, with 0.44 Pods per object.

## The gatekeeper's largest snapshots

The gatekeeper has to take any snapshot its contract allows, 64 MiB
decompressed. Those numbers come from `test/e2e/split-load.sh`, which is in
#556 and not on main yet. Until #556 merges, they can't be rerun from this
folder alone. They were taken with #556 at 34d85021 on this branch's source.

With `split-load.sh` at 1Gi and the gatekeeper's CPU at 1400m, 3 runs each:

| Snapshot | Gatekeeper peak MiB |
|---|---|
| The collector's, of 66 ConfigMaps of encoded text | 235, 234, 234 |
| 37 objects of encoded text | 255, 257, 250 |
| 40 objects of plain text | 251, 259, 251 |
| 250,000 tiny objects | 362, 371, 381 |

Once at 500m and 480Mi, nothing was OOMKilled, the peak was 375 MiB, and the
slowest snapshot took 52 seconds to send. The largest snapshots weren't run at
150m. Scaled from 500m, the slowest would take about 175 seconds, 6% of the
collector's 45-minute wait.

## What the chart takes from it

| Value | From (main) | To | Why |
|---|---|---|---|
| Agent CPU request | `50m` | `100m` | The owner's pick, with the limit |
| Agent CPU limit | none | `300m` | The owner's pick. A 10k snapshot takes about 35 seconds alone and 100 with the gatekeeper, 6% of the 10-minute send and 4% of the collector's 45-minute wait |
| Agent memory request | `128Mi` | `96Mi` | The hour's p90 is the settled working set, 53 to 77 MiB |
| Agent memory limit | `512Mi` | `960Mi` | Kept under 1 GiB. At 10k the natural p99 is 1,075 MiB, so the rule would give 1568Mi. At 960Mi the Go soft limit (864 MiB) held the 10k peak to 882 MiB, with no OOMKill and no slowdown, as measured. By the rule, with its headroom, 960Mi covers about 6,000 objects of this mix |
| Gatekeeper CPU request | `20m` | `50m` | The owner's pick, with the limit |
| Gatekeeper CPU limit | none | `150m` | The owner's pick. A 10k snapshot's check fits the split times above. The largest contract snapshots weren't measured at 150m, estimated at about 175 seconds |
| Gatekeeper memory request | `32Mi` | `32Mi` | The settled working set is 10 MiB |
| Gatekeeper memory limit | `384Mi` | `576Mi` | It must take any snapshot the contract allows. 381 MiB × 1.25 × 1.15 is 548, rounded up to 576Mi. At 10k it peaked at 201 MiB |

Above about 6,000 objects, or with a heavier mix, raise the agent's limit by
the rule with `--set resources.limits.memory`. See
[Sizing](../../../docs/agent/install.md#sizing).

## Limits of this method

- Kind on one Apple silicon node isn't EKS, AKS or GKE. Cloud vCPUs are often
  slower, which is one reason the CPU limits keep a 4x margin under the
  deadlines.
- The mix is made up. Real clusters with larger CRDs, more Pods or larger
  ConfigMaps use more. [Sizing](../../../docs/agent/install.md#sizing) in the
  install docs shows how to size your own.
