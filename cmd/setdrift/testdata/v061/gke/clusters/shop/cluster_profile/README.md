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
| Cloud | Google Cloud |
| Account | my-project |
| Region | us-central1 |
| Zones | us-central1-a |
| Platform | GKE, managed (high confidence) |
| Kubernetes | v1.30.0 |

## Compute

| | |
|---|---|
| Nodes | 1 |
| Instance types | e2-standard-2 1 |
| Pools | default-pool 1 |
| OS and CPU | not found |
| Kubelet versions | v1.30.0 1 |
| Allocatable | 0 CPU, 0 memory, 0 pods |

## Network

| | |
|---|---|
| Pod network | not found (the GKE default is a secondary range of the node subnet, a /24 per node; not read from this cluster) |
| Most pods per node | not found |
| Service network | not found (the GKE default is a secondary range GKE picks; not read from this cluster) |
| IP families | not found |
| Node addresses | not found |
| Network plugin (CNI) | gke-default |
| CNI settings | not found |
| kube-proxy mode | not found |
| VPC / network | not found |
| Security groups | not found |
| API endpoint | not found |

## DNS

| | |
|---|---|
| Cluster domain | not found (the GKE default is cluster.local; not read from this cluster) |
| Cluster DNS address | not found |
| Upstreams | not found |
| Managed domains (external-dns) | not found |
| Host names served | not found |

## Storage

| Class | Provisioner | Default | Claims | Settings |
|---|---|---|---|---|
| fast | pd.csi.storage.gke.io |  | 0 | acme.io/settings={"settings": "{\"password\": \"PLANTEDGPLANTEDGPLANTEDGPLANTEDG\"}"}, reclaim Delete, binding WaitForFirstConsumer |

## Components

None of the components SetDrift recognizes were found.

## Where each value was found

| Found | Where |
|---|---|
| Google Cloud project my-project | the nodes (spec.providerID) |
| cloud gcp | the platform classification |
| network plugin gke-default (GKE's built-in networking, no other network plugin found) | the nodes (cloud.google.com/gke-nodepool label) |
| region us-central1 | the platform classification |
