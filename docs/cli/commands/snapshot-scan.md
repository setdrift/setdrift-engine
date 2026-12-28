# setdrift snapshot scan

Lists the values in an export or a snapshot that look like credentials, by the rule that found each one, with its file, object and path. It never prints a value. An export an older version wrote can hold a credential outside a Secret that version didn't recognize, and this is how to find each one so you can rotate it. An export this version writes scans clean, since the same checks already replaced those values when it was written.

## Synopsis

```sh
setdrift snapshot scan <path>... [flags]
```

## Inputs

Each `<path>` is a file or a directory, and a directory is read with everything under it. Links are followed, to a file or a directory, and a directory reached twice, like through a link back up the tree, is read once.

| Files | Read as |
|---|---|
| `.yaml`, `.yml`, `.json` and the `.redacted` copies in an export's `redacted/` directory | Manifests |
| `.pb`, the agent's `.pb.zst` and the readable `.json` | Snapshots |
| Any other text file, like a `.txt` or a `cm.yaml.bak` | Text, one line at a time |

Extensions match in any case, so `cm.YAML` is a manifest. The command doesn't read Markdown, like an export's `README.md` and `RESTORE.md`, since their commands name secret-like keys. It doesn't read compressed or binary files, like a `.yaml.gz`, or a Git checkout's `.git` directory. It names each one it skips in a line on stderr, so none is skipped without saying so.

| Argument | Example |
|---|---|
| A whole export | `setdrift snapshot scan setdrift-export` |
| Snapshots saved elsewhere with `--snapshot` | `setdrift snapshot scan ~/snapshots` |
| A Git checkout an export was committed to | `setdrift snapshot scan ~/src/acme-gitops/clusters/prod` |
| Several at once | `setdrift snapshot scan setdrift-export ~/snapshots` |

It reads the files as they are on disk. In a Git checkout that's the current files, not the history, so a credential removed in a later commit is still in the history even when the scan is clean.

## Output

Each rule gets a heading, like `an AWS access key` or `secret-like name PGPASSWORD`, and under it one line for each value it found, with the file, the object and the path to the value. The list goes to stdout and the count to stderr. A value is listed once for each file that holds it, so an export's snapshot `.pb` and its `.json` each list the same value. The rules are the ones an export uses, listed in [Secrets](../secrets.md#what-setdrift-replaces). Secrets themselves are never listed, since every version replaced their values.

| Exit status | Means |
|---|---|
| `0` | No value looks like a credential |
| `1` | At least one value looks like a credential, or an error, like a path that can't be read, a link to nothing, a `.pb` that isn't a snapshot, a file named on its own that the command doesn't read, or no file scanned at all |

An error prints a line starting `error:` to stderr for each path that wasn't scanned, and the scan goes on with the rest. A file that isn't counted as scanned is never called clean.

A file skipped under a directory, like a `README.md` or a `.yaml.gz`, doesn't change the exit status. It's listed on stderr before the count, and the count says how many were skipped. Check that list before you share the files, since a skipped file can still hold a credential.

A manifest that doesn't parse as YAML or JSON is still read one line at a time as text, so a credential in it is listed by its line, like `app.yaml  line 7  read as text`. So is any other text file. A line of JSON is read key by key, so a minified file is read too. Read this way, a value can be missed, such as one split over several lines. Fix the file and scan it again to be sure.

## Examples

An export from an older version, with two values to rotate.

```sh
setdrift snapshot scan setdrift-export
```

```
a secret-like setting
  setdrift-export/clusters/prod/namespaces/shop/configmap/app.yaml  ConfigMap shop/app  data.app.env

secret-like name PGPASSWORD
  setdrift-export/snapshots/2026-11-16T090000Z-prod.json  Deployment shop/api  spec.template.spec.containers[api].env[PGPASSWORD].value
4 files scanned, 2 values look like credentials. Each is in the files in clear: rotate it, then export again
```

Rotate each credential where it's issued, move it into a Secret, then export again. The new export replaces the value. Older copies, like Git history, saved snapshots and a bucket the agent sends to, still hold it until you delete them.

An export this version wrote.

```sh
setdrift snapshot scan setdrift-export
```

```
2 paths skipped, not scanned, as scan doesn't read Markdown, compressed or binary files, or a .git directory: setdrift-export/clusters/prod/README.md, setdrift-export/clusters/prod/RESTORE.md
16 files scanned, no value looks like a credential. 2 paths skipped, not scanned, listed above
```

## Flags

### `--help`, `-h`

*on/off · default off*

Prints the command's help.

## See also

- [Secrets](../secrets.md), what SetDrift replaces and how
- [`snapshot`](snapshot.md)
- [`export`](export.md), which writes the files this command reads
