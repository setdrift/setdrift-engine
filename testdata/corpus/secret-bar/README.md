# Secret corpus

This is the fixed secret corpus, the v0.7.0 release bar. It holds secrets SetDrift must redact and ordinary values it must keep, each in a place a real cluster puts them. [TestSecretBar](../../../cmd/setdrift/secretbar_test.go) runs every case through four outputs and counts each secret kept and each ordinary value redacted:

- **export** is every file `setdrift export` writes outside `snapshots/`, including the `.yaml.redacted` files under `redacted/`, plus what it prints.
- **snapshot** is the snapshot JSON that export writes.
- **errtext** puts the value in a webhook's denial and runs it through `redact.Message`, `redact.Scrub` and `redact.ErrorText`. A secret counts as missed if any of the three keeps it. An ordinary value counts as flagged if `Message`, the layer for text from outside, drops it.
- **agent** is the agent's capture (`agent.Capturer`) as protobuf JSON, the way uplink sends it.

A secret counts as missed when its object or the shared output holds it. That includes base64, gzip, hex, UTF-16 and URL-encoded copies. An ordinary value counts as flagged when its place in the object changed, or when it's gone and the object holds a placeholder. Export drops tool markers like Helm's `managed-by` label, and that doesn't count.

## The bar

The counts must match [baseline.json](baseline.json), case by case. If a change does worse on any case, the test fails. If it does better, the test also fails until the baseline is rewritten, so the gain is locked in:

```sh
SECRETBAR_UPDATE=1 make secret-bar
```

CI also checks the pull request's `baseline.json` against main's. A case main catches can't become a miss, and a value main keeps can't become a false positive. A pull request can only add cases or improve the numbers.

## Baseline on main

Measured on origin/main at 27ee7819 and again at 4542f037 (2026-12-30), with the same results: 1,342 cases, 715 of them secrets and 627 ordinary values. Each cell gives missed secrets, or false positives, for export / snapshot / errtext / agent.

| Where | Secrets | Missed | Not secrets | False positives |
|---|---|---|---|---|
| configmap | 126 | 36 / 37 / 49 / 37 | 82 | 1 / 1 / 1 / 1 |
| embedded | 285 | 54 / 54 / 55 / 54 | 63 | 0 / 0 / 18 / 0 |
| env | 235 | 29 / 29 / 170 / 29 | 126 | 0 / 0 / 0 / 0 |
| args | 6 | 2 / 2 / 4 / 2 | 54 | 0 / 0 / 2 / 0 |
| annotation | 26 | 10 / 10 / 8 / 10 | 102 | 0 / 0 / 1 / 0 |
| label | 7 | 6 / 6 / 1 / 6 | 157 | 0 / 0 / 0 / 0 |
| crd | 8 | 1 / 1 / 4 / 1 | 30 | 0 / 0 / 0 / 0 |
| errtext | 22 | - / - / 5 / - | 13 | - / - / 1 / - |
| **all** | **715** | **138 / 139 / 296 / 139** | **627** | **1 / 1 / 23 / 1** |

Error text sits on no object, so only the errtext path measures it. Most errtext misses are bare tokens. A denial quotes the value without its env name, so `Message` has no key to go on.

## Sources

| File | Cases | From | License |
|---|---|---|---|
| [blockers.yaml](blockers.yaml) | 91 secrets | Category 1 of the v0.7.0 blockers list (2026-12-30). These are the probe-gen shapes at 16 and 32 characters. | Apache-2.0 |
| [pr548.yaml](pr548.yaml) | 82 secrets, 39 kept | The probe tests in #548 at a82cfc3f | Apache-2.0 |
| [pr524.yaml](pr524.yaml) | 71 secrets, 41 kept | The probe tests in #524 at 3d85d6c9 | Apache-2.0 |
| [pr569-571-532.yaml](pr569-571-532.yaml) | 58 secrets, 16 kept | The probe tests in #569, #571 and #532 | Apache-2.0 |
| [gitleaks.yaml](gitleaks.yaml) | 413 secrets | gitleaks v8.30.1 rule true positives. They come from its rule definitions with seed 1, the way `scripts/redact-gate.sh upstream` makes them: one bare under an env name per rule, and one in its line of code. | MIT, Copyright (c) 2019 Zachary Rice |
| [charts.yaml](charts.yaml) | 531 kept | Values outside Secrets in the charts `scripts/redact-gate.sh charts` renders with their defaults | Apache-2.0, each chart's repository |

Some things are left out on purpose:

- Blockers rows with no value to plant: scan gaps, `diff` output, platform and infra items.
- p35 (a key name), p38 (letter-spaced), and p41 and p45, which need a Tiller release and a Secret's data.
- The #566 probes, which test load balancer exposure, not secrets.
- From charts.yaml, loki (AGPL-3.0) and vault (MPL-2.0), which aren't permissive.
- 12 gitleaks rules whose line form read as a leak even with a marker, and sourcegraph-access-token, whose stored form still matched its rule.

Split-word, leetspeak and letter-spaced permutations are out by the owner's call. Every case is a value a real cluster, chart or tool would hold.

## Format

Each file names its `source` and `license` and lists `cases`. A case has these fields:

- `id` names the case and never holds a value.
- `where` is one of configmap, embedded (a whole config file in a ConfigMap value), env, args (items split by `||`), annotation, label, crd (a custom resource or CRD field) or errtext.
- `name` is the data key, env var, annotation or label key, or the field path for crd. A name starting with `.` is a path from the object's root, like `.metadata.generateName`.
- `kind` is optional. Annotation, label and crd cases can sit on a ConfigMap, Secret, Deployment, CustomResourceDefinition or Widget.
- `binary` puts a configmap value in binaryData.
- `secret` says whether the value must be redacted or kept.
- `from` says exactly where the case came from.
- `text` is the value.
- `values` holds one shape for each secret in `text`.

**No file holds a secret value.** Each secret in `text` is a marker of the value's exact length. The marker is `PLANTED` plus the value's letter (A for the first, B for the second), repeated and cut to length. The test builds the value from its shape and swaps it in:

- `{A32}` gives 32 random characters. The alphabets are A (letters and digits), B (base64), W (base64url), H (hex), U (upper case and digits), L (lower case and digits) and D (digits).
- `{uuid}` gives a UUID.
- `hex:` gives the value's bytes reversed, written in hex. The gitleaks cases use it.
- Wrappers encode part of the text after the markers are swapped in, innermost first: `«b64:…»`, `«gz64:…»`, `«hex:…»`, `«url:…»`, `«utf16:…»` and `«utf16b64:…»`.
- `«@»`, `«%40»`, `«%2540»` and `«pk»` stand for `@`, `%40`, `%2540` and the words PRIVATE KEY. Without them a scanner would read a URL's password and host as an address, or a key's header as a key.

## Adding a case

Every new leak anyone finds gets a case here, in the file for its source or a new one:

1. Write the case with markers and shapes, never a value.
2. Run `go test ./internal/secretbar` to check it loads. A marker of the wrong length fails.
3. Run `scripts/secret-scan.sh staged`. It must pass with no allowlist entry for this directory.
4. Run `SECRETBAR_UPDATE=1 make secret-bar` and commit `baseline.json`. Before a fix lands, the baseline records a new case as a miss.
