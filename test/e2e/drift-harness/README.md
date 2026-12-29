# Drift harness

A free kind cluster with real apps, a recorded list of changes and an answer
key, to measure how much drift SetDrift catches and how often it flags
something that isn't drift.

| File | What it is |
|---|---|
| [drift-harness.sh](drift-harness.sh) | The run. It creates the kind cluster `setdrift-drift`, installs the apps, takes a snapshot, makes the changes, takes a second snapshot, scores `setdrift diff` of the two and deletes the cluster however the run ends |
| [pins.sh](pins.sh) | The apps' sources, pinned by commit or chart version |
| [apps.sh](apps.sh) | Installs the apps the way teams do. Argo CD runs guestbook (self-heal on) and helm-guestbook (self-heal off) from argocd-example-apps, Flux runs apps/staging of flux2-kustomize-helm-example, plain helm installs Bitnami redis, kubectl apply installs microservices-demo with an HPA, and OpenTofu applies [tofu/main.tf](tofu/main.tf) |
| [drift.sh](drift.sh) | The baseline's 26 changes, kubectl edit, label, annotate, scale, set image and patch, a helm upgrade over an Argo CD app, Argo CD and Flux taking changes back, a deleted object, objects made by hand, and decoys |
| [answer-key.yaml](answer-key.yaml) | One entry per change: the object, the field, the actor (field manager) and whether SetDrift should report it |
| [seed.sh](seed.sh) | The seed mode, below |
| [score](score) | The scorer, and the seed mode's planner |

## Runs

```sh
test/e2e/drift-harness/drift-harness.sh                    # the baseline
test/e2e/drift-harness/drift-harness.sh --seed 7 --count 3 # three corpus sets picked with seed 7
```

Each run keeps its snapshots, the diff, the answer key and `score.txt` in
`~/.cache/setdrift-e2e/drift-harness-<time>`. The score lists what was caught,
what was missed, decoys flagged, and changes the key doesn't explain, with
precision and recall.

`DH_KEEP=1` keeps the cluster, and `DH_REUSE=1` runs again on a kept cluster
without installing. The baseline's changes don't undo themselves, so a reused
baseline cluster scores only the first run.

## Seed mode

`--seed N --count K` picks K sets from the static corpus with
`test/corpus/pick.sh --seed N --count K`, from the corpus `test/corpus/fetch.sh`
built (see [test/corpus](../../corpus/README.md)). `DH_PICK_TAGS` adds pick's
filters, like `--tag shape=app-stack`, and `DH_PICK` names another pick.sh.

Each set goes into its own namespace, `sd-c-<set>`, the way its `delivery` tag
says. A `helm` set is installed as a release, `kubectl-apply` and `kustomize`
sets are applied with kubectl apply (they're already rendered), and `argocd`,
`flux` and `terraform` sets are applied with that tool's field manager and
tracking marker. Before each set, prep leaves out what can't apply on the
cluster as it stands. That's kinds the cluster doesn't serve and the set's CRDs
don't define, cluster-scoped objects already there (like the harness's own
Argo CD CRDs), APIServices, Helm tests, and Helm hook Jobs and Pods, which
have no place to finish on kind. The rest of a chart's hook objects lose their
hook annotations and install as plain objects. Each object left out is logged
with why, in the run's log and `left-out.txt`. A set's CRDs are created
first, server-side, and its admission webhooks fail open since their servers
don't run here. `score plan` logs how many of the objects prep wrote the
before snapshot holds, and which are missing, also in the key's header, with a
WARNING when it's under 80% (`DH_MIN_HELD` sets another floor).
`score plan` then picks `DH_CHANGES` changes (25 by default),
one per object, from its templates, and writes the answer key with them. A
change that fails, like one on an object whose CRD the set didn't bring, is
left out of the score. The same seed and corpus make the same run, and the
seed is logged at the end, so a failure is replayed with the same `--seed` and
`--count`.

Argo CD and Flux sets are written as those tools write, not synced from Git,
since the corpus is a local folder. A seed run tests provenance and drift, and
the baseline tests self-heal.

## Findings

`DH_FINDINGS_CMD` names a command that takes the two snapshots and prints the
objects some findings logic judged changed outside your tools, as a JSON list
of `{group, kind, namespace, name, change, outside, owner, manager, held}`.
The scorer scores it by object beside the diff.
