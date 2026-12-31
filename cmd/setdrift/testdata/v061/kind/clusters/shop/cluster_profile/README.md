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
| Cloud | a local machine |
| Account | not found |
| Region | not found |
| Zones | not found |
| Platform | kind, self-managed (high confidence) |
| Kubernetes | v1.37.0 |

## Compute

| | |
|---|---|
| Nodes | 1 |
| Instance types | not found |
| Pools | not found |
| OS and CPU | not found |
| Kubelet versions | not found |
| Allocatable | 6 CPU, 24558576Ki memory, 110 pods |

## Network

| | |
|---|---|
| Pod network | 10.244.0.0/16 |
| Each node's pod range | /24 |
| Most pods per node | 110 |
| Service network | 10.96.0.0/16 |
| IP families | ipv4 |
| Node addresses | within 172.18.0.9/32 |
| Network plugin (CNI) | kindnet |
| CNI settings | not found |
| kube-proxy mode | iptables |
| VPC / network | not found |
| Security groups | not found |
| API endpoint | not found |

## DNS

| | |
|---|---|
| Cluster domain | cluster.local |
| Cluster DNS address | 10.96.0.10 |
| Upstreams | /etc/resolv.conf |
| Managed domains (external-dns) | not found |
| Host names served | not found |

## Storage

| Class | Provisioner | Default | Claims | Settings |
|---|---|---|---|---|
| standard | rancher.io/local-path | yes | 0 | reclaim Delete, binding WaitForFirstConsumer |

## Components

| Role | Component | Version | Runs as |
|---|---|---|---|
| cni | kindnet | v20260820-69b56db7 | apps/DaemonSet kube-system/kindnet |
| dns | coredns | v1.14.6 | apps/Deployment kube-system/coredns |
| kube-proxy | kube-proxy | v1.37.0 | apps/DaemonSet kube-system/kube-proxy |
| storage | local-path-provisioner | v20260820-69b56db7 | apps/Deployment local-path-storage/local-path-provisioner |

## Where each value was found

| Found | Where |
|---|---|
| DNS upstream /etc/resolv.conf | ConfigMap kube-system/coredns |
| IP family ipv4 | Service default/kubernetes |
| cloud local | the platform classification |
| cluster DNS address 10.96.0.10 | Service kube-system/kube-dns |
| cluster domain cluster.local | ConfigMap kube-system/coredns |
| cluster domain cluster.local | ConfigMap kube-system/kubeadm-config |
| cni kindnet v20260820-69b56db7 | apps/DaemonSet kube-system/kindnet |
| dns coredns v1.14.6 | apps/Deployment kube-system/coredns |
| kube-proxy kube-proxy v1.37.0 | apps/DaemonSet kube-system/kube-proxy |
| kube-proxy mode iptables | ConfigMap kube-system/kube-proxy |
| most pods per node 110 | the nodes (allocatable pods) |
| node addresses within 172.18.0.9/32 | the nodes (internal addresses) |
| node pod range /24 | the nodes (spec.podCIDR) |
| node pod ranges within 10.244.0.0/24 | the nodes (spec.podCIDR) |
| pod network 10.244.0.0/16 | ConfigMap kube-system/kube-proxy |
| pod network 10.244.0.0/16 | ConfigMap kube-system/kubeadm-config |
| pod network 10.244.0.0/16 | apps/DaemonSet kube-system/kindnet |
| service network 10.96.0.0/16 | ConfigMap kube-system/kubeadm-config |
| service network 10.96.0.0/16 | networking.k8s.io/ServiceCIDR kubernetes |
| service network includes 10.96.0.1 | Service default/kubernetes |
| storage local-path-provisioner v20260820-69b56db7 | apps/Deployment local-path-storage/local-path-provisioner |
