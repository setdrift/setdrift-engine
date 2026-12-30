"""Prints test/e2e/sizing.sh's results as one markdown table, a row per run.

report.py <results.jsonl> <cpu.log>

cpu.log holds one line a second per container: time, name, container ID and usage_usec from its cgroup's cpu.stat.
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
            if len(parts) == 4:
                t, name, cid, usage = parts
                out.setdefault((name, cid), []).append((float(t), int(usage) / 1e6))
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


if __name__ == "__main__":
    main(*sys.argv[1:3])

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
