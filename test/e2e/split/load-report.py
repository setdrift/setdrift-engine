"""Joins test/e2e/split-load.sh's results with its CPU samples, writes load.json and prints one table.

load-report.py <results.jsonl> <cpu.log> <load.json>

cpu.log holds one line a second per container: time, name, container ID, usage_usec and throttled_usec from its cgroup's cpu.stat.
"""

import json
import math
import sys

# a rate is taken over at least this many seconds, so one late sample doesn't make a peak
WINDOW = 3.0
# cores above which a container counts as busy, for its sustained rate
BUSY = 0.1


def samples(path):
    out = {}
    with open(path) as f:
        for line in f:
            parts = line.split()
            if len(parts) == 5:
                t, name, cid, usage, throttled = parts
                out.setdefault((name, cid), []).append((float(t), int(usage) / 1e6, int(throttled) / 1e6))
    return out


def cpu(all_samples, name, start, end):
    """What a container used between two times, over every container of the name that ran then."""
    peak = seconds = throttled = busy_cpu = busy_time = 0.0
    for (n, _), rows in all_samples.items():
        inside = [r for r in rows if start <= r[0] <= end]
        if n != name or not inside:
            continue
        # a container first seen in the window started in it, so all it has used is the window's
        first = (inside[0][0], 0.0, 0.0) if rows[0][0] >= start else inside[0]
        seconds += inside[-1][1] - first[1]
        throttled += inside[-1][2] - first[2]
        for a, b in zip(inside, inside[1:]):
            rate = (b[1] - a[1]) / (b[0] - a[0])
            if rate > BUSY:
                busy_cpu += b[1] - a[1]
                busy_time += b[0] - a[0]
        j = 0
        for i, a in enumerate(inside):
            while j < len(inside) - 1 and inside[j][0] - a[0] < WINDOW:
                j += 1
            span = inside[j][0] - a[0]
            if span >= WINDOW:
                peak = max(peak, (inside[j][1] - a[1]) / span)
    return {"peakMillicores": round(peak * 1000), "sustainedMillicores": round(busy_cpu / busy_time * 1000) if busy_time else 0,
            "cpuSeconds": round(seconds, 1), "throttledSeconds": round(throttled, 1)}


def main(results_path, cpu_path, out_path):
    with open(results_path) as f:
        results = [json.loads(line) for line in f if line.strip()]
    all_samples = samples(cpu_path)
    for r in results:
        r.update(cpu(all_samples, r["container"], r.pop("from"), r.pop("to")))
    peaks = {}
    for r in results:
        if r["cgroupPeakMiB"] is not None:
            peaks[r["container"]] = max(peaks.get(r["container"], 0), r["cgroupPeakMiB"])
    recommended = {c: math.ceil(p * 1.3 / 64) * 64 for c, p in peaks.items()}
    with open(out_path, "w") as f:
        json.dump({"results": results, "highestCgroupPeakMiB": peaks, "memoryLimitMiBAtPeakPlus30Percent": recommended}, f, indent=1)
    table = [["limits", "container", "work", "RSS MiB", "cgroup MiB", "CPU peak", "CPU busy", "CPU s", "throttled s", "seconds", "OOM", "answer"]]
    for r in results:
        table.append([r["limits"], r["container"], r["work"], r["peakRSSMiB"], r["cgroupPeakMiB"], "%dm" % r["peakMillicores"],
                      "%dm" % r["sustainedMillicores"], r["cpuSeconds"], r["throttledSeconds"],
                      r["seconds"] if r["seconds"] is not None else "-", "yes" if r["oomKilled"] else "no", r["answer"].strip()])
    widths = [max(len(str(row[i])) for row in table) for i in range(len(table[0]))]
    for row in table:
        print("  ".join(str(v).ljust(w) for v, w in zip(row, widths)).rstrip())
    print("highest memory peaks:", ", ".join("%s %d MiB (%dMi with 30%% on top)" % (c, p, recommended[c]) for c, p in sorted(peaks.items())))


if __name__ == "__main__":
    main(*sys.argv[1:4])

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
