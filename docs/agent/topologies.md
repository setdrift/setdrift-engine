# Topologies

How the agent fits around your clusters, where its snapshots go, when it takes them, and how to run it from a private registry or in an air-gapped cluster. [Install](install.md) covers one cluster with the defaults.

> **To revisit:** this page describes v0.7.0, and its commands pin chart 0.6.1 and its digests until v0.7.0 is released. The release moves every pin, found with the grep in docs/contributing/releasing.md (Move the agent docs' pins).

## One cluster or many

Run one agent per cluster, in a namespace of its own. Two agents in one cluster would fork its snapshot sequence, so the chart runs one replica.

| Clusters | Installs from the SetDrift app | Installs with your own bucket |
|---|---|---|
| One | Add the cluster in SetDrift and run its install | One bucket, one prefix |
| Many | Add each cluster in SetDrift. Each one gets its own enrollment token, and its own install command with its name | One bucket, a prefix per cluster, like `clusters/prod` and `clusters/staging`, and a `clusterName` for each |

Each cluster takes its hourly snapshot at its own point in the hour, worked out from its fingerprint, so a fleet installed in the same minute doesn't snapshot all at once. A snapshot names its cluster by fingerprint, the UID of its `kube-system` namespace, so two clusters with the same `clusterName` are still told apart.

For a fleet that writes to your own bucket, give each cluster's IAM role `s3:PutObject` on its own prefix only, so one cluster can't write over another's snapshots.

```json
{
  "Effect": "Allow",
  "Action": "s3:PutObject",
  "Resource": "arn:aws:s3:::acme-snapshots/clusters/staging/*"
}
```

## Destinations

[`destination.type`](settings.md#destinationtype) sets where snapshots go. Each snapshot is written once, with its signature.

| Destination | `destination.type` | What you set | How the agent signs in |
|---|---|---|---|
| SetDrift, for the beta, by invitation | `ingest` | `ingest.url` and the enrollment token Secret | Mutual TLS 1.3 with a certificate SetDrift issues at enrollment, good for 7 days and renewed when half its life is left |
| Your S3 bucket | `s3` | `s3.bucket`, `s3.region`, `s3.prefix` | The pod's identity, IRSA or EKS Pod Identity, or access keys in a Secret |
| An S3-compatible store, like MinIO | `s3` | The same, with `s3.endpoint` and usually `s3.pathStyle=true` | Access keys in a Secret you name in `s3.credentialsSecret` |
| A directory in the pod, for tests | `dir` | `dir.path` | None |

Azure Blob Storage and Google Cloud Storage aren't destinations yet.

### SetDrift

The agent trades its enrollment token for a certificate, then takes its first snapshot. The token works once, so once the agent is enrolled you can delete its Secret, and the agent keeps running. A token that is wrong, used or expired is logged, and the agent tries again every minute, so put a new token in the Secret and it enrolls. In SetDrift, a new token is at **Clusters**, the cluster, **Agent settings**, then **Agent install**.

An agent whose certificate expired before it could renew it, because it couldn't reach SetDrift for that long, proves it holds its enrolled key and gets a new certificate without a token. If SetDrift refuses that, a new token in the Secret enrolls it again. Either way it keeps its key and sequence, since they're on a PersistentVolumeClaim that outlasts the pod. It replaces its signing key every 90 days, and SetDrift certifies the new one.

The agent also reports its health every minute. SetDrift's answer can ask for one more snapshot, the only thing it can ask for, and the agent takes it at once, at most one a minute. When SetDrift can't take a snapshot, the agent tries again after a wait that doubles from 5 seconds to 2 minutes. When SetDrift answers 429 or 503 with `Retry-After`, the agent waits at least that long, and at most an hour.

### S3 with EKS Pod Identity

Associate the role with the agent's ServiceAccount, and let the agent reach the Pod Identity agent on the node, which the chart's NetworkPolicy blocks otherwise.

```sh
aws eks create-pod-identity-association --cluster-name prod \
  --namespace setdrift --service-account setdrift-agent \
  --role-arn arn:aws:iam::111122223333:role/setdrift-agent
helm install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift --create-namespace \
  --set clusterName=prod \
  --set destination.type=s3 \
  --set s3.bucket=acme-snapshots \
  --set s3.prefix=clusters/prod \
  --set s3.region=us-east-1 \
  --set-json 'networkPolicy.extraEgress=[{"to":[{"ipBlock":{"cidr":"169.254.170.23/32"}}],"ports":[{"port":80,"protocol":"TCP"}]}]'
```

### An S3-compatible store

Create a Secret with the store's keys, and name it. An in-cluster store, like MinIO in the namespace `minio`, needs an egress rule too, since the chart's NetworkPolicy allows only public addresses for the destination.

```sh
kubectl create namespace setdrift
kubectl -n setdrift create secret generic setdrift-agent-s3 \
  --from-literal=AWS_ACCESS_KEY_ID=<access key> --from-literal=AWS_SECRET_ACCESS_KEY=<secret key>
helm install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift \
  --set clusterName=prod \
  --set destination.type=s3 \
  --set s3.bucket=acme-snapshots \
  --set s3.prefix=clusters/prod \
  --set s3.region=us-east-1 \
  --set s3.endpoint=http://minio.minio.svc:9000 \
  --set s3.pathStyle=true \
  --set s3.credentialsSecret=setdrift-agent-s3 \
  --set-json 'networkPolicy.extraEgress=[{"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"minio"}}}],"ports":[{"port":9000,"protocol":"TCP"}]}]'
```

With S3, each snapshot is two objects under `s3.prefix`, `<id>.pb.zst` and `<id>.pb.zst.sig`, and the agent needs only `s3:PutObject` on them. A refused upload stays in the buffer and is tried again, so fixing the bucket's policy lets the buffer drain.

## Schedule

The agent snapshots on events, with an hourly snapshot as a floor.

| Trigger | When | Sent |
|---|---|---|
| Start | When the agent starts. On a fresh agent install from the SetDrift app it's skipped, and the first snapshot comes right after enrollment, logged as `timer` | Always |
| Change | Once the cluster has been quiet for [`capture.settle`](settings.md#capturesettle), 60 seconds, after a change | Only when one of the manifests export writes changed, or a one-off Job ran |
| Hourly | Every [`capture.interval`](settings.md#captureinterval), an hour, at the cluster's own point in the hour | Always, unless a start or change snapshot was sent, or an hourly snapshot was taken, in the 2 minutes before. A snapshot on request doesn't count |
| On request | When someone presses **Trigger snapshot** in SetDrift, or SetDrift asks for one | Always, at most one a minute |

A change is a new or deleted object, or a change to its spec, labels, annotations or owners. Status updates don't count. A change only to the platform's own objects, like AKS reinstalling its add-ons, isn't sent, since export leaves those out. The hourly snapshot records those changes, along with a Kubernetes upgrade or a new node pool.

The cluster's point in the hour comes from a hash of its fingerprint, to the second, so it's the same every hour, through restarts and upgrades. An agent that starts at 12:05 on a cluster whose point is 17:23 past the hour snapshots at 12:05, then 12:17:23, 13:17:23 and so on. Until it can read the fingerprint, it uses its start time's place in the hour, and moves to the cluster's point once it can.

To snapshot more often, set `capture.interval`, like `15m`. To wait longer after a change, set `capture.settle`.

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift --reset-then-reuse-values \
  --set capture.interval=15m
```

## Private registry and air-gapped

The agent's image, and the gatekeeper's, can come from a registry of your own. You need `crane`, `cosign` 3 or later and Helm 3.14 or later. Copy the images by digest, so the copy is the image you verified, and verify the signatures against `ghcr.io` before you copy (see [Verify the images](install.md#verify-the-images)). A digest is the hash of the image's content, so the same digest in your registry is the same image.

```sh
crane copy ghcr.io/setdrift/agent@sha256:06742fb476768c627e17fc79ddbcbf69c38c96b46f8a0d0bd94922113a967b00 registry.acme.example.com/setdrift/agent:v0.6.1
crane copy ghcr.io/setdrift/gatekeeper@sha256:8dee4cffed82ae7e51441646a07e54c3d13af59e241fb6b9e02835ba01f96f16 registry.acme.example.com/setdrift/gatekeeper:v0.1.1
helm pull oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1
helm push setdrift-agent-0.6.1.tgz oci://registry.acme.example.com/charts
```

Then install from your registry, with the images by digest. This is the guarded install from the SetDrift app, so it runs both images. Put the enrollment token in the cluster first, with the token command in the Values file tab of the [Guarded install from the SetDrift app](install.md#guarded-install-from-the-setdrift-app). For an install with your own bucket, leave out the `gatekeeper` and `topology` lines and set the S3 values as in [Install](install.md#agent-install-with-your-own-bucket).

```sh
kubectl get --raw /openid/v1/jwks > service-account-keys.json
helm install setdrift-agent oci://registry.acme.example.com/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift \
  --set image.repository=registry.acme.example.com/setdrift/agent \
  --set image.digest=sha256:06742fb476768c627e17fc79ddbcbf69c38c96b46f8a0d0bd94922113a967b00 \
  --set gatekeeper.image.repository=registry.acme.example.com/setdrift/gatekeeper \
  --set gatekeeper.image.digest=sha256:8dee4cffed82ae7e51441646a07e54c3d13af59e241fb6b9e02835ba01f96f16 \
  --set clusterName=prod \
  --set destination.type=ingest \
  --set ingest.url=https://ingest.setdrift.io \
  --set buffer.persistence.enabled=true \
  --set topology=split \
  --set-file gatekeeper.serviceAccountKeys=service-account-keys.json
```

The chart has no `imagePullSecrets` value, so the nodes must be able to pull from your registry on their own, as EKS nodes pull from ECR with their node role, AKS from an attached ACR, and GKE from Artifact Registry with the node's service account.

In an air-gapped cluster, use an install with your own bucket, with an S3-compatible store the cluster can reach, as in [An S3-compatible store](#an-s3-compatible-store). The installs from the SetDrift app need HTTPS to `ingest.setdrift.io`. The agent reads a proxy from `HTTPS_PROXY` for SetDrift, but the chart has no value to set one.

> **To revisit:** the private registry and Pod Identity blocks weren't run here. The chart has no imagePullSecrets or proxy value, which a private registry with pull secrets or a proxied cluster needs.
