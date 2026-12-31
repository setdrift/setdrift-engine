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
| Cloud | AWS |
| Account | not found |
| Region | us-east-1 |
| Zones | us-east-1a |
| Platform | EKS, managed (high confidence) |
| Kubernetes | v1.30.0 |

## Compute

| | |
|---|---|
| Nodes | 1 |
| Instance types | m5.large 1 |
| Pools | default 1 |
| OS and CPU | not found |
| Kubelet versions | v1.30.0 1 |
| Allocatable | 0 CPU, 0 memory, 0 pods |

## Network

| | |
|---|---|
| Pod network | not found (the EKS default is the VPC subnets: with the VPC CNI pods take node subnet addresses; not read from this cluster) |
| Most pods per node | not found |
| Service network | not found (the EKS default is 10.100.0.0/16 or 172.20.0.0/16, whichever does not overlap the VPC; not read from this cluster) |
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
| Cluster domain | not found (the EKS default is cluster.local; not read from this cluster) |
| Cluster DNS address | not found (the EKS default is 10.100.0.10 or 172.20.0.10, the tenth address of the service network; not read from this cluster) |
| Upstreams | not found |
| Managed domains (external-dns) | not found |
| Host names served | not found |

## Storage

| Class | Provisioner | Default | Claims | Settings |
|---|---|---|---|---|
| fast | ebs.csi.aws.com |  | 0 | acme.io/settings={"settings": "{\"password\": \"PLANTEDGPLANTEDGPLANTEDGPLANTEDG\"}"}, reclaim Delete, binding WaitForFirstConsumer |

## Components

None of the components SetDrift recognizes were found.

## Where each value was found

| Found | Where |
|---|---|
| cloud aws | the platform classification |
| region us-east-1 | the platform classification |
