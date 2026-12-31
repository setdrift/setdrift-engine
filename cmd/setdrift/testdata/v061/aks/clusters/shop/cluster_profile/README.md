# Cluster profile: shop

What the cluster is built on and with, as SetDrift found it in the cluster's
system components, their settings, its nodes and, with `--cloud`, the cloud's
API. It is where recreating the cluster on another platform or cloud starts.
profile.json holds the same for tools, and the last section says where each
value was found. A range found only from what is in use ("within") is the part
the cluster uses now: the network it is in is that size or larger.

## Cloud

| | |
|---|---|
| Cloud | Azure |
| Account | 00000000-0000-0000-0000-000000000000 |
| Region | eastus |
| Zones | not found |
| Resource group | mc_acme_shop_eastus |
| Platform | AKS, managed (high confidence) |
| Kubernetes | v1.30.0 |

## Compute

| | |
|---|---|
| Nodes | 1 |
| Instance types | Standard_D2s_v3 1 |
| Pools | nodepool1 1 |
| OS and CPU | not found |
| Kubelet versions | v1.30.0 1 |
| Allocatable | 0 CPU, 0 memory, 0 pods |

## Network

| | |
|---|---|
| Pod network | not found (the AKS default is 10.244.0.0/16 (Azure CNI Overlay); not read from this cluster) |
| Most pods per node | not found |
| Service network | not found (the AKS default is 10.0.0.0/16; not read from this cluster) |
| IP families | not found |
| Node addresses | not found |
| Network plugin (CNI) | not found |
| CNI settings | not found |
| kube-proxy mode | not found |
| VPC / network | not found |
| Security groups | not found |
| API endpoint | not found |

## DNS

| | |
|---|---|
| Cluster domain | not found (the AKS default is cluster.local; not read from this cluster) |
| Cluster DNS address | not found (the AKS default is 10.0.0.10; not read from this cluster) |
| Upstreams | not found |
| Managed domains (external-dns) | not found |
| Host names served | not found |

## Storage

| Class | Provisioner | Default | Claims | Settings |
|---|---|---|---|---|
| fast | disk.csi.azure.com |  | 0 | acme.io/settings={"settings": "{\"password\": \"PLANTEDGPLANTEDGPLANTEDGPLANTEDG\"}"}, reclaim Delete, binding WaitForFirstConsumer |

## Components

None of the components SetDrift recognizes were found.

## Where each value was found

| Found | Where |
|---|---|
| Azure resource group mc_acme_shop_eastus | the nodes (spec.providerID) |
| Azure subscription 00000000-0000-0000-0000-000000000000 | the nodes (spec.providerID) |
| cloud azure | the platform classification |
| region eastus | the platform classification |
