# Kubernetes permissions

Every Kubernetes API request SetDrift makes, by API group, resource and verb, with the command that makes it, what it feeds and what happens without it. This applies to any cluster; on EKS, AKS and GKE the cloud's own access controls can grant the same permissions (see [AWS](aws.md), [Azure](azure.md) and [Google Cloud](gcp.md)). The in-cluster agent's permissions, which its Helm chart grants, are in [Agent permissions](../../agent/permissions.md).

SetDrift only reads, except `verify`'s server-side apply with `dryRun=All`, which the API server checks and then discards, so the cluster stays as it was. No command uses `watch`, `create` (other than the self-review requests below, which the API server doesn't store), `update` or `delete`.

## Every command that reads a cluster

`export`, the live side of `diff`, and `verify`.

| API group | Resource or path | Verb | For | Without it |
|---|---|---|---|---|
| (none) | `/version` | `get` | the Kubernetes version; the first request, which also checks the kubeconfig works | the command stops, as the cluster can't be reached |
| (none) | `/api`, `/apis` | `get` | discovery, which resource types the cluster serves, read once as aggregated discovery | the command stops |
| `authentication.k8s.io` | `selfsubjectreviews` | `create` | who the cluster says you are, named in every refusal (Kubernetes 1.28 and later) | the name comes from the refusal message instead |
| `authorization.k8s.io` | `selfsubjectaccessreviews` | `create` | telling which namespaces you can read, by asking whether you may list ConfigMaps, Pods or Deployments in each | an unanswered check counts as yes, and a refused list is reported |
| `authorization.k8s.io` | `selfsubjectrulesreviews` | `create` | saying what you may list in a namespace, when a type is refused there, and in which namespaces to read a type refused across the cluster | the refusal is reported without the hint, and the type is tried in every namespace |

Every signed-in user already has these. The built-in `system:discovery`, `system:public-info-viewer` and `system:basic-user` ClusterRoles allow them, so they need no grant.

## `export`, and the live side of `diff`

| API group | Resource | Verb | Scope | For | Without it |
|---|---|---|---|---|---|
| every group | every resource type the cluster serves that can be listed, except the runtime state below | `list` | each namespace read; cluster-wide for cluster-scoped types | the objects themselves, for the export's manifests, the snapshot and the diff | that type is skipped where refused, and named in the summary |
| every group | the same | `get` | the same | fetching single objects, a controller owner that wasn't in the lists (up to 200), and a Pod, ReplicaSet, Job, ControllerRevision or EndpointSlice that no collected object owns | the object is left out and named |
| (core) | `pods` | `list` | each namespace read | listed metadata-only first (names, owners, labels), so Pods a controller owns are never read in full | Pods are skipped and named |
| `apps` | `replicasets`, `controllerrevisions` | `list` | the same | the same, metadata-only first | skipped and named |
| `batch` | `jobs` | `list` | the same | the same, and a Job a CronJob owns is left out while one that ran once is marked | skipped and named |
| `discovery.k8s.io` | `endpointslices` | `list` | the same | the same, and those a Service owns are left out | skipped and named |
| (core) | `secrets` | `list` | each namespace read | Secrets with their key names only, every value dropped as soon as it is read; Helm's release records (type `helm.sh/release.v1`), decompressed in memory, keeping only the chart and release metadata, never their values or manifest | Secrets are skipped and named; objects still show as Helm-managed by their labels, but the releases' chart versions are not read |
| (core) | `namespaces` | `list` | cluster-wide | finding the namespaces you can read, first with a one-item list | the kubeconfig context's namespace is read, or `-n` is asked for |
| (core) | `namespaces` | `get` | each one given with `-n` | checking `-n` before anything is read or written | the command stops, naming the RoleBinding that would grant it |
| (core) | `nodes` | `list` | cluster-wide | identifying the platform (a few nodes), and the node summary and cluster profile (count, instance types, zones, pools, capacity, pod ranges, address ranges, cloud account) | the platform is identified from less evidence; the node summary and those profile values are left out |
| (core) | `configmaps` | `list` | `kube-system`, `kube-flannel` | the cluster profile, from kubeadm's, kube-proxy's, cilium's, flannel's and CoreDNS's settings (networks, proxy mode, cluster domain) | those profile values read "not found" |
| (core) | `services` | `list` | `default`, `kube-system` | the cluster profile, the service network's start (`kubernetes`) and the cluster DNS address (`kube-dns`) | those profile values read "not found" |
| `networking.k8s.io` | `servicecidrs` | `list` | cluster-wide, also with `-n` | the cluster profile's service network (Kubernetes 1.33 and later), the only place in an EKS Auto Mode cluster that names it | read from kubeadm or the EKS API instead, if there |
| `apps` | `deployments`, `daemonsets`, `statefulsets` | `list` | each namespace read | also the cluster profile's components and their settings (network plugin, ingress, DNS, autoscaling) | those components are not listed |

Types that hold runtime state rather than configuration are not listed at all, whatever the permissions. These are Events, Nodes as objects (read only for the summary above), CSINodes, VolumeAttachments, CSIStorageCapacities, ResourceSlices, Karpenter NodeClaims, CNINodes, Azure CNI NodeNetworkConfigs and NodeInfos, NodeDiagnostics, CertificateSigningRequests, Leases, PodMetrics and NodeMetrics, IPAddresses and ComponentStatuses. AKS ExtensionConfigs and ConfigSyncStatuses are left out too. AKS writes them from the cluster's extensions in Azure, and ExtensionConfigs hold the extensions' protected settings.

Reading only some namespaces, with `-n` or because that is all you can read, leaves out cluster-scoped types (ClusterRoles, CRDs, StorageClasses), except the Namespace objects of the namespaces read.

## `verify`

| API group | Resource | Verb | Scope | For | Without it |
|---|---|---|---|---|---|
| every group | every resource the export builds | `get` | its namespace, or cluster-wide | the live object, to compare; a missing one is reported as not in the cluster, without an apply | counted as not checked, and the run fails for it, naming the permission |
| every group | every resource the export builds | `patch` | the same | the server-side apply with `dryRun=All` and SetDrift's field manager, which gives what the object would become | the same |
| (core) | `namespaces` | `get` | `kube-system`, and each one given with `-n` | telling whether the cluster is the export's own (by `kube-system`'s uid); checking `-n` | the check is skipped; `-n` is reported |
| (core) | `nodes` | `list` | cluster-wide | choosing the platform set with `--set auto`; for a translation that recorded the source's ranges, this cluster's pod ranges | the generic set is verified; the pod range is reported as not read |
| (core) | `services` | `get` | `kubernetes` in `default` | for a translation that recorded the source's ranges, this cluster's Service range, from the API's own address | the Service range is reported as not read |
| `apps` | `daemonsets` | `list` | `kube-system` and `calico-system` | the network policy check, finding this cluster's engine, only when the export has NetworkPolicies its source enforced | the run fails, saying the engine couldn't be read, unless `--accept-unenforced-network-policies` |
| `apps` | `daemonsets` | `list` | `ovn-kubernetes` and `openshift-ovn-kubernetes` | the same, finding OVN-Kubernetes | the same, unless an engine is found in `kube-system` or `calico-system` |
| (core) | `configmaps` | `get` | `amazon-vpc-cni` in `kube-system` | the same, EKS's network policy setting | the same, unless a DaemonSet already shows an engine |
| (core) | `configmaps` | `get` | `cilium-config` in `kube-system`, only when this cluster runs Cilium | the policy kind check, whether Cilium has `ClusterNetworkPolicy` turned on | a warning that the setting can't be read, or a failure with `--strict-network-policy-versions` |
| (core) | `configmaps` | `get` | `antrea-config` in `kube-system`, only when this cluster runs Antrea | the policy kind check, whether Antrea's controller has the `AdminNetworkPolicy` or `ClusterNetworkPolicy` feature gate turned on | the same |
| (core) | `configmaps` | `get` | `ovnkube-config` in `openshift-ovn-kubernetes`, only when this cluster runs OpenShift's OVN-Kubernetes | the policy kind check, whether OVN-Kubernetes has `enable-admin-network-policy` turned on | the same |
| `authorization.k8s.io` | `selfsubjectaccessreviews` | `create` | cluster-wide, not stored | asking before the dry-runs whether you may patch the export's types, so a run with no `patch` at all stops at once with the role to add | each resource is tried and counted as not checked |

`verify` never needs `create`, since a resource missing from the cluster is found with `get` and reported, not applied.

## Commands that read no cluster

`diff` of two snapshots or directories, `export --from-dir`, `snapshot json`, `helm-postrender` and `completion` make no Kubernetes requests and need no permissions.

## Choosing a role

RBAC can't tell a dry run from a real write, and it can't grant read on everything but Secrets. So each option below trades what SetDrift sees against what its holder could do. They're listed from least to most access.

### For `export` and `diff`

The CLI lists every type the cluster serves, apart from the runtime types above. So the role decides what goes in the export. A type the role doesn't cover is skipped and named in the summary.

| Option | What it grants | What the export misses |
|---|---|---|
| The built-in `view` ClusterRole alone | Read on most namespaced objects. No Secrets, no RBAC objects, no cluster-scoped types except Namespaces, no Nodes, and custom resources only where an operator adds them to `view` with the `rbac.authorization.k8s.io/aggregate-to-view` label | Secrets, RBAC objects, StorageClasses, PersistentVolumes, CRDs, IngressClasses, PriorityClasses, webhook configurations and most custom resources. Without Nodes, the platform is identified from less evidence, so `translate` may fall back to the files alone |
| `view` plus `setdrift-export-cluster` below | The above, plus read on the built-in types SetDrift exports that `view` leaves out. That's the cluster-scoped ones, Nodes, RBAC objects, PodTemplates, and DRA device classes. Still no Secrets | Secrets, custom resources in groups you don't add, and built-in types newer than this page |
| [setdrift-export.yaml](#templates) | `get` and `list` on every type, cluster-wide. This includes every Secret's values, which the CLI drops in memory as it reads them | Nothing it can list |

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: setdrift-export-cluster
rules:
- apiGroups: [""]
  resources: ["nodes", "persistentvolumes", "podtemplates"]
  verbs: ["get", "list"]
- apiGroups: ["storage.k8s.io"]
  resources: ["storageclasses", "csidrivers", "volumeattributesclasses"]
  verbs: ["get", "list"]
- apiGroups: ["apiextensions.k8s.io"]
  resources: ["customresourcedefinitions"]
  verbs: ["get", "list"]
- apiGroups: ["networking.k8s.io"]
  resources: ["ingressclasses", "servicecidrs"]
  verbs: ["get", "list"]
- apiGroups: ["scheduling.k8s.io"]
  resources: ["priorityclasses"]
  verbs: ["get", "list"]
- apiGroups: ["node.k8s.io"]
  resources: ["runtimeclasses"]
  verbs: ["get", "list"]
- apiGroups: ["admissionregistration.k8s.io"]
  resources: ["mutatingwebhookconfigurations", "validatingwebhookconfigurations", "validatingadmissionpolicies", "validatingadmissionpolicybindings", "mutatingadmissionpolicies", "mutatingadmissionpolicybindings"]
  verbs: ["get", "list"]
- apiGroups: ["flowcontrol.apiserver.k8s.io"]
  resources: ["flowschemas", "prioritylevelconfigurations"]
  verbs: ["get", "list"]
- apiGroups: ["resource.k8s.io"]
  resources: ["deviceclasses", "resourceclaims", "resourceclaimtemplates"]
  verbs: ["get", "list"]
- apiGroups: ["certificates.k8s.io"]
  resources: ["clustertrustbundles"]
  verbs: ["get", "list"]
- apiGroups: ["apiregistration.k8s.io"]
  resources: ["apiservices"]
  verbs: ["get", "list"]
- apiGroups: ["rbac.authorization.k8s.io"]
  resources: ["roles", "rolebindings", "clusterroles", "clusterrolebindings"]
  verbs: ["get", "list"]
# add a rule like this for each custom resource group you want exported
# - apiGroups: ["cert-manager.io"]
#   resources: ["*"]
#   verbs: ["get", "list"]
```

Bind it with a ClusterRoleBinding beside one for `view`. Helm releases' chart versions are read from Helm's release Secrets, so without Secrets, objects still show as Helm-managed by their labels, but the versions aren't read.

### For `verify`

`verify` needs `patch` on each type the export holds, for the server-side apply with `dryRun=All`. The API server discards a dry run, but it checks `patch` as it would for a real apply. Only SetDrift's own code keeps the request a dry run. So whoever holds the role can change those objects for real, with `kubectl` or anything else.

| Option | What it grants | What `verify` can't check |
|---|---|---|
| A Role in one namespace, with `get`, `list` and `patch` only on the types that namespace's export holds, bound only while `verify` runs | Writes to those types in that namespace, for as long as the binding exists. If the types include Secrets, it can overwrite them | Cluster-scoped types, and other namespaces. Without `kube-system`, NetworkPolicy enforcement can't be read either (see [Templates](#templates)) |
| [setdrift-verify-namespace.yaml](#templates) | Writes to every type in that namespace, Secrets and Roles included | The same |
| [setdrift-verify.yaml](#templates) | Writes to every object in the cluster. That includes webhook configurations, `kube-system` workloads, every Secret and RBAC objects, which is close to `cluster-admin` | Nothing it can patch |

The least access is the first option, bound for the run and deleted after. The types an export holds are the folder names under `clusters/<cluster>/namespaces/<namespace>/`, like `deployment.apps` or `configmap`. A Role's rules name them by group and plural resource instead, so `deployment.apps` is `apiGroups: ["apps"]` with `resources: ["deployments"]`, and `configmap` is `apiGroups: [""]` with `resources: ["configmaps"]`. `kubectl api-resources` lists each kind's resource name. Use the cluster-wide role only where you'd give the same person `cluster-admin`, like a new cluster no one serves traffic from yet, and remove the binding when the run is done.

The built-in roles don't fit `verify`. `edit` lets its holder read Secrets and run Pods as any ServiceAccount in the namespace (Kubernetes' own [user-facing roles](https://kubernetes.io/docs/reference/access-authn-authz/rbac/#user-facing-roles) say so), and it can't patch cluster-scoped types or RBAC objects. `admin` patches Roles and RoleBindings in its namespace, but not ClusterRoles, ClusterRoleBindings or other cluster-scoped types.

Kubernetes also refuses a change to a Role or ClusterRole that grants more than you already hold, unless you have the `escalate` verb, and the same goes for bindings and `bind`. The check runs even on a dry run, but only when the object would change. So with a `verify` role of only `get`, `list` and `patch`, a Role or binding that already matches the export passes. One that would change is reported as differing in a way this role can't check, and counted as not checked. To check it, add `escalate` on `roles` and `clusterroles` and `bind` on them, or use credentials that hold what it grants.

## A role with exactly these

For `export` and `diff`, cluster-wide, Secrets included. The CLI drops each value in memory as it reads it, but the role itself lets its holder read every Secret's value.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: setdrift-export
rules:
- apiGroups: ["*"]
  resources: ["*"]
  verbs: ["get", "list"]
```

For `verify`, add `patch`. As [For `verify`](#for-verify) says, this lets its holder change any object in the cluster.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: setdrift-verify
rules:
- apiGroups: ["*"]
  resources: ["*"]
  verbs: ["get", "list", "patch"]
```

For one namespace, the same rules in a Role, with a RoleBinding in that namespace; cluster-scoped types are then not read.

## Templates

Ready to apply, each a role and a binding to the group of the same name (`setdrift-export` or `setdrift-verify`), in [deploy/permissions/kubernetes/](https://github.com/setdrift/setdrift-engine/blob/main/deploy/permissions/kubernetes).

| Template | Grants | For |
|---|---|---|
| [setdrift-export.yaml](https://github.com/setdrift/setdrift-engine/blob/main/deploy/permissions/kubernetes/setdrift-export.yaml) | `get`, `list` on everything, cluster-wide, every Secret's values included | `export`, `diff` |
| [setdrift-verify.yaml](https://github.com/setdrift/setdrift-engine/blob/main/deploy/permissions/kubernetes/setdrift-verify.yaml) | `get`, `list`, `patch` on everything, cluster-wide, so its holder can change any object for real | `verify` (and `export`, `diff`) |
| [setdrift-export-namespace.yaml](https://github.com/setdrift/setdrift-engine/blob/main/deploy/permissions/kubernetes/setdrift-export-namespace.yaml) | the same as `setdrift-export`, in one namespace | `export -n`, `diff -n` |
| [setdrift-verify-namespace.yaml](https://github.com/setdrift/setdrift-engine/blob/main/deploy/permissions/kubernetes/setdrift-verify-namespace.yaml) | the same as `setdrift-verify`, in one namespace, Secrets and Roles included | `verify -n`. It can't read `kube-system`, so for an export whose source enforced NetworkPolicies, `verify` can't confirm this cluster enforces them and fails, unless you pass `--accept-unenforced-network-policies` once you know it does |

```sh
kubectl apply -f https://raw.githubusercontent.com/setdrift/setdrift-engine/main/deploy/permissions/kubernetes/setdrift-export.yaml
kubectl apply -n shop -f https://raw.githubusercontent.com/setdrift/setdrift-engine/main/deploy/permissions/kubernetes/setdrift-export-namespace.yaml
```

Put the people or pipelines who run SetDrift in the group, or change the binding's subject to name them. On EKS, name the group in their access entry ([AWS](aws.md)); on GKE, use a Google Group or an email ([Google Cloud](gcp.md)); on AKS, an Entra ID group's object ID ([Azure](azure.md)).
