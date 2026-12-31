# Translated for EKS

Written by `setdrift translate`: this export's generic set, from a cluster on no known cloud, with what EKS reads differently rewritten. The generic set itself is unchanged. Apply this directory on EKS with `kubectl apply --server-side -k .`, and check it with `setdrift verify`.

## Defaults you inherit

What a new EKS cluster does on its own, for anything this translation doesn't set and for what you add later.

| Setting | On EKS |
|---|---|
| Default StorageClass | none, EKS clusters mark no class default |
| Load balancer exposure, for a Service that doesn't say | internal, with its class `eks.amazonaws.com/nlb` |
| Ingress exposure, for one that doesn't say | internal |
| NetworkPolicy enforcement | off until you turn on the VPC CNI's network policy agent: on the VPC CNI add-on, set enableNetworkPolicy to "true" in its configuration; on EKS Auto Mode, create the ConfigMap amazon-vpc-cni in kube-system with enable-network-policy-controller: "true" |
| Pod addresses | from the node network |

## Network ranges

The source's ranges are pods 10.244.0.0/16 and Services 10.96.0.0/16. Its nodes are in 172.18.0.8/32. The choice is **keep**.

| Range | The target is created with | Flag |
|---|---|---|
| Pods | addresses from the node network | none |
| Services | 10.96.0.0/16 | `--service-ipv4-cidr` |

### Outside the cluster

These name the source's ranges and don't move with the cluster. Check each:

- Firewall rules and security groups that allow the node, pod or Service ranges
- Network peering, VPN and private links to other networks, whose routes name the ranges
- Allowlists in databases, APIs and SaaS services that name the cluster's outbound addresses
- DNS records and monitoring that point at node or load balancer addresses

## Before you apply

- the source's pod range 10.244.0.0/16 can't be kept: EKS pods take addresses from the node network, so pod addresses will change

## Decisions

translate-decisions.yaml has the features with no 1:1 equivalent on EKS and the choice for each.

- `network/ranges`: keep (the default)
