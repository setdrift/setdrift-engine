# setdrift snapshot scan

Lists the values in an export or a snapshot that look like credentials, by the rule that found each one, with its file, object and path. It never prints a value. An export an older version wrote can hold a credential outside a Secret that version didn't recognize. This is how to find each one so you can rotate it. An export this version writes scans clean, since the same checks already replaced those values.

## Synopsis

```sh
setdrift snapshot scan <path>... [flags]
```

## Inputs

Each `<path>` is a file or a directory, and a directory is read with everything under it. It reads manifests (`.yaml`, `.yml`, `.json` and the `.redacted` copies in an export's `redacted/` directory) and snapshots (`.pb`, the agent's `.pb.zst` and the readable `.json`). Other files are skipped.

| Argument | Example |
|---|---|
| A whole export | `setdrift snapshot scan setdrift-export` |
| Snapshots saved elsewhere with `--snapshot` | `setdrift snapshot scan ~/snapshots` |
| A Git checkout an export was committed to | `setdrift snapshot scan ~/src/acme-gitops/clusters/prod` |

The command exits with status 1 when it finds a value, and 0 when it finds none.

## Examples

An export from an older version, with two values to rotate.

```sh
setdrift snapshot scan setdrift-export
```

```
a secret-like setting
  setdrift-export/repo/clusters/prod/namespaces/shop/configmap/app.yaml  ConfigMap shop/app  data.app.env

secret-like name PGPASSWORD
  setdrift-export/snapshots/2026-11-16T090000Z-prod.json  Deployment shop/api  spec.template.spec.containers[api].env[PGPASSWORD].value
```

```
24 files scanned, 2 values look like credentials. Each is in the files in clear: rotate it, then export again
```

Rotate each credential where it's issued, move it into a Secret, then export again. The new export replaces the value. Older copies, like Git history and saved snapshots, still hold it until you delete them.

## Flags

### `--help`, `-h`

*on/off · default off*

Prints the command's help.

## See also

- [Secrets](../secrets.md), what SetDrift replaces and how
- [`snapshot`](snapshot.md)
- [`export`](export.md), which writes the files this command reads
