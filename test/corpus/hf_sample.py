# Samples Kubernetes manifests from the-stack-yaml-k8s parquet shards, capped per kind so every kind shows up.
# Usage: hf_sample.py <parquet-dir> <sets-dir> <set-prefix> count=N,seed=S,per=P
# Writes <sets-dir>/<prefix>-NN/ with P files each, and index.jsonl naming each file's original repo, path, commit and licenses.
import glob, json, os, random, re, sys

try:
    import pyarrow.parquet as pq
except ImportError:
    sys.exit("hf_sample.py needs pyarrow: python3 -m pip install pyarrow")

pqdir, setsdir, prefix, spec = sys.argv[1:5]
opts = dict(kv.split("=") for kv in spec.split(","))
want, seed, per = int(opts["count"]), int(opts["seed"]), int(opts["per"])
cols = ["hexsha", "content", "max_stars_repo_name", "max_stars_repo_path", "max_stars_repo_head_hexsha", "max_stars_repo_licenses"]
kindre = re.compile(r"^kind:\s*['\"]?([A-Za-z0-9]+)", re.M)

rows = []
for f in sorted(glob.glob(os.path.join(pqdir, "*.parquet"))):
    for r in pq.read_table(f, columns=cols).to_pylist():
        r["shard"] = os.path.basename(f)
        rows.append(r)
rows.sort(key=lambda r: r["hexsha"])
random.Random(seed).shuffle(rows)

cap = max(40, want // 25)
bykind, picked = {}, []
for r in rows:
    kinds = kindre.findall(r["content"])
    if not kinds or len(r["content"]) > 200000:
        continue
    if bykind.get(kinds[0], 0) >= cap:
        continue
    bykind[kinds[0]] = bykind.get(kinds[0], 0) + 1
    picked.append((r, kinds))
    if len(picked) >= want:
        break

for i, (r, kinds) in enumerate(picked):
    d = os.path.join(setsdir, "%s-%02d" % (prefix, i // per + 1))
    os.makedirs(d, exist_ok=True)
    name = r["hexsha"][:12] + ".yaml"
    with open(os.path.join(d, name), "w") as f:
        f.write(r["content"])
    with open(os.path.join(d, "index.jsonl"), "a") as f:
        f.write(json.dumps({"file": name, "kinds": sorted(set(kinds)), "repo": r["max_stars_repo_name"],
                            "path": r["max_stars_repo_path"], "commit": r["max_stars_repo_head_hexsha"],
                            "licenses": list(r["max_stars_repo_licenses"] or []), "shard": r["shard"]}) + "\n")
print("%d files, %d kinds, from %d rows" % (len(picked), len(bykind), len(rows)), file=sys.stderr)

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
