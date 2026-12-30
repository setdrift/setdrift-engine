# Install

Each install is one block to copy and run, in a terminal where `kubectl` points at the cluster. [Choose an install](index.md#choose-an-install) compares them. Every block installs the release `setdrift-agent` in the namespace `setdrift`, names the cluster `prod`, and pins chart 0.6.1. Change `prod` to your cluster's name, and see [Settings](settings.md) for anything else.

> **To revisit:** this page describes v0.7.0, and its commands pin chart 0.6.1 and its digests until v0.7.0 is released. The release moves every pin, found with the grep in docs/contributing/releasing.md (Move the agent docs' pins).

| Install | Destination | `topology` | Section |
|---|---|---|---|
| Guarded install from the SetDrift app | SetDrift | `split` | [Guarded install from the SetDrift app](#guarded-install-from-the-setdrift-app) |
| Agent install from the SetDrift app | SetDrift | `single` | [Agent install from the SetDrift app](#agent-install-from-the-setdrift-app) |
| Guarded install with your own bucket | Your S3 bucket | `single`, with the guardrails | [Guarded install with your own bucket](#guarded-install-with-your-own-bucket) |
| Agent install with your own bucket | Your S3 bucket | `single` | [Agent install with your own bucket](#agent-install-with-your-own-bucket) |

## Guarded install from the SetDrift app

A collector reads the cluster and can reach only the API server and the gatekeeper. The gatekeeper doesn't read the cluster, checks every snapshot, and is the only pod that reaches SetDrift.

| You need | How to check |
|---|---|
| A SetDrift beta invitation | You can sign in at [app.setdrift.io](https://app.setdrift.io) |
| An enrollment token | In SetDrift, add the cluster at **Clusters**, then **Add cluster**. It's shown once, works once, and expires an hour after you create the cluster |
| A network plugin that enforces NetworkPolicy | Cilium, Calico, GKE Dataplane V2, or EKS with its network policy controller on. The collector checks it before it reads anything, and stops if it isn't enforced |
| bash, `kubectl` and Helm 3.14 or later | `helm version` |

On EKS, turn the network policy controller on first.

```sh
kubectl apply -f - <<'YAML'
apiVersion: v1
kind: ConfigMap
metadata:
  name: amazon-vpc-cni
  namespace: kube-system
data:
  enable-network-policy-controller: "true"
YAML
```

<!-- tabs -->
#### Helm

SetDrift shows this command with your cluster's name in it. It asks for the enrollment token with the terminal's echo off, puts it in a Secret, saves the cluster's ServiceAccount signing keys for the gatekeeper, and installs the chart.

```sh
bash -c 'set -euo pipefail
printf "Paste the enrollment token from SetDrift, then press Enter. It will not show: " >&2
IFS= read -rs token; echo >&2
[ -n "$token" ] || { echo "No enrollment token was pasted." >&2; exit 1; }
kubectl apply --server-side --force-conflicts -f - >/dev/null <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: setdrift
  labels:
    app.kubernetes.io/managed-by: setdrift-agent
    app.kubernetes.io/name: setdrift-agent
EOF
kubectl apply --server-side --force-conflicts -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: setdrift-agent-enrollment
  namespace: setdrift
  labels:
    app.kubernetes.io/managed-by: setdrift-agent
    app.kubernetes.io/name: setdrift-agent
stringData:
  token: "$token"
EOF
unset token
keys=$(mktemp); trap "rm -f $keys" EXIT
kubectl get --raw /openid/v1/jwks >"$keys"
helm upgrade --install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift \
  --set clusterName=prod \
  --set destination.type=ingest \
  --set ingest.url=https://ingest.setdrift.io \
  --set buffer.persistence.enabled=true \
  --set topology=split \
  --set-file gatekeeper.serviceAccountKeys="$keys"
'
```

#### Values file

Put the enrollment token in the cluster first. This asks for it, like the Helm tab does.

```sh
bash -c 'set -euo pipefail
printf "Paste the enrollment token from SetDrift, then press Enter. It will not show: " >&2
IFS= read -rs token; echo >&2
[ -n "$token" ] || { echo "No enrollment token was pasted." >&2; exit 1; }
kubectl apply --server-side --force-conflicts -f - >/dev/null <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: setdrift
  labels:
    app.kubernetes.io/managed-by: setdrift-agent
    app.kubernetes.io/name: setdrift-agent
EOF
kubectl apply --server-side --force-conflicts -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: setdrift-agent-enrollment
  namespace: setdrift
  labels:
    app.kubernetes.io/managed-by: setdrift-agent
    app.kubernetes.io/name: setdrift-agent
stringData:
  token: "$token"
EOF
unset token
'
```

Save this as `values.yaml`.

```yaml
clusterName: prod
destination:
  type: ingest
ingest:
  url: https://ingest.setdrift.io
buffer:
  persistence:
    enabled: true
topology: split
```

Then install with it.

```sh
kubectl get --raw /openid/v1/jwks > service-account-keys.json
helm upgrade --install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift -f values.yaml \
  --set-file gatekeeper.serviceAccountKeys=service-account-keys.json
```

#### Argo CD

Argo CD renders the chart without a cluster, so it can't look up three things the Helm tab finds on its own. Print them first.

```sh
kubectl get --raw /openid/v1/jwks
kubectl get endpointslice kubernetes -n default -o jsonpath='{range .endpoints[*].addresses[*]}{@}/32{"\n"}{end}'
kubectl get service kubernetes -n default -o jsonpath='{.spec.clusterIP}/32{"\n"}'
kubectl get crd -o jsonpath='{range .items[*]}{.spec.group}{"\n"}{end}' | sort -u
```

The first is the cluster's public ServiceAccount signing keys. The next two are the API server's addresses, which the collector may reach. On EKS, use the cluster's subnet CIDRs instead, since an EKS upgrade replaces the API server's addresses (see [`networkPolicy.apiServer.cidrs`](settings.md#networkpolicyapiservercidrs)). The last is every CRD group in the cluster.

Put the enrollment token in the cluster with the token command from the Values file tab, never in Git. Argo CD pulls the chart from `ghcr.io` as an OCI Helm repository, so add one.

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: setdrift-charts
  namespace: argocd
  labels:
    argocd.argoproj.io/secret-type: repository
stringData:
  type: helm
  name: setdrift
  url: ghcr.io/setdrift/charts
  enableOCI: "true"
```

Then add the Application, with what you printed.

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: setdrift-agent
  namespace: argocd
spec:
  project: default
  destination:
    server: https://kubernetes.default.svc
    namespace: setdrift
  source:
    repoURL: ghcr.io/setdrift/charts
    chart: setdrift-agent
    targetRevision: 0.6.1
    helm:
      releaseName: setdrift-agent
      valuesObject:
        clusterName: prod
        destination:
          type: ingest
        ingest:
          url: https://ingest.setdrift.io
        buffer:
          persistence:
            enabled: true
            size: 314Mi
        topology: split
        gatekeeper:
          serviceAccountKeys: '{"keys":[{"use":"sig","kty":"RSA","kid":"...","alg":"RS256","n":"...","e":"AQAB"}]}'
        networkPolicy:
          apiServer:
            cidrs:
              - 172.18.0.10/32
              - 10.96.0.1/32
        rbac:
          extraApiGroups:
            - shop.acme.example.com
            - cilium.io
  syncPolicy:
    automated: {}
```

If every CRD group in the cluster is in [`rbac.renderedGroups`](settings.md#rbacrenderedgroups), set `rbac.renderedGroupsOnly: true` in place of `extraApiGroups`. When the cluster rotates its signing keys, update `serviceAccountKeys`.
<!-- /tabs -->

> **To revisit:** the Argo CD tabs were rendered with `helm template` and applied to a kind cluster, as Argo CD would, but not run in Argo CD itself.

### Check it worked

Both pods are running and ready.

```sh
kubectl -n setdrift get pods
```

```text
NAME                                         READY   STATUS    RESTARTS   AGE
setdrift-agent-d97f449b9-xmg4j               1/1     Running   0          30s
setdrift-agent-gatekeeper-6bd4466847-mqblf   1/1     Running   0          30s
```

The collector found its NetworkPolicy enforced, and checked its permissions. The gatekeeper enrolled and forwards each snapshot.

```sh
kubectl -n setdrift logs deploy/setdrift-agent | grep -E 'NetworkPolicy|permissions|sent'
kubectl -n setdrift logs deploy/setdrift-agent-gatekeeper | grep -E 'enrolled|forwarded'
```

In SetDrift, the cluster's checklist shows **Agent enrolled**, then the first snapshot, then its findings. If it stalls, see [Troubleshooting](troubleshooting.md).

## Agent install from the SetDrift app

One pod reads the cluster and sends signed snapshots to SetDrift. It runs on any cluster.

| You need | How to check |
|---|---|
| A SetDrift beta invitation | You can sign in at [app.setdrift.io](https://app.setdrift.io) |
| An enrollment token | In SetDrift, add the cluster at **Clusters**, then **Add cluster**. It's shown once, works once, and expires an hour after you create the cluster |
| bash, `kubectl` and Helm 3.14 or later | `helm version` |

<!-- tabs -->
#### Helm

```sh
bash -c 'set -euo pipefail
printf "Paste the enrollment token from SetDrift, then press Enter. It will not show: " >&2
IFS= read -rs token; echo >&2
[ -n "$token" ] || { echo "No enrollment token was pasted." >&2; exit 1; }
kubectl apply --server-side --force-conflicts -f - >/dev/null <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: setdrift
  labels:
    app.kubernetes.io/managed-by: setdrift-agent
    app.kubernetes.io/name: setdrift-agent
EOF
kubectl apply --server-side --force-conflicts -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: setdrift-agent-enrollment
  namespace: setdrift
  labels:
    app.kubernetes.io/managed-by: setdrift-agent
    app.kubernetes.io/name: setdrift-agent
stringData:
  token: "$token"
EOF
unset token
helm upgrade --install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift \
  --set clusterName=prod \
  --set destination.type=ingest \
  --set ingest.url=https://ingest.setdrift.io \
  --set buffer.persistence.enabled=true
'
```

#### Values file

Put the enrollment token in the cluster with the token command from the Values file tab of the [Guarded install from the SetDrift app](#guarded-install-from-the-setdrift-app). Save this as `values.yaml`.

```yaml
clusterName: prod
destination:
  type: ingest
ingest:
  url: https://ingest.setdrift.io
buffer:
  persistence:
    enabled: true
```

Then install with it.

```sh
helm upgrade --install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift -f values.yaml
```

#### Argo CD

Put the enrollment token in the cluster with the token command, and add the repository Secret, both from the tabs of the [Guarded install from the SetDrift app](#guarded-install-from-the-setdrift-app). List the cluster's CRD groups for `rbac.extraApiGroups`.

```sh
kubectl get crd -o jsonpath='{range .items[*]}{.spec.group}{"\n"}{end}' | sort -u
```

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: setdrift-agent
  namespace: argocd
spec:
  project: default
  destination:
    server: https://kubernetes.default.svc
    namespace: setdrift
  source:
    repoURL: ghcr.io/setdrift/charts
    chart: setdrift-agent
    targetRevision: 0.6.1
    helm:
      releaseName: setdrift-agent
      valuesObject:
        clusterName: prod
        destination:
          type: ingest
        ingest:
          url: https://ingest.setdrift.io
        buffer:
          persistence:
            enabled: true
            size: 314Mi
        rbac:
          extraApiGroups:
            - shop.acme.example.com
            - cilium.io
  syncPolicy:
    automated: {}
```
<!-- /tabs -->

### Check it worked

The pod is running, and its log has `permissions checked`, `enrolled`, then a `snapshot` and a `sent` line for each snapshot.

```sh
kubectl -n setdrift get pods
kubectl -n setdrift logs deploy/setdrift-agent
```

In SetDrift, the cluster's checklist shows **Agent enrolled**, then the first snapshot, then its findings.

## Guarded install with your own bucket

One pod sends snapshots to your S3 bucket, with three guardrails you control. You verify the image and the chart and install them by digest, so a moved tag can't change what runs. The agent's ClusterRole comes from a file you read and apply. An admission policy refuses any image in the `setdrift` namespace you didn't approve, and any binding that names the agent other than its own. [Permissions](permissions.md) explains each one.

| You need | How to check |
|---|---|
| Kubernetes 1.30 or later, for ValidatingAdmissionPolicy | `kubectl version` |
| An S3 bucket | `aws s3 ls s3://acme-snapshots` |
| An IAM role the agent's ServiceAccount, `setdrift/setdrift-agent`, can assume with IRSA, allowed `s3:PutObject` under its prefix | The policy below |
| `cosign` 3 or later, `curl`, `kubectl`, and Helm 3.17 or later, or Helm 4 | `cosign version` |

The role needs only this permission.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": "s3:PutObject",
      "Resource": "arn:aws:s3:::acme-snapshots/clusters/prod/*"
    }
  ]
}
```

<!-- tabs -->
#### Helm

The digests are release 0.6.1's. [Verify the images](#verify-the-images) shows how to find them for another release.

```sh
AGENT_DIGEST=sha256:06742fb476768c627e17fc79ddbcbf69c38c96b46f8a0d0bd94922113a967b00
CHART_DIGEST=sha256:0ff77b927ab2e5f7feceb59f2af5a4655e85becfbbdc778f2c71a84d0102dfde
cosign verify ghcr.io/setdrift/agent@$AGENT_DIGEST \
  --certificate-identity https://github.com/setdrift/setdrift-engine/.github/workflows/release.yaml@refs/tags/v0.6.1 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com > /dev/null
cosign verify ghcr.io/setdrift/charts/setdrift-agent@$CHART_DIGEST \
  --certificate-identity https://github.com/setdrift/setdrift-engine/.github/workflows/chart.yaml@refs/tags/v0.6.1 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com > /dev/null
curl -fsSLO https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.6.1/deploy/agent/rbac.yaml
curl -fsSLO https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.6.1/deploy/agent/admission-policy.yaml
sed -i.bak "s/sha256:0\{64\}/$AGENT_DIGEST/" admission-policy.yaml
kubectl create namespace setdrift
kubectl apply -f rbac.yaml -f admission-policy.yaml
helm install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent@$CHART_DIGEST \
  --namespace setdrift \
  --set image.digest=$AGENT_DIGEST \
  --set rbac.create=false \
  --set clusterName=prod \
  --set destination.type=s3 \
  --set s3.bucket=acme-snapshots \
  --set s3.prefix=clusters/prod \
  --set s3.region=us-east-1 \
  --set 'serviceAccount.annotations.eks\.amazonaws\.com/role-arn=arn:aws:iam::111122223333:role/setdrift-agent'
```

Read `rbac.yaml` and `admission-policy.yaml` before you apply them. The ClusterRole in `rbac.yaml` reads the common custom resource groups in [`rbac.renderedGroups`](settings.md#rbacrenderedgroups). Add your own CRDs' groups to its second rule, from `kubectl get crd -o jsonpath='{range .items[*]}{.spec.group}{"\n"}{end}' | sort -u`, or each snapshot names them in an `UNREAD_GROUPS` finding.

#### Argo CD

Verify the digests and download the two files as in the Helm tab, set the digest in `admission-policy.yaml`, and commit both files to the repository Argo CD syncs, in an Application of their own that syncs before the agent's. Add the repository Secret from the Argo CD tab of the [Guarded install from the SetDrift app](#guarded-install-from-the-setdrift-app), then this Application.

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: setdrift-agent
  namespace: argocd
spec:
  project: default
  destination:
    server: https://kubernetes.default.svc
    namespace: setdrift
  source:
    repoURL: ghcr.io/setdrift/charts
    chart: setdrift-agent
    targetRevision: 0.6.1
    helm:
      releaseName: setdrift-agent
      valuesObject:
        clusterName: prod
        image:
          digest: sha256:06742fb476768c627e17fc79ddbcbf69c38c96b46f8a0d0bd94922113a967b00
        rbac:
          create: false
        destination:
          type: s3
        s3:
          bucket: acme-snapshots
          prefix: clusters/prod
          region: us-east-1
        serviceAccount:
          annotations:
            eks.amazonaws.com/role-arn: arn:aws:iam::111122223333:role/setdrift-agent
  syncPolicy:
    automated: {}
    syncOptions:
      - CreateNamespace=true
```

Argo CD pins the chart by version, not digest. The image digest and the admission policy still hold what runs to the image you verified.
<!-- /tabs -->

### Check it worked

The agent checked its permissions and took a snapshot.

```sh
kubectl -n setdrift logs deploy/setdrift-agent | grep -E 'permissions checked|snapshot|sent'
```

A pod with an image you didn't approve is refused in the `setdrift` namespace.

```sh
kubectl -n setdrift run probe --restart=Never --image=ghcr.io/setdrift/agent:v0.6.1
```

```text
Error from server (Forbidden): pods "probe" is forbidden: ValidatingAdmissionPolicy 'setdrift-agent-images' with binding 'setdrift-agent-images' denied request: only approved SetDrift agent images run in the setdrift namespace, by digest; not approved: ghcr.io/setdrift/agent:v0.6.1
```

A binding that names the agent is refused too.

```sh
kubectl create clusterrolebinding acme-admin --clusterrole=cluster-admin --serviceaccount=setdrift:setdrift-agent
```

```text
error: failed to create clusterrolebinding: clusterrolebindings.rbac.authorization.k8s.io "acme-admin" is forbidden: ValidatingAdmissionPolicy 'setdrift-agent-rbac' with binding 'setdrift-agent-rbac' denied request: ClusterRoleBinding acme-admin names the SetDrift agent; only the chart binding setdrift-agent may, to the ClusterRole setdrift-agent, so the agent never gets more than reads
```

Then compare two snapshots from the bucket, as in the [Agent install with your own bucket](#agent-install-with-your-own-bucket).

## Agent install with your own bucket

One pod sends signed snapshots to your S3 bucket. This block is for EKS with IRSA. For EKS Pod Identity, an S3-compatible store or access keys, see [Destinations](topologies.md#destinations).

| You need | How to check |
|---|---|
| An S3 bucket | `aws s3 ls s3://acme-snapshots` |
| An IAM role the agent's ServiceAccount, `setdrift/setdrift-agent`, can assume with IRSA, allowed `s3:PutObject` under its prefix | The policy in the [Guarded install with your own bucket](#guarded-install-with-your-own-bucket) |
| `kubectl` and Helm 3.14 or later | `helm version` |

<!-- tabs -->
#### Helm

```sh
helm install setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift --create-namespace \
  --set clusterName=prod \
  --set destination.type=s3 \
  --set s3.bucket=acme-snapshots \
  --set s3.prefix=clusters/prod \
  --set s3.region=us-east-1 \
  --set 'serviceAccount.annotations.eks\.amazonaws\.com/role-arn=arn:aws:iam::111122223333:role/setdrift-agent'
```

#### Argo CD

Add the repository Secret from the Argo CD tab of the [Guarded install from the SetDrift app](#guarded-install-from-the-setdrift-app), and list the cluster's CRD groups for `rbac.extraApiGroups`.

```sh
kubectl get crd -o jsonpath='{range .items[*]}{.spec.group}{"\n"}{end}' | sort -u
```

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: setdrift-agent
  namespace: argocd
spec:
  project: default
  destination:
    server: https://kubernetes.default.svc
    namespace: setdrift
  source:
    repoURL: ghcr.io/setdrift/charts
    chart: setdrift-agent
    targetRevision: 0.6.1
    helm:
      releaseName: setdrift-agent
      valuesObject:
        clusterName: prod
        destination:
          type: s3
        s3:
          bucket: acme-snapshots
          prefix: clusters/prod
          region: us-east-1
        serviceAccount:
          annotations:
            eks.amazonaws.com/role-arn: arn:aws:iam::111122223333:role/setdrift-agent
        rbac:
          extraApiGroups:
            - shop.acme.example.com
            - cilium.io
  syncPolicy:
    automated: {}
    syncOptions:
      - CreateNamespace=true
```
<!-- /tabs -->

### Check it worked

The agent logs `permissions checked`, `started`, then a `snapshot` and a `sent` line for each snapshot.

```sh
kubectl -n setdrift logs deploy/setdrift-agent
```

Change a Deployment, and a new `snapshot` line follows within about two minutes. Then compare two snapshots from the bucket. `diff` checks each one's signature first.

```sh
aws s3 ls s3://acme-snapshots/clusters/prod/
aws s3 cp s3://acme-snapshots/clusters/prod/ snapshots/ --recursive
setdrift diff snapshots/<older-id>.pb.zst snapshots/<newer-id>.pb.zst
```

## Verify the images

Every image and chart SetDrift releases is signed with cosign, keyless, by the GitHub workflow that built it. Find a release's digests, check each signature, then install by digest, as the [Guarded install with your own bucket](#guarded-install-with-your-own-bucket) does. This works for any install.

| You need | How to check |
|---|---|
| `crane`, to find an image's digest and to copy images | `crane version` |
| `cosign` 3 or later | `cosign version` |
| Helm 3.14 or later (3.17 or later, or Helm 4, to install by digest) | `helm version` |

```sh
helm pull oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1
crane digest ghcr.io/setdrift/agent:v0.6.1
crane digest ghcr.io/setdrift/gatekeeper:v0.1.1
```

`helm pull` prints the chart's digest, and `crane digest` an image's. The gatekeeper's digest is also the chart's default, in [`gatekeeper.image.digest`](settings.md#gatekeeperimagedigest).

| What | Signed by | `--certificate-identity` |
|---|---|---|
| `ghcr.io/setdrift/agent` | The engine's release workflow | `https://github.com/setdrift/setdrift-engine/.github/workflows/release.yaml@refs/tags/v0.6.1` |
| `ghcr.io/setdrift/charts/setdrift-agent` | The chart workflow | `https://github.com/setdrift/setdrift-engine/.github/workflows/chart.yaml@refs/tags/v0.6.1` |
| `ghcr.io/setdrift/gatekeeper` | The gatekeeper's release workflow, on its own tags | `https://github.com/setdrift/setdrift-engine/.github/workflows/release-gatekeeper.yaml@refs/tags/gatekeeper-v0.1.1` |

```sh
cosign verify ghcr.io/setdrift/gatekeeper@sha256:8dee4cffed82ae7e51441646a07e54c3d13af59e241fb6b9e02835ba01f96f16 \
  --certificate-identity https://github.com/setdrift/setdrift-engine/.github/workflows/release-gatekeeper.yaml@refs/tags/gatekeeper-v0.1.1 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Use cosign 3 or later. The signatures are in Sigstore's newer bundle format, and cosign 2 reports `no signatures found`. To pin the installs from the SetDrift app, add `--set image.digest=<agent digest>` to the helm command. The gatekeeper is pinned by digest already.

## Sizing

The defaults fit a cluster of up to about 6,000 objects your organization owns, leaving plenty of headroom. They come from a test on a heavy made-up cluster with large CRDs, large ConfigMaps and 4 Pods for every 10 objects. [test/e2e/sizing](https://github.com/setdrift/setdrift-engine/tree/main/test/e2e/sizing) has the method and every result.

| Container | CPU request | CPU limit | Memory request | Memory limit |
|---|---|---|---|---|
| The agent, or the collector in the Guarded install from the SetDrift app | `100m` | `300m` | `96Mi` | `960Mi` |
| The gatekeeper | `50m` | `150m` | `32Mi` | `576Mi` |

A snapshot runs once an hour. At 10,000 objects, a snapshot in an install without a gatekeeper took about 35 seconds with the agent at its default CPU limit of 300m. In the Guarded install from the SetDrift app, which runs a gatekeeper, it took about 100 seconds with the gatekeeper at its default CPU limit of 150m and the collector at its default of 300m. A CPU limit only makes a snapshot slower. It never makes one fail.

### Count your objects

SetDrift has no command that counts for you yet, so this one is approximate. It counts what [`setdrift export`](../cli/commands/) would pick, in namespaces and cluster-scoped, except Secrets, so it never reads one. It also leaves out Pods a controller made and anything else that has an owner, the platform's namespaces, and the defaults Kubernetes makes. Pods you made without a controller count. On the test cluster it gave 10,037 where the snapshot held 10,061. It needs permission to list objects in every namespace and cluster-wide.

```sh
skip='^(secrets|replicasets\.apps|controllerrevisions\.apps|events|events\.events\.k8s\.io|endpoints|endpointslices\.discovery\.k8s\.io|leases\.coordination\.k8s\.io|nodes|componentstatuses|csinodes\.storage\.k8s\.io|volumeattachments\.storage\.k8s\.io|csistoragecapacities\.storage\.k8s\.io|certificatesigningrequests\.certificates\.k8s\.io|clustertrustbundles\.certificates\.k8s\.io|ipaddresses\.networking\.k8s\.io|servicecidrs\.networking\.k8s\.io)$|metrics\.k8s\.io'
cols='NS:.metadata.namespace,KIND:.kind,NAME:.metadata.name,OWNER:.metadata.ownerReferences[0].kind,DEFAULT:.metadata.labels.kubernetes\.io/bootstrapping,AUTO:.metadata.labels.kube-aggregator\.kubernetes\.io/automanaged,APF:.metadata.annotations.apf\.kubernetes\.io/autoupdate-spec'
for namespaced in true false; do
  kubectl get "$(kubectl api-resources --verbs=list --namespaced=$namespaced -o name | grep -Ev "$skip" | paste -sd, -)" -A --no-headers -o custom-columns="$cols"
done | awk '$1 !~ /^(kube-system|kube-public|kube-node-lease|gmp-system|gmp-public|aks-istio-system|gke-managed-.*)$/ && $4 == "<none>" && $5 $6 $7 == "<none><none><none>" &&
  $3 !~ /^system[:-]/ && $3 != "kube-root-ca.crt" && !($2 == "ServiceAccount" && $3 == "default") && !($2 == "Namespace" && $3 ~ /^(default|kube-.*|gmp-.*|gke-managed-.*)$/)' |
  wc -l
```

### Up to about 6,000 objects

The defaults fit, so change nothing. Each container's Go soft limit is 90% of its memory limit, read from the limit itself. At 10,000 objects it held the agent's peak to 882 MiB under the 960Mi limit, with no slowdown. Past 6,000 that leaves less headroom than we want, so raise the limit as below.

### Above about 6,000 objects

Give the agent 160Mi of memory limit for every 1,000 objects, rounded up to a multiple of 32Mi. Leave the request at 96Mi and CPU as it is.

| Objects | Memory limit |
|---|---|
| 6,000 | 960Mi (the default) |
| 8,000 | 1280Mi |
| 10,000 | 1600Mi |
| 12,000 | 1920Mi |
| 15,000 | 2400Mi |

Where 160Mi comes from. In the test, the agent's working set grew by about 0.11 MiB for each object (259 MiB at 2,801 objects, 583 MiB at 5,221, 1,075 MiB at 10,061). The limit adds 25% for headroom and 15% for clusters that differ from the test, so 0.11 × 1.44 rounds to 0.16 MiB per object.

CPU only changes how long a snapshot takes, so raise it only if that's too slow for you. At 10,000 objects in an install without a gatekeeper, a snapshot took about 35 seconds with the agent at its default CPU limit of 300m. In the Guarded install from the SetDrift app it took about 100 seconds with the gatekeeper at its default CPU limit of 150m, and the gatekeeper spent most of that time checking every object. So in the Guarded install from the SetDrift app, raising the collector's CPU limit alone won't speed a snapshot up much. Raise the gatekeeper's CPU limit too. With the gatekeeper's CPU limit at 750m and the collector's at 1 CPU, the snapshot took about 25 seconds.

### Check a cluster with large objects

If your cluster has unusually large objects, like large ConfigMaps or CRDs, measure the agent's memory before you pick a limit. Under its current limit the Go soft limit holds the agent's memory down, so a measurement there reads low. These steps use the acme cluster, which has 15,000 objects, so its table value is 2400Mi.

1. Raise the agent's memory limit to twice the table value or 2Gi, whichever is bigger. For acme that's 4800Mi.

   <!-- release: set --version to the v0.7.0 chart -->
   ```sh
   helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
     --namespace setdrift --reset-then-reuse-values --wait \
     --set resources.limits.memory=4800Mi
   ```

   The upgrade restarts the agent, and `--wait` makes helm return once the new pod is running. The agent takes a snapshot as soon as it starts. That's the snapshot you measure, so you don't wait for the hourly one. If you install by digest, change the first line as in [Raise the defaults](#raise-the-defaults).

2. Watch the agent's memory while that snapshot runs. This prints it every 5 seconds and stops by itself once the agent logs `sent`, or after 10 minutes. It needs metrics-server in the cluster.

   ```sh
   for i in $(seq 120); do
     kubectl top pod -n setdrift --containers | awk '$2 == "agent"'
     kubectl -n setdrift logs deploy/setdrift-agent | grep -q '"msg":"sent"' && break
     sleep 5
   done
   ```

   Note the highest MEMORY value. `kubectl top` reads memory every 15 seconds or so, so it can read a little low. Acme's highest value is `1800Mi`.

   If it runs the full 10 minutes without a send, the snapshot hasn't gone through yet. In the Guarded install from the SetDrift app the collector waits up to 45 minutes for the gatekeeper, so a large snapshot can take longer there. Read the agent's log with `kubectl -n setdrift logs deploy/setdrift-agent`, look up its message in [Troubleshooting](troubleshooting.md), and run step 2 again after the next snapshot. If it prints no MEMORY values at all, metrics-server isn't running.

3. Set the real limit, the table value or the highest value × 1.44, whichever is bigger, rounded up to a multiple of 32Mi. For acme, 1,800 × 1.44 is 2,592, which is more than 2400, so the limit is 2592Mi.

   <!-- release: set --version to the v0.7.0 chart -->
   ```sh
   helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
     --namespace setdrift --reset-then-reuse-values \
     --set resources.limits.memory=2592Mi
   ```

   The agent restarts again with its new limit.

### Raise the defaults

This example is for a cluster of 12,000 objects in the Guarded install from the SetDrift app, with both CPU limits raised too. The agent takes the same memory and CPU settings in every install.

<!-- release: set --version to the v0.7.0 chart -->
```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift --reset-then-reuse-values \
  --set resources.limits.cpu=600m \
  --set gatekeeper.resources.limits.cpu=750m \
  --set resources.limits.memory=1920Mi
```

- Required. The first two lines name the chart and the release. `--reset-then-reuse-values` keeps the rest of your settings.
- Optional. `resources.limits.cpu=600m` raises the agent's CPU limit, or the collector's in the Guarded install from the SetDrift app, from 300m. Add it only if snapshots take longer than you'd like.
- Optional, only in the Guarded install from the SetDrift app. `gatekeeper.resources.limits.cpu=750m` raises the gatekeeper's CPU limit from 150m. There the gatekeeper takes most of a snapshot's time, so add it with the line above to speed snapshots up. Leave it out in the other installs, which have no gatekeeper.
- Required. `resources.limits.memory=1920Mi` sets the agent's memory limit, from the table for 12,000 objects. It's last, so you can delete either optional line and the command still runs.

If you install by digest, as the Guarded install with your own bucket does, name the chart by its digest and leave out `--version`.

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent@$CHART_DIGEST \
  --namespace setdrift --reset-then-reuse-values \
  --set resources.limits.memory=1920Mi
```

See [`resources`](settings.md#resources) and [`gatekeeper.resources`](settings.md#gatekeeperresources).

In the Guarded install from the SetDrift app, the gatekeeper also refuses any snapshot over 64 MiB before compression. Higher limits don't change that. Leave namespaces out with [`exclude.namespaces`](settings.md#excludenamespaces) to get under it.

## Keep it scheduled

Pods run at priority 0 unless they name a PriorityClass, so on a full node a system pod can evict the agent, and snapshots stop until a node has room. Turn on the chart's PriorityClass so the agent, and the gatekeeper, outrank your workloads.

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.6.1 \
  --namespace setdrift --reset-then-reuse-values \
  --set priorityClass.create=true
```

The cloud's system pods still come first. With the default `PreemptLowerPriority`, an agent pod that doesn't fit evicts a pod of yours at a lower priority. Set [`priorityClass.preemptionPolicy`](settings.md#priorityclasspreemptionpolicy) to `Never` if you'd rather it waited.

## Next

- [Upgrade](upgrade.md), [Rollback](rollback.md) and [Uninstall](uninstall.md)
- [Settings](settings.md), to change the schedule, leave namespaces out, or drop ConfigMap values
- [Troubleshooting](troubleshooting.md), when a check above fails
