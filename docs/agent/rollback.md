# Rollback

A rollback is one command, the same for every install, and needs no cleanup after. Helm puts back the chart, the values and the images of the revision before, the gatekeeper's included.

> **To revisit:** this page describes v0.7.0, and its commands pin chart 0.6.1 and its digests until v0.7.0 is released. The release moves every pin, found with the grep in docs/contributing/releasing.md (Move the agent docs' pins).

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

> **To revisit:** sync with #524. A rollback to a chart without the role syncer leaves its ClusterRole `<release>-crds` unbound, so it grants no access, and the syncer's own binding garbage-collects it. Confirm the "no cleanup" promise against #524 once it merges.

> **To revisit:** rollback was run on kind for the agent install with your own bucket (main's chart back to 0.6.1), the guarded install from the SetDrift app with a PriorityClass added, and a `topology` switch, all with chart 0.6.1. It wasn't run with a real SetDrift enrollment.
