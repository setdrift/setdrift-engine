# Permissions

`export`, `diff` and `verify` follow the same rules, and every refusal names who the cluster says you are (`system:serviceaccount:team:ci`, an IAM role on EKS) and how to fix it. `-n` limits all three to some namespaces.

| Your access | Without `-n` | With `-n X` |
|---|---|---|
| The whole cluster | Everything is read | `X` is read |
| Some namespaces, and you can list namespaces | The namespaces you can read are read, and the rest are named as not readable | `X` is read if you can read it |
| Some namespaces, and you can't list namespaces | The kubeconfig context's namespace is read; with none set, you're asked for `-n` | `X` is read if you can read it |
| None | An error naming what you need | An error naming what you need |

Reading only some namespaces, with `-n` or because that is all you can read, leaves out cluster-scoped resources (ClusterRoles, CRDs, StorageClasses), except the Namespace objects of the namespaces read.

- **`-n X` must exist and be readable,** checked before anything is read, so a typo stops the run before it writes a file. A namespace that does not exist gets the cluster's namespaces listed; one you can't read gets the RoleBinding that would grant it.
- **A type refused in one namespace** (a role that allows Pods but not ConfigMaps) is skipped there only, and listed in the summary.
- **A type refused across the cluster** but allowed in some namespaces, by a Role there, is read in those namespaces. SetDrift asks the cluster what you may list in each namespace, with one `SelfSubjectRulesReview` each, and lists the type only where it's allowed. The rest are listed in the summary. Where the review can't answer, the type is tried anyway, but only up to 10 refusals in a row and 500 tries in all, so a cluster with thousands of namespaces isn't asked for every type in every one. A namespace left untried is listed as not tried (`LIST_NOT_TRIED`), never as refused, and the export exits 3.
- **`export` exits `3`** when it couldn't read everything, for any of these reasons, after writing the export and listing what it lacks. Pass `--allow-incomplete` to exit `0`. A refused Secrets list alone isn't incomplete, as view-only roles like AmazonEKSViewPolicy refuse it, so the export exits `0` and RESTORE.md lists the Secrets to create again. See [export](../commands/export.md#--allow-incomplete).
- **`verify`** counts a resource you may not get, or may not patch for the dry-run, as not checked: out of the percentage, and the run fails for it, saying which permission is missing. It never reports a refusal as a difference. With `-n`, a namespace that does not exist in the target is not an error: its resources show as not in the cluster (before a restore).
- **`diff`** compares only what both sides read: a side that read some namespaces, or could not list a type, limits the other to the same, so a resource shows as in one side only when it really is, never because it wasn't read.
- **The kubeconfig itself -** a missing, empty, unreadable or malformed file, a directory instead of a file, a context that does not exist, an expired token, a missing credential plugin or an unreachable cluster each get their own message, within 15 seconds, before anything is written. A context that turns off the API server's certificate check (`insecure-skip-tls-verify`) gets a warning: anything on the network path could answer in the cluster's place.
- **`export --cloud` on EKS** reads with your AWS credentials (the default chain, or the AWS profile the kubeconfig context uses), read-only; every call is in [AWS](aws.md). `eks:DescribeCluster` is checked first: without it, or with the wrong cluster name or region, the export stops before reading the cluster. Any other refused call is recorded and listed in RESTORE.md's AWS settings, and the export goes on without that part.
- **`export --cloud` on AKS** reads with your Azure sign-in (environment variables, a workload or managed identity, or `az login`), read-only; every call is in [Azure](azure.md#azure-api-calls). The cluster is read first: without access to it, or with the wrong name, resource group or subscription, the export stops before reading the cluster.
- **`export --cloud` on GKE** reads with Google's application default credentials (`gcloud auth application-default login`), read-only; every call is in [Google Cloud](gcp.md#google-cloud-api-calls). The cluster is read first: without access to it, or with the wrong name, location or project, the export stops before reading the cluster.

## Read coverage

Every snapshot records each type it couldn't read and why, in `scope.unread` (see it with [`setdrift snapshot json`](../commands/snapshot-json.md)). `diff` goes by the reason to tell access lost since an earlier snapshot from a type a side just didn't read.

| Reason | When | What `diff` does |
|---|---|---|
| `UNREAD_REASON_FORBIDDEN` | The credentials were refused the list, everywhere or in one namespace | When the earlier snapshot listed the type, shows it under **Lost access since the earlier snapshot** rather than as deleted. Otherwise leaves it out of both sides |
| `UNREAD_REASON_NOT_FOUND` | The API server no longer serves the type | Leaves it out of both sides |
| `UNREAD_REASON_API_UNAVAILABLE` | The API server answered 503, or discovery couldn't read the type's API group, as with an aggregated API like `metrics.k8s.io` whose server is down | Leaves it out of both sides |
| `UNREAD_REASON_EXCLUDED` | The capture's settings left it out, like the agent's `exclude.kinds` and `exclude.namespaces` | Leaves it out of both sides |
| `UNREAD_REASON_BY_DESIGN` | The capture never reads it, like Secrets for the [agent](../../agent/permissions.md), which has no permission on them | Leaves it out of both sides |
| `UNREAD_REASON_NOT_TRIED` | A type the cluster refused across namespaces wasn't tried in these namespaces, as the read stops trying it namespace by namespace after 10 refusals in a row, or 500 tries in all | Leaves it out of both sides |
| `UNREAD_REASON_ERROR` | Any other failure of the list | Leaves it out of both sides |

What's left out of both sides is named in a note, like `left out where a side could not list them: ConfigMap (3)`, so a resource shows as in one side only when it really is.

An entry with a group and no kind covers every type of that API group, one discovery couldn't read, so its kinds aren't known. `diff` leaves out every resource of the group on both sides. An entry with a namespace and the kind `*` is a whole namespace the capture's settings excluded.

A snapshot taken by v0.6.1 or earlier records the agent's Secrets as `UNREAD_REASON_EXCLUDED` and doesn't record the groups discovery couldn't read.

A snapshot also counts, in `scope.ownedDropped`, the objects it read and left out because their controller owner was read too, which carries their configuration, like a Deployment's ReplicaSets or the Ingress cert-manager makes for a challenge. Each type gets a group, a kind and a count. It's set, and empty when nothing was left out, on every snapshot after v0.6.1. `translate` reads an Ingress left out this way, or a snapshot without the count, like one taken by v0.6.1 or earlier, as an IngressGroup member it can't see, so it asks before a translation changes who can reach the group.

## Least-privilege permissions

Every permission SetDrift uses, each tied to the command and the output that needs it and to what happens without it, has its own page:

- **[Kubernetes](kubernetes.md) -** each API group, resource and verb (`list` on every type, `get` for single objects, `list` `nodes`, `patch` for `verify`'s dry-run), on any cluster.
- **[AWS](aws.md) -** each IAM action `export --cloud` calls (`eks:DescribeCluster`, `ec2:DescribeSubnets`, ...), and how EKS access entries and access policies give the Kubernetes permissions.
- **[Azure](azure.md) -** each Azure action `export --cloud` calls on AKS, the kubeconfig actions, and the AKS data actions for a cluster with Azure RBAC for Kubernetes.
- **[Google Cloud](gcp.md) -** each permission `export --cloud` uses on GKE, the kubeconfig permission, and the GKE IAM permissions that can grant the Kubernetes access.

Each page ends with templates to apply, in [deploy/permissions/](https://github.com/setdrift/setdrift-engine/blob/main/deploy/permissions): Kubernetes roles and bindings, an IAM policy and a CloudFormation stack, an ARM template of Azure custom roles, and Google Cloud custom roles.

In short:

| Command | Kubernetes | Cloud |
|---|---|---|
| `export` | `get`, `list` on what it exports; `list` on Secrets, namespaces and nodes, each optional | with `--cloud`, the AWS, Azure or Google Cloud actions; none otherwise |
| `diff` | the same as `export` for each live side; none for snapshots and directories | none |
| `verify` | `get` and `patch` on what the export holds | none |
| `export --from-dir`, `snapshot json`, `helm-postrender` | none | none |
