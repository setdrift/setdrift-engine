# Snapshots

Each export writes a snapshot of everything it read, in two forms, protobuf (`.pb`) and JSON, for reading or for `jq`. [`setdrift diff`](commands/diff.md) reads either. The [agent](../agent/index.md) takes them in the cluster, on every change and on a timer, and signs each one.

## When to use a snapshot

A snapshot records the cluster as it was at the moment of the export, so it's what you compare against later.

- **Drift and incidents.** `setdrift diff <snapshot> prod` shows what changed in `prod` since the export, and who changed it. Keep the snapshot from before a change or an upgrade, and when something breaks, the diff against the live cluster points to what moved.
- **After a migration.** Once the old cluster is gone, its snapshot stands in for it, and `diff` compares the new cluster with it through the translation.
- **Questions across the cluster.** The JSON works with `jq`, for scripted questions like every resource a given tool manages, or every finding of one kind.

[Choose a comparison](which-comparison.md) shows when to diff against a snapshot, a directory or a live cluster.

## What a snapshot holds

- Every resource, normalized and redacted, including what the repository leaves out, the platform's own objects and Jobs that already finished, which would run again if applied
- Who manages each resource, and who wrote it and when, from its field managers (names and times only, never the fields they own)
- Every finding
- The inventory, volumes, Helm releases, load balancers and nodes, and with `--cloud` the AWS, Azure or Google Cloud settings
- What the capture read and couldn't, and the objects it left out because their owner carries their configuration, counted by type (see [Read coverage](permissions/index.md#read-coverage))

Snapshots hold no Secret values. A snapshot you take with the CLI stays on your disk. One the agent sends goes to the destination you set.

## Where snapshots are kept

Exports into the same directory build a history, one pair per export. The export's `.gitignore` keeps `snapshots/` out of Git, since they change with every export and the repository holds what is applied.

`--snapshot` and `--snapshot-json` write the snapshot to a file or a directory of your choosing. An existing file is replaced only with `--force`.
