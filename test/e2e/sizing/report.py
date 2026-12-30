"""Prints test/e2e/sizing.sh's results as markdown: a row per run, then the percentiles of each container's CPU and memory per config.

report.py <results.jsonl> <cpu.log>

cpu.log holds one line a second per container: time, name, container ID, usage_usec from its cgroup's cpu.stat and its working set in bytes.
The percentiles are over every second-by-second sample in a config's runs, from the pods' start to 10 seconds after the send.
"""

import json
import sys

# a rate is taken over at least this many seconds, so one late sample doesn't make a peak
WINDOW = 3.0


def samples(path):
    out = {}
    with open(path) as f:
        for line in f:
            parts = line.split()
            if len(parts) in (4, 5):
                t, name, cid, usage = parts[:4]
                ws = int(parts[4]) / 1048576 if len(parts) == 5 else None
                out.setdefault((name, cid), []).append((float(t), int(usage) / 1e6, ws))
    return out


def peak(all_samples, name, start, end):
    """The highest rate over WINDOW seconds, in millicores, of the containers of the name that ran between two times."""
    best = 0.0
    for (n, _), rows in all_samples.items():
        inside = [r for r in rows if start <= r[0] <= end]
        if n != name:
            continue
        j = 0
        for a in inside:
            while j < len(inside) - 1 and inside[j][0] - a[0] < WINDOW:
                j += 1
            span = inside[j][0] - a[0]
            if span >= WINDOW:
                best = max(best, (inside[j][1] - a[1]) / span)
    return round(best * 1000)


def pct(values, p):
    """The p-th percentile, nearest rank."""
    if not values:
        return None
    v = sorted(values)
    return v[min(len(v) - 1, max(0, int(round(p / 100 * len(v) + 0.5)) - 1))]


def spread(all_samples, name, windows):
    """Per-second CPU rates in millicores and working sets in MiB of the containers of the name, inside any of the windows."""
    rates, sets = [], []
    for (n, _), rows in all_samples.items():
        if n != name:
            continue
        inside = [r for r in rows if any(a <= r[0] <= b for a, b in windows)]
        for a, b in zip(inside, inside[1:]):
            if 0 < b[0] - a[0] < 3:
                rates.append((b[1] - a[1]) / (b[0] - a[0]) * 1000)
        sets += [r[2] for r in inside if r[2]]
    return rates, sets


def cells(r, c, all_samples):
    s = r[c]
    if s is None:
        return ["-"] * 5
    return [s["peakRSSMiB"], s["cgroupPeakMiB"], "%dm" % peak(all_samples, c, r["from"], r["to"]),
            "%d of %d" % (s["throttledPeriods"], s["periods"]), round(s["throttledSeconds"], 1)]


def main(results_path, cpu_path):
    with open(results_path) as f:
        results = [json.loads(line) for line in f if line.strip()]
    all_samples = samples(cpu_path)
    head = ["limits", "topology", "run", "objects", "capture s", "to sent s",
            "agent RSS MiB", "agent cgroup MiB", "agent CPU peak", "agent throttled periods", "agent throttled s",
            "gatekeeper RSS MiB", "gatekeeper cgroup MiB", "gatekeeper CPU peak", "gatekeeper throttled periods", "gatekeeper throttled s"]
    print("| " + " | ".join(head) + " |")
    print("|" + "---|" * len(head))
    for r in results:
        row = [r["limits"], r["topology"], r["run"], r["objects"], r["captureSeconds"], r["sendSeconds"]]
        row += cells(r, "agent", all_samples) + cells(r, "gatekeeper", all_samples)
        print("| " + " | ".join(str(v) for v in row) + " |")
    groups = {}
    for r in results:
        groups.setdefault((r["limits"], r["topology"]), []).append(r)
    print()
    print("| limits | topology | container | runs | CPU p50 / p90 / p95 / p99 / max | working set MiB p50 / p90 / p95 / p99 / max | peak MiB, highest |")
    print("|---|---|---|---|---|---|---|")
    for (limits, topology), rs in groups.items():
        windows = [(r["from"], r["to"]) for r in rs]
        for c in ("agent", "gatekeeper"):
            if rs[0][c] is None:
                continue
            rates, sets = spread(all_samples, c, windows)
            cpu = " / ".join("%dm" % pct(rates, p) if rates else "-" for p in (50, 90, 95, 99, 100))
            mem = " / ".join("%d" % pct(sets, p) if sets else "-" for p in (50, 90, 95, 99, 100))
            peak = max(max(r[c]["peakRSSMiB"], r[c]["cgroupPeakMiB"]) for r in rs)
            print("| %s | %s | %s | %d | %s | %s | %d |" % (limits, topology, c, len(rs), cpu, mem, peak))


if __name__ == "__main__":
    main(*sys.argv[1:3])

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
