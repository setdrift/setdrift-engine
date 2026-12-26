# Test corpus

Real Kubernetes manifests to test SetDrift against, grouped into sets a test run can draw from at random.
The corpus itself lives outside the repository, in `~/.cache/setdrift-corpus` (or `$SETDRIFT_CORPUS`).
Only the tools, the source list and a small sample are committed here.

## Build the corpus

```sh
test/corpus/fetch.sh                 # every set
test/corpus/fetch.sh bookinfo        # one set
FORCE=1 test/corpus/fetch.sh         # rebuild sets already built
```

It needs git, helm, and kubectl for kustomize builds.
The bulk sample needs python3 with pyarrow; point `PYTHON` at one that has it.

`fetch.sh` reads `sources.tsv` and builds each set at its pinned commit or chart version:

| Method | What it does |
|---|---|
| `files` | copies the manifests at a path in a repository |
| `split` | copies each fixture file to a flat name, for linter and policy test fixtures |
| `kustomize` | runs `kubectl kustomize` on a path |
| `helm-dir` | runs `helm template` on a chart in a repository |
| `helm-repo` | runs `helm template` on a chart from a chart repository |
| `tf-helm` | renders a Terraform module's Helm values files with every flag off, then the charts they feed |
| `hf` | samples manifests from a Hugging Face dataset's parquet files, capped per kind |

The `args` column takes `values=values/<file>.yaml` (a production values set in `values/`), `values=@<file>` (a file in the chart), or `set=key=value`.
Each run writes `SOURCES.md` beside the sets, naming the repo, commit, path and license each set came from.
The bulk sample's `index.jsonl` names each file's original repository, path, commit and licenses.

## The layout

```
~/.cache/setdrift-corpus/
  sets.yaml           every set, its files, object counts by kind, tags and sources
  SOURCES.md
  sets/<set>/         the set's manifests, a directory one run applies or translates as a unit
  src/                the repositories, at their pinned commits
```

Each set in `sets.yaml` has these tags, one `key=value` each:

| Key | Values |
|---|---|
| `cloud` | `aws`, `azure`, `gcp`, `any` |
| `delivery` | `helm`, `kustomize`, `argocd`, `flux`, `kubectl-apply`, `terraform` |
| `shape` | `app-stack`, `platform-addon`, `crd-heavy`, `bad-yaml`, `bulk-sample` (a set can have more than one) |
| `size` | `small` (under 20 objects), `medium` (under 150), `large` |

## Pick sets

```sh
test/corpus/pick.sh --seed 1224 --count 3 --tag cloud=aws --tag delivery=helm
test/corpus/pick.sh --seed 1224 --count 3 --copy /tmp/picked    # copies each set to /tmp/picked/<set>/
```

The same seed always gives the same picks, on any machine and Go version.
A set's rank is a hash of the seed and its name, so adding sets later doesn't reorder the ones already picked.
Every `--tag` must match.
The seed is printed on stderr every run; without `--seed`, one comes from the clock, so a failing run can still be replayed.
Without `--sets`, it reads `$SETDRIFT_CORPUS/sets.yaml`, or the committed sample in `testdata/sample/` when the corpus isn't built.

## The sample

`testdata/sample/` holds four small sets written for these tests: the same shop on AWS, Azure and Google Cloud, and a bad-yaml set with a values file beside a manifest.
Rebuild its `sets.yaml` after changing it:

```sh
go run ./test/corpus/cmd/corpus index --corpus test/corpus/testdata/sample --sources test/corpus/testdata/sample/sources.tsv
```

## Licenses

Nothing fetched is committed.
A fixture from the corpus copied into this repository must be small, from an Apache-2.0 or MIT source, and carry a comment naming its repo and path.
