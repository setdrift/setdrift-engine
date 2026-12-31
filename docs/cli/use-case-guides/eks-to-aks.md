# EKS to AKS

Moving production workloads from EKS on AWS to AKS on Azure means rebuilding everything AWS did for you, storage, load balancers, identity, network policy, secrets, images, and proving it all arrived the same. This guide walks one production cluster through it with SetDrift, and says at each step what SetDrift does and what stays yours.

## The cluster

acme's shop runs in production on EKS (Auto Mode) in us-east-2, managed partly by Argo CD, partly by hand. Moving it to AKS without a rewrite means each of these.

| In the shop | Why it's hard | What SetDrift does |
|---|---|---|
| A gp3 StorageClass with IOPS and throughput set, and a claim with order data | AKS has no gp3, and its default disk is slower | Writes AKS's Premium SSD v2 under the same name, with the same IOPS and throughput, so claims need no change. The data is yours to copy, RESTORE.md says how |
| An internal NLB | AKS makes a load balancer public unless told otherwise | Writes AKS's internal load balancer setting, explicitly |
| `reports` reads S3 through IRSA | An AKS Pod has no AWS credentials | A decision. By default the AWS role is kept, and the AKS cluster federated to it, so the code runs unchanged |
| 12 NetworkPolicies enforced by the VPC CNI | An AKS cluster created without a policy engine applies them without enforcing them | Requires enforcement. `verify` fails on an AKS cluster that doesn't enforce them |
| External Secrets reading AWS Secrets Manager | The store authenticates as the EKS cluster | A decision, keep reading AWS's store or move the secrets to Azure Key Vault yourself. Values never pass through SetDrift |
| An ACK `Bucket`, a real S3 bucket managed from the cluster | Applied to a second cluster, two operators would manage one bucket | Held back from every apply, and a decision, keep it with EKS, leave it out, or write Azure's equivalent |
| Argo CD and Flux apps, and hotfixes applied by hand | The hand-made ones exist nowhere but the cluster | Exports all of them, and names the hand-made ones |
| Images in a private ECR registry | AKS can't pull from ECR without AWS credentials | The commands that copy each image to Azure Container Registry, and the lines that point the manifests at the copies |
| 4 nodes of 2 vCPUs and 4 GiB, Services in 172.20.0.0/16 | The new cluster has to be built to match | An `az aks create` command written from that shape |
| ACM certificate, KMS key and SQS queue ARNs, subnet IDs | They exist only in that AWS account and region | Listed, with where each one is, to change before applying |

We ran the rows through hotfixes on real EKS and AKS clusters. The translation applied cleanly, and `verify` and `diff` passed. Those runs didn't check what the cloud did with the result. We haven't yet checked that a disk came up at the source's IOPS, that the load balancer is internal, that the kept AWS role works from AKS, or that the policies block traffic, so check those on your own clusters before you cut over. The image commands and the `az aks create` command are written from the export and tested offline, not yet run in a live migration.

## Before you start

You need `setdrift` (see [Install](../install.md)), kubectl, the AWS CLI and the Azure CLI, and a kubeconfig context for each cluster. This guide calls them `eks-prod` and `aks-prod`.

```sh
aws eks update-kubeconfig --name prod --region us-east-2 --alias eks-prod
az aks get-credentials --resource-group shop --name prod --context aks-prod   # once the AKS cluster exists
```

Export only reads EKS, see [Permissions](../permissions/index.md) for what each command needs.

## 1. Export from EKS

```sh
setdrift export --context eks-prod -o ./prod-export
```

The cluster's README.md lists what was applied by hand, and the values bound to us-east-2 and the AWS account, the ACM, KMS and SQS ARNs and the subnet IDs, each to change before the move. Secret values are never written.

## 2. Translate for AKS and make the decisions

```sh
setdrift translate ./prod-export --to aks
```

Translate writes the overlay to `prod-export/clusters/prod/translations/te2a` (EKS to AKS), with what has no 1:1 equivalent in `translate-decisions.yaml`. In this cluster that's four decisions.

| Decision | Options | What to choose in production |
|---|---|---|
| `identity/shop/reports` | `keep-source`, `leave-out` | `keep-source` while the app still calls S3. Moving it to Azure Storage is a change to the app, outside SetDrift |
| `secret-store/aws-secrets-manager` | `keep-source`, `equivalent` | `keep-source` to keep reading AWS's store during the move, `equivalent` once the secrets are in Key Vault |
| `cloud-resource/Bucket/shop/orders` | `keep-source`, `equivalent`, `leave-out` | `keep-source` keeps the bucket with EKS. `equivalent` creates a new, empty Azure container, the data is yours to copy |
| `network-policy-enforcement` | `require`, `accept-unenforced` | `require`. `accept-unenforced` is for an emergency, and verify says so every run |
| `network-policy-enforcement/CiliumNetworkPolicy.cilium.io`, only when the source ran Cilium | `require`, `accept-unenforced`, `leave-out` | `require`, and the create command turns Cilium on. `leave-out` if AKS won't run Cilium |

Set `choose` for each and run translate again. The file stays with the export, so the next translation keeps your choices, and asks again if the source changes under one.

## 3. Create the AKS cluster

The translation's RESTORE.md starts with the command, written from the EKS cluster's shape.

```sh
az aks create --resource-group '<resource group>' --name '<new cluster>' --location '<location>' --tier standard \
  --kubernetes-version 1.37 \
  --node-count 4 --node-vm-size '<a size with 2 vCPUs and 4 GiB>' \
  --zones 1 2 3 \
  --network-plugin azure --network-plugin-mode overlay --service-cidr 172.20.0.0/16 --dns-service-ip 172.20.0.10 \
  --network-dataplane cilium --network-policy cilium \
  --enable-oidc-issuer --enable-workload-identity
```

Cilium enforces the NetworkPolicies, the OIDC issuer is what the kept AWS role trusts, and keeping the Service range means whatever names a Service address keeps working. RESTORE.md has the command that lists Azure's VM sizes of 2 vCPUs and 4 GiB. Change anything you want different, SetDrift runs none of it.

## 4. Copy the images

RESTORE.md has an `az acr import` for each image in ECR, signed in with the AWS CLI, and the `images:` entries to add to the overlay's `kustomization.yaml` so the Pods pull the copies. Attach the registry to the cluster with `az aks update --attach-acr`. Images in public registries pull as they are.

## 5. Apply, supply the secrets, bring the data

Follow the translation's RESTORE.md in order. It trusts the new cluster's OIDC issuer in the `reports` role, installs the CRDs and controllers, applies the overlay, then has you supply the secret values and copy the claim's data with Velero or the app's own tools. The overlay is applied like any kustomization.

```sh
kubectl --context aks-prod apply --server-side -k ./prod-export/clusters/prod/translations/te2a
```

## 6. Check it applied

`verify` checks that the translation applied. A dry run of it again would leave each resource it holds as it is. It also checks that AKS enforces the NetworkPolicies. It compares only the fields the translation holds, so it can't see a field the export left out. It doesn't check that the Pods run, that Azure built the load balancers and disks that were asked for, or that each workload's identity can reach what it needs. Check those yourself before the [cutover](#7-cut-over), with `kubectl get pods`, the Azure portal and the app's own health checks.

```sh
setdrift verify --context aks-prod ./prod-export
```

For the shop it prints something like this.

```
PASSED: 205 of 207 resources would not change (99.0%; 95% required)
Skipped 10: redacted (Secret values were replaced; not applied on purpose)

Would change (2):
  Won't work on this platform (they name another platform's features) (2):
    ServiceAccount shop/reports
        explained: decided in translate-decisions.yaml: identity/shop/reports is keep-source (as chosen)
    external-secrets.io/ClusterSecretStore aws-secrets-manager
        explained: decided in translate-decisions.yaml: secret-store/aws-secrets-manager is keep-source (as chosen)
Network policies: 12 NetworkPolicies enforced here by Cilium.
```

Then `diff` compares the two live clusters through the translation, so what was translated on purpose or decided isn't counted, and anything else is.

```sh
setdrift diff eks-prod aks-prod --translation-dir ./prod-export/clusters/prod/translations/te2a
```

Something like this.

```
208 in both: 204 identical, 4 as translated, 0 differ
Only in eks-prod: 0   Only in aks-prod: 0
Translated on purpose (5), not counted:
  StorageClass gp3  (parameters.DiskIOPSReadWrite, parameters.DiskMBpsReadWrite, parameters.skuName, provisioner, ...)
  shop/reports Deployment  (spec.template.spec.containers[reports].env, ...)
  shop/web-lb Service  (metadata.annotations["service.beta.kubernetes.io/azure-load-balancer-internal"], ...)
  ...
Decided in translate-decisions.yaml (2), not counted:
  ClusterSecretStore aws-secrets-manager
  shop/reports ServiceAccount
```

`0 differ` and no resource in only one cluster is the proof the AKS cluster is the EKS one, translated. Don't take SetDrift's word alone. Compare `kubectl get` counts by kind on both, and check that a connection the NetworkPolicies block is blocked on both.

## 7. Cut over

SetDrift doesn't move traffic. A checklist for the cutover.

- **Keep EKS running -** Until the AKS cluster has taken traffic for a while, and `setdrift diff eks-prod aks-prod --translation-dir ... --exit-code` stays clean in CI.
- **Point DNS -** At the AKS load balancer's address once it's assigned. Clients of the internal one need it too.
- **Then retire EKS -** Before deleting it, set the retain setting on any cloud-resource object kept with EKS, like the ACK `Bucket`, or deleting the cluster deletes the bucket. RESTORE.md names the setting.

## What else can come up

| On EKS | On AKS |
|---|---|
| Karpenter or Auto Mode node pools, pinned by label | The pool name is kept and the label key rewritten, the node pools are created with the same names |
| Karpenter itself, its controller, EC2NodeClasses and NodePools | Left out, with the [`node-provisioner`](../commands/translate.md#node-provisioning) decision. Its default, `equivalent`, turns on node auto-provisioning, AKS's managed Karpenter, in the `az aks create` command. Write the NodePools again with an AKSNodeClass, see [Node autoscaling](../cloud-features/node-autoscaling.md) |
| Spot nodes | AKS's spot label and the toleration its spot taint needs |
| A GPU count, pinned by label | AKS's `karpenter.azure.com/sku-gpu-count`, with "no GPUs" as `In 0` or `DoesNotExist`, since node auto-provisioning sets the count to `0` on its nodes and AKS's other node pools leave it off |
| An ALB Ingress | An Ingress on Application Gateway for Containers, public kept public. An internal one is a decision, see [translate](../commands/translate.md#what-it-rewrites). Certificates, health checks and WAF settings are listed to set again |
| EKS Pod Identity | Its associations live in AWS, not in the cluster. With an export taken with `--cloud`, each one is an `identity/<namespace>/<name>` decision for the association's role, which wins over an IRSA annotation naming another, and `keep-source` federates AKS to that role. When the ServiceAccount's IRSA annotation names another role and an External Secrets store or generator authenticates as it, the annotation's role is an `identity-store/<namespace>/<name>` decision, with no default, unless the store's `secret-store` decision is `equivalent`. Without `--cloud`, each ServiceAccount a workload runs as that names no IAM role is an `identity-trace` decision |
| Cilium or Calico policies (`CiliumNetworkPolicy`, `GlobalNetworkPolicy`) | Exported as they are, each kind a decision. AKS created with Cilium enforces Cilium's L3 and L4 rules. FQDN rules need Advanced Container Networking Services, and L7 rules need it with `--acns-advanced-networkpolicies L7`. AKS blocks those policies without it, so translate lists each one that has them in a note to check on the new cluster. `verify` fails on an AKS cluster that doesn't run the engine a kind needs |
| `ClusterNetworkPolicy`, in `policy.networking.k8s.io` | Exported as it is, a decision. AKS's Cilium is older than 1.20, the first Cilium that enforces it, so run Calico 3.32.0 or later on AKS for it, or choose `leave-out`. `verify` reads Calico's version from its image and fails on an older one |
| `AdminNetworkPolicy` and `BaselineAdminNetworkPolicy`, in `policy.networking.k8s.io` | Calico 3.29 to 3.31 enforces them, and 3.32 dropped them for `ClusterNetworkPolicy`. From a source on Calico 3.32 or later they weren't enforced, so they come with a note and no decision. Otherwise rewrite them as `ClusterNetworkPolicy` before moving to Calico 3.32 |
| AWS's `ClusterNetworkPolicy` and `ApplicationNetworkPolicy` | Only the VPC CNI enforces them, so AKS can't. Rewrite them as NetworkPolicies or Cilium policies, or choose `leave-out` |

## What next

- [setdrift translate](../commands/translate.md), every rewrite and decision.
- [setdrift diff](../commands/diff.md#comparing-across-a-translation), comparing across a translation.
- [Understanding your export](../understanding-your-export.md), what each part of an export is for.
- [Cloud features](../cloud-features/index.md), what a cloud's service mesh, managed Prometheus or node autoscaling becomes on another.
- [Failover readiness](failover-readiness.md), a daily gate between a primary and a failover cluster.
