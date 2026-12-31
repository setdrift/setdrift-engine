# Restoring shop: EKS steps

For a new cluster on EKS too, these are the EKS settings that are not Kubernetes objects: add-ons, access entries, and the IAM roles ServiceAccounts use (IRSA and Pod Identity). RESTORE.md in the cluster's directory
says when to follow these; on another platform, skip them. Commands run from
the cluster's directory (clusters/shop), like RESTORE.md's. Set these first:

```sh
SRC=fake   # kubeconfig context of shop
DST=<target-context>   # kubeconfig context of the new cluster
DST_CLUSTER=<target-eks-cluster-name>
REGION='<region>'
```


## 1. Cluster settings outside Kubernetes

Add-ons and access entries are EKS settings, not Kubernetes objects. Export
with `--cloud` to have them listed here, or list them on the source:

```sh
aws eks list-addons --region "$REGION" --cluster-name shop
aws eks list-access-entries --region "$REGION" --cluster-name shop
```


## 2. IAM roles for service accounts

**IAM roles for service accounts (IRSA).** These service accounts assume IAM
roles through the cluster's OIDC provider. The new cluster has a different
one, so each role's trust policy must trust it. The commands below replace
the old issuer; to keep the source working too, add a statement instead.

| Service account | Role |
|---|---|
| shop/orders | `arn:aws:iam::000000000000:role/shop-orders` |

```sh
NEW_OIDC=$(aws eks describe-cluster --region "$REGION" --name "$DST_CLUSTER" --query cluster.identity.oidc.issuer --output text | sed 's#^https://##')
aws iam list-open-id-connect-providers | grep -q "$NEW_OIDC" || aws iam create-open-id-connect-provider --url "https://$NEW_OIDC" --client-id-list sts.amazonaws.com
aws iam get-role --role-name shop-orders --query Role.AssumeRolePolicyDocument > shop-orders-trust.json
OLD_OIDC='<source-oidc-issuer-host>' NEW_OIDC="$NEW_OIDC" perl -pi -e 's#\Q$ENV{OLD_OIDC}\E#$ENV{NEW_OIDC}#g' shop-orders-trust.json
aws iam update-assume-role-policy --role-name shop-orders --policy-document file://shop-orders-trust.json
```

**EKS Pod Identity.** Associations are EKS settings, not Kubernetes objects.
Export with `--cloud` to have them listed here, or list them on the source
and create each for the new cluster:

```sh
aws eks list-pod-identity-associations --region "$REGION" --cluster-name shop
```

