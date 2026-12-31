# Rollback

A rollback is one command, the same for every install, and needs no cleanup after, but in [one case](#from-an-aggregated-group-to-v061). Helm puts back the chart, the values and the images of the revision before, the gatekeeper's included.

```sh
helm rollback setdrift-agent --namespace setdrift
```

To go back further, name the revision. `helm history` lists them.

```sh
helm history setdrift-agent --namespace setdrift
helm rollback setdrift-agent 3 --namespace setdrift
```

## What each install keeps

| Install | Keeps through a rollback | Watch for |
|---|---|---|
| Guarded install from the SetDrift app | The key, the certificate, the sequence and any snapshot not yet sent, on the claim. A rollback across `topology` keeps them too | The revision's ServiceAccount signing keys come back with it. If the cluster rotated its keys since, upgrade with the new keys as in [Upgrade](upgrade.md#guarded-install-from-the-setdrift-app) |
| Agent install from the SetDrift app | The key, the certificate, the sequence and any snapshot not yet sent, on the claim | None |
| Guarded install with your own bucket | The snapshots in the bucket | The admission policy must still approve the revision's image digest, or the rollback fails at the API server with the image named. Keep the old digest in `approved` until you're sure you won't roll back |
| Agent install with your own bucket | The snapshots in the bucket. The new pod makes a new key and starts its sequence at 1 | None |

A PriorityClass, a NetworkPolicy or a gatekeeper the newer revision added goes with the rollback, and one it removed comes back.

## The role syncer

`helm rollback`, or `helm upgrade` to an older chart, applies the older chart's ClusterRole `setdrift-agent`, then deletes the syncer's CronJob, ServiceAccount, NetworkPolicy, admission policy and the binding `setdrift-agent-crds`. The garbage collector then deletes `setdrift-agent-crds`, so nothing the syncer wrote is left to grant anything. Switching to `rbac.syncRoles=false` works the same way. Upgrading or rolling back again puts the syncer back, and its hook Job writes the role again as soon as the upgrade or rollback is done.

The admission policy lets `setdrift-agent` grant every resource of a group other than the core group in one shape only, an older chart's role, since this chart's own role names every resource, with `rbac.syncRoles=false` too. That older role's first rule is exactly the chart's core rule, and its second grants every resource of its groups, with no names. So that role passes the policy while it's still installed. That second rule may hold only the built-in groups v0.6.1 read, and groups with a dot that no APIService hands to a Service. The policy reads each APIService as a parameter to tell, so a wildcard never reaches an aggregated API's subresources, like KubeVirt's VM console. It's held to v0.6.1's never-read list, `aks.clusterconfig.azure.com` alone, so a rollback with a CRD in `clusterconfig.azure.com` or `tap.linkerd.io` still works. A wildcard anywhere else, in another rule, beside a named resource, with names or in either other role, is refused. So are the core group, Secrets, a named subresource and, outside that rule, the three groups the agent never reads.

## From an aggregated group to v0.6.1

A v0.6.1 release that read an aggregated API's group with `rbac.extraApiGroups` can't roll back in one step while the policy is installed, since its wildcard rule names that group. The policy refuses it and its message names the way past. `helm rollback` replays the old values, so roll back with `helm upgrade` to v0.6.1 instead, with that group taken out of `rbac.extraApiGroups`. That upgrade also removes the policy, so a second upgrade can put the group back. Keep your CRDs' groups in both, and take out only the aggregated one.

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 -n setdrift --reset-then-reuse-values \
  --set-json 'rbac.extraApiGroups=["shop.acme.example.com"]'
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 -n setdrift --reset-then-reuse-values \
  --set-json 'rbac.extraApiGroups=["shop.acme.example.com","usage.acme.example.com"]'
```

Here `shop.acme.example.com` is a CRD's group and `usage.acme.example.com` the aggregated one. The API server can take a few seconds to drop a removed policy, so the second upgrade, run right after the first, can be refused with the same message. Nothing is half done then. The release runs v0.6.1 without the aggregated group, so it's safe to run the second upgrade again.

## Check it worked

The revision you rolled back to is `deployed`, and the pods run its images.

```sh
helm history setdrift-agent --namespace setdrift | tail -2
kubectl -n setdrift get pods
kubectl -n setdrift logs deploy/setdrift-agent | grep started
```

```text
2         Tue Dec 29 18:44:05 2026  superseded  setdrift-agent-0.6.1  v0.6.1       Upgrade complete
3         Tue Dec 29 18:44:31 2026  deployed    setdrift-agent-0.6.1  v0.6.1       Rollback to 1
```

Under Argo CD, set `targetRevision` back to the version you want and sync, since Argo CD doesn't use Helm's revisions.

> **To revisit:** rollback was run on kind for the agent install with your own bucket (main's chart back to 0.6.1), the guarded install from the SetDrift app with a PriorityClass added, and a `topology` switch, all with chart 0.6.1. It wasn't run with a real SetDrift enrollment.
