# Container registries

The images move with translate's copy steps, but a registry made from the cluster is its cloud's resource, and each cloud makes repositories, caches and node pull access differently. This page says what SetDrift does with registries made from the cluster when it exports, compares and translates it.

## On each cloud

What each registry becomes on the other clouds, as `translate` names it.

| On the source | On EKS | On AKS | On GKE |
|---|---|---|---|
| ACK's ECR controller, its `Repository`, `PullThroughCacheRule` and `RepositoryCreationTemplate` | | Azure Service Operator's Azure Container Registry, with its artifact cache in `RegistryCacheRule` objects | Config Connector's Artifact Registry repositories, with remote repositories in place of a pull through cache |
| Azure Service Operator's Azure Container Registry, its `Registry`, `RegistryCacheRule` and `RegistryReplication` | ACK's ECR controller, with repositories and pull through cache rules | | Config Connector's Artifact Registry repositories, with remote repositories in place of cache rules |
| Config Connector's Artifact Registry repositories, its `ArtifactRegistryRepository` | ACK's ECR controller, with repositories and pull through cache rules | Azure Service Operator's Azure Container Registry, with its artifact cache in `RegistryCacheRule` objects | |

How each cloud's nodes pull from its registry.

| Cloud | How nodes pull |
|---|---|
| EKS | The node role's `AmazonEC2ContainerRegistryPullOnly` policy |
| AKS | The kubelet identity's AcrPull role, given by `az aks update --attach-acr` |
| GKE | The node service account, which needs `roles/artifactregistry.reader` |

## The images themselves

Images in another cloud's registry get a step of their own in the translation's RESTORE.md, with the commands that copy each one to the target's registry, see [What it rewrites](../commands/translate.md#what-it-rewrites). A registry SetDrift doesn't know is mapped in a target profile's [`map.registries`](../target-profiles.md#map).

## What export does

| In the cluster | What export does |
|---|---|
| ACK's, Azure Service Operator's and Config Connector's registries, repositories and cache rules | Writes them to `cloud-resources/`, outside every kustomization, since each one manages a real registry in the cloud. See [Cloud resources](../output.md#cloud-resources) |

## What the profile and diff show

The cluster profile lists these registries as components, from their kinds, so [`diff`](../commands/diff.md#features-across-clouds) pairs each cloud's with its counterparts on the others, ACK's ECR repositories with Azure Service Operator's Azure Container Registry and Config Connector's Artifact Registry repositories. A paired registry isn't a gap and doesn't show in the components line. The registry objects themselves still show in one side only. A snapshot of the shop on EKS, with an ECR `Repository` and a `PullThroughCacheRule` for Docker Hub, compared with one of the shop on AKS with an Azure Container Registry, shows them this way.

```
Only in eks-prod (2):
  shop, applied by hand: PullThroughCacheRule docker-hub; Repository shop-web

Only in aks-prod (1):
  shop, applied by hand: Registry shop
```

Against a cluster with no registry made from it, the ECR controller is listed under **Counterpart not confirmed** and isn't counted, since a snapshot doesn't always show the counterpart. The same EKS snapshot, compared with one of the shop on AKS with no Azure Container Registry, shows this.

```
Counterpart not confirmed (1), shown, not counted:
  ack-ecr (ACK's ECR controller), in eks-prod, none in aks-prod (aks)
      equivalent on aks: Azure Service Operator's Azure Container Registry, with its artifact cache in RegistryCacheRules
      doesn't carry over: ACR makes a repository on its first push, so there's nothing to create ahead of it
      doesn't carry over: ACR's artifact cache takes Docker Hub, Quay, GitHub Container Registry, registry.k8s.io, ECR Public and others, with credentials in Azure Key Vault. GitLab and Chainguard have no cache rule there, and a private ECR upstream is in preview
      doesn't carry over: EKS nodes pull from ECR with their node role's `AmazonEC2ContainerRegistryPullOnly` policy. AKS nodes pull from ACR with the kubelet identity's AcrPull role, given by `az aks update --attach-acr`
      not counted: a snapshot doesn't always show its counterpart, so it can't tell aks-prod doesn't run one
```

## What translate tells you

The shop on EKS makes its `shop/web` repository with an ACK `Repository`, and a Docker Hub cache with a `PullThroughCacheRule`, and its Deployment pulls `123456789012.dkr.ecr.us-east-1.amazonaws.com/shop/web:1.4.2`. Translated for AKS, the `Repository` and the `PullThroughCacheRule` are each a decision in `translate-decisions.yaml`, `keep-source`, which leaves them with the source cluster's ACK, or `leave-out`. The image gets the translation's RESTORE.md step to copy it.

```
## 4. Copy the images

The workloads use 1 image from another cloud's registry, which the new cluster can't pull from without that cloud's credentials. Copy each to AKS's registry, then point the translation at the copies. An image you know is public pulls as it is, skip it. Copy by tag as shown, or pin a digest (`crane digest <image>`). `crane copy` copies every platform of a multi-platform image.
```

The README's "Before you apply" names the equivalent for the registry objects too, though they're held back in `cloud-resources/`.

> The export uses ACK's ECR controller (Repository, PullThroughCacheRule). On AKS the equivalent is Azure Service Operator's Azure Container Registry, with its artifact cache in RegistryCacheRules. ACR makes a repository on its first push, so there's nothing to create ahead of it. ACR's artifact cache takes Docker Hub, Quay, GitHub Container Registry, registry.k8s.io, ECR Public and others, with credentials in Azure Key Vault. GitLab and Chainguard have no cache rule there, and a private ECR upstream is in preview. EKS nodes pull from ECR with their node role's `AmazonEC2ContainerRegistryPullOnly` policy. AKS nodes pull from ACR with the kubelet identity's AcrPull role, given by `az aks update --attach-acr`.

## What doesn't carry over

| From | To | What doesn't carry over |
|---|---|---|
| ECR | ACR | ACR makes a repository on its first push, so a `Repository` or `RepositoryCreationTemplate` has nothing to create ahead of it. ACR's artifact cache takes Docker Hub, Quay, GitHub Container Registry, registry.k8s.io, ECR Public and others, with credentials in Azure Key Vault. GitLab and Chainguard have no cache rule there, and a private ECR upstream is in preview |
| ECR | Artifact Registry | One Docker repository holds many images, at `<location>-docker.pkg.dev/<project>/<repository>/<image>`, so ECR's repositories become paths in one. A remote repository caches one upstream, like Docker Hub, with credentials in Secret Manager |
| ACR | ECR | An ACR is a registry of its own, with its own login server. ECR has one registry for each account and Region, each image's repository made with a `Repository`. ECR's pull through cache takes ECR Public, registry.k8s.io, Quay, Docker Hub, GitHub Container Registry, GitLab, Azure Container Registry, Chainguard and private ECR, with credentials in Secrets Manager. Microsoft Artifact Registry, NVIDIA NGC, Red Hat's and Google's registries have no rule there. ECR replicates with its registry's replication configuration, which ACK's ECR controller doesn't serve |
| ACR | Artifact Registry | A cache rule becomes a remote repository, which caches one upstream, with credentials in Secret Manager |
| Artifact Registry | ECR | One Docker repository's images become an ECR repository each. A remote repository becomes a `PullThroughCacheRule`, for the upstreams ECR lists only, like Docker Hub, Quay, GitHub Container Registry and ECR Public |
| Artifact Registry | ACR | A remote repository becomes a `RegistryCacheRule`, for the upstreams ACR's artifact cache lists only, like Docker Hub, Quay, GitHub Container Registry and Google Artifact Registry |
| Any | Any | Node pull access, as in the table above |

These come from each cloud's docs, read on 2026-12-25 and cited in SetDrift's feature table, `pkg/capability/features.yaml`.

## Not covered yet

- Registries made outside the cluster, with the cloud's console, CLI or an infrastructure tool, which SetDrift doesn't see.

## Permissions

None beyond what export reads in the cluster, see [Kubernetes permissions](../permissions/kubernetes.md). `export --cloud` doesn't read the cloud's registries.

## See also

- [Cloud features](index.md), the three parts of a feature
- [setdrift translate](../commands/translate.md#what-it-rewrites)
- [Target profiles](../target-profiles.md)
- [DNS](dns.md)
