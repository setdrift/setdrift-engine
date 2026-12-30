# Agent

The SetDrift agent runs in your cluster and keeps a signed snapshot of it at one destination, your own S3 bucket or SetDrift ingest, so you have a record of every change without running `setdrift export` yourself.

## What it does

- **Captures the cluster** with the same pipeline as [`export`](../cli/commands/export.md), when it starts, once the cluster has been quiet for 60 seconds after a change, every hour whether or not anything changed, and when someone presses **Trigger snapshot** in SetDrift. A change is a new or deleted object, or a change to its spec, labels, annotations or owners. Status updates don't count, and a capture after a change is sent only when one of the manifests export writes changed, or a one-off Job ran. A change only to the platform's own objects, like AKS reinstalling its add-ons, sends nothing. Each cluster takes its hourly snapshot at its own minute, so a fleet doesn't snapshot all at once, and it skips that snapshot when one was sent at start or after a change, or taken by the hourly timer, in the 2 minutes before. A snapshot from **Trigger snapshot** doesn't count.
- **Signs each snapshot** with a key it makes in the cluster, and sends it to the one destination you set.
- **Keeps snapshots in a buffer** while the destination can't take them, up to 200 MiB or 24 hours. Past either, the oldest are dropped first and the gap is reported.

It never sends data out of the cluster except to the destination you set. It talks to the Kubernetes API and that destination, with S3 to AWS for its credentials, and with [cloud reads](#cloud-reads) on to your cloud's APIs, nothing else. It never reads Secrets, and has no permission on them. In what it does read, it removes each value in a recognized credential format (a private key, an AWS access key, a GitHub token) or under a secret-like name like `DB_PASSWORD`, but a random credential under a neutral key name in a ConfigMap isn't recognized and is sent as it is, and stored at your destination with the snapshot (see [Handle secrets](../cli/secrets.md)). It writes nothing in the cluster, and opens no port unless you turn metrics on. It checks its own permissions on start and before every snapshot, and stops if it can read Secrets or reach them another way (see [Permissions](#permissions)). To keep what it runs and reads in your own hands, see [Guardrails](guardrails.md).

## Install

The agent is a Helm chart, `oci://ghcr.io/setdrift/charts/setdrift-agent`, running the image `ghcr.io/setdrift/agent` (linux/amd64 and linux/arm64). Run one agent per cluster, in a namespace of its own. The chart has no default destination, so set `destination.type` to `s3` or `ingest`, or the install fails. It installs the Standard install, one pod, unless you choose the [Guarded install](#guarded-install), which splits the agent in two.

For an S3 bucket on EKS with IRSA, put the agent's IAM role on its ServiceAccount.

```sh
helm install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift --create-namespace \
  --set clusterName=prod \
  --set destination.type=s3 \
  --set s3.bucket=acme-snapshots \
  --set s3.prefix=clusters/prod \
  --set s3.region=us-east-1 \
  --set 'serviceAccount.annotations.eks\.amazonaws\.com/role-arn=arn:aws:iam::111122223333:role/setdrift-agent'
```

For SetDrift ingest, SetDrift gives you a token and URL when you join the beta. Save the token to a file, create the Secret the chart reads it from, label it as the agent's so SetDrift doesn't report it as a change outside your tools, delete the file, and install with the URL.

```sh
kubectl create namespace setdrift
kubectl -n setdrift create secret generic setdrift-agent-enrollment --from-file=token=enrollment-token
kubectl -n setdrift label secret setdrift-agent-enrollment app.kubernetes.io/managed-by=setdrift-agent app.kubernetes.io/name=setdrift-agent
rm enrollment-token
helm install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift \
  --set clusterName=prod \
  --set destination.type=ingest \
  --set ingest.url="$SETDRIFT_INGEST_URL"
```

The agent trades the token for a certificate, then takes its first snapshot. The token works once, so once the agent is enrolled you can delete its Secret, and the agent keeps running. A token that is wrong, used or expired is logged, and the agent tries again every minute, so replace the Secret with a new token and it enrolls. An agent whose certificate expired before it could renew it, because it couldn't reach ingest for that long, proves to ingest that it holds its enrolled key and gets a new certificate without a token. If ingest refuses that, or stopped renewing the certificate, a new token in the Secret enrolls the agent again. Either way it keeps its key and sequence, as long as they're on a volume that outlasts the pod. With ingest, the chart puts them on a PersistentVolumeClaim by default, so a new pod (an upgrade, a drained node) keeps them and needs no new token. The claim uses the cluster's default StorageClass. On a cluster without one, name a class in `buffer.persistence.storageClass`, or the pod waits for its volume. An agent that ran on an `emptyDir` moves to the claim on its next upgrade, and needs a new token that once. On upgrade, a claim keeps its size unless you set `buffer.persistence.size`. Argo CD, Flux and `helm template` render without the cluster, so they can't see the claim. With them, set `buffer.persistence.size` to your claim's size, `256Mi` if you never set one, or they try to resize it.

The claim holds the agent's signing key, so a backup of the volume (Velero, CSI snapshots) has a copy of the key, and a `Retain` reclaim policy keeps the disk after you uninstall. Leave the claim out of your backups, or treat them as you would the key. A state file the agent can't read, like a corrupt one, stops the agent each time it starts, and its log names the state file. To recover, put a new token in the Secret, delete the claim (`setdrift-agent-buffer` for the install above) and the agent's pod, the gatekeeper's in the Guarded install. Wait for the claim to go with `kubectl -n setdrift wait --for=delete pvc/setdrift-agent-buffer`, since Kubernetes keeps it until its pod is gone, then run `helm upgrade` with your values to make a new claim. The agent makes a new key, enrolls again, and loses any snapshot it hadn't sent.

### Guarded install

The Guarded install runs the agent as two pods, so the pod that reads your cluster can't reach the internet. A collector reads the cluster and can reach only the API server and the gatekeeper. The gatekeeper reads nothing in the cluster, checks every snapshot against its contract, and is the only pod that reaches ingest. A snapshot that breaks the contract locks the gatekeeper down, and it forwards none until you acknowledge it. It's an opt-in for SetDrift ingest, and the Standard install stays the default.

| | Standard install | Guarded install |
|---|---|---|
| `topology` | `single`, the default | `split` |
| Pods | The agent | The collector and the gatekeeper |
| Destination | `s3` or `ingest` | `ingest` only |
| Reaches outside the cluster | The agent | The gatekeeper only |
| Cluster permissions | The agent's read-only ClusterRole | The collector's, the same ClusterRole. The gatekeeper has no ServiceAccount token and no permission in the cluster |
| Needs | A destination | A CNI that enforces NetworkPolicy, and the cluster's ServiceAccount signing keys |

The collector's NetworkPolicy is what keeps it off the internet, so the collector checks that the policy is enforced before it reads anything, and stops if it isn't. It's been run on AKS with Cilium, GKE with Dataplane V2, and EKS Auto Mode with its network policy controller turned on. EKS Auto Mode enforces NetworkPolicy only after you turn the controller on.

```sh
kubectl apply -f - <<'YAML'
apiVersion: v1
kind: ConfigMap
metadata:
  name: amazon-vpc-cni
  namespace: kube-system
data:
  enable-network-policy-controller: "true"
YAML
```

The gatekeeper takes snapshots only from the collector, which it knows by a token the cluster signs. It checks the token against the cluster's public ServiceAccount signing keys, which Helm can't read, so save them to a file and pass it to the chart. Create the token Secret as for the Standard install, then install with `topology=split`.

```sh
kubectl get --raw /openid/v1/jwks > service-account-keys.json
helm install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift \
  --set clusterName=prod \
  --set destination.type=ingest \
  --set ingest.url="$SETDRIFT_INGEST_URL" \
  --set topology=split \
  --set-file gatekeeper.serviceAccountKeys=service-account-keys.json
```

The gatekeeper enrolls with the token and holds the signing key, the certificate and the snapshot sequence. Its log has an `enrolled` line, then a `forwarded` line for each snapshot, and the collector's log has a `sent` line for each one it hands over. The collector numbers its snapshots as `collector_sequence`, which starts at 1 in each new pod. The gatekeeper seals each snapshot again in its own sequence, the one ingest sees, and with `buffer.persistence.enabled` that sequence carries on across new pods. When ingest asks for a snapshot, the gatekeeper keeps the request for 10 minutes, and the collector, which asks the gatekeeper every 15 seconds, takes it. The collector learns only that a snapshot was asked for.

```sh
kubectl -n setdrift logs deploy/setdrift-agent-gatekeeper
```

Pass the keys again on every upgrade. When the cluster rotates its signing keys, the gatekeeper refuses the collector's new token and snapshots stop until it has the new keys.

```sh
kubectl get --raw /openid/v1/jwks > service-account-keys.json
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift --reuse-values \
  --set-file gatekeeper.serviceAccountKeys=service-account-keys.json
```

To move to a new chart version, upgrade with `--reset-then-reuse-values` or your values file, never `--reuse-values`. `--reuse-values` keeps every value of the chart version you're on, its defaults too, so it keeps the old gatekeeper beside the new collector. The old contract would lock down on the new snapshots, so the chart refuses that upgrade. An `extra-field` lockdown left by an older gatekeeper clears by itself once the new gatekeeper starts, so there's nothing to acknowledge.

When a snapshot breaks the contract, the gatekeeper stops forwarding and its pod goes not ready. A Warning event on the pod names the rule, the object and the lockdown's ID. The gatekeeper keeps the lockdown on its volume, so a restart doesn't clear it. The exception is an `extra-field` lockdown an older gatekeeper left. `extra-field` means any field the gatekeeper's contract refuses, and after an upgrade it's most often one the new collector added. A newer gatekeeper clears that lockdown, checks the next snapshot against its own contract and says so once in the health it reports. Look at the object first. When you're sure the snapshot is safe to drop, acknowledge the lockdown by its ID, and the gatekeeper forwards again and refuses that one snapshot for good.

```sh
kubectl -n setdrift describe pod -l app.kubernetes.io/name=setdrift-gatekeeper
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift --reuse-values \
  --set gatekeeper.acknowledge=4f9c2e1a
```

To go back to the Standard install, upgrade with `--set topology=single`. With the claim, the key, the sequence and any snapshot not yet sent carry over between the two installs, in either direction, with no new token.

Under Argo CD, put the keys file's contents in `gatekeeper.serviceAccountKeys` as a string, and set `networkPolicy.apiServer.cidrs`, since the chart can't look up the API server's address when it's rendered without a cluster. `kubectl get endpointslice kubernetes -n default` shows the addresses.

### Keep it scheduled

Pods run at priority 0 unless they name a PriorityClass. On a full node the scheduler evicts lower-priority pods to make room, so a system pod, like a resized metrics-server, can evict the agent, and the agent waits until a node has room. Snapshots stop while it waits. Turn on the chart's PriorityClass so the agent, and the gatekeeper with the Guarded install, outrank your workloads.

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift --reuse-values \
  --set priorityClass.create=true
```

The cloud's system pods still come first. With the default `PreemptLowerPriority`, an agent pod that doesn't fit evicts a pod of yours at a lower priority. Set `priorityClass.preemptionPolicy=Never` if you'd rather it waited.

### Install with Argo CD

Argo CD renders the chart with `helm template`, which has no cluster to look CRDs up in, and so does a client dry run. Rendered that way, the chart can't find your CRDs' groups. It fails with a message saying so, rather than give the agent a ClusterRole that can't read your custom resources. Name the groups in `rbac.extraApiGroups`. This lists every CRD group in the cluster.

```sh
kubectl get crd -o jsonpath='{range .items[*]}{.spec.group}{"\n"}{end}' | sort -u
```

Add each group to the Application's Helm values. The agent also reads the common groups in `rbac.renderedGroups`, like `argoproj.io` and `cert-manager.io`.

```yaml
helm:
  valuesObject:
    clusterName: shop-prod
    destination:
      type: s3
    s3:
      bucket: acme-snapshots
    rbac:
      extraApiGroups:
        - shop.acme.example.com
        - cilium.io
```

If every CRD in the cluster is in `rbac.renderedGroups`, set `rbac.renderedGroupsOnly=true` instead. To read no custom resources, set `rbac.customResourceGroups=false`. The list doesn't grow on its own, so when you install a CRD with a new group, add the group. Until then, each snapshot names the groups the agent can't read in an `UNREAD_GROUPS` finding, with the line to add (see [Groups it can't read](#groups-it-cant-read)).

## Destinations

`destination.type` sets where snapshots go. Each snapshot is written once, with its signature.

| Destination | `destination.type` | What you set | How the agent signs in |
|---|---|---|---|
| Your S3 bucket, or an S3-compatible store | `s3` | `s3.bucket`, `s3.region`, and for a store other than AWS `s3.endpoint` | The pod's identity (IRSA, EKS Pod Identity), or a Secret you name in `s3.credentialsSecret` |
| SetDrift ingest, for the SetDrift beta, by invitation | `ingest` | `ingest.url`, and the token Secret | Mutual TLS 1.3 with a certificate ingest issues at enrollment, good for 7 days and renewed when half its life is left |

With S3, each snapshot is two objects under `s3.prefix`, `<id>.pb.zst` and `<id>.pb.zst.sig`, and the agent needs only `s3:PutObject` on them. A refused upload stays in the buffer and is tried again, so fixing the bucket's policy lets the buffer drain.

With ingest, the agent also reports its health every minute, its version, what its buffer holds, when it last took and sent a snapshot, its last error and how many snapshots it dropped. Ingest's answer can ask for one more snapshot, the only thing it can ask for, and the agent takes it at once, signed and chained like any other. It takes at most one a minute this way, whatever ingest asks. It replaces its signing key every 90 days, and ingest certifies the new one. When ingest can't take a snapshot, the agent tries again after a wait that doubles from 5 seconds to 2 minutes, each wait cut by a random amount up to half so that many agents don't retry at once. When ingest answers 429 or 503 with `Retry-After`, the agent waits at least that long before its next snapshot or certificate request, and at most an hour.

## What a snapshot holds

The same as an export's snapshot (see [Snapshots](../cli/snapshots.md)), every resource normalized and redacted, who manages each one, every finding, and the inventory with no Secrets, with the cloud settings of `export --cloud` when [cloud reads](#cloud-reads) are on. The inventory lists the Secrets the objects name, and the keys they name, so a restore knows what to supply (see [Handle secrets](../cli/secrets.md) for what else is redacted). Like every snapshot, it records when it was taken and what took it, here `setdrift-agent` and its version. The agent's snapshots use schema `setdrift.snapshot.v1alpha2`, which adds what ties each one to its cluster and to the one before it.

| Field | What it holds |
|---|---|
| Cluster fingerprint | The UID of the cluster's `kube-system` namespace, which stays the same for the cluster's life |
| Sequence | The snapshot's number, from 1 |
| Previous snapshot | The SHA-256 of the snapshot before it, so a missing or changed one shows |
| Object hashes | A SHA-256 of each object's manifest |
| Cluster and org | The IDs ingest enrolled the agent as, with ingest only |

Each snapshot is protobuf, compressed with zstd (`.pb.zst`). The agent signs the SHA-256 of the uncompressed protobuf with Ed25519. In a bucket, the `.sig` beside it holds the hash, the public key and the signature, and ingest gets the signature with the snapshot. The key is made by the agent and never leaves the cluster. It's kept in a file on the agent's volume, with the certificate and the sequence, readable only by the agent. With ingest the volume is a PersistentVolumeClaim by default and outlasts the pod. With `s3` or `dir`, or with `buffer.persistence.enabled=false`, it's an `emptyDir`, which outlasts a restart of the container but not a new pod.

[`setdrift diff`](../cli/commands/diff.md) and [`setdrift snapshot json`](../cli/commands/snapshot-json.md) read a `.pb.zst`. They check each object's hash, and when the `.sig` is beside it, the signature, and name the key that signed it. A snapshot that changed after it was signed is an error. The check proves which key signed it, not whose key that is, so compare the key with the one your agent's earlier snapshots name.

## Permissions

The agent reads everything except Secrets, `aks.clusterconfig.azure.com`, `clusterconfig.azure.com`, `tap.linkerd.io` and the aggregated APIs you haven't opted in to, and it can't change anything or reach into pods or nodes. It also skips runtime state like Events and Leases, and a CRD installed after the chart isn't read until the next `helm upgrade`. An aggregated API you opt in to can reach into workloads or return Secret contents, so opting in is your call. The table shows what the chart grants its ServiceAccount, from its RBAC templates.

| Kind | API group | Resource | Verbs | Scope | For |
|---|---|---|---|---|---|
| ClusterRole | (core) | `configmaps`, `endpoints`, `limitranges`, `namespaces`, `nodes`, `persistentvolumeclaims`, `persistentvolumes`, `pods`, `podtemplates`, `replicationcontrollers`, `resourcequotas`, `serviceaccounts`, `services` | `get`, `list`, `watch` | the whole cluster | Capturing the cluster as `export` does, and watching for changes, metadata only. Endpoints, EndpointSlices, HorizontalPodAutoscalers and ResourceQuotas are watched whole, and the agent keeps only a hash of what each holds |
| ClusterRole | the built-in groups (`apps`, `batch`, `networking.k8s.io`, `rbac.authorization.k8s.io`, `storage.k8s.io` and the rest), each CRD's group, and `rbac.extraApiGroups` | every resource | `get`, `list`, `watch` | the whole cluster | The same |

### Why the groups are named

RBAC can only grant, never deny. A rule for every group (`*`) would also grant Secrets, and every subresource that reaches into a pod or node, like `pods/exec`, `pods/log` and `nodes/proxy`. So the ClusterRole names each group and core resource instead. It takes the CRD groups in the cluster when the chart is installed or upgraded. It never grants `aks.clusterconfig.azure.com` or `clusterconfig.azure.com`, whose ExtensionConfigs and FluxConfigs hold the protected settings and Git credentials Azure sends AKS and Arc clusters ([Microsoft's data exchange page](https://learn.microsoft.com/en-us/azure/azure-arc/kubernetes/conceptual-data-exchange)). It never grants `tap.linkerd.io` either, which streams live requests, not configuration. The chart refuses all three in `rbac.extraApiGroups` and `rbac.renderedGroups`. It grants none on Secrets, and the chart makes no Role. The agent can't create, change or delete anything. The enrollment token reaches the pod as a mounted volume, so the agent needs no access to its Secret. To apply this RBAC from a file yourself, see [Guardrails](guardrails.md#apply-the-rbac-yourself).

### Groups it can't read

A named list can miss a group. It can be a CRD installed after the chart, a group the chart couldn't look up because it was rendered without a cluster, or an API that isn't a CRD. So the agent checks when it starts and before every snapshot. It reads the groups the cluster serves, and asks the API server which ones it can't list across the cluster. Each snapshot names them in one `UNREAD_GROUPS` finding, with the command that grants them, and the agent logs it as `not read`.

Some types the agent doesn't read on purpose, and they aren't counted. These are Secrets, the three groups it never reads, the groups that only compute metrics live (`metrics.k8s.io`, `custom.metrics.k8s.io` and `external.metrics.k8s.io`), the types it skips as runtime state, like Events and Leases, and the kinds your capture settings leave out. A core type it can't read shows only as a `LIST_FAILED` finding, since `rbac.extraApiGroups` can't add one.

```text
the agent can't read 1 API group, so its objects aren't in this snapshot: shop.acme.example.com (Cart, Order). To read it, run helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 -n setdrift --reset-then-reuse-values. Each command sets the whole list from what the agent reads now, so run one, then take the next from the following snapshot's findings.
```

The command follows how the chart chose its custom resource groups.

| The chart | The command |
|---|---|
| Looked up the CRDs at install, the default | A plain `helm upgrade` grants every CRD's group. A group that isn't a CRD's goes in `rbac.extraApiGroups`, set with every group the agent's rules grant now outside the built-in ones and CRD groups, since a list set on the command line replaces the one there |
| Set `rbac.customResourceGroups=false` | Every group goes in `rbac.extraApiGroups`, CRD groups too, with the ones the rules grant now |
| Was rendered without a cluster, as under Argo CD | The `rbac.extraApiGroups` line to add to your values, beside the groups listed there now |
| Set `rbac.create=false`, with a ClusterRole you apply yourself | The groups to add to the second rule of that ClusterRole |

The command uses `--reset-then-reuse-values`, as every upgrade should. With the Guarded install it passes `gatekeeper.serviceAccountKeys` too. When the agent can't tell its release, namespace or chart version, the command holds `RELEASE`, `NAMESPACE` or `CHART` to replace. A list too long for the command becomes the groups to add to your values file. Each command sets the whole list from what the agent reads now, so run one, then take the next from the following snapshot's findings. `setdrift diff` prints the finding under "Not readable by the agent, so not compared". The types it names still show one by one as `LIST_FAILED` findings.

### Aggregated APIs are opt-in

An aggregated API is a separate server the API server passes requests to, registered with an APIService, like a made-up `usage.acme.example.com` served by the Service `acme/usage-api`. The agent doesn't read one unless you opt in, even when a CRD has the same group, since the APIService takes over that group's version. Aggregated APIs can serve subresources that reach into workloads, like a VM's console, or that return Secret contents, like OpenShift's imagestreams/secrets in image.openshift.io, and granting the group grants those too, so opting in can break the agent's no-Secrets boundary.

Each aggregated group the agent can't read gets its own `UNREAD_AGGREGATED_GROUP` finding, marked optional, apart from `UNREAD_GROUPS`. It says what serves the group, and gives the command or the `rbac.extraApiGroups` line that opts in. The command also grants the groups `UNREAD_GROUPS` names. When the agent can't read the cluster's APIServices to tell whether a group is aggregated, and the group isn't built in, it's held back the same way, a CRD's group too, so no fix command grants it by surprise. Declining is a choice, not a gap.

```text
optional: usage.acme.example.com (Usage) is an aggregated API, served by the Service acme/usage-api rather than the API server itself, so the agent doesn't read it unless you opt in. Aggregated APIs can serve subresources that reach into workloads, like a VM's console, or that return Secret contents, like OpenShift's imagestreams/secrets in image.openshift.io, and granting the group grants those too, so opting in can break the agent's no-Secrets boundary. To opt in, run helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 -n setdrift --reset-then-reuse-values --set-json 'rbac.extraApiGroups=["usage.acme.example.com"]'. The command also grants any groups the UNREAD_GROUPS finding names. Each command sets the whole list from what the agent reads now, so run one, then take the next from the following snapshot's findings.
```

### What the agent must not do

The agent checks its own permissions when it starts and before every snapshot. It asks the API server, with a SelfSubjectAccessReview for each permission below in every namespace, and a SelfSubjectRulesReview in its own namespace and in each one whose RoleBindings name its ServiceAccount, its groups or every authenticated user.

| It must not | Why |
|---|---|
| `get`, `list` or `watch` `secrets`, even one Secret by name | Reads Secret values |
| `create` `pods`, or `create`, `update` or `patch` Deployments, ReplicaSets, StatefulSets, DaemonSets, Jobs, CronJobs or ReplicationControllers | A new or changed pod can mount any Secret in its namespace |
| `update` or `patch` `pods` or `pods/ephemeralcontainers` | A changed image or an added container runs with the pod's Secrets |
| `create` or `get` `pods/exec`, `pods/attach` or `pods/portforward` | Reaches into a running pod that holds one |
| `create` or `get` `pods/proxy` or `services/proxy` | Reaches a pod's ports through the API server |
| `create` `serviceaccounts/token`, `impersonate` users, groups or ServiceAccounts | Becomes someone who can read Secrets |
| `bind` or `escalate` roles or ClusterRoles | Grants itself more |
| `get` or `create` `nodes/proxy` | Reaches the kubelet, and every pod on the node |

A rule limited to some names counts the same as one without them. The agent asks about each name, so the refusal still names the binding that grants it.

If it holds any of them, it logs the refusal, sends it in its health report with ingest, and exits with a termination message that names each binding and how to remove it. Kubernetes restarts it, it checks again, and the pod stays in `CrashLoopBackOff` until the binding is gone. There's no setting to turn this off. A check that can't run on start stops the agent the same way, and one that can't run later skips that snapshot.

```sh
kubectl -n setdrift get pod -l app.kubernetes.io/name=setdrift-agent \
  -o jsonpath='{.items[0].status.containerStatuses[0].lastState.terminated.message}'
```

With [cloud reads](#cloud-reads) on, it checks its cloud access the same way before every read (see [What it refuses](#what-it-refuses)).

```text
refusing to run: ServiceAccount setdrift/setdrift-agent can do more than read, and the agent never reads Secrets or reaches them another way. Remove ServiceAccount setdrift/setdrift-agent from ClusterRoleBinding "acme-admin" of ClusterRole "cluster-admin" (kubectl delete clusterrolebinding acme-admin, if nothing else needs it). It grants in every namespace: get list watch secrets; create pods; ...
```

## Cloud reads

With cloud reads on, the agent reads the cloud settings around your cluster into each snapshot, the same ones `setdrift export --cloud` reads. That's the roles behind each workload identity, the add-ons, access entries and Pod Identity associations, and the disks behind each PersistentVolume. They're off by default, so an upgrade never widens what the agent reaches. Cloud reads come to the Standard install first. With the Guarded install the chart refuses them until the next release, since the collector never reaches the internet.

### What it reads in your cloud

It makes 17 read-only actions on EKS, 5 on AKS and 4 on GKE, the ones on the [AWS](../cli/permissions/aws.md), [Azure](../cli/permissions/azure.md) and [Google Cloud](../cli/permissions/gcp.md) permissions pages. It never reads a secret value, a parameter, an object in a bucket or a key, and no call it makes can return one. An add-on's configuration values are dropped as they're read. Any cloud value longer than 8 KiB, or in a credential's format, is dropped too, and the snapshot names where it was.

It reads live on the first snapshot, on **Trigger snapshot**, and on the timed snapshot once the last live read is an hour old. A snapshot after a change reuses the last read and the time it was made, with no call. The whole read gets `cloud.timeout`, 60 seconds by default. What isn't read by then is reported, and the snapshot goes out on time without it. A slow or unreachable cloud never delays or blocks a snapshot.

### How it signs in

Through your cluster's own workload identity, EKS Pod Identity or IRSA, Entra Workload ID, or GKE Workload Identity Federation. Nobody types or stores a key. The cloud role trusts one ServiceAccount, `setdrift-agent` in `setdrift`, on one cluster. The agent never signs in as the node, which is often broad. On AWS it turns off the instance metadata service and its NetworkPolicy blocks it, on Azure it uses the workload identity credential alone, and on GKE it checks the metadata server answers for the workload pool, not the node. It refuses static AWS keys in its environment.

Before it reads, it checks the cloud cluster is this one, by the issuer of its own ServiceAccount token and by the account, node resource group or project the nodes name. A wrong name or region reads nothing more.

| Cloud | What you make | What you set |
|---|---|---|
| EKS with Pod Identity | An IAM role trusting `pods.eks.amazonaws.com`, with the [policy](../cli/permissions/aws.md#aws-api-calls), and a Pod Identity association for `setdrift/setdrift-agent`. The cluster needs the `eks-pod-identity-agent` add-on | `cloud.provider=aws`, `cloud.cluster` |
| EKS with IRSA, for Fargate | The same role, trusting the cluster's OIDC provider for `system:serviceaccount:setdrift:setdrift-agent` | Also `cloud.aws.roleArn` |
| AKS | A managed identity with a federated credential for the cluster's issuer and `system:serviceaccount:setdrift:setdrift-agent`, given the SetDrift Cloud Read role from the [Azure template](../cli/permissions/azure.md#templates). The cluster needs workload identity on | `cloud.provider=azure`, `cloud.cluster`, `cloud.resourceGroup`, `cloud.azure.clientId` |
| GKE | The [cloud read role](../cli/permissions/gcp.md#templates), granted on the project to the principal `principal://iam.googleapis.com/projects/PROJECT_NUMBER/locations/global/workloadIdentityPools/PROJECT.svc.id.goog/subject/ns/setdrift/sa/setdrift-agent`. The node pools need `GKE_METADATA` | `cloud.provider=gcp`, `cloud.cluster`, `cloud.location` |

On EKS with Pod Identity, once the association is made, turn them on with an upgrade.

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.1 \
  --namespace setdrift --reset-then-reuse-values \
  --set cloud.enabled=true \
  --set cloud.provider=aws \
  --set cloud.cluster=prod
```

With S3 over IRSA, the pod has one identity, so the read policy goes on the role that uploads snapshots. Its `s3:PutObject` on your bucket and `s3.prefix` is the one write the agent allows itself. The chart refuses `s3.credentialsSecret` with cloud reads on AWS.

The chart checks each value in its cloud's own format before anything is installed, the cluster name, region or zone, resource group, subscription and project IDs, role ARN, client ID, timeout and CIDRs, and names what to fix. The agent's NetworkPolicy adds only the credential endpoint, Pod Identity's `169.254.170.23` and `fd00:ec2::23` on port 80, or GKE's metadata server on `169.254.169.252` port 988 and `169.254.169.254` port 80. Your cloud's APIs are public addresses on port 443, which the destination rule already allows. With `networkPolicy.destination.cidrs` set, name your cloud's API addresses in `cloud.egress.cidrs`, or the agent can reach any public address on 443 for them.

### What it refuses

Before every live read, the agent checks its own cloud access, as it does its Kubernetes permissions. If it can write, delete, read a secret or data, grant itself more, or holds a broad role, it reads nothing more and names each grant and how to remove it. There's no setting to turn this off.

| Cloud | It must not have |
|---|---|
| AWS | The managed policies AdministratorAccess, PowerUserAccess, ReadOnlyAccess, ViewOnlyAccess or SecurityAudit. Any action that isn't a Describe, List, Get or BatchGet, except `s3:PutObject` on its own bucket and prefix. Actions that return a value or data, like `secretsmanager:GetSecretValue`, `ssm:GetParameter*`, `s3:GetObject*`, `kms:Decrypt`, `lambda:GetFunction*` and `eks:DescribeAddonConfiguration`. A wildcard action, or `NotAction` |
| Azure | The roles Owner, Contributor, Reader, User Access Administrator or Role Based Access Control Administrator. Any data action. Any action that isn't a read, like a write, a delete or `listKeys`. A wildcard action |
| Google Cloud | The basic roles `roles/owner`, `roles/editor` or `roles/viewer`. Any permission that isn't a get, list or getIamPolicy. Gets that return data, like `storage.objects.get` and `secretmanager.versions.get`. A wildcard permission |

A broad read role is refused even though it only reads, since it reads far more than SetDrift needs, and on some services values. A read SetDrift doesn't use but that returns only metadata isn't refused. The snapshot gets a `CLOUD_EXTRA_ACCESS` warning that names it, so you can remove it.

### What it reports

Each snapshot records how the read went, which identity it read as, and the outcome of each permission, read, denied, throttled, not found, not made in time or failed. Anything short of a full read is an `UNREAD_CLOUD` finding with the reason and the fix.

| Outcome | What it means |
|---|---|
| Read | Everything was read |
| Partly read | Some calls were denied, throttled or not made in time, and are named |
| No identity | The pod got no workload identity, or only the node's, which is refused |
| Wrong cluster | The cloud cluster named isn't this one |
| Refused | The identity can do more than read, each grant named with its fix |
| Unreachable | The cloud's APIs didn't answer, by the timeout or a network error |
| Off | Cloud reads are off on an EKS, AKS or GKE cluster, an optional note |

### What's left

A grant SetDrift can't see, like a bucket policy that names the role, or an assignment in another subscription, is listed as not checked. Anyone who can run a pod as the agent's ServiceAccount gets its cloud access, so install SetDrift in a namespace only your platform team controls. If the agent were taken over, it could send the metadata its role reads to a public address. It couldn't change anything in your cluster or cloud.

## Settings

Set with `--set` or a values file. A duration is like `60s`, `15m` or `24h`.

| Value | Default | What it does |
|---|---|---|
| `clusterName` | none | The name recorded in each snapshot for this cluster |
| `destination.type` | none, required | Where snapshots go, `s3` (your bucket) or `ingest` (the SetDrift beta, by invitation); `dir` writes in the pod, for tests |
| `topology` | `single` | `single` is the Standard install, one pod. `split` is the [Guarded install](#guarded-install), a collector and a gatekeeper, with `ingest` only |
| `gatekeeper.serviceAccountKeys` | none, required with `split` | The cluster's public ServiceAccount signing keys, the JSON `kubectl get --raw /openid/v1/jwks` prints. Pass them on every upgrade with `--set-file` |
| `gatekeeper.acknowledge` | none | The ID of a lockdown you acknowledge, from the Warning event on the gatekeeper's pod. The gatekeeper forwards again and refuses that one snapshot for good |
| `gatekeeper.image.repository` | `ghcr.io/setdrift/gatekeeper` | The image the gatekeeper runs, released apart from the agent |
| `gatekeeper.image.tag` | the gatekeeper release the chart was tested with, like `v0.1.1` | The gatekeeper's image tag, for people. The digest is what runs |
| `gatekeeper.image.digest` | that release's digest | The gatekeeper's image digest. Set, the pod runs it and the tag is ignored. The digest you pin is the contract the gatekeeper checks |
| `gatekeeper.clusterIP` | none | A fixed address for the gatekeeper's Service, from the cluster's Service range, for clusters whose pods run without service links. The collector never uses DNS |
| `gatekeeper.resources` | requests `20m` CPU and `64Mi`, limit `512Mi` | CPU and memory for the gatekeeper |
| `capture.settle` | `60s` | How long the cluster must be quiet after a change before a snapshot |
| `capture.interval` | `1h` | Time between full snapshots, taken whether or not anything changed, each at the same point in the interval for a cluster |
| `ingest.url` | none | The base URL of SetDrift ingest, from your beta invitation, required with `ingest` |
| `ingest.caBundle` | none | A PEM CA bundle to trust for ingest's certificate, for a self-signed ingest; none uses the system roots |
| `enrollment.tokenSecret` | `setdrift-agent-enrollment` | The Secret holding the one-time enrollment token, created before install |
| `enrollment.tokenKey` | `token` | The key in that Secret holding the token |
| `keyRotation` | `2160h` | The age at which the agent replaces its signing key, with ingest; `0` never rotates |
| `s3.bucket` | none | The bucket to write snapshots and their `.sig` files to, required with `s3` |
| `s3.prefix` | none | The key prefix in the bucket, like `clusters/prod` |
| `s3.region` | none | The bucket's region, required unless the pod's environment sets one |
| `s3.endpoint` | none | The endpoint of an S3-compatible store, like MinIO; none for AWS |
| `s3.pathStyle` | `false` | Path-style bucket addressing, which most S3-compatible stores need |
| `s3.credentialsSecret` | none | A Secret with `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, for a store without workload identity; none uses the pod's identity |
| `dir.path` | `/var/lib/setdrift-agent/snapshots` | The directory in the pod to write snapshots to with `dir` |
| `buffer.maxSize` | `200Mi` | The most the buffer holds; past it the oldest snapshots are dropped |
| `buffer.maxAge` | `24h` | The oldest a buffered snapshot gets before it's dropped |
| `buffer.persistence.enabled` | empty | Keeps the buffer, and the agent's key, certificate and sequence, on a PersistentVolumeClaim so they survive the pod. Empty is on with ingest and off with `s3` or `dir`. `false` uses an `emptyDir` |
| `buffer.persistence.size` | empty | The claim's size, more than `buffer.maxSize`. Empty is `buffer.maxSize`, a quarter more and 64Mi (314Mi for the default), or the size of a claim the release already has. Without persistence the `emptyDir` is sized from `buffer.maxSize` |
| `buffer.persistence.storageClass` | none | The claim's StorageClass; none uses the cluster's default |
| `health.interval` | `1m` | Time between health reports to ingest and certificate renewal checks |
| `metrics.enabled` | `false` | Serves Prometheus metrics on `/metrics` |
| `metrics.port` | `9090` | The port for `/metrics` |
| `rbac.create` | `true` | Makes the agent's ClusterRole and ClusterRoleBinding; `false` when you apply them yourself (see [Guardrails](guardrails.md)) |
| `rbac.customResourceGroups` | `true` | Reads the custom resources of every CRD in the cluster at install or upgrade |
| `rbac.extraApiGroups` | none | More API groups to read, like an aggregated API's; never `""` or `*` |
| `rbac.renderedGroups` | common groups like `argoproj.io`, `cert-manager.io`, `monitoring.coreos.com`, `eks.amazonaws.com`, `elbv2.k8s.aws` and `approuting.kubernetes.azure.com` | The custom resource groups read when the chart is rendered without a cluster, as under Argo CD, along with `rbac.extraApiGroups` |
| `rbac.renderedGroupsOnly` | `false` | Rendered without a cluster and with no `rbac.extraApiGroups`, reads only `rbac.renderedGroups` instead of failing (see [Install with Argo CD](#install-with-argo-cd)) |
| `image.repository` | `ghcr.io/setdrift/agent` | The image the agent runs |
| `image.tag` | the chart's `appVersion`, like `v0.5.0` | The image tag |
| `image.digest` | none | An image digest, `sha256:` and 64 hex digits; set, the pod runs the image by digest and the tag is ignored |
| `configMaps` | `values` | `keys` drops every ConfigMap value as it's read, keeping the key names |
| `exclude.namespaces` | none | Namespaces the agent never reads, left out of every list and watch |
| `exclude.kinds` | none | Kinds the agent never reads, `Kind` for the core group or `Kind.group`, like `Certificate.cert-manager.io` |
| `networkPolicy.enabled` | `true` | Lets the agent's pod reach only DNS, the API server and its destination, and lets traffic in only to metrics; needs a CNI that enforces NetworkPolicy |
| `networkPolicy.apiServer.cidrs` | none, the API server's endpoints read at install | The API server's addresses the agent may reach, as CIDRs. On EKS, name the cluster's subnet CIDRs. The API server's endpoints there are network interfaces in those subnets, and an upgrade replaces them with new addresses, so a policy that names today's endpoints can lose the API server after one. `aws eks describe-cluster` lists the subnets. Without a cluster to read, as under Argo CD, none allows the API server's ports to any address |
| `networkPolicy.dns.cidrs` | none, the cluster's DNS address read at install | DNS addresses the agent may reach on port 53, as CIDRs, beside the `kube-dns` pods. It's for DNS that no pod serves, like EKS Auto Mode's CoreDNS, which runs on each node. Without a cluster to read, none allows port 53 to private addresses only |
| `networkPolicy.destination.cidrs` | none, any public address | The addresses snapshots go to, as CIDRs. A NetworkPolicy can't name a host, so none allows any public address, and never private, link-local or the cloud metadata address |
| `networkPolicy.extraEgress` | none | More egress rules, as NetworkPolicy egress entries, like EKS Pod Identity's agent at `169.254.170.23/32` on port 80 or an in-cluster MinIO. With the Guarded install they go to the gatekeeper's policy, and the collector still reaches only the API server and the gatekeeper |
| `cloud.enabled` | `false` | Reads the cloud around the cluster into each snapshot, read-only, through the agent's workload identity (see [Cloud reads](#cloud-reads)). Standard install only, for now |
| `cloud.provider` | none | The cluster's cloud, `aws`, `azure` or `gcp`, required with cloud reads |
| `cloud.cluster` | none | The cluster's name in its cloud, required with cloud reads |
| `cloud.location` | none | The cluster's region, or on GKE region or zone, required on GKE. None on EKS takes the region in the pod's token |
| `cloud.project` | none, from the nodes | The GKE cluster's project ID, or the AKS cluster's subscription ID |
| `cloud.resourceGroup` | none | The AKS cluster's resource group, not its `MC_` node resource group, required on AKS |
| `cloud.timeout` | `60s` | The most one cloud read takes. What isn't read by then is reported, and the snapshot goes out on time |
| `cloud.aws.roleArn` | none, EKS Pod Identity | The IAM role for IRSA, put on the agent's ServiceAccount |
| `cloud.azure.clientId` | none | The client ID of the managed identity the agent signs in as through Entra Workload ID, required on AKS. It goes on the ServiceAccount, and the pod gets the `azure.workload.identity/use` label |
| `cloud.egress.cidrs` | none, any public address | Your cloud's API addresses on port 443, as CIDRs |
| `image.pullPolicy` | `IfNotPresent` | When the node pulls the image |
| `serviceAccount.annotations` | none | Annotations for the agent's ServiceAccount, like an IRSA role for S3 |
| `resources` | requests `50m` CPU and `128Mi`, limit `512Mi` | CPU and memory for the agent |
| `priorityClass.create` | `false` | Makes a PriorityClass named after the release, and the agent's pods run with it. Turn it on (see [Keep it scheduled](#keep-it-scheduled)) |
| `priorityClass.value` | `1000000` | The class's value, from 1 to 1000000000, above your workloads' and below the cloud's system pods. Kubernetes won't change it once the class is made |
| `priorityClass.preemptionPolicy` | `PreemptLowerPriority` | `PreemptLowerPriority` lets a SetDrift pod that doesn't fit evict a lower-priority pod. `Never` only puts it first in line to schedule |
| `priorityClassName` | none | A PriorityClass of your own for the agent's pods, in place of the chart's |
| `nodeSelector`, `tolerations`, `affinity`, `podAnnotations` | none | Where the pod runs, and its annotations |

## Check it's working

The agent logs a JSON line for each step, `started`, then `enrolled` with ingest, and a `snapshot` and a `sent` line for each snapshot.

```sh
kubectl -n setdrift logs deploy/setdrift-agent
```

Change a Deployment, and a new `snapshot` line follows within about two minutes. A line at level `ERROR` names what failed, and the agent carries on and tries again.

With S3, compare two snapshots from the bucket. `diff` checks each one's signature first.

```sh
aws s3 ls s3://acme-snapshots/clusters/prod/
aws s3 cp s3://acme-snapshots/clusters/prod/ snapshots/ --recursive
setdrift diff snapshots/<older-id>.pb.zst snapshots/<newer-id>.pb.zst
```

With `metrics.enabled`, `/metrics` shows the buffer's size, the snapshots dropped, and when the last snapshot was taken and sent, as `setdrift_agent_*` gauges.

## Uninstall

```sh
helm uninstall setdrift-agent --namespace setdrift
kubectl -n setdrift delete secret setdrift-agent-enrollment --ignore-not-found
```

`helm uninstall` removes the agent, its RBAC and its volume, with its key and any snapshot not yet sent. A new install makes a new key and needs a new enrollment token for ingest. Snapshots already at the destination stay there. An agent from v0.5.0 or earlier kept its key in the Secret `setdrift-agent-key`, which this version doesn't read, so delete it with `kubectl -n setdrift delete secret setdrift-agent-key`. Delete the namespace too if it holds nothing else.
