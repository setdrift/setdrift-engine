# Translated for EKS

Written by `setdrift translate`: this export's generic set, from AKS, with what EKS reads differently rewritten. The generic set itself is unchanged. Apply this directory on EKS with `kubectl apply --server-side -k .`, and check it with `setdrift verify`.

## What changed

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

## Before you apply

- ZONE REDUNDANCY BY HAND: StorageClass default keeps its disks in several zones (StandardSSD_ZRS), and its claims move to the target profile's class gp3. Check gp3 keeps disks in several zones, or replicate the data yourself
- ServiceAccount shop/orders gets AWS identity arn:aws:iam::123456789012:role/shop-orders from the target profile: have it trust the new cluster's OIDC issuer for this ServiceAccount before its Pods start
- Service shop/web is an internal load balancer on EKS; its address will be new, so point DNS and clients at it

## Decisions

translate-decisions.yaml has the features with no 1:1 equivalent on EKS and the choice for each.

- `zone-redundancy/default`: multi-az
