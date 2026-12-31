# setdrift snapshot scan

Lists the values in an export or a snapshot that look like credentials, by the rule that found each one, with its file, object and path. It never prints a value. An export an older version wrote can hold a credential outside a Secret that version didn't recognize, and this is how to find each one so you can rotate it. An export this version writes scans clean, since the same checks already replaced those values when it was written.

## Synopsis

```sh
setdrift snapshot scan <path>... [flags]
```

## Inputs

Each `<path>` is a file or a directory, and a directory is read with everything under it. Links are followed, to a file or a directory, and a directory reached twice, like through a link back up the tree, is read once. A link to a file is read by the file it links to, so a link named `app` to `app.yaml` is read as a manifest.

| Files | Read as |
|---|---|
| `.yaml`, `.yml`, `.json` and the `.redacted` copies in an export's `redacted/` directory | Manifests |
| `.pb`, the agent's `.pb.zst` and the readable `.json` | Snapshots |
| Any other text file, like a `.txt`, a `.md` or a `cm.yaml.bak` | Text, one line at a time |

Extensions match in any case, so `cm.YAML` is a manifest. A file in UTF-16 with a byte order mark is read as text too. Comments, YAML anchor names and tags are read as well, since a credential can be left in one. So is a key that looks like a credential itself, listed under `a key that looks like a credential`.

An export's `.setdrift-export` is read as text too. The fields SetDrift fills in itself are left out when each has the shape SetDrift writes: `snapshotId`, `snapshot`, `kubeSystemUID`, `exportedAt` and `setdriftVersion`. A snapshot's ID is random hex, so it would otherwise look like a credential. Any other line, or one of those with a value of another shape, is read.

The command skips these, and names each one on stderr with the reason, so none is skipped without saying so.

| Skipped | Reason given |
|---|---|
| The `README.md` and `RESTORE.md` at an export's root, beside its `.setdrift-export` | Their commands name secret-like keys. Any other Markdown file is read |
| A compressed file, like a `.yaml.gz` | `compressed` |
| A file with a NUL byte, like a `.png` | `binary` |
| A file that isn't UTF-8 or UTF-16 with a byte order mark, like a Latin-1 `.properties` | `not UTF-8 text` |
| A file in UTF-7 with a byte order mark, which would look clean read as ASCII | `UTF-7 text` |
| A pipe, socket or device | `a special file` |
| Any file over 512 MiB, or a binary file over 64 MiB, like a database dump | `over 512 MiB` or `over 64 MiB` |
| A `.pb.zst` that decompresses past 512 MiB | `over 512 MiB once decompressed` |
| A Git checkout's `.git` directory | `a Git directory` |

Parsing takes many times the size of what's parsed, so the command doesn't parse what's too big. It reads that one line at a time as text instead, and names it on stderr as `not parsed, only read line by line as text`. Read this way, a value can be missed.

| Too big to parse | Named as |
|---|---|
| A YAML or JSON document over 16 MiB, far past the 1.5 MiB etcd allows for an object, or one holding more than 1,000,000 values. The file's other documents are parsed | `document 2 is over 16 MiB` or `document 2 is over 1000000 values`, and `the document` when it's the only one |
| A manifest in a `.pb` or `.pb.zst` snapshot past those same limits, or the manifests past 256 MiB together | `resource 3's manifest is over 16 MiB`, or `the manifests from resource 9 on are past 256 MiB together` |
| A snapshot's values outside its manifests over 64 MiB | `the values outside its manifests are over 64 MiB` |
| Any other file over 64 MiB, up to 512 MiB | `the file is over 64 MiB` |
| A snapshot's readable JSON in a `.pb` file over 16 MiB | `the snapshot's readable JSON is over 16 MiB` |

A snapshot's readable `.json` that's too big is also told to `scan its .pb.zst instead`, which holds the same snapshot.

The rules also stop at limits of their own. A file that reaches one is scanned as far as they go, and named on stderr as `holds` the case, then `so it wasn't read whole`. It counts as a path not read whole, so `--strict` fails on it, and naming it on its own is an error.

| Not read whole | Named as |
|---|---|
| JSON text in a value over 4 MiB | `JSON text over 4 MiB` |
| JSON text held in a string inside JSON text | `JSON text inside JSON text` |
| Gzipped data in a value that inflates past 1 MiB, or to something that isn't text | `a value that inflates past 1 MiB` or `a compressed value that isn't text once inflated` |
| Gzipped data in one object, or in one part read as text, that together inflates past 4 MiB. Each value past it is hidden and listed as `too large to check once inflated` | `encoded values that together inflate past 4 MiB` |
| zstd, bzip2, xz or zip data in a value, or compressed data in a ConfigMap's `binaryData` | `a compressed value, which isn't inflated` or `a compressed value in binaryData, which isn't inflated` |
| A value encoded twice, like base64 of base64. One layer is decoded | `a value encoded more than once` or `a value URL-encoded more than once` |
| More than 32 URLs, or 32 matches of one rule, in one value | `more than 32 URLs in one value` or `more than 32 matches of one pattern in a value` |
| A key of more than 32 parts, like `a.b.c` and on | `a key of more than 32 parts` |
| A line over 64 KiB, read in overlapping pieces | `a line over 64 KiB, read in pieces` |

| Argument | Example |
|---|---|
| A whole export | `setdrift snapshot scan setdrift-export` |
| Snapshots saved elsewhere with `--snapshot` | `setdrift snapshot scan ~/snapshots` |
| A Git checkout an export was committed to | `setdrift snapshot scan ~/src/acme-gitops/clusters/prod` |
| Several at once | `setdrift snapshot scan setdrift-export ~/snapshots` |

It reads the files as they are on disk. In a Git checkout that's the current files, not the history, so a credential removed in a later commit is still in the history even when the scan is clean.

## Output

Each rule gets a heading, like `an AWS access key` or `secret-like name PGPASSWORD`, and under it one line for each value it found, with the file, the object and the path to the value. A key, kind, namespace or name that looks like a credential, or holds one joined to other text by a dot, slash, space or any other mark, is shown as `redacted-key`, then `redacted-key-2` and on. A value in a comment is listed by its line, like `app.yaml  line 3, a comment  read as text`. The list goes to stdout and the count to stderr. The list stops at 10,000 lines and ends with how many more weren't listed and the files they're in, like `250 more not listed, fix these and scan again. They're in app.yaml`. The count on stderr and the exit status include them. A value is listed once for each file that holds it, so an export's snapshot `.pb` and its `.json` each list the same value. The rules are the ones an export uses, listed in [Secrets](../secrets.md#what-setdrift-replaces).

A Secret is listed under `a Secret value that isn't redacted` for each key in its `data` or `stringData` that holds anything but SetDrift's placeholder, like a Secret another tool or a person wrote into the files. A key that's empty or null is clean. A Secret is found wherever it is in a file, like in a List inside a List or a template's objects, and its labels and other annotations are read as any object's are. A Secret that keeps its `kubectl.kubernetes.io/last-applied-configuration` annotation is listed under `a Secret's last-applied annotation, a copy of its values`, since that annotation can hold the values in plain text and an export always removes it.

| Exit status | Means |
|---|---|
| `0` | No value looks like a credential in what was read |
| `1` | At least one value looks like a credential, a file was skipped or not read whole and you passed `--strict`, or an error, like a path that can't be read, a link to nothing, a `.pb` that isn't a snapshot, a file named on its own that the command skips, or no file scanned at all |

An error prints a line starting `error:` to stderr for each path that wasn't scanned, and the scan goes on with the rest. A file that isn't counted as scanned is never called clean.

A file skipped or not read whole under a directory, like an export's `README.md` or a `.yaml.gz`, doesn't change the exit status unless you pass `--strict`. It's listed on stderr before the count, and the count says how many there were. The count then reads `nothing found in what was read` instead of `no value looks like a credential`. Check that list before you share the files, since what wasn't read whole can still hold a credential.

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
  setdrift-export/snapshots/2026-11-16T090000Z-prod-000-7c1a.json  Deployment shop/api  spec.template.spec.containers[api].env[PGPASSWORD].value
4 files scanned, 2 values look like credentials. Each is in the files in clear: rotate it, then export again
```

Rotate each credential where it's issued, move it into a Secret, then export again. The new export replaces the value. Older copies, like Git history, saved snapshots and a bucket the agent sends to, still hold it until you delete them.

An export this version wrote.

```sh
setdrift snapshot scan setdrift-export
```

```
2 paths skipped, not scanned: setdrift-export/clusters/prod/README.md (the README.md export writes, its commands name secret-like keys), setdrift-export/clusters/prod/RESTORE.md (the RESTORE.md export writes, its commands name secret-like keys)
16 files scanned, nothing found in what was read. 2 paths skipped, not scanned, listed above
```

A Git checkout in a pipeline, which fails when any file was skipped. The `.gz` file wasn't read, so the scan can't call it clean.

```sh
setdrift snapshot scan --strict ~/src/acme-gitops/clusters/prod
```

```
1 path skipped, not scanned: /home/acme/src/acme-gitops/clusters/prod/shop/app.yaml.gz (compressed)
1 file scanned, nothing found in what was read. 1 path skipped, not scanned, listed above
```

The exit status is `1`. Unpack the file, or move it out of the directory, and scan again.

## Flags

### `--help`, `-h`

*on/off · default off*

Prints the command's help.

### `--strict`

*on/off · default off*

Ends with exit status `1` when a file under a directory was skipped or not read whole, as well as when a value looks like a credential. Use it in a pipeline, so a file the scan couldn't read whole stops the job. Without it, such a file is listed on stderr and doesn't change the exit status.

## See also

- [Secrets](../secrets.md), what SetDrift replaces and how
- [`snapshot`](snapshot.md)
- [`export`](export.md), which writes the files this command reads
