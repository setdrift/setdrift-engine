# Guardrails

The agent has no permission on Secrets and stops if it ever gets one. These three guardrails put the rest in your hands, so what runs and what it can read is decided by files you read and keep, not by SetDrift.

| Guardrail | What it does | What you use |
|---|---|---|
| Install by digest | The chart and the image you run are the exact ones you checked, and a moved tag can't change them | `helm install` with `@sha256:` and `image.digest` |
| Apply the RBAC yourself | The agent's ClusterRole comes from a file you apply, not from the chart | [`deploy/agent/rbac.yaml`](https://github.com/setdrift/setdrift-engine/blob/main/deploy/agent/rbac.yaml) and `rbac.create=false` |
| Admission policy | The API server refuses any image in the `setdrift` namespace you didn't approve, and any binding that gives the agent more | [`deploy/agent/admission-policy.yaml`](https://github.com/setdrift/setdrift-engine/blob/main/deploy/agent/admission-policy.yaml), a sample to edit |

Each one works on its own. The files assume the release `setdrift-agent` in the namespace `setdrift`, as in [Install](index.md#install).

## Install by digest

Find the chart's digest with `helm pull`, which prints it, and the image's with `crane digest`.

```sh
helm pull oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1
crane digest ghcr.io/setdrift/agent:v0.6.1
```

Install with both. The chart reference takes the chart's digest in place of `--version`, and `image.digest` makes the pod run `ghcr.io/setdrift/agent@sha256:...`, whatever the tag.

```sh
helm install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent@sha256:<chart digest> \
  --namespace setdrift --create-namespace \
  --set image.digest=sha256:<image digest> \
  --set clusterName=prod \
  --set destination.type=s3 \
  --set s3.bucket=acme-snapshots \
  --set s3.region=us-east-1
```

To upgrade, find the new release's two digests and run `helm upgrade` with them the same way.

## Apply the RBAC yourself

Download the file from the release's tag, read it, and apply it. It grants `get`, `list` and `watch` only, and none on Secrets. Then install the chart with `rbac.create=false`, so the chart makes no RBAC of its own.

```sh
curl -fsSLO https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.6.1/deploy/agent/rbac.yaml
kubectl apply -f rbac.yaml
helm install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift --create-namespace \
  --set rbac.create=false \
  --set clusterName=prod \
  --set destination.type=s3 \
  --set s3.bucket=acme-snapshots \
  --set s3.region=us-east-1
```

The file is the chart's own ClusterRole, rendered without a cluster, so its custom resource groups are the common ones in `rbac.renderedGroups`. Add your CRDs' groups to its second rule. A group it doesn't list shows in each snapshot's `UNREAD_GROUPS` finding (see [Groups it can't read](index.md#groups-it-cant-read)). Compare the file between releases before you apply a new one, since a change in it is a change in what the agent can read.

## Admission policy

The sample holds two ValidatingAdmissionPolicies, each with a binding that denies. It needs Kubernetes 1.30 or later.

| Policy | Refuses |
|---|---|
| `setdrift-agent-images` | A Pod, Deployment, ReplicaSet, StatefulSet, DaemonSet, Job or CronJob in `setdrift` whose image isn't in its `approved` list, by digest. Debug containers added with `kubectl debug` too |
| `setdrift-agent-rbac` | A RoleBinding or ClusterRoleBinding that names the agent's ServiceAccount, or the group of every ServiceAccount in `setdrift`, other than the chart's binding `setdrift-agent` to the ClusterRole `setdrift-agent`. A change to that ClusterRole that adds a verb past `get`, `list` and `watch`, reaches Secrets, a core wildcard or a subresource, or aggregates other roles |

Download it, replace the zero digest in `approved` with the image digest you install, and apply it.

```sh
curl -fsSLO https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.6.1/deploy/agent/admission-policy.yaml
kubectl apply -f admission-policy.yaml
```

Before an upgrade, add the new image digest to `approved` and apply it again, then upgrade, then remove the old digest. A release you didn't approve fails at `helm upgrade`, with the image named.

A policy can't see what a role grants, so a binding to a group the agent is in, like `system:authenticated`, isn't refused. The agent's own check catches that one, see [Permissions](index.md#permissions). Anyone who can delete the policies can turn them off, so keep that to your cluster admins.

## With cloud reads

[Cloud reads](index.md#cloud-reads) add a cloud identity to the agent, so each guardrail has a cloud side too. Each layer stops something different.

| Layer | What it stops |
|---|---|
| The cloud role | Holds only the read-only actions on the permissions pages, trusted by one ServiceAccount in one namespace on one cluster |
| The agent's own check | Refuses to read with any write, delete, data or secret read, grant or broad role, whatever the role holds, with no setting to turn it off |
| The chart | Checks each `cloud.*` value before install, keeps the identity on the agent's ServiceAccount alone, and refuses cloud reads with the Guarded install for now |
| The NetworkPolicy | Adds only the credential endpoint, and keeps the instance metadata address blocked |
| The admission policy | Refuses a binding that gives the agent more in the cluster, which would reach its cloud identity's token too |

Copy the cloud policy from the [AWS](../cli/permissions/aws.md#aws-api-calls), [Azure](../cli/permissions/azure.md#templates) or [Google Cloud](../cli/permissions/gcp.md#templates) page, read it, and keep it with your files, as with the RBAC. Install, upgrade and roll back with the same digests as above, adding the `cloud.*` values.

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent@sha256:<chart digest> \
  --namespace setdrift --reset-then-reuse-values \
  --set image.digest=sha256:<image digest> \
  --set cloud.enabled=true \
  --set cloud.provider=aws \
  --set cloud.cluster=prod
```

To turn cloud reads off, upgrade with `--set cloud.enabled=false`, then delete the Pod Identity association, managed identity or IAM binding you made for them. `helm uninstall` removes the agent and its ServiceAccount, but not what you made in your cloud.

## Check it worked

The agent logs its permission check when it starts.

```sh
kubectl -n setdrift logs deploy/setdrift-agent | grep 'permissions checked'
```

A pod with an image you didn't approve is refused in the `setdrift` namespace.

```sh
kubectl -n setdrift run probe --restart=Never \
  --image=ghcr.io/setdrift/agent@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
```

```text
Error from server (Forbidden): pods "probe" is forbidden: ValidatingAdmissionPolicy 'setdrift-agent-images' with binding 'setdrift-agent-images' denied request: only approved SetDrift agent images run in the setdrift namespace, by digest; not approved: ghcr.io/setdrift/agent@sha256:bbbb...
```

A binding that names the agent is refused too.

```sh
kubectl create clusterrolebinding acme-admin --clusterrole=cluster-admin --serviceaccount=setdrift:setdrift-agent
```

```text
error: failed to create clusterrolebinding: clusterrolebindings.rbac.authorization.k8s.io "acme-admin" is forbidden: ValidatingAdmissionPolicy 'setdrift-agent-rbac' with binding 'setdrift-agent-rbac' denied request: ClusterRoleBinding acme-admin names the SetDrift agent; only the chart binding setdrift-agent may, to the ClusterRole setdrift-agent, so the agent never gets more than reads
```
