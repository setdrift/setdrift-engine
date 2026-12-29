# Choose a comparison

A difference comes from time (a cluster changed) or from location (two clusters are set up differently); each comparison holds one fixed, so you can tell which:

| Command | Answers |
|---|---|
| `setdrift diff <snapshot> prod` | What changed in prod since the snapshot, and who changed it (drift, incidents) |
| `setdrift diff staging prod` | How two clusters differ right now (before a release, [failover readiness](use-case-guides/failover-readiness.md), blue/green, regions) |
| `setdrift verify <export>` | Whether applying the export would change the cluster: is the export right, did the restore work |

Comparing an old export of one cluster with another cluster mixes the two: each difference could be either. `diff` accepts any combination of contexts, snapshots and directories; two contexts is the same as exporting both now and comparing the snapshots.

## What counts as a difference

Both sides are normalized as export reads them, so server defaults, status, controller state, replicas a HorizontalPodAutoscaler sets and Secret values don't show up; Secrets compare by their keys. A value that differs only in each cluster's own name, region or account is shown apart and not counted (`--exit-code` too):

| East | West | Counts? |
|---|---|---|
| `111111111111.dkr.ecr.us-east-1.amazonaws.com/app:v1.4.2` | `222222222222.dkr.ecr.us-west-2.amazonaws.com/app:v1.4.2` | No: only the region and account differ |
| `111111111111.dkr.ecr.us-east-1.amazonaws.com/app:v1.4.2` | `222222222222.dkr.ecr.us-west-2.amazonaws.com/app:v1.4.3` | Yes: the tag differs |
| `arn:aws:sqs:us-east-1:111111111111:east-jobs` | `arn:aws:sqs:us-west-2:222222222222:west-jobs` | No: region, account and cluster name |
| `us-central1-docker.pkg.dev/acme-staging/shop/api:1.0` | `us-east1-docker.pkg.dev/acme-prod/shop/api:1.0` | No: only the region and Google Cloud project differ |
| `/subscriptions/0000…0001/resourceGroups/acme/…/vaults/acme-eastus2` | `/subscriptions/0000…0002/resourceGroups/acme/…/vaults/acme-westus2` | No: only the Azure subscription and region differ |
| `harbor-a.example.com/app:v1.4.2` | `harbor-b.example.com/app:v1.4.2` | Yes: the hosts hold none of the clusters' own values |

The region comes from the cluster's nodes (`topology.kubernetes.io/region`) on any platform, or from the EKS cluster's ARN. The account is the AWS account on EKS, from the cluster's ARN, and the Google Cloud project or the Azure subscription on GKE and AKS, from the nodes' provider IDs. Without permission to list nodes, GKE and AKS snapshots know neither, and values naming them count. When a snapshot is missing its account or region, like one exported with `--from-dir`, SetDrift reads the account and region its ECR image hosts name, if every host names the same ones. AWS's own registries, like AWS Marketplace's and the EKS add-ons', are left out. Those values belong to the registry, not the cluster, so the header shows them as where the side's images come from, like `images from 111111111111.dkr.ecr.us-east-1`. They set aside only each side's own ECR host, wherever it appears. The rest of the value still counts, so an image's tag or digest always does.
