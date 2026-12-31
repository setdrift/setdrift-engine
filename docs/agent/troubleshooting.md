# Troubleshooting

Every finding the agent puts in a snapshot, and every error it or the gatekeeper stops on, with what it means and the fix. Start with the pods and their logs.

```sh
kubectl -n setdrift get pods
kubectl -n setdrift logs deploy/setdrift-agent --tail=50
kubectl -n setdrift logs deploy/setdrift-agent-gatekeeper --tail=50
kubectl -n setdrift describe pod -l app.kubernetes.io/name=setdrift-agent
```

The agent logs a JSON line for each step. A line at level `ERROR` names what failed, and the agent carries on and tries again, unless the line is `stopped`. Then the pod restarts, and `kubectl describe pod` shows why it stopped in its termination message. The agent's pod has no readiness probe, so a stopped agent shows as `CrashLoopBackOff`. Only the gatekeeper goes not ready, when it's locked down.

| Log line | Means |
|---|---|
| `started` | The agent is up, with its version, destination and schedule |
| `permissions checked` | The [self-check](permissions.md#what-the-agent-must-not-do) passed, logged on the first check |
| `the collector's NetworkPolicy is enforced` | In the guarded install from the SetDrift app, the collector may read the cluster |
| `enrolled` | The agent, or the gatekeeper, traded its token for a certificate |
| `snapshot` | A snapshot was taken, with its trigger, `start`, `watch`, `timer` or `request`. On a fresh agent install from the SetDrift app, the first one comes right after enrollment and logs `timer` |
| `sent` | The agent handed a snapshot to its destination, or the collector to the gatekeeper |
| `forwarded` | The gatekeeper sent a snapshot to SetDrift |
| `no change to send` | A change touched only what export leaves out, so no snapshot went |
| `not read` | A snapshot left a group or type out, see the findings below |

## Findings in a snapshot

| Code | Means | Fix |
|---|---|---|
| `READ_LIMITED` | The capture's settings left something out. Every agent snapshot has it, since the agent never reads Secrets. It also names `configmaps=keys` when [`configMaps`](settings.md#configmaps) is `keys`, and the namespaces and kinds you excluded | None. It records what the snapshot doesn't hold |
| `UNREAD_GROUPS` | The agent can't read one or more API groups, so their objects aren't in the snapshot. Most often a CRD installed since the role syncer's last run | The finding names the next run. Otherwise run the command in it. [Groups it can't read](permissions.md#groups-it-cant-read) explains it |
| `UNREAD_AGGREGATED_RESOURCE` | A resource of an aggregated API, which the agent doesn't read unless you opt in. Marked optional | Opt in with the command in the finding, or decline. [Aggregated APIs are opt-in](permissions.md#aggregated-apis-are-opt-in) |
| `UNREAD_CRD_NEEDS_OPTIN` | A CRD the role syncer won't grant on its own. A note | Opt in with the command in the finding, or decline. [Which CRDs are read on their own](permissions.md#which-crds-are-read-on-their-own) |
| `RBAC_POLICY_MISSING` | The admission policy that bounds the role syncer, or its binding, is missing or changed | Run `helm upgrade`, which puts it back |
| `ACCESS_POLICY_MISSING` | The tokens or exec admission policy, or its binding, is missing or changed (an error), or the chart was installed with `accessPolicies.enabled=false` (a warning) | Run `helm upgrade`, which puts them back, and check the API server's audit log for who changed them. [Tokens and exec](permissions.md#tokens-and-exec) |
| `RBAC_SYNC_FAILED` | The syncer's ClusterRole is being deleted, holds what the syncer didn't write, is missing 10 minutes after its binding was made or is owned by an earlier binding, or the last run failed after one retry | Read the syncer's log with `kubectl -n setdrift logs job/<its last failed Job>`, fix the cause, then run `helm upgrade` |
| `LIST_FAILED` | Listing one type failed, with the API server's error. A core type the agent can't read shows only here | Read the error. A permission error on a core type means its ClusterRole was changed, so apply the chart's or `rbac.yaml` again |
| `LIST_DENIED` | The agent may not list a type in one namespace, so it wasn't read there | A webhook authorizer or policy refuses it there. Grant `list` there, or leave it |
| `DISCOVERY_PARTIAL` | The API server couldn't list every API group, often an aggregated API that's down | Check `kubectl get apiservice` for one that isn't `Available` |

The other findings in a snapshot are about your cluster, not the agent, and are the same as an export's (see [Snapshots](../cli/snapshots.md)).

## The agent refuses to run

The agent stops when its ServiceAccount can do more than read, and the pod stays in `CrashLoopBackOff` until the binding is gone. Its termination message names each binding and how to remove it.

```sh
kubectl -n setdrift get pod -l app.kubernetes.io/name=setdrift-agent \
  -o jsonpath='{.items[0].status.containerStatuses[0].lastState.terminated.message}'
```

```text
refusing to run: ServiceAccount setdrift/setdrift-agent can do more than read, and the agent never reads Secrets or reaches them another way. Remove ServiceAccount setdrift/setdrift-agent from ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin" (kubectl delete clusterrolebinding acme-admin, if nothing else needs it). It grants in every namespace: get list watch secrets; create pods; ... The agent checks again when it restarts.
```

Remove the binding, or the agent's ServiceAccount from it. When the grant comes from something other than RBAC, like a webhook authorizer, the message says so. A check that can't run on start stops the agent the same way, with `checking if it can ...` and the API server's error. One that can't run later skips that snapshot, logged as `snapshot skipped until the agent can check its permissions`.

## The agent stops

Each of these logs `stopped` and restarts the pod.

| Message | Means | Fix |
|---|---|---|
| `the collector's NetworkPolicy isn't enforced: it reached ...` | The collector reached an address its policy forbids. The network plugin doesn't enforce NetworkPolicy, or the policy was removed or widened | Use a network plugin that enforces NetworkPolicy, turn on EKS's network policy controller, or move to the agent install from the SetDrift app with `--set topology=single` |
| `the gatekeeper Service ... isn't in this pod's environment` | The collector started before the gatekeeper's Service existed, or pods run without service links | Restart the collector's pod. Without service links, set [`gatekeeper.clusterIP`](settings.md#gatekeeperclusterip) |
| `reading the state file: ...` or `the state file is not the agent's JSON` | The file on the claim that holds the key, certificate and sequence can't be read | See [A damaged state file](#a-damaged-state-file) |
| `--s3-bucket is required ...`, `--s3-region is required when the environment sets no AWS region` | An S3 value is missing | Set [`s3.bucket`](settings.md#s3bucket) and [`s3.region`](settings.md#s3region) |
| `--ingest-url must be an https:// URL with a host` | `ingest.url` isn't a base `https://` URL | Set it to `https://ingest.setdrift.io` |
| `--ingest-ca-file holds no PEM certificate` | `ingest.caBundle` isn't PEM | Pass the file with `--set-file` |

While it waits for the gatekeeper, the collector logs `waiting for the gatekeeper before reading anything` every 5 seconds and doesn't read the cluster yet. That's normal for the first seconds of a guarded install from the SetDrift app.

### A damaged state file

To recover, put a new enrollment token in the Secret, then delete the claim and the pod that mounts it, the gatekeeper's in the guarded install from the SetDrift app. Wait for the claim to go, since Kubernetes keeps it until its pod is gone, then upgrade to make a new one. The agent makes a new key, enrolls again, and loses any snapshot it hadn't sent.

```sh
kubectl -n setdrift delete pvc setdrift-agent-buffer --wait=false
kubectl -n setdrift delete pod -l 'app.kubernetes.io/name in (setdrift-agent,setdrift-gatekeeper)'
kubectl -n setdrift wait --for=delete pvc/setdrift-agent-buffer
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 \
  --namespace setdrift --reset-then-reuse-values
```

## Enrollment and SetDrift

These don't stop the agent. It logs them as `prepare` and tries again every [`health.interval`](settings.md#healthinterval), a minute, and takes no snapshot until it's enrolled. In the guarded install from the SetDrift app, the gatekeeper logs them.

| Message | Means | Fix |
|---|---|---|
| `enrollment: reading the token file (the chart's enrollment.tokenSecret)` | The token Secret isn't there | Put the token in the cluster with the token command in [Install](install.md#guarded-install-from-the-setdrift-app) |
| `enrollment: ingest refused the token (bad, used or expired), make a new one and update the token Secret` | The token was wrong, used or more than an hour old | In SetDrift, get a new token at **Clusters**, the cluster, **Agent settings**, **Agent install**, and run the token command. The agent enrolls within a minute |
| `enrollment: ingest took the token but its answer could not be used, so the token is spent` | Something other than SetDrift answered, or the answer was damaged | Check `ingest.url` and any proxy, then put a new token in the Secret |
| `renewal: ingest refused this cluster (revoked or unknown)` | The cluster was revoked or deleted in SetDrift | Add the cluster again in SetDrift, and put its token in the Secret |
| `the client certificate expired, so the agent is recovering with its key` | The agent couldn't reach SetDrift for the certificate's 7 days | None. It proves it holds its key and gets a new certificate. If SetDrift refuses, it asks for a new token |
| `ingest reads an older snapshot schema than this agent writes` | The agent is newer than SetDrift can read | None. Snapshots stay in the buffer until SetDrift is upgraded |
| `ingest refused it (400)` or `(413)` | SetDrift refused one snapshot for good, often for its size | Leave large or noisy namespaces out with [`exclude.namespaces`](settings.md#excludenamespaces) or [`exclude.kinds`](settings.md#excludekinds) |
| `ingest answered with a redirect` | Something in front of SetDrift redirected, which the agent never follows | Check `ingest.url` and any proxy |
| `... ingest answered 429 ... and asked the agent to wait until ...` | SetDrift asked it to slow down | None. It waits, at most an hour |

To check the cluster can reach SetDrift at all, run a pod that asks it. Any status number, like 404, means it can, and a timeout or `could not resolve` means a firewall, proxy or DNS rule is in the way.

```sh
kubectl run setdrift-check --rm -i --restart=Never --image=curlimages/curl -- \
  curl -sS -o /dev/null -w '%{http_code}\n' https://ingest.setdrift.io/
```

## The collector and the gatekeeper

The collector logs these as `send` and tries again.

| Message | Means | Fix |
|---|---|---|
| `the gatekeeper didn't accept the collector's token` | The gatekeeper can't verify the collector's token, most often because the cluster rotated its ServiceAccount signing keys | Upgrade with the new keys, as in [Upgrade](upgrade.md#guarded-install-from-the-setdrift-app) |
| `the gatekeeper is locked down (lockdown ...)` | A snapshot broke the gatekeeper's contract | See [Gatekeeper lockdowns](#gatekeeper-lockdowns) |
| `the gatekeeper at ... can't be reached` | The gatekeeper's pod isn't running, or a policy blocks it | Check the gatekeeper's pod and log |
| `the gatekeeper refused it for good` | SetDrift wouldn't take that snapshot, its check would cost more than a check may, or it's the one whose lockdown you acknowledged | For `check-too-costly`, see below. Otherwise none. The collector drops it and goes on |

Before it checks a snapshot, the gatekeeper guesses how much text the check would read, from each value's size and how deep it looks encoded. When the guess passes 256 MiB, it logs `refused a snapshot before its check`, with the rule `check-too-costly`, the object and the field, and refuses the snapshot. It doesn't lock down, and nothing in the snapshot was found to be secret. SetDrift shows the reason in the cluster's health, like `a value looks encoded 3 layers deep`, without the object or the field. Fix or exclude that value. Snapshots after it go through once the value is gone. The largest real-looking snapshot we measured reads 174 MiB, so only a value encoded many layers deep, or written to cost the check more, gets here.

The collector makes the same guess before it sends. When it's past 256 MiB, the collector doesn't send the snapshot, and logs `snapshot not sent, the gatekeeper would refuse it before its check` with the rule, the object and the field. That log stays in the cluster, since the collector's health doesn't leave it.

When a check doesn't finish, the gatekeeper logs `a snapshot's check didn't finish`, doesn't forward the snapshot and asks the collector to send it again later. It doesn't lock down, and SetDrift shows the rule in the cluster's health. The rule `check-timed-out` means the check ran for an hour, most often on a node with no CPU to spare. Raise `gatekeeper.resources.requests.cpu`. The rule `check-too-slow` means it read more than 2 GiB of text, which the guess before it should prevent. The collector sends it again in an hour.

The gatekeeper logs `a submit that isn't the collector's was refused, nothing was read or forwarded`, with the reason, at most once a minute. `signed by a key that isn't one of the cluster's signing keys the chart was given` means the keys rotated. Upgrade with the new ones.

## Gatekeeper lockdowns

When a snapshot breaks the contract, the gatekeeper stops forwarding, and its pod goes not ready. A Warning event on the pod names the rule, where in the snapshot, and the lockdown's ID. The lockdown is kept on the gatekeeper's volume, so a restart doesn't clear it.

```sh
kubectl -n setdrift describe pod -l app.kubernetes.io/name=setdrift-gatekeeper
```

```text
SetDrift gatekeeper lockdown 4f9c2e1a: a snapshot broke the contract (credential:jwt at resources[12] ConfigMap shop/settings: data.session). No snapshot leaves the cluster until you acknowledge it: fix or exclude the object, then helm upgrade with --set gatekeeper.acknowledge=4f9c2e1a
```

| Rule | Means |
|---|---|
| `credential:<kind>` | A value in a credential format the agent didn't remove, like `aws-key`, `private-key`, `github-token`, `slack-token`, `stripe-key`, `google-key`, `jwt`, `azure-storage-key`, `setdrift-api-token`, `url-token-user` or `url-password` |
| `denied-kind` | The snapshot holds a Secret |
| `not-redacted` | A field the agent always removes is there, like `metadata.managedFields` or `kubectl.kubernetes.io/last-applied-configuration` |
| `extra-field` | A field the contract doesn't know. After an upgrade, most often one a newer collector added |
| `wrong-schema`, `not-a-snapshot`, `bad-id`, `bad-time`, `bad-manifest`, `identity-mismatch` | The snapshot isn't one the collector should send |
| `bad-fingerprint` | The snapshot is from another cluster than the one the gatekeeper first saw |
| `body-too-large`, `object-too-large`, `string-too-long`, `too-many-objects` | Past the contract's size limits, 32 MiB compressed or 64 MiB decompressed, 2 MiB an object, 8 KiB a string outside a manifest, 250,000 objects |
| `inflate-limit` | A manifest's encoded text would inflate past 8 MiB, or all the manifests' past 32 MiB, so what wasn't inflated could hold anything |
| `encoded-too-deep` | A value is still encoded after 4 layers of base64, base32 or hex, or is compressed with xz, which the gatekeeper doesn't read |
| `lockdown-record` | The gatekeeper's lockdown record on its volume is damaged, so it stays closed |

The collector replaces each value that would break `inflate-limit` or `encoded-too-deep` before it sends a snapshot, with a `VALUE_NOT_CHECKED` warning on the object, so a working collector never trips them. A value compressed with brotli isn't read under its compression, since brotli has no mark that tells it apart.

Look at the object first. Move a credential into a Secret, or leave the object out with [`exclude.kinds`](settings.md#excludekinds) or [`exclude.namespaces`](settings.md#excludenamespaces). When you're sure the snapshot is safe to drop, acknowledge the lockdown by its ID. The gatekeeper forwards again and refuses that one snapshot for good.

```sh
kubectl get --raw /openid/v1/jwks > service-account-keys.json
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 \
  --namespace setdrift --reset-then-reuse-values \
  --set-file gatekeeper.serviceAccountKeys=service-account-keys.json \
  --set gatekeeper.acknowledge=4f9c2e1a
```

An `extra-field` lockdown an older gatekeeper left clears by itself once a newer gatekeeper starts, which checks the next snapshot against its own contract and says so once in its health report. SetDrift shows a lockdown with its rule, never the object or field.

## Snapshots dropped

The buffer holds snapshots while the destination can't take them. Past [`buffer.maxSize`](settings.md#buffermaxsize) or [`buffer.maxAge`](settings.md#buffermaxage), the oldest are dropped, logged as `dropped a snapshot` with the reason, and counted in the health report and the `setdrift_agent_dropped_snapshots` metric. A snapshot bigger than `buffer.maxSize` on its own is dropped at once. A buffered file that can't be read is set aside, never sent, and logged as `set aside a snapshot that cant be read`. SetDrift sees the gap in the sequence.

With S3, an `AccessDenied` stays in the buffer and is tried again, so fixing the role or the bucket policy lets it drain. `EntityTooLarge` drops the snapshot.

## The chart refuses to install

The chart checks its values before anything changes in the cluster.

| Message | Fix |
|---|---|
| `destination.type is required` | Set [`destination.type`](settings.md#destinationtype) |
| `topology split needs destination.type ingest` | The guarded install from the SetDrift app sends to SetDrift only. Use an install with your own bucket for S3 |
| `topology split needs gatekeeper.serviceAccountKeys` | Pass `--set-file gatekeeper.serviceAccountKeys=service-account-keys.json`, from `kubectl get --raw /openid/v1/jwks` |
| `topology split needs networkPolicy.enabled` | Leave [`networkPolicy.enabled`](settings.md#networkpolicyenabled) on |
| `topology split needs networkPolicy.apiServer.cidrs when the chart is rendered without a cluster` | Under Argo CD, set [`networkPolicy.apiServer.cidrs`](settings.md#networkpolicyapiservercidrs) |
| `rendered without a cluster (Argo CD, helm template, a client dry run), so the chart can't look up your CRDs` | Only with `rbac.syncRoles=false`. Name your CRDs' resources in [`rbac.extraApiResources`](settings.md#rbacextraapiresources), or set [`rbac.renderedGroupsOnly`](settings.md#rbacrenderedgroupsonly) to read only [`rbac.renderedGroups`](settings.md#rbacrenderedgroups), or leave `rbac.syncRoles` on |
| `rbac.renderedGroups: the chart doesn't know the resources of` | Only with `rbac.syncRoles=false`, rendered without a cluster. The chart never grants a whole group. Take the group out of [`rbac.renderedGroups`](settings.md#rbacrenderedgroups) and name each of its resources in [`rbac.extraApiResources`](settings.md#rbacextraapiresources), from `kubectl api-resources --api-group=GROUP -o name` (see [From an unlisted rbac.renderedGroups group](permissions.md#from-an-unlisted-rbacrenderedgroups-group)) |
| `gatekeeper ... is retired. Its contract knows agents up to ...` | Upgrade the agent and the gatekeeper together in one `helm upgrade`, with `--reset-then-reuse-values` or your values file, not `--reuse-values` (see [Gatekeeper upgrades](upgrade.md#gatekeeper-upgrades)) |
| `the existing claim setdrift-agent-buffer (...) is no bigger than buffer.maxSize` | Set [`buffer.persistence.size`](settings.md#bufferpersistencesize) to more than `buffer.maxSize`, on a StorageClass that allows volume expansion |
| `rbac.extraApiGroups is gone ...` | Upgrade with the `rbac.extraApiResources` the message gives (see [From rbac.extraApiGroups](permissions.md#from-rbacextraapigroups)) |
| `rbac.extraApiResources can't name ...` | Name each resource with its group, and leave out what the message names (see [`rbac.extraApiResources`](settings.md#rbacextraapiresources)) |
| `install the agent in a dedicated namespace ...` | Use `--namespace setdrift --create-namespace` |
| `the ClusterRole setdrift-agent-crds is the role syncer's alone ...` | Run the two commands in the message, then run `helm` again |
| `image.digest must be sha256: and 64 hex digits` | Give the whole digest, `sha256:` included |
