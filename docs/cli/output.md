# Output

What `setdrift export` writes. For a walkthrough of one export and what to take from each part, see [Understanding your export](understanding-your-export.md).

```
.gitignore                  keeps snapshots/ out of Git
snapshots/<time>-<cluster>-<suffix>.pb, .json   what each export read (not in Git)
verify/<time>-<cluster>-report.md, .json   each setdrift verify run
clusters/<cluster>/
  README.md                 what the export found, and how to apply it
  RESTORE.md                the restore playbook
  cluster_profile/README.md, profile.json   the cluster as infrastructure
  kustomization.yaml        everything that can be applied, in order
  crds/<name>.yaml
  cluster-scoped/<kind>[.<group>]/<name>.yaml
  namespaces/<ns>/<kind>[.<group>]/<name>.yaml
  redacted/namespaces/<ns>/<kind>[.<group>]/<name>.yaml.redacted
  external-secrets/namespaces/<ns>/externalsecret.external-secrets.io/<name>.yaml
  cloud-resources/namespaces/<ns>/<kind>.<group>/<name>.yaml   objects that manage real cloud resources (not applied)
  translations/<code>/      written by setdrift translate, e.g. translations/te2g for EKS to GKE (kept when exporting again)
  restore/volumes/<ns>/<claim>.yaml
  restore/storageclasses/<name>.yaml
  platform/<cloud>/<distribution>/   e.g. platform/aws/eks, platform/local/kind
  .setdrift-export          where and when the export was taken, what enforced NetworkPolicies there, and the ARNs of the node roles it left out of aws-auth
```

## What export leaves out

An export holds the resources you and your tools created. It leaves out the rest, and the summary and the export's README count what went.

| Left out | Why | Where it's listed |
|---|---|---|
| What the platform makes in every cluster, like EKS's, AKS's, GKE's or kind's own objects | The new platform makes its own | [Platform identification](#platform-identification) |
| Nodes, and runtime state like Events, Leases, CSINodes, VolumeAttachments and metrics | It's state, not configuration. Runtime types are never listed, and Nodes are read only for the platform and the node summary | [Kubernetes permissions](permissions/kubernetes.md) |
| Any object whose controller owner was collected, like the Pods, ReplicaSets, ControllerRevisions, Jobs and EndpointSlices of the objects exported | The owner's controller makes them again | [How it works](how-it-works.md) |
| Objects the cluster makes itself, like `kube-root-ca.crt`, default RBAC and dynamically provisioned volumes | The new cluster makes its own | [How it works](how-it-works.md) |
| Terminated Pods, finished Jobs, the hooks that run (Pods, Jobs and Workflows with a Helm or Argo CD hook annotation), and objects being deleted | Applying them would run them again or bring back what's going away. RESTORE.md lists finished Jobs. A hook's other objects, like its ConfigMaps and RBAC, are kept, with a `HOOK_RESOURCE` note, since the hook makes them again on each sync | [How it works](how-it-works.md) |
| Server defaults, status and controller state on each object | The API server and controllers set them again | [How it works](how-it-works.md) |
| What some webhooks add to a bare Pod | The webhook adds it again | [What export leaves out of Pods](how-it-works.md#what-export-leaves-out-of-pods) |
| Secret values, and values that look like credentials | They're replaced in memory as they're read. Secrets are written with placeholders under `redacted/` | [Handle secrets](secrets.md) |
| The data in volumes | Export reads the API, not the disks. RESTORE.md has the commands to copy each volume, or points to Velero or the app's own tools | [Storage](#storage) |
| Cloud settings outside Kubernetes, like node pools and IAM | Kubernetes doesn't hold them. With `--cloud`, RESTORE.md lists them, to set up by hand | [How it works](how-it-works.md) |
| Types your credentials can't list | Skipped, and named in the summary | [Kubernetes permissions](permissions/kubernetes.md) |

## Platform identification

The cluster's directory applies to any Kubernetes cluster. SetDrift also works out the platform it ran on (EKS, AKS, GKE, OpenShift, k3s, RKE2, kubeadm, kind, minikube, Docker Desktop, and the cloud underneath) from the kubeconfig, the API server and the cluster's objects, and acts only when the evidence is clear. Then `platform/<cloud>/<distribution>/` (or `platform/<cloud>/vm/` for a self-managed cluster on a cloud's VMs) is an overlay of the generic set plus the objects only that platform serves, with its own README and, for AWS, EKS, AKS and GKE, its own restore steps (`platform/aws/RESTORE.md`, `platform/aws/eks/RESTORE.md`, `platform/azure/aks/RESTORE.md`, `platform/gcp/gke/RESTORE.md`). With `--cloud`, `platform/<cloud>/identities/` has a reference template per service account's cloud identity, what it may do, for people to read and for `translate`; SetDrift assigns no IAM.

## Cluster profile

`cluster_profile/` describes the cluster as infrastructure, where recreating it on another platform or cloud starts: README.md for people, profile.json (the snapshot's `inventory.profile`) for tools. SetDrift reads it from what the cluster already says about itself, so it needs no permission beyond what export uses:

| Part | Read from |
|---|---|
| Cloud, account, region, zones | The platform classification; the nodes' provider IDs (Google Cloud project, Azure subscription and resource group) and zones; on EKS the cluster ARN and, with `--cloud`, the EKS API |
| Pod network | kubeadm's ClusterConfiguration, kube-proxy's `clusterCIDR`, cilium's cluster pool, calico's IPPools, flannel's net-conf.json, kindnet's `POD_SUBNET`; else the range holding the nodes' `spec.podCIDR`s |
| Service network | `ServiceCIDR` objects (Kubernetes 1.33 and later), kubeadm's ClusterConfiguration, the EKS API; the `kubernetes` Service's address shows where it starts |
| Node addresses | The smallest range holding the nodes' internal addresses, per zone: the subnet is that size or larger |
| Node pools | The pool label on each node (EKS node group, Karpenter node pool, GKE node pool, AKS agent pool); per pool, the taints all its nodes carry, without the node lifecycle's own, the labels all its nodes carry with one value, without the ones Kubernetes and the platform set (like `kubernetes.io/hostname`, `topology.kubernetes.io/zone`, `cloud.google.com/*`, `eks.amazonaws.com/*`, `kubernetes.azure.com/*` and the GPU feature discovery's `nvidia.com/*`), and the range holding its nodes' `spec.podCIDR`s, which on GKE shows a pool with its own secondary range |
| VPC, subnets, security groups | EKS Auto Mode NodeClasses and Karpenter EC2NodeClasses (as resolved, with zones), VPC CNI ENIConfigs (pod subnets), the AWS Load Balancer Controller's `--aws-vpc-id`, TargetGroupBindings, load balancer annotations on Services and Ingresses, and with `--cloud` the EKS API; with `--cloud`, EC2 gives each subnet's range, zone and free addresses and the VPC's ranges |
| CNI, kube-proxy | The network plugin's workload and settings (VPC CNI prefix delegation, custom networking; cilium IPAM, routing, kube-proxy replacement; calico encapsulation), kube-proxy's mode |
| DNS | CoreDNS's Corefile (cluster domain, upstreams), the Corefile ConfigMap an EKS Auto Mode NodeClass names, the cluster DNS Service, external-dns's `--domain-filter`, the host names Ingresses and Gateway routes serve |
| Ingress and gateway classes | IngressClasses and GatewayClasses, the controller each names and the default IngressClass |
| Storage | StorageClasses, their settings and how many claims use each; the CSI drivers registered (CSIDriver objects), managed ones included |
| Workload identity | ServiceAccount annotations: IRSA (`eks.amazonaws.com/role-arn`), Azure Workload Identity (`azure.workload.identity/client-id`), GKE Workload Identity (`iam.gke.io/gcp-service-account`) |
| Components | The images of Deployments, DaemonSets and StatefulSets: network plugins, ingress and load balancer controllers, service meshes, cert-manager, autoscalers, identity agents (EKS Pod Identity, Azure Workload Identity, GKE's metadata server), CSI drivers, secret operators, GitOps tools, observability and policy agents; EKS Auto Mode and AKS node auto provisioning from their node classes; Config Sync and Backup for GKE from their API groups (`configsync.gke.io`, `gkebackup.gke.io`), by a custom resource definition or one of their objects; Azure Backup for AKS from its backup extension's workloads in `dataprotection-microsoft` or its backup and restore hooks; the EKS capability for Argo CD from an Application whose destination is an EKS cluster ARN, or an `argocd-notifications-cm` labeled `eks.amazonaws.com/managed-notifications` |

Each value is listed under "Where each value was found" with its source, so two sources that disagree both show. A part where SetDrift found no value reads "not found" rather than a guess; when the platform is known (medium or high confidence), the README adds that platform's default, labelled as not read from the cluster, such as EKS's service network. profile.json holds only what was read. A subnet's range is held by the cloud, not the cluster: on EKS's default VPC CNI the pods take their addresses from the node subnets, so without `--cloud` the profile can say only that the nodes' addresses fall within a range. Like the rest of an export, it holds settings only: it reads the objects after every secret value has been replaced. The directory read (`diff ./export`, `export --from-dir`) leaves `cluster_profile/` out, as it is not manifests. A directory of manifests with no system components gets no profile.

The components include the service mesh and managed Prometheus it finds, which `diff` pairs across clouds, see [Cloud features](cloud-features/index.md).

## CRDs

CRDs are in `crds/`, first in the root `kustomization.yaml`. Argo CD and Flux apply them before the resources that use them; with kubectl, apply `crds/` first (the cluster's README.md has the commands), because kubectl rejects a custom resource whose definition does not exist yet. Custom resources whose definition the export lacks are listed in RESTORE.md, to install first.

## Cloud resources

Some objects create and manage real cloud resources, like an S3 bucket for an ACK `Bucket`. These are the objects of AWS Controllers for Kubernetes (ACK), Azure Service Operator, Config Connector, and Crossplane's AWS, Azure and Google Cloud providers. Export writes them to `cloud-resources/`, which no kustomization lists, so `kubectl apply -k`, Argo CD and Flux never apply them, and `setdrift verify` doesn't check them. An operator's own install and config objects aren't cloud resources and are exported with the rest, like Config Connector's `ConfigConnector` and `ConfigConnectorContext`, Crossplane's `ProviderConfig` and `StoreConfig`, ACK's `FieldExport` and `IAMRoleSelector`, and the Azure CNI and Azure Container Storage objects AKS has under `azure.com`.

They're held back because applied to a second cluster, its operator would manage the same resource as the source cluster's, and deleting the object from either cluster could delete the resource itself.

- **On the same cloud,** RESTORE.md's "Cloud resources" step moves each one to the new cluster one controller at a time. You set the operator's retain setting on the source cluster's object, delete that object (the resource stays), then apply the object on the new cluster, which takes the resource over.
- **On another cloud,** [`setdrift translate`](commands/translate.md) asks what to do with each one, keep it with the source cluster, leave it out, or for a bucket, write the target's equivalent.

## Values bound to a region or account

Some values work only in the cluster's own region or cloud account, and break when the cluster is rebuilt elsewhere. Export looks for these in every manifest it writes, Secrets and CRDs aside.

| Kind | Example | Bound to |
|---|---|---|
| ECR image | `111122223333.dkr.ecr.us-east-2.amazonaws.com/acme/shop:1.4` | The region and account |
| AWS ARN (ACM, KMS, SQS, SNS, IAM and others) | `arn:aws:kms:us-east-2:111122223333:key/…` | The region and account, IAM's the account only |
| AWS subnet and security group IDs | `subnet-0a1b2c3d4e5f6a7b8`, `sg-0c3d4e5f6a7b8c9d0` | One VPC |
| EKS OIDC issuer | `oidc.eks.us-east-2.amazonaws.com/id/…` | One EKS cluster |
| Azure resource ID | `/subscriptions/…/resourceGroups/acme-shop/…` | The subscription and resource group |
| Azure Key Vault URL | `https://acme-shop-kv.vault.azure.net/` | One Key Vault |
| Artifact Registry image | `us-central1-docker.pkg.dev/acme-shop/acme/shop:1.4` | The region and project |

The cluster's README.md lists each value once under "Bound to one region or account", and RESTORE.md's "Values bound to a region or account" step lists every place one is, by file and line, to change before applying the export in another region, account or cloud. A role named in an IRSA annotation is in the IRSA step instead, with the trust policy to change.

[`setdrift diff`](commands/diff.md#what-counts-as-a-difference) between two clusters in different regions or accounts counts two values of the same kind, like each cluster's subnet IDs, as differing by design.

## NetworkPolicy enforcement

A NetworkPolicy applies on any cluster, but only does anything where a network policy engine enforces it, and whether one runs is a cluster setting. `.setdrift-export` records the engine that enforced them on the source, like Calico, Cilium or GKE Dataplane V2, or that none did. [`setdrift verify`](commands/verify.md) checks the cluster it runs against enforces them too.

Policy kinds only some engines enforce, like `CiliumNetworkPolicy`, are exported as they are. RESTORE.md's "Network policy engines" step lists each, with how many there are and which engines enforce it, so you run one on the target before applying. A kind ending in `NetworkPolicy` that SetDrift doesn't know is listed too, to check by hand. [`setdrift verify`](commands/verify.md#other-policy-kinds) checks the kinds it knows.

## Helm

Helm does not record which repository a chart came from. RESTORE.md takes it from Argo CD or Flux installing the same chart, or from a file passed with `--helm-repos`, and lists the charts left to fill in; see [contrib/helm](../../contrib/helm), which also has a post-renderer that records the repository at install time (`setdrift.io/chart-repo`).

## Storage

`--keep-source-defaults` keeps the storage class a claim got from this cluster's default class (normally left out), so claims ask for the same class by name in any cluster. RESTORE.md creates each class the claims use when the target lacks it, from this cluster's definition, and says how to point it at another platform's provisioner. Volumes another cluster can reach (EBS, and other CSI volumes) get a PersistentVolume in `restore/volumes/`, bound in advance to its claim, an Azure Files share with its class's parameters as its `volumeAttributes`, as dynamic provisioning gives them, so the driver mounts it as the source did, as NFS for an NFS class and with its `encryptInTransit` and `mountPermissions`. The parameters naming the account are left out, since the volume's handle names it; volumes on a node's own disk (local, hostPath, kind's local-path) are reported as not portable. For EBS volumes, Azure managed disks and Compute Engine persistent disks, RESTORE.md also writes the commands that snapshot each one and create a copy from the snapshot, in another region too. An Azure disk or Azure Files share in the cluster's node resource group (`MC_...`), where the drivers make them when the class names no group, is always copied, never reused, since AKS deletes that group with the cluster whatever the reclaim policy. For a share, RESTORE.md writes the `azcopy` commands that copy it to a storage account of your own, sized as the volume, NFS for an NFS class, and gives the target cluster's kubelet identity Reader and Data Access on the account, so the Azure Files driver reads its key itself and no key is printed. A copied share's volume leaves out its class's settings that name the source's account, its key's Secret, endpoint or managed identity, and RESTORE.md lists them to set by hand. Without `--cloud`, which reads the node resource group's name, RESTORE.md prints it with `az aks show`, so disks and shares in a group of a custom name are copied too. On another platform, it points to Velero (with Kopia) or the app's own tools to copy the data.

## Exporting again

`export` writes into an empty directory. To export again into a repository, pass `--force`: it replaces only `clusters/<cluster>/`, so resources gone from the cluster don't leave stale files, and keeps everything else, including the earlier snapshots and verify reports. It asks first; `--yes` skips the question in scripts.
