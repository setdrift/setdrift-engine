# Uninstall

`helm uninstall` removes the agent, its RBAC, its NetworkPolicies, its PriorityClass and its claim, with the key and any snapshot not yet sent. What you made yourself stays, the namespace and the Secrets among them. Snapshots already at the destination stay there too.

| Install | Run | Left behind |
|---|---|---|
| Guarded install from the SetDrift app | `helm uninstall`, then delete the namespace | The cluster in SetDrift, with its snapshots and history |
| Agent install from the SetDrift app | The same | The same |
| Guarded install with your own bucket | `helm uninstall`, then delete the RBAC and the admission policy you applied, then the namespace | The snapshots in your bucket, and the IAM role |
| Agent install with your own bucket | `helm uninstall`, then delete the namespace | The snapshots in your bucket, and the IAM role |

## Guarded install and agent install from the SetDrift app

```sh
helm uninstall setdrift-agent --namespace setdrift
kubectl delete namespace setdrift
```

Deleting the namespace deletes the enrollment token's Secret with it. An agent from v0.5.0 or earlier kept its key in the Secret `setdrift-agent-key`, which goes with the namespace too.

Then, in SetDrift, revoke or delete the cluster at **Clusters**. Revoking refuses the agent's next connection and keeps the snapshots already stored. Deleting removes the cluster, its snapshots and its history, and can't be undone. A new install makes a new key and needs a new enrollment token.

## Guarded install with your own bucket

Delete the files you applied, from the same release's tag.

```sh
helm uninstall setdrift-agent --namespace setdrift
kubectl delete -f admission-policy.yaml -f rbac.yaml
kubectl delete namespace setdrift
```

## Agent install with your own bucket

```sh
helm uninstall setdrift-agent --namespace setdrift
kubectl delete namespace setdrift
```

The bucket keeps every snapshot and its `.sig`. Delete them with `aws s3 rm s3://acme-snapshots/clusters/prod/ --recursive` if you no longer want them, and the IAM role if no other workload uses it.

## Check it worked

None of the agent's objects are left in the cluster.

```sh
kubectl get namespace setdrift
kubectl get clusterrole,clusterrolebinding,priorityclass | grep setdrift-agent
kubectl get validatingadmissionpolicy | grep setdrift-agent
```

```text
Error from server (NotFound): namespaces "setdrift" not found
```

The `grep` lines print none. With a StorageClass whose reclaim policy is `Retain`, the disk behind the claim stays after the claim goes, and it holds the agent's signing key. Check for it and delete it.

```sh
kubectl get pv | grep setdrift-agent-buffer
```

Under Argo CD, delete the Application with cascading deletion, then the namespace and, for the guarded install with your own bucket, the RBAC and policy Application.

> **To revisit:** sync with #524. The role syncer's ClusterRole `<release>-crds` is owned by the `<release>-crds` binding, so `helm uninstall` removes it with its pre-delete hook Job, and after an Argo CD prune the garbage collector deletes it with the binding. Add a check line for it.
