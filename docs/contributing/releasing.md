# Releasing

Push a version tag: `git tag v0.1.0 && git push origin v0.1.0`. The release workflow ([.github/workflows/release.yaml](../../.github/workflows/release.yaml)) first runs the whole of CI and govulncheck on the tagged commit, and publishes only when every job of both passes. It then runs GoReleaser ([.goreleaser.yaml](../../.goreleaser.yaml)): archives for macOS, Linux and Windows with `checksums.txt` on the GitHub release, the formula in [setdrift/homebrew-tap](https://github.com/setdrift/homebrew-tap), and build provenance attestations. CI builds the same archives on every pull request and runs both installers on Linux, macOS and Windows, on Intel/AMD and ARM. Run `make e2e-restore` before a release.

## Release the gatekeeper first

The chart pins the gatekeeper by digest, and that digest is the contract it checks snapshots against. When a release changes what the collector sends, release the gatekeeper first and move the chart's default to it.

1. Write the snapshot fields the new gatekeeper knows with `SCHEMA_RECORD=gatekeeper-v0.2.2 go test ./internal/gatekeeper/contract -run TestSchemaRecord`, named for the tag, and merge it. CI on the gatekeeper tag fails until the record matches the tagged commit.
1. Push a gatekeeper tag, like `gatekeeper-v0.2.0`. The gatekeeper's release workflow ([.github/workflows/release-gatekeeper.yaml](../../.github/workflows/release-gatekeeper.yaml)) prints the image's digest.
2. Set `gatekeeper.image.tag` and `gatekeeper.image.digest` in [charts/setdrift-agent/values.yaml](../../charts/setdrift-agent/values.yaml), run `make golden` for `deploy/gatekeeper/admission-policy.yaml`, and merge it.
3. Add the old digest and tag to the retired lists in the chart's `setdrift-agent.gatekeeperRetired` helper, with the last agent version it fits.
4. When the new contract refuses something an older collector sends, add the new digest and tag to the lists in the chart's `setdrift-agent.gatekeeperNeeds` helper, with the first agent version it fits.

Gatekeeper v0.2.1 checks contract 14. It refuses a copy of a Secret in an annotation, like the one Rancher and k3s keep in `objectset.rio.cattle.io/applied`. Collectors before v0.7.0 leave some of those in, so v0.2.1 would lock down beside them. Release it with agent v0.7.0, which drops them, and add its digest beside its tag in `setdrift-agent.gatekeeperNeeds`, where it's listed as needing agent v0.7.0 or newer.

CI on the version tag renders the chart's defaults at that version, and the release stops when the default gatekeeper is retired. On other runs the test is skipped with a note saying the next release would fail.

The gatekeeper locks down on a snapshot field it doesn't know. A pull request that adds one raises `ContractVersion` in [internal/gatekeeper/contract/contract.go](../../internal/gatekeeper/contract/contract.go), or CI fails. The higher contract is what clears the old gatekeeper's lockdown when the new one starts. CI on the version tag also fails while the chart's default gatekeeper doesn't know every field. On other runs that test is skipped with the fields it would fail on.

Gatekeeper v0.2.2 checks contract 15. It knows the fields agent v0.7.1 adds: `ReadScope.opted_in`, which every agent snapshot holds, and `Inventory.cloud_read` with the read flags of `export --cloud`. Gatekeeper v0.2.1 locks down on the first snapshot of agent v0.7.1. Release v0.2.2 and pin it before v0.7.1, and retire v0.2.1 with agent v0.7.0 as its last. `setdrift-agent.gatekeeperRetired` also retires every gatekeeper before v0.2.2 by its version tag, beside agent v0.7.1 or newer.

## Move the agent docs' pins

The agent pages in [docs/agent](../agent/index.md) describe main, and their commands pin the last released chart, agent image and gatekeeper, by version and by digest, so they can be copied as they are. After the release publishes, put the new versions and digests in place of each one this lists, and the new gatekeeper's if the release moved it.

```sh
grep -rnE '0\.7\.0|v0\.2\.1|dfeb8998|83fa5c10|947c3ca6' docs/agent
```

Leave a line that says what an older chart did, like the claim size chart 0.6.1 made, as it is. Then change the pattern here to the new values, so the next release finds them.

## Versions

SetDrift follows [semantic versioning](https://semver.org): `vMAJOR.MINOR.PATCH`. What it promises not to break is its interface: the command-line flags, the layout of an export (its directories, files and RESTORE.md's steps), and the snapshot format (`proto/`, today `setdrift.snapshot.v1alpha1`).

| Release | When | Example |
|---|---|---|
| Patch: v0.1.0 to v0.1.1 | Fixes only. No new flag, no change to the export layout or the snapshot format. An export or snapshot from v0.1.0 reads and compares the same. | A wrong default removed, a crash fixed, a clearer error |
| Minor: v0.1.x to v0.2.0 | New features, or anything that changes a flag, the export layout or the snapshot format. Before v1.0.0, a minor release may break: its notes say what changed and what to do. | A new command or flag, a new file in the export, a field added to the snapshot |
| Major: v0.x to v1.0.0 | The interface is declared stable: from here, flags, the export layout and the snapshot format only change compatibly within a major version. | The snapshot schema leaves `v1alpha1` for `v1`, and `buf breaking` runs in CI to hold it there |
| Major after v1: v1.x to v2.0.0 | A breaking change to the stable interface. | A flag removed or renamed, an export layout another tool can no longer read |

A security fix is released as a patch on the newest release line, even when it changes behavior to close the hole; its notes say so. Before v1.0.0, only the newest release gets fixes (see [SECURITY.md](../../.github/SECURITY.md)).

A tag with a pre-release suffix (`v0.2.0-rc.1`) is published as a pre-release (GoReleaser's `prerelease: auto`) and does not update the Homebrew formula's stable version.

## Docs fixes between releases

setdrift.io shows each release line's docs as released, so a docs fix on main waits for the next release. To publish one sooner, put it on the line's release branch too, `release-v0.2` for v0.2.

1. Merge the fix to main as usual.
2. If the branch doesn't exist yet, start it at the newest release with `git push origin v0.2.0^{commit}:refs/heads/release-v0.2`. v0.2.0 is older than the workflows below, so v0.2's branch also takes main's `.github/workflows/release-docs.yaml` and `docs.yaml`; later releases hold them already.
3. Cherry-pick the fix onto a branch from `release-v0.2`, named outside the `release-v*` pattern (`upgrade-docs-v0.2`), and open a pull request into `release-v0.2`.

The `release-docs` check refuses anything outside `docs/`, `README.md` and `.github/workflows/` since the release, so the branch never holds code. Once merged, setdrift.io rebuilds with the fix. Only fixes that are true of the released version go there. A page for a feature on main waits for its release.

The next release on the line, like v0.2.1, is tagged from main as always, and holds the fix already. setdrift.io uses a release branch only while it holds the line's newest tag, so after v0.2.1 it shows v0.2.1's docs until the branch is moved up with `git push --force origin v0.2.1^{commit}:refs/heads/release-v0.2`.
