# Upgrade

An upgrade is one `helm upgrade` with the new chart version. Use `--reset-then-reuse-values` or your values file, never `--reuse-values`, which keeps the old chart's defaults, the old gatekeeper's digest among them. Each block moves to chart 0.7.0, so put the version you're moving to in its place.

| Install | What else the upgrade needs | Section |
|---|---|---|
| Guarded install from the SetDrift app | The cluster's ServiceAccount signing keys, every time | [Guarded install from the SetDrift app](#guarded-install-from-the-setdrift-app) |
| Agent install from the SetDrift app | None | [Agent install from the SetDrift app](#agent-install-from-the-setdrift-app) |
| Guarded install with your own bucket | The new digests, approved in the admission policy first, and the new `rbac.yaml` | [Guarded install with your own bucket](#guarded-install-with-your-own-bucket) |
| Agent install with your own bucket | None | [Agent install with your own bucket](#agent-install-with-your-own-bucket) |

With SetDrift, the agent's key, certificate and sequence are on a PersistentVolumeClaim, so the new pod keeps them and needs no new enrollment token. A snapshot not yet sent waits in the buffer on the same claim. On upgrade, the claim keeps its size unless you set [`buffer.persistence.size`](settings.md#bufferpersistencesize). With S3, the new pod makes a new key and starts its sequence at 1 again, and the bucket keeps every snapshot sent.

## Guarded install from the SetDrift app

Pass the cluster's ServiceAccount signing keys on every upgrade. When the cluster rotates them, the gatekeeper refuses the collector's new token, and snapshots stop until it has the new keys.

```sh
kubectl get --raw /openid/v1/jwks > service-account-keys.json
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 \
  --namespace setdrift --reset-then-reuse-values \
  --set-file gatekeeper.serviceAccountKeys=service-account-keys.json
```

### Gatekeeper upgrades

The gatekeeper is released apart from the agent, on its own tags like `gatekeeper-v0.2.1`, and far less often. Each chart release names the gatekeeper it was tested with, by digest, in [`gatekeeper.image.digest`](settings.md#gatekeeperimagedigest). The command above moves the gatekeeper too, whenever the new chart names a new one, since `--reset-then-reuse-values` takes the new chart's default. A chart that names the same gatekeeper leaves it running as it is.

A gatekeeper's contract knows the snapshots of the agent versions up to a point. A newer collector can add a field the old contract doesn't know, and the old gatekeeper would lock down on it. So the chart refuses a pair that can't work, before anything changes in the cluster.

| You run | The chart |
|---|---|
| The chart's own collector and its own default gatekeeper | Installs them. A release ships only a pair that fits |
| `helm upgrade --reuse-values` from an older chart | Refuses, when the old gatekeeper it kept is retired, with `gatekeeper ... is retired. Its contract knows agents up to ...` |
| A gatekeeper you pinned in `gatekeeper.image.digest` or `gatekeeper.image.tag` that is retired, beside the chart's own collector | Refuses the same way. Set the new chart's gatekeeper digest, or leave the value out |
| A collector you pinned in `image.tag` newer than the gatekeeper's contract knows | Refuses the same way. Upgrade the agent and the gatekeeper together in one `helm upgrade` |
| A collector you pinned in `image.tag` older than the gatekeeper needs | Refuses, with `gatekeeper ... needs agent ... or newer` |
| A collector you pinned in `image.digest` | Installs. The pair is yours to match |

A new gatekeeper can need a new collector too. Gatekeeper v0.2.1 refuses a copy of a Secret in an annotation, like the one Rancher and k3s keep in `objectset.rio.cattle.io/applied`, and agents before v0.7.0 leave some of those in. So the chart refuses gatekeeper v0.2.1 beside an agent you pin to v0.6.2 or older with `image.tag`. Upgrade the agent with it.

Agent v0.7.1 adds snapshot fields that gatekeeper v0.2.1 doesn't know, so gatekeeper v0.2.1 or older would lock down on its first snapshot. The chart refuses that pair and names gatekeeper v0.2.2 as its default. Upgrade the agent and the gatekeeper together in one `helm upgrade`, as the command above does.

An `extra-field` lockdown an older gatekeeper left clears by itself once the new gatekeeper starts, so you don't need to acknowledge it. Any other lockdown holds through an upgrade (see [Lockdowns](troubleshooting.md#gatekeeper-lockdowns)).

### Check it worked

```sh
kubectl -n setdrift get pods
kubectl -n setdrift logs deploy/setdrift-agent-gatekeeper | grep -E 'started|forwarded'
```

The gatekeeper's `started` line names its version and its contract, and a `forwarded` line follows for the next snapshot.

## Agent install from the SetDrift app

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 \
  --namespace setdrift --reset-then-reuse-values
```

### Check it worked

The agent's `started` line names its new version, and it doesn't log `enrolled` again, since it kept its certificate.

```sh
kubectl -n setdrift logs deploy/setdrift-agent | grep -E 'started|sent'
```

## Guarded install with your own bucket

Approve the new image in the admission policy before you upgrade, then upgrade by digest, then remove the old digest once you won't [roll back](rollback.md). A release you didn't approve fails at `helm upgrade`, with the image named. Upgrading a chart by digest needs Helm 3.17 or later, or Helm 4.

1. Find the new release's digests and verify them, as in [Verify the images](install.md#verify-the-images).
2. Compare the new `rbac.yaml` with the one you run, since a change in it is a change in what the agent can read, then apply it.
3. Add the new agent digest to `approved` in `admission-policy.yaml`, beside the old one, and apply it.
4. Upgrade.

```sh
AGENT_DIGEST=sha256:83fa5c109d0aaa0726c9496dc1434084513005e5ef028a12957fe1904b719ba4
CHART_DIGEST=sha256:947c3ca68612090f68d9e2091c1f25ee9518789640a8d86d3366673a9a5bcc03
curl -fsSL https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.7.0/deploy/agent/rbac.yaml -o rbac-new.yaml
diff rbac.yaml rbac-new.yaml
mv rbac-new.yaml rbac.yaml
kubectl apply -f rbac.yaml
kubectl apply -f admission-policy.yaml
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent@$CHART_DIGEST \
  --namespace setdrift --reset-then-reuse-values \
  --set image.digest=$AGENT_DIGEST
```

`kubectl apply -f admission-policy.yaml` runs after you've added the digest by hand. The `approved` list is a CEL list of strings, one `'ghcr.io/setdrift/agent@sha256:...'` per line.

### Check it worked

```sh
kubectl -n setdrift logs deploy/setdrift-agent | grep -E 'permissions checked|started'
kubectl -n setdrift get deploy setdrift-agent -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'
```

The image is the new digest, and the agent checked its permissions.

## Agent install with your own bucket

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 \
  --namespace setdrift --reset-then-reuse-values
```

### Check it worked

```sh
kubectl -n setdrift logs deploy/setdrift-agent | grep -E 'started|sent'
```

## Change a setting

A setting changes the same way, with `--set` on the same command. The agent picks it up when its pod restarts, which the upgrade does.

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 \
  --namespace setdrift --reset-then-reuse-values \
  --set capture.interval=15m
```

With the guarded install from the SetDrift app, add `--set-file gatekeeper.serviceAccountKeys=service-account-keys.json` as above. [Settings](settings.md) lists every value.

A change to `image.repository`, `gatekeeper.image.repository`, `ingest.url`, `s3.bucket`, `s3.endpoint`, `enrollment.tokenKey` or `gatekeeper.clusterIP` can fail the first time with `setdrift-agent-tokens ... denied request`. Helm changes the Deployment before the [tokens policy](permissions.md#tokens-and-exec), so the policy doesn't know the new value yet. Run the same upgrade again. Change these in an upgrade of their own, not in the same one as a move to the guarded install, since Helm stops at a refused new Deployment before it changes the policy.

## Move between installs

| From | To | How |
|---|---|---|
| Agent install from the SetDrift app | Guarded install from the SetDrift app | Upgrade with `--set topology=split` and the signing keys, as in the [guarded block](#guarded-install-from-the-setdrift-app) |
| Guarded install from the SetDrift app | Agent install from the SetDrift app | Upgrade with `--set topology=single` |
| Agent install with your own bucket | Guarded install with your own bucket | Apply `rbac.yaml` and the admission policy, then upgrade by digest with `--set rbac.create=false` |

Between the two installs from the SetDrift app, the key, the sequence and any snapshot not yet sent carry over on the claim, in either direction, with no new token.

## Under Argo CD

Change `targetRevision` to the new chart version and sync. With the guarded install from the SetDrift app, update `gatekeeper.serviceAccountKeys` when the cluster rotates its keys. Argo CD renders the chart without reading the cluster, so the [tokens policy](permissions.md#tokens-and-exec) holds only the values being synced, not the ones running. A sync that changes `image.repository`, `ingest.url`, `s3.bucket`, `s3.endpoint`, `enrollment.tokenKey` or `gatekeeper.clusterIP`, or goes back across such a change, is refused at the Deployment until the policy is applied, and the next sync passes. Turn on sync retry. Flux reads the cluster as Helm does. Argo CD can't see the claim either, so keep [`buffer.persistence.size`](settings.md#bufferpersistencesize) at your claim's size, `256Mi` for a claim chart 0.6.1 or earlier made with no size set, or Argo CD tries to resize it.

> **To revisit:** the version moves in these blocks (0.6.1 to 0.7.0) and the retired-gatekeeper refusal weren't run against the released charts. The upgrade path was run on kind from chart 0.6.1 to main's chart, and the guarded upgrade and the topology switch on chart 0.6.1. The `256Mi` claim size is what chart 0.6.1 made with `buffer.persistence.enabled=true`, and chart 0.7.0 makes 314Mi.
