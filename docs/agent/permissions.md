# Permissions

The agent reads, and never writes. It has no permission on Secrets, and stops if it gets one. This page lists what the chart grants, what the agent checks it can't do, and how to keep its RBAC and images in your own hands.

| Part | What it does | Where |
|---|---|---|
| The ClusterRole | Grants `get`, `list` and `watch` on named groups and core resources, never Secrets | The chart, or [`deploy/agent/rbac.yaml`](../../deploy/agent/rbac.yaml) when you [apply it yourself](#apply-the-rbac-yourself) |
| The self-check | Stops the agent if it can do more than read | The agent, on start and before every snapshot |
| The unread groups check | Names every API group the agent can't read, with the command that grants it | Each snapshot's findings |
| The admission policy | Refuses any image you didn't approve in the namespace, and any binding that names the agent other than its own | [`deploy/agent/admission-policy.yaml`](../../deploy/agent/admission-policy.yaml), a sample you apply |

## What it reads

The agent reads everything except Secrets, `aks.clusterconfig.azure.com`, `clusterconfig.azure.com`, `tap.linkerd.io` and the aggregated APIs you haven't opted in to. It can't change anything or reach into pods or nodes. It also skips runtime state like Events and Leases. The table shows what the chart grants its ServiceAccount.

| Kind | API group | Resource | Verbs | Scope | For |
|---|---|---|---|---|---|
| ClusterRole | (core) | `configmaps`, `endpoints`, `limitranges`, `namespaces`, `nodes`, `persistentvolumeclaims`, `persistentvolumes`, `pods`, `podtemplates`, `replicationcontrollers`, `resourcequotas`, `serviceaccounts`, `services` | `get`, `list`, `watch` | The whole cluster | Capturing the cluster as `export` does, and watching for changes. Endpoints, EndpointSlices, HorizontalPodAutoscalers and ResourceQuotas are watched whole, and the agent keeps only a hash of what each holds |
| ClusterRole | The built-in groups (`apps`, `batch`, `networking.k8s.io`, `rbac.authorization.k8s.io`, `storage.k8s.io` and the rest), each CRD's group, and `rbac.extraApiGroups` | Every resource | `get`, `list`, `watch` | The whole cluster | The same |

The chart makes no Role, and none on Secrets. The enrollment token reaches the pod as a mounted volume, so the agent needs no access to its Secret. In the guarded install from the SetDrift app, the gatekeeper has no ServiceAccount token and no permission in the cluster.

### Why the groups are named

RBAC can only grant, never deny. A rule for every group (`*`) would also grant Secrets, and every subresource that reaches into a pod or node, like `pods/exec`, `pods/log` and `nodes/proxy`. So the ClusterRole names each group and core resource instead. It takes the CRD groups in the cluster when the chart is installed or upgraded, so a CRD installed after that isn't read until the next `helm upgrade`.

It never grants three groups, and the chart refuses them in `rbac.extraApiGroups` and `rbac.renderedGroups`.

| Group | Why |
|---|---|
| `aks.clusterconfig.azure.com` and `clusterconfig.azure.com` | Their ExtensionConfigs and FluxConfigs hold the protected settings and Git credentials Azure sends AKS and Arc clusters ([Microsoft's data exchange page](https://learn.microsoft.com/en-us/azure/azure-arc/kubernetes/conceptual-data-exchange)) |
| `tap.linkerd.io` | It streams live requests, not configuration |

> **To revisit:** sync with #524. It replaces the install-time lookup with a role syncer, a Job that runs the agent's image at install and upgrade, then hourly, a few minutes before the hourly snapshot. The syncer writes a second ClusterRole, `<release>-crds`, naming each CRD's resources, so a new CRD is read within the hour with no `helm upgrade`. A CRD is granted on its own only when its schema is fully structural and names no field like a credential, and any other becomes an opt-in finding. An admission policy the chart installs bounds what the syncer may write. `rbac.syncRoles` turns it on, `rbac.syncMinute` sets its minute, and `rbac.renderedGroups` and `rbac.renderedGroupsOnly` are deprecated with it.

## Groups it can't read

A named list can miss a group. It can be a CRD installed after the chart, a group the chart couldn't look up because it was rendered without a cluster, or an API that isn't a CRD. So the agent checks when it starts and before every snapshot. It reads the groups the cluster serves, and asks the API server which ones it can't list across the cluster. Each snapshot names them in one `UNREAD_GROUPS` finding, with the command that grants them, and the agent logs it as `not read`.

```text
the agent can't read 1 API group, so its objects aren't in this snapshot: shop.acme.example.com (Cart, Order). To read it, run helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 -n setdrift --reset-then-reuse-values. Each command sets the whole list from what the agent reads now, so run one, then take the next from the following snapshot's findings.
```

Some types the agent doesn't read on purpose, and they aren't counted. These are Secrets, the three groups it never reads, the groups that only compute metrics live (`metrics.k8s.io`, `custom.metrics.k8s.io` and `external.metrics.k8s.io`), runtime state like Events and Leases, and the kinds your settings leave out. A core type it can't read shows only as a `LIST_FAILED` finding, since `rbac.extraApiGroups` can't add one.

The command follows how the chart chose its custom resource groups.

| The chart | The command |
|---|---|
| Looked up the CRDs at install, the default | A plain `helm upgrade` grants every CRD's group. A group that isn't a CRD's goes in `rbac.extraApiGroups`, set with every group the agent's rules grant now outside the built-in ones and CRD groups, since a list set on the command line replaces the one there |
| Set `rbac.customResourceGroups=false` | Every group goes in `rbac.extraApiGroups`, CRD groups too, with the ones the rules grant now |
| Was rendered without a cluster, as under Argo CD | The `rbac.extraApiGroups` line to add to your values, beside the groups listed there now |
| Set `rbac.create=false`, with a ClusterRole you apply yourself | The groups to add to the second rule of that ClusterRole |

The command uses `--reset-then-reuse-values`, as every upgrade should. With the guarded install from the SetDrift app it passes `gatekeeper.serviceAccountKeys` too. When the agent can't tell its release, namespace or chart version, the command holds `RELEASE`, `NAMESPACE` or `CHART` to replace. A list too long for the command becomes the groups to add to your values file. `setdrift diff` prints the finding under "Not readable by the agent, so not compared".

## Aggregated APIs are opt-in

An aggregated API is a separate server the API server passes requests to, registered with an APIService, like a made-up `usage.acme.example.com` served by the Service `acme/usage-api`. The agent doesn't read one unless you opt in, even when a CRD has the same group, since the APIService takes over that group's version. Aggregated APIs can serve subresources that reach into workloads, like a VM's console, or that return Secret contents, like OpenShift's imagestreams/secrets in image.openshift.io. Granting the group grants those too, so opting in can break the agent's no-Secrets boundary, and it's your call.

Each aggregated group the agent can't read gets its own `UNREAD_AGGREGATED_GROUP` finding, marked optional, apart from `UNREAD_GROUPS`. It says what serves the group, and gives the command that opts in. When the agent can't read the cluster's APIServices to tell whether a group is aggregated, and the group isn't built in, it's held back the same way, so no fix command grants it by surprise. Declining is a choice, not a gap.

To opt in, run the command from the finding. It sets the whole list, so it carries every group `rbac.extraApiGroups` holds now.

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 \
  --namespace setdrift --reset-then-reuse-values \
  --set-json 'rbac.extraApiGroups=["usage.acme.example.com"]'
```

> **To revisit:** sync with #524, which opts in by resource instead of by group. `rbac.extraApiResources` takes `{group, resource}` pairs, like `{group: usage.acme.example.com, resource: usages}`, never a whole group or `*`, and `rbac.extraApiGroups` is gone. Each new aggregated resource is its own optional finding.

## What the agent must not do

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

A rule limited to some names counts the same as one without them. If the agent holds any of them, it logs the refusal, sends it in its health report with SetDrift, and exits with a termination message that names each binding and how to remove it. Kubernetes restarts it, it checks again, and the pod stays in `CrashLoopBackOff` until the binding is gone. There's no setting to turn this off. [Troubleshooting](troubleshooting.md#the-agent-refuses-to-run) shows the message.

## Apply the RBAC yourself

Download the file from the release's tag, read it, and apply it. It grants `get`, `list` and `watch` only, and none on Secrets. Then install the chart with `rbac.create=false`, so the chart makes no RBAC of its own. The [Guarded install with your own bucket](install.md#guarded-install-with-your-own-bucket) does this, and it works with any install.

```sh
curl -fsSLO https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.7.0/deploy/agent/rbac.yaml
kubectl apply -f rbac.yaml
```

The file is the chart's own ClusterRole for a release named `setdrift-agent` in `setdrift`, rendered without a cluster, so its custom resource groups are the common ones in [`rbac.renderedGroups`](settings.md#rbacrenderedgroups). Add your CRDs' groups to its second rule. A group it doesn't list shows in each snapshot's `UNREAD_GROUPS` finding, with the groups to add. Compare the file between releases before you apply a new one, since a change in it is a change in what the agent can read.

```sh
diff <(curl -fsSL https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.6.1/deploy/agent/rbac.yaml) \
  <(curl -fsSL https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.7.0/deploy/agent/rbac.yaml)
```

## Tokens and exec

The chart makes two ValidatingAdmissionPolicies of its own, each with a binding that denies and `failurePolicy: Fail`, so an API server that can't run them refuses the request. They're named after the release and apply only in its namespace.

| Policy | Refuses |
|---|---|
| `setdrift-agent-tokens` | A token for the agent's ServiceAccount from anyone but the kubelet, like `kubectl create token setdrift-agent`, and a legacy token Secret for it. A clone or snapshot of the claim that holds the agent's signing key. A pod or workload that runs as the agent's ServiceAccount, or mounts or reads that claim, the enrollment Secret or `s3.credentialsSecret`, unless it runs as the chart runs it (see below). A copy made with `kubectl debug --copy-to`, and a debug container from anyone outside a break-glass group, too |
| `setdrift-agent-exec` | `kubectl exec`, `attach`, `port-forward` and `debug` in the agent's pod, and the collector's and the gatekeeper's in the guarded install, from anyone outside a break-glass group. The first three arrive as `CONNECT`, a debug container as an `UPDATE` of `pods/ephemeralcontainers` |

Running as the chart runs it means it's the chart's Deployment, the agent's or the gatekeeper's, or a ReplicaSet or pod that Kubernetes' Deployment or ReplicaSet controller made from one. A pod or ReplicaSet you make yourself is refused, even with the agent's image. Every container, init container and debug container has these.

- A SetDrift image repository, with the image's own command. No lifecycle hook, and no probe but the chart's own, so nothing runs another command in it. No `hostAliases` or `dnsConfig`.
- Only the chart's environment and what the clouds' identity webhooks add, for IRSA, EKS Pod Identity and Azure Workload Identity. A variable that says where a token is read from or sent, like `AWS_CONTAINER_CREDENTIALS_FULL_URI` or `AZURE_AUTHORITY_HOST`, has the webhook's own value. So `AWS_ENDPOINT_URL_STS`, `HTTPS_PROXY`, `SSL_CERT_FILE` or `GCE_METADATA_HOST` can't send a token or a snapshot elsewhere. `envFrom` names only `s3.credentialsSecret`.
- Only arguments the chart renders, each as `--flag=value`. Where a credential goes or is read from, like `--ingest-url`, `--s3-endpoint`, `--gate-address` or `--enrollment-token-file`, is what the chart renders.
- Only `emptyDir`, ConfigMap, downward API, its own claim and Secrets, and projected tokens for its own audiences (`setdrift-gatekeeper`, `sts.amazonaws.com`, `pods.eks.amazonaws.com` and `api://AzureADTokenExchange`).

The kubelet gets each pod's token for itself, as `system:node:<node>`, so SetDrift's pods still start. A sidecar injector, like a service mesh's, can't add a container to the agent's pod, so keep it out of the release's namespace. The exec policy knows SetDrift's pods by the names their Deployments give them, like `setdrift-agent-5d66db6984-wh85j`, so another pod in a namespace you share isn't covered. A release name longer than 46 letters is matched by its start, since Kubernetes cuts those pods' names.

### Break-glass

A member of a group in [`accessPolicies.breakGlassGroups`](settings.md#accesspoliciesbreakglassgroups), `setdrift:break-glass` by default, can still exec into SetDrift's pods. Reach it through impersonation, which needs `impersonate` on your user and on the group. Where the API server's audit log is on, it records each use under your own name.

```sh
kubectl -n setdrift exec deploy/setdrift-agent --as=$(kubectl auth whoami -o jsonpath='{.status.userInfo.username}') \
  --as-group=setdrift:break-glass -- /usr/bin/setdrift-agent --help
```

### What they can't reach

| Path | Why |
|---|---|
| Impersonating the agent, with `impersonate` on its ServiceAccount or on the user `system:serviceaccount:setdrift:setdrift-agent` | The API server acts as the agent before admission sees the request. Grant `impersonate` only to cluster admins |
| `nodes/proxy`, the kubelet's API | It execs into any pod on the node without the API server. The agent's own check refuses it for the agent. Grant it to no one else who doesn't need it |
| The cloud's access to a node, like SSH, AWS Systems Manager, `az vmss run-command` or GKE's node SSH | It runs on the node, outside Kubernetes |
| A pod that mounts the node's disk, with `hostPath` | It reads any volume on the node. Refuse it with Pod Security admission's `baseline` level on the namespace |
| Changing the Secrets or ConfigMaps the pods read, like the gatekeeper's signing keys or `s3.credentialsSecret` | It needs `update` on them, which you grant. Keep it to cluster admins |
| Deleting or changing the policies | A cluster admin can. Keep `validatingadmissionpolicies` writes to cluster admins |
| Kubernetes older than 1.30 | ValidatingAdmissionPolicy is v1 from 1.30. On an older cluster the chart installs without them and its notes say so |

Turn them off with [`accessPolicies.enabled=false`](settings.md#accesspoliciesenabled).

## Admission policy

The sample holds two ValidatingAdmissionPolicies, each with a binding that denies. It needs Kubernetes 1.30 or later.

| Policy | Refuses |
|---|---|
| `setdrift-agent-images` | A Pod, Deployment, ReplicaSet, StatefulSet, DaemonSet, Job or CronJob in `setdrift` whose image isn't in its `approved` list, by digest. Debug containers added with `kubectl debug` too |
| `setdrift-agent-rbac` | A RoleBinding or ClusterRoleBinding that names the agent's ServiceAccount, or the group of every ServiceAccount in `setdrift`, other than the chart's binding `setdrift-agent` to the ClusterRole `setdrift-agent`. A change to that ClusterRole that adds a verb past `get`, `list` and `watch`, reaches Secrets, a core wildcard or a core subresource, or aggregates other roles |

Download it, replace the zero digest in `approved` with the image digest you install, and apply it.

```sh
curl -fsSLO https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.7.0/deploy/agent/admission-policy.yaml
sed -i.bak "s/sha256:0\{64\}/sha256:83fa5c109d0aaa0726c9496dc1434084513005e5ef028a12957fe1904b719ba4/" admission-policy.yaml
kubectl apply -f admission-policy.yaml
```

For the guarded install from the SetDrift app, apply [`deploy/gatekeeper/admission-policy.yaml`](../../deploy/gatekeeper/admission-policy.yaml) in place of the image policy. It has the same name, and approves both images, the collector's and the gatekeeper's, each by digest. The `setdrift-agent-rbac` policy still applies as it is. Install with `--set image.digest=<agent digest>`, so the collector runs the digest the policy approves.

A policy can't see what a role grants, so a binding to a wider group the agent is in, like `system:authenticated` or `system:serviceaccounts`, isn't refused. The agent's own check catches that one. Anyone who can delete the policies can turn them off, so keep that to your cluster admins.

> **To revisit:** sync with #524, which moves the admission policy into the chart with names from the release, adds a policy that bounds the role syncer, and has the agent raise a finding when the policy is missing or changed.

## Next

- [Install](install.md#guarded-install-with-your-own-bucket), whose check shows each refusal
- [Upgrade](upgrade.md), for approving a new digest before an upgrade
- [Troubleshooting](troubleshooting.md), for `UNREAD_GROUPS` and the refusal message
