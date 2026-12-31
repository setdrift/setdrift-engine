# Settings

Every value the chart takes, from [charts/setdrift-agent/values.yaml](../../charts/setdrift-agent/values.yaml). Set them with `--set` on `helm install` or `helm upgrade`, or in a values file with `-f`. Each example is a line to add to the commands in [Install](install.md) or [Upgrade](upgrade.md). A duration is like `60s`, `15m` or `24h`, and a size like `200Mi` or `1Gi`.

The values come in nine groups, the basics, the schedule, what it reads, SetDrift, S3, the buffer, RBAC, the network, and the pod.

## The basics

### `clusterName`

*text · default none*

The name recorded in each snapshot for this cluster. SetDrift's install command sets it to the name you gave the cluster. A snapshot is tied to its cluster by fingerprint, so the name is for people.

```sh
--set clusterName=prod
```

### `destination.type`

*`ingest`, `s3` or `dir` · default none, required*

Where snapshots go. `ingest` is SetDrift, for the beta, by invitation. `s3` is your bucket or an S3-compatible store. `dir` writes in the pod, for tests. The install fails without it. [Destinations](topologies.md#destinations) compares them.

```sh
--set destination.type=s3
```

### `topology`

*`single` or `split` · default `single`*

`single` runs one pod. `split` is the guarded install from the SetDrift app, a collector and a gatekeeper. `split` needs `destination.type=ingest`, `gatekeeper.serviceAccountKeys` and `networkPolicy.enabled`, and the chart fails without them.

```sh
--set topology=split
```

### `image.repository`

*text · default `ghcr.io/setdrift/agent`*

The image the agent runs, and the collector in the guarded install from the SetDrift app. Set it to a mirror for a [private registry](topologies.md#private-registry-and-air-gapped).

```sh
--set image.repository=registry.acme.example.com/setdrift/agent
```

### `image.tag`

*text · default the chart's `appVersion`, like `v0.7.0`*

The image tag. Leave it empty to run the version the chart was released with. A tag you set means the chart no longer checks that the collector fits the gatekeeper (see [Gatekeeper upgrades](upgrade.md#gatekeeper-upgrades)).

```sh
--set image.tag=v0.7.0
```

### `image.digest`

*`sha256:` and 64 hex digits · default none*

Runs the image by digest, `repository@digest`, and the tag is ignored, so a moved tag can't change what runs. The chart fails on a value that isn't a digest. [Verify the images](install.md#verify-the-images) shows how to find it.

```sh
--set image.digest=sha256:83fa5c109d0aaa0726c9496dc1434084513005e5ef028a12957fe1904b719ba4
```

### `image.pullPolicy`

*`IfNotPresent`, `Always` or `Never` · default `IfNotPresent`*

When the node pulls the agent's image.

```sh
--set image.pullPolicy=Always
```

## The schedule

### `capture.settle`

*duration · default `60s`*

How long the cluster must be quiet after a change before a snapshot. A longer wait folds a rollout's many changes into one snapshot. More than zero.

```sh
--set capture.settle=2m
```

### `capture.interval`

*duration · default `1h`*

Time between full snapshots, taken whether or not anything changed, each at the same point in the interval for a cluster. More than zero. [Schedule](topologies.md#schedule) has how the point is chosen.

```sh
--set capture.interval=15m
```

## What it reads

### `configMaps`

*`values` or `keys` · default `values`*

How much of each ConfigMap the agent reads. `keys` drops every value as it's read, keeping the key names, for a cluster whose ConfigMaps may hold credentials under neutral names. Each snapshot's `READ_LIMITED` finding says so.

```sh
--set configMaps=keys
```

### `exclude.namespaces`

*list · default none*

Namespaces the agent never reads, left out of every list and watch. The ClusterRole still covers them, since RBAC can't leave a namespace out.

```sh
--set 'exclude.namespaces={shop-sandbox,shop-load-test}'
```

### `exclude.kinds`

*list · default none*

Kinds the agent never reads, `Kind` for the core group or `Kind.group`, like `ConfigMap` or `Certificate.cert-manager.io`.

```sh
--set 'exclude.kinds={Certificate.cert-manager.io}'
```

## SetDrift

### `ingest.url`

*URL · default none, required with `destination.type=ingest`*

The base URL of SetDrift, `https://ingest.setdrift.io`. It must be `https://` with a host, and no user, password, query or fragment.

```sh
--set ingest.url=https://ingest.setdrift.io
```

### `ingest.caBundle`

*PEM · default none, the system roots*

A CA bundle to trust for SetDrift's certificate, for a SetDrift that isn't signed by a public CA, as in a test.

```sh
--set-file ingest.caBundle=acme-ca.pem
```

### `enrollment.tokenSecret`

*text · default `setdrift-agent-enrollment`*

The Secret that holds the one-time enrollment token, created before the install. It's mounted as an optional volume, so the agent keeps running once enrolled after you delete it.

```sh
--set enrollment.tokenSecret=setdrift-agent-enrollment-prod
```

### `enrollment.tokenKey`

*text · default `token`*

The key in that Secret that holds the token.

```sh
--set enrollment.tokenKey=token
```

### `keyRotation`

*duration · default `2160h`, 90 days*

The age at which the agent replaces its signing key, with SetDrift. It rotates only when its buffer is empty. `0` never rotates.

```sh
--set keyRotation=720h
```

### `health.interval`

*duration · default `1m`*

Time between health reports to SetDrift and certificate renewal checks. An agent that isn't enrolled yet tries to enroll at the same pace.

```sh
--set health.interval=1m
```

### `gatekeeper.serviceAccountKeys`

*JSON · default none, required with `topology=split`*

The cluster's public ServiceAccount signing keys, the JSON that `kubectl get --raw /openid/v1/jwks` prints. The gatekeeper takes snapshots only from a token they verify as the collector's. Pass them on every upgrade, so the gatekeeper has the new ones after the cluster rotates them. The chart fails on JSON without a `keys` list.

```sh
--set-file gatekeeper.serviceAccountKeys=service-account-keys.json
```

### `gatekeeper.acknowledge`

*text · default none*

The ID of a lockdown you acknowledge, from the Warning event on the gatekeeper's pod. The gatekeeper forwards again and refuses that one snapshot for good. [Lockdowns](troubleshooting.md#gatekeeper-lockdowns) says when.

```sh
--set gatekeeper.acknowledge=4f9c2e1a
```

### `gatekeeper.image.repository`

*text · default `ghcr.io/setdrift/gatekeeper`*

The image the gatekeeper runs, released apart from the agent.

```sh
--set gatekeeper.image.repository=registry.acme.example.com/setdrift/gatekeeper
```

### `gatekeeper.image.tag`

*text · default the gatekeeper release the chart was tested with, like `v0.2.2`*

The gatekeeper's image tag, for people. The digest is what runs. With no digest set, the tag runs, and the chart refuses a retired tag beside a newer collector, the chart's own or one you pin with `image.tag`.

```sh
--set gatekeeper.image.tag=v0.2.2
```

### `gatekeeper.image.digest`

*`sha256:` and 64 hex digits · default that release's digest*

The gatekeeper's image digest. The pod runs it, and the tag is ignored. The digest is the contract the gatekeeper checks snapshots against, so leave it at the chart's default unless you've verified another. The chart refuses a retired digest beside a newer collector.

```sh
--set gatekeeper.image.digest=sha256:80e728e0c5f7c07a5d562038be75888524b52ba97852cf47c90b5139b562d43f
```

### `gatekeeper.image.pullPolicy`

*`IfNotPresent`, `Always` or `Never` · default `IfNotPresent`*

When the node pulls the gatekeeper's image.

```sh
--set gatekeeper.image.pullPolicy=IfNotPresent
```

### `gatekeeper.clusterIP`

*IP address · default none*

A fixed address for the gatekeeper's Service, from the cluster's Service range, for clusters whose pods run without service links (`enableServiceLinks: false`). The collector never uses DNS to find the gatekeeper.

```sh
--set gatekeeper.clusterIP=10.96.42.168
```

### `gatekeeper.resources`

*resources · default requests `50m` CPU and `32Mi`, limits `150m` CPU and `576Mi`*

CPU and memory for the gatekeeper. Measured on gatekeeper v0.2.1, the one the chart pins, it holds one snapshot about four times over while it checks it. Checking a typical 10 MB snapshot takes about 3.4 seconds of CPU, so at `50m` it's checked in about a minute even on a node with no CPU to spare. The largest real-looking snapshot we measured reads 174 MiB of text in about 30 seconds of CPU, which takes about 10 minutes at `50m`. The gatekeeper refuses a snapshot before its check when it guesses the check would read more than 256 MiB, and the collector waits up to 45 minutes for an answer. A slow check only delays the snapshot. Raise the request if the gatekeeper logs checks that don't finish, with the rule `check-timed-out`. Between snapshots it holds about 10 MiB. The `576Mi` limit is sized to take the largest snapshot its contract allows, 64 MiB decompressed.

```sh
--set gatekeeper.resources.limits.memory=1Gi
```

## S3

### `s3.bucket`

*text · default none, required with `destination.type=s3`*

The bucket to write snapshots and their `.sig` files to.

```sh
--set s3.bucket=acme-snapshots
```

### `s3.prefix`

*text · default none*

The key prefix in the bucket. Give each cluster its own.

```sh
--set s3.prefix=clusters/prod
```

### `s3.region`

*text · default none*

The bucket's region. Required unless the pod's environment sets one.

```sh
--set s3.region=us-east-1
```

### `s3.endpoint`

*URL · default none, AWS*

The endpoint of an S3-compatible store, like MinIO. Its port is the one the NetworkPolicy opens, to public addresses only, so a store in the cluster or on a private network needs a rule in [`networkPolicy.extraEgress`](#networkpolicyextraegress) too.

```sh
--set s3.endpoint=http://minio.minio.svc:9000 \
--set-json 'networkPolicy.extraEgress=[{"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"minio"}}}],"ports":[{"port":9000,"protocol":"TCP"}]}]'
```

### `s3.pathStyle`

*on/off · default off*

Path-style bucket addressing, which most S3-compatible stores need.

```sh
--set s3.pathStyle=true
```

### `s3.credentialsSecret`

*text · default none, the pod's identity*

A Secret with `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, for a store without workload identity. Without it the agent uses the pod's identity, IRSA or EKS Pod Identity.

```sh
--set s3.credentialsSecret=setdrift-agent-s3
```

### `dir.path`

*path · default `/var/lib/setdrift-agent/snapshots`*

The directory in the pod to write snapshots to with `destination.type=dir`, on the buffer volume.

```sh
--set dir.path=/var/lib/setdrift-agent/snapshots
```

## The buffer

### `buffer.maxSize`

*size · default `200Mi`*

The most the buffer holds while the destination can't take snapshots. Past it the oldest are dropped. A snapshot bigger than this on its own is dropped at once.

```sh
--set buffer.maxSize=500Mi
```

### `buffer.maxAge`

*duration · default `24h`*

The oldest a buffered snapshot gets before it's dropped.

```sh
--set buffer.maxAge=72h
```

### `buffer.persistence.enabled`

*on, off or empty · default empty*

Keeps the buffer, and the agent's key, certificate and sequence, on a PersistentVolumeClaim so they survive a new pod. Empty is on with SetDrift and off with S3 or `dir`. Off uses an `emptyDir`, so with SetDrift a new pod needs a new enrollment token. SetDrift's install command sets it on.

```sh
--set buffer.persistence.enabled=true
```

### `buffer.persistence.size`

*size · default empty*

The claim's size, more than `buffer.maxSize`. Empty is the size of a claim the release already has, so an upgrade never resizes it, or else `buffer.maxSize`, a quarter more and 64Mi, 314Mi for the default. Under Argo CD, which can't see the claim, set it to the claim's size.

```sh
--set buffer.persistence.size=314Mi
```

### `buffer.persistence.storageClass`

*text · default none, the cluster's default*

The claim's StorageClass. On a cluster without a default class, name one, or the pod waits for its volume.

```sh
--set buffer.persistence.storageClass=gp3
```

## RBAC

### `rbac.create`

*on/off · default on*

Makes the agent's ClusterRoles and bindings. Off runs no role syncer, for when you [apply them yourself](permissions.md#apply-the-rbac-yourself) from `deploy/agent/rbac.yaml`.

```sh
--set rbac.create=false
```

### `rbac.syncRoles`

*on/off · default on*

Runs the role syncer and installs the admission policy that bounds it, so a new CRD is read within the hour (see [What changes the agent's RBAC](permissions.md#what-changes-the-agents-rbac)). Off looks the CRDs up at install or upgrade instead. Needs a dedicated namespace, so the chart refuses `kube-system`, `default`, `kube-public` and `kube-node-lease`.

```sh
--set rbac.syncRoles=false
```

### `rbac.syncMinute`

*number, 0 to 59 · default 5 minutes before the cluster's hourly snapshot*

The minute past each hour, UTC, the role syncer runs. Rendered without a cluster, as under Argo CD, the default is 55.

```sh
--set rbac.syncMinute=40
```

### `rbac.customResourceGroups`

*on/off · default on*

Reads the custom resources of every CRD in the cluster. The role syncer adds a new one at its next run. With `rbac.syncRoles=false`, the CRDs are looked up when the chart is installed or upgraded. Off reads none.

```sh
--set rbac.customResourceGroups=false
```

### `rbac.extraApiResources`

*list of `{group, resource}` · default none*

More resources to read, one at a time, like an aggregated API's or a CRD the role syncer won't grant on its own. The chart refuses a whole group, `*`, a subresource, `secrets`, the core group, a group the API server serves itself and a group the agent never reads. A list set on the command line replaces the one there, so give every resource. It replaces `rbac.extraApiGroups`, which the chart refuses (see [From rbac.extraApiGroups](permissions.md#from-rbacextraapigroups)).

```sh
--set-json 'rbac.extraApiResources=[{"group":"usage.acme.example.com","resource":"usages"}]'
```

### `rbac.renderedGroups`

*list · default 22 common groups*

Deprecated, and ignored with the role syncer. With `rbac.syncRoles=false`, these are the custom resource groups read when the chart is rendered without a cluster, as under Argo CD or `helm template`, along with `rbac.extraApiResources`. The chart names each group's resources one by one and never grants a whole group, so it takes only the groups it knows the resources of, and fails on any other. Name another group's resources in [`rbac.extraApiResources`](#rbacextraapiresources) instead (see [From an unlisted rbac.renderedGroups group](permissions.md#from-an-unlisted-rbacrenderedgroups-group)). The default holds `approuting.kubernetes.azure.com`, `argoproj.io`, `cert-manager.io`, `eks.amazonaws.com`, `elbv2.k8s.aws`, `external-secrets.io`, `gateway.networking.k8s.io`, `helm.toolkit.fluxcd.io`, `image.toolkit.fluxcd.io`, `karpenter.k8s.aws`, `karpenter.sh`, `keda.sh`, `kustomize.toolkit.fluxcd.io`, `kyverno.io`, `monitoring.coreos.com`, `networking.istio.io`, `notification.toolkit.fluxcd.io`, `policy.networking.k8s.io`, `security.istio.io`, `snapshot.storage.k8s.io`, `source.toolkit.fluxcd.io` and `traefik.io`.

```sh
--set-json 'rbac.renderedGroups=["argoproj.io","cert-manager.io"]'
```

### `rbac.renderedGroupsOnly`

*on/off · default off*

Deprecated, and ignored with the role syncer. With `rbac.syncRoles=false`, rendered without a cluster and with no `rbac.extraApiResources`, reads only `rbac.renderedGroups` instead of failing. For a cluster whose CRDs are all in that list.

```sh
--set rbac.renderedGroupsOnly=true
```

### `accessPolicies.enabled`

*on/off · default on*

Makes the two admission policies that let no one but the kubelet get a token for the agent's ServiceAccount, run nothing with it or with the agent's claim or Secrets but the chart's own pods, and refuse exec, attach, port-forward and debug containers in SetDrift's pods. The chart needs Kubernetes 1.30 or later. Turned off, each snapshot carries an `ACCESS_POLICY_MISSING` warning. See [Tokens and exec](permissions.md#tokens-and-exec).

```sh
--set accessPolicies.enabled=false
```

### `accessPolicies.breakGlassGroups`

*list · default `setdrift:break-glass`*

Groups whose members can still exec, attach, port-forward and debug in SetDrift's pods. Never a `system:` group. An empty list leaves no break-glass path. See [Break-glass](permissions.md#break-glass).

```sh
--set-json 'accessPolicies.breakGlassGroups=["acme:oncall"]'
```

## The network

### `networkPolicy.enabled`

*on/off · default on*

Lets the agent's pod reach only DNS, the API server and its destination, and lets traffic in only to metrics. It needs a network plugin that enforces NetworkPolicy, and the guarded install from the SetDrift app needs it on.

```sh
--set networkPolicy.enabled=false
```

### `networkPolicy.apiServer.cidrs`

*list · default none, the API server's endpoints read at install*

The API server's addresses the agent may reach, as CIDRs. On EKS, name the cluster's subnet CIDRs, since the API server's endpoints there are network interfaces in those subnets and an upgrade replaces them. Without a cluster to read, as under Argo CD, none allows the API server's ports to any address, except in the guarded install from the SetDrift app, where the chart fails without it.

```sh
aws ec2 describe-subnets --subnet-ids $(aws eks describe-cluster --name prod --query 'cluster.resourcesVpcConfig.subnetIds' --output text) --query 'Subnets[].CidrBlock'
```

```sh
--set-json 'networkPolicy.apiServer.cidrs=["10.0.0.0/19","10.0.32.0/19"]'
```

### `networkPolicy.apiServer.ports`

*list · default `443` and `6443`*

The API server's ports. With `networkPolicy.apiServer.cidrs` empty, the ports come from the API server's EndpointSlice at install.

```sh
--set-json 'networkPolicy.apiServer.ports=[443]'
```

### `networkPolicy.dns.cidrs`

*list · default none, the cluster's DNS address read at install*

DNS addresses the agent may reach on port 53, as CIDRs, beside the DNS pods. It's for DNS that no pod serves, like EKS Auto Mode's CoreDNS, which runs on each node. Without a cluster to read, none allows port 53 to private addresses only.

```sh
--set-json 'networkPolicy.dns.cidrs=["172.20.0.10/32"]'
```

### `networkPolicy.dns.namespaceSelector`

*label selector · default `kubernetes.io/metadata.name: kube-system`*

The namespaces DNS is served from.

```sh
--set-json 'networkPolicy.dns.namespaceSelector={"matchLabels":{"kubernetes.io/metadata.name":"dns"}}'
```

### `networkPolicy.dns.podSelector`

*label selector · default `k8s-app: kube-dns`*

The pods that serve DNS. The default matches kube-dns and CoreDNS on EKS, AKS, GKE and kind.

```sh
--set-json 'networkPolicy.dns.podSelector={"matchLabels":{"k8s-app":"coredns"}}'
```

### `networkPolicy.dns.nodeLocalPodSelector`

*label selector · default `k8s-app: node-local-dns`*

The pods of a NodeLocal DNSCache in the same namespaces, allowed beside the DNS pods. GKE runs one as `node-local-dns`. Set it to `null` to leave it out.

```sh
--set networkPolicy.dns.nodeLocalPodSelector=null
```

### `networkPolicy.destination.cidrs`

*list · default none, any public address*

The addresses snapshots go to, as CIDRs. A NetworkPolicy can't name a host, so none allows any public address, and never private, link-local or the cloud metadata address.

```sh
--set-json 'networkPolicy.destination.cidrs=["203.0.113.0/24"]'
```

### `networkPolicy.extraEgress`

*list of NetworkPolicy egress rules · default none*

More egress rules, like EKS Pod Identity's agent at `169.254.170.23/32` on port 80, or an in-cluster MinIO. With the guarded install from the SetDrift app they go to the gatekeeper's policy, and the collector still reaches only the API server and the gatekeeper.

```sh
--set-json 'networkPolicy.extraEgress=[{"to":[{"ipBlock":{"cidr":"169.254.170.23/32"}}],"ports":[{"port":80,"protocol":"TCP"}]}]'
```

### `metrics.enabled`

*on/off · default off*

Serves Prometheus metrics on `/metrics`, the agent's only inbound port. The gauges are `setdrift_agent_buffer_bytes`, `setdrift_agent_buffer_snapshots`, `setdrift_agent_dropped_snapshots`, `setdrift_agent_last_snapshot_timestamp_seconds` and `setdrift_agent_last_send_timestamp_seconds`.

```sh
--set metrics.enabled=true
```

### `metrics.port`

*port · default `9090`*

The port for `/metrics`.

```sh
--set metrics.port=9090
```

## The pod

### `serviceAccount.annotations`

*map · default none*

Annotations for the agent's ServiceAccount, like an IRSA role for S3.

```sh
--set 'serviceAccount.annotations.eks\.amazonaws\.com/role-arn=arn:aws:iam::111122223333:role/setdrift-agent'
```

### `resources`

*resources · default requests `100m` CPU and `96Mi`, limits `300m` CPU and `960Mi`*

CPU and memory for the agent. See [Sizing](install.md#sizing) before you change them.

```sh
--set resources.limits.memory=1568Mi
```

### `priorityClass.create`

*on/off · default off*

Makes a PriorityClass named after the release, and the agent's pods run with it, the gatekeeper's too. Recommended on (see [Keep it scheduled](install.md#keep-it-scheduled)).

```sh
--set priorityClass.create=true
```

### `priorityClass.value`

*number · default `1000000`*

The class's value, from 1 to 1000000000, above your workloads' and below the cloud's system pods. Kubernetes won't change it once the class is made.

```sh
--set priorityClass.value=1000000
```

### `priorityClass.preemptionPolicy`

*`PreemptLowerPriority` or `Never` · default `PreemptLowerPriority`*

`PreemptLowerPriority` lets a SetDrift pod that doesn't fit evict a lower-priority pod. `Never` only puts it first in line to schedule.

```sh
--set priorityClass.preemptionPolicy=Never
```

### `priorityClassName`

*text · default none*

A PriorityClass of your own for the agent's pods, in place of the chart's.

```sh
--set priorityClassName=acme-platform
```

### `nodeSelector`

*map · default none*

Where the agent's pods run, the gatekeeper's too.

```sh
--set 'nodeSelector.kubernetes\.io/os=linux'
```

### `tolerations`

*list · default none*

Tolerations for the agent's pods, the gatekeeper's too.

```sh
--set-json 'tolerations=[{"key":"acme.example.com/platform","operator":"Exists","effect":"NoSchedule"}]'
```

### `affinity`

*affinity · default none*

Affinity for the agent's pods, the gatekeeper's too.

```sh
--set-json 'affinity={"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchExpressions":[{"key":"acme.example.com/pool","operator":"In","values":["platform"]}]}]}}}'
```

### `podAnnotations`

*map · default none*

Annotations for the agent's pods, the gatekeeper's too. The chart adds `cluster-autoscaler.kubernetes.io/safe-to-evict: "true"` when a new pod picks up where the old one left off, so a cluster autoscaler can drain the node and a node pool can scale to zero. That's when the key is on the buffer's claim, the default with ingest, and when there's no key to keep, as with s3, dir and the split collector. Set it to `"false"` here to keep the node.

With ingest and `buffer.persistence.enabled=false`, the key is on an emptyDir and the enrollment token works once. A new pod would need a new token before it sends snapshots again, so the chart leaves the annotation off and the autoscaler leaves that node alone. Turn on persistence to scale to zero, or set the annotation to `"true"` here if you'd rather enroll again after each move.

```sh
--set 'podAnnotations.acme\.example\.com/team=platform'
```
