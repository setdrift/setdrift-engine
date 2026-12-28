# Translated for EKS

Written by `setdrift translate`: this export's generic set, from AKS, with what EKS reads differently rewritten. The generic set itself is unchanged. Apply this directory on EKS with `kubectl apply --server-side -k .`, and check it with `setdrift verify`.

## What changed

- **Deployment shop/web**
  - node pool label kubernetes.azure.com/agentpool=userpool becomes eks.amazonaws.com/nodegroup=shop-ng, the target profile's map.nodePools
- **PersistentVolumeClaim shop/data**
  - its class default moves to the target profile's gp3
- **PersistentVolumeClaim shop/uploads**
  - its class azurefile moves to the target profile's efs-sc
- **Service shop/web**
  - load balancer class service.k8s.aws/nlb added: EKS's load balancer controller serves it
  - internal load balancer (service.beta.kubernetes.io/azure-load-balancer-internal: true), written explicitly for EKS
- **ServiceAccount shop/orders**
  - its identity is arn:aws:iam::123456789012:role/shop-orders, AWS's, as the target profile's map says
- **StorageClass azurefile**
  - left out: the target profile's shared-file class is efs-sc, which the target already has, so this class's claims move to it
- **StorageClass default**
  - left out: the target profile's map moves its claims to gp3, which the target already has

## Defaults you inherit

What a new EKS cluster does on its own, for anything this translation doesn't set and for what you add later.

| Setting | On EKS |
|---|---|
| Default StorageClass | none, EKS clusters mark no class default |
| Load balancer exposure, for a Service that doesn't say | internal, with its class `service.k8s.aws/nlb` |
| Ingress exposure, for one that doesn't say | internal |
| NetworkPolicy enforcement | off until you turn on the VPC CNI's network policy agent: on the VPC CNI add-on, set enableNetworkPolicy to "true" in its configuration; on EKS Auto Mode, create the ConfigMap amazon-vpc-cni in kube-system with enable-network-policy-controller: "true" |
| Pod addresses | from the node network |
| Service range | 10.100.0.0/16 or 172.20.0.0/16 |

## Before you apply

- ZONE REDUNDANCY BY HAND: StorageClass default keeps its disks in several zones (StandardSSD_ZRS), and its claims move to the target profile's class gp3. Check gp3 keeps disks in several zones, or replicate the data yourself
- ServiceAccount shop/orders gets AWS identity arn:aws:iam::123456789012:role/shop-orders from the target profile: have it trust the new cluster's OIDC issuer for this ServiceAccount before its Pods start
- Service shop/web is an internal load balancer on EKS; its address will be new, so point DNS and clients at it
- the load balancer idle timeout default changes for shop/web, which set none. On AKS its Azure load balancer closes an idle TCP connection after 4 minutes; on EKS a Classic Load Balancer or an ALB closes an idle connection after 60 seconds, an NLB's TCP listener after 350 seconds. If a client holds a connection idle for longer, set it on EKS with service.beta.kubernetes.io/aws-load-balancer-listener-attributes.TCP-<port>: tcp.idle_timeout.seconds=<seconds> for an NLB, or service.beta.kubernetes.io/aws-load-balancer-connection-idle-timeout: <seconds> for a Classic Load Balancer

## Decisions

translate-decisions.yaml has the features with no 1:1 equivalent on EKS and the choice for each.

- `zone-redundancy/default`: multi-az
