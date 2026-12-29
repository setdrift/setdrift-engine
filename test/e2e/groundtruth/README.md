# Ground-truth e2e cases

Each case under `cases/<category>/<id>/` checks a translate rule against what the real clouds build, never against SetDrift's own tables. `case.yaml` names the source manifest beside it, what to read from the source and target clouds, and the meaning expected, with evidence from the controller's source at a tag or a dated docs page. `source.yaml` holds the objects, applied in the case's own namespace.

The runner that applies them on the fixtures isn't built yet. Until it is, `go test ./test/e2e/groundtruth/` checks that every case loads, reads both clouds and cites its evidence, and that nothing here imports a SetDrift package.

<!-- Copyright The SetDrift Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
