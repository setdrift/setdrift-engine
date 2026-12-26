# Code scanning

`setdrift verify` and `setdrift diff` can write their findings as SARIF, the format GitHub code scanning reads, so each difference shows as an alert on the manifest it came from, in the repository's Security tab and on pull requests.

## What it writes

`--format sarif` writes SARIF 2.1.0 to stdout, one result per finding. Each kind of finding is a rule with a stable ID, so code scanning tracks an alert from run to run and closes it once the finding is gone.

| Command | Rules | Level |
|---|---|---|
| `verify` | One per cause of a difference, like `verify/changed` and `verify/not-in-cluster` | `error` when it fails the run, `warning` when it has a known explanation |
| `verify` | `verify/not-checked`, `verify/below-threshold`, `verify/policy-not-enforced` | `error` when it fails the run, `warning` for a policy kind SetDrift can't check |
| `verify` | `verify/needs-step-outside-cluster` and `verify/already-there` | `warning` and `note`, they don't fail the run |
| `diff` | `diff/changed`, `diff/only-in-a`, `diff/only-in-b` | `warning` |
| `diff` | `diff/wont-work-here`, `diff/no-counterpart` | `error` |

A finding points at the manifest file in the export, or in a directory `diff` was given, with a path relative to where `setdrift` ran. Run it from the repository's root so code scanning finds the files. A finding with no file, like a resource only in the cluster, names the resource by kind, namespace and name. A feature with no counterpart on the other cloud names the feature. The run-wide `verify` findings point at the checked set's `kustomization.yaml`.

Field values never go in the SARIF, only the paths of the fields that differ. The report `verify` writes, and `diff --format json`, have the values.

The exit status is the same as with text. With `verify`, the text result goes to stderr, so the job log still shows it.

## GitHub Actions

Run `verify` with `--format sarif`, then upload the file with GitHub's `upload-sarif` action. The upload step runs even when `verify` fails, so the alerts show for a failed run too. The job needs `security-events: write`.

```yaml
jobs:
  verify:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      security-events: write
    steps:
      - uses: actions/checkout@v4
      # Put the kubeconfig for the cluster in place here
      - name: Verify the export
        run: setdrift verify shop-export --context prod --no-report --format sarif > setdrift.sarif
      - name: Upload to code scanning
        if: always()
        uses: github/codeql-action/upload-sarif@v3
        with:
          sarif_file: setdrift.sarif
          category: setdrift-verify
```

For `diff`, compare the repository's manifests with the cluster the same way, and give the upload its own `category` so its alerts stay apart from `verify`'s.

```yaml
      - name: Compare the manifests with prod
        run: setdrift diff ./deploy context:prod --format sarif > setdrift-diff.sarif
      - name: Upload to code scanning
        if: always()
        uses: github/codeql-action/upload-sarif@v3
        with:
          sarif_file: setdrift-diff.sarif
          category: setdrift-diff
```
