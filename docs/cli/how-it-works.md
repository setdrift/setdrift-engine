# How it works

The CLI and the in-cluster [agent](../agent/index.md) (`cmd/agent`) are thin shells around one pipeline ([pkg/pipeline](../../pkg/pipeline/pipeline.go)):

```
collect -> redact -> (inventory) -> hygiene -> ownership -> lifecycle -> platform -> provenance -> normalize -> snapshot -> emit
```

| Package | Role |
|---|---|
| [pkg/collect](../../pkg/collect) | Lists every listable resource with each API group's preferred version, using paginated calls, several types at once. Skips runtime state (Nodes, Leases, metrics, CSRs and similar). High-volume child types (Pods, ReplicaSets, ControllerRevisions, Jobs, EndpointSlices) are listed metadata-only first; only those with no exported controller owner are fetched in full. Controller owners missing from the lists are looked up, to tell a rollout in progress from a deleted owner. An API error for one type skips that type with a `LIST_FAILED` finding; credential and connection errors abort. With `-n`, the Namespace objects are exported too. `FileSource` reads manifests from a directory (or a repository checkout) for tests and offline runs. |
| [pkg/redact](../../pkg/redact) | Replaces Secret values and strips `last-applied-configuration`. Image pull secrets get valid JSON placeholders that keep no part of the value, not even the registry names. Service account token data is removed, as the token controller writes it. Always runs first, enforced by `Pipeline`. The emitter keeps redacted resources out of the applied set. |
| [pkg/inventory](../../pkg/inventory) | Records what restoring the cluster needs that the manifests do not hold: each claim's volume (volume ID, driver, zone, reclaim policy, including StatefulSet claims) and the addresses load balancers were given. Runs right after redaction, before later stages drop those objects and status. |
| [pkg/awsinventory](../../pkg/awsinventory) | With `--cloud`: reads the cluster's settings held in AWS (OIDC issuer, Pod Identity associations, IRSA role trust, access entries, add-ons and whether each has configuration, never its values, EBS volume details), read-only, for RESTORE.md. |
| [pkg/azureinventory](../../pkg/azureinventory) | With `--cloud` on AKS: reads the cluster's settings held in Azure (version, tier, networking, add-ons, node pools, OIDC issuer and workload identity) and the managed identities ServiceAccounts name by client ID, with their federated credentials for this cluster's issuer and their role assignments. Plain read-only calls to Azure Resource Manager, signed in with Azure's own library. A refused call is recorded and the rest still run. |
| [pkg/gcpinventory](../../pkg/gcpinventory) | With `--cloud` on GKE: reads the cluster's settings held in Google Cloud (version, release channel, networking, add-ons, node pools, workload identity pool), the Google service accounts ServiceAccounts name with who may act as each, and the roles the project grants them or grants ServiceAccounts directly. Plain read-only calls to Google's APIs, signed in with Google's own library. A refused call is recorded and the rest still run. |
| [pkg/identity](../../pkg/identity) | With `--cloud`: the identity report, what each ServiceAccount's cloud identity may do, in one form for every cloud. Export writes it as a reference template per identity and in plain words in the platform's RESTORE.md, and `translate` maps it to the target's equivalent through `pkg/capability/permissions.yaml`, never granting more than the source. |
| [pkg/hygiene](../../pkg/hygiene) | Report-only cleanup suggestions: terminated Pods per namespace by what keeps them, standalone Jobs without `ttlSecondsAfterFinished` or with one over a day, CronJobs whose history limits exceed the defaults, Deployments that keep more old ReplicaSets than the default 10, and objects stuck in deletion behind a finalizer. Runs before ownership so it sees child objects. |
| [pkg/ownership](../../pkg/ownership) | Keeps top-level objects only, dropping anything controller-owned by another exported object, garbage whose owner was deleted, and objects the cluster generates itself (`kube-root-ca.crt`, default RBAC, Endpoints of Services with a selector, dynamically provisioned volumes and others). |
| [pkg/lifecycle](../../pkg/lifecycle) | Drops finished or temporary objects: terminated Pods, Helm or Argo CD hooks, and the objects in a Namespace being deleted. The README counts the hooks left out in each namespace. An object being deleted stays in the snapshot but is never written to the export, so a new cluster doesn't get what this one is removing; one stuck behind a finalizer for over an hour shows in the README's cleanup suggestions, marked as stuck in deletion. Finished standalone Jobs stay in the snapshot as a record of what ran, but are never written to the export (applying one runs it again); RESTORE.md lists them with their result, image and command, to re-run by hand if a new cluster needs one, with a per-namespace count in the snapshot findings. Flags running Pods that have no controller, and Jobs and run-once Pods that a GitOps tool would re-run. |
| [pkg/platform](../../pkg/platform) | Classifies the platform from weighed evidence (kubeconfig, API server, nodes, the cluster's objects, `--cloud`, and with `--from-dir` the cloud node labels and annotations the manifests name) with a confidence; conflicting evidence means no classification. |
| [pkg/provenance](../../pkg/provenance) | Classifies each object as Argo CD, Flux, Helm, CI/CD (the `setdrift.io/source-*` annotations), operator, platform or unmanaged, and flags objects whose manager is gone from the cluster. Drops Helm's release records. |
| [pkg/normalize](../../pkg/normalize) | Strips server-owned state so the export round-trips cleanly: fields only Kubernetes' controllers own (from managedFields), values equal to the API server's defaults (see [Defaults in custom resources](#defaults-in-custom-resources)), owner references, status and server-set metadata, `kubectl rollout restart` timestamps, the finalizers operators add themselves (Argo CD, cert-manager, Config Connector, Crossplane, External Secrets, Flux and Velero, which add them again on a cluster they run on, while on one they don't the object could never be deleted; Argo CD's `resources-finalizer.argocd.argoproj.io`, which people set, stays), and the markers Argo CD, Flux and Helm stamp on what they apply (the snapshot keeps them as provenance evidence, and the export writes Helm's back). On a bare Pod, removes what Istio's sidecar injection added (its containers, volumes, labels and annotations, as its `sidecar.istio.io/status` annotation lists them and no field manager owns them) and puts back the probes and scrape annotations it rewrote. Linkerd's proxy injection goes the same way when its injector's `linkerd.io/created-by` annotation is there and no field manager owns it, and so do EKS's and Azure's identity injection, Vault's agent injection, Dapr's sidecar injection, the OpenTelemetry Operator's and the Datadog admission controller's, see [What export leaves out of Pods](#what-export-leaves-out-of-pods). |
| [pkg/snapshot](../../pkg/snapshot) | The versioned snapshot ([proto](../../proto/setdrift/snapshot/v1alpha1/snapshot.proto)), the contract between the CLI, the agent and the control plane. Protobuf is canonical; JSON is for inspection. |
| [pkg/emit/kustomize](../../pkg/emit/kustomize) | Writes a snapshot as a Kustomize repository: the generic set, the platform's set, the README's overview, the ExternalSecrets and RESTORE.md. Resources with redacted values go to `redacted/`, outside every kustomization; objects the platform manages are left out. A Helm release's objects, installed by hand or by a Flux HelmRelease, get back Helm's `app.kubernetes.io/managed-by` label and `meta.helm.sh/release-*` annotations, so `helm install` or Flux's helm-controller adopts them even if they were applied first. |
| [pkg/diff](../../pkg/diff) | Compares two snapshots: pairs resources by group, kind, namespace and name (with namespace mapping), compares the normalized manifests field by field (lists of named items, such as containers, by name, and a Role's rules as a set), sets aside each cluster's own values (name, region, account, mapped namespaces), and gives what the snapshots tell about why: the manager on each side, the Helm chart versions, the API versions. Platform objects are not compared. |
| [pkg/verify](../../pkg/verify) | The acceptance test: a server-side dry-run apply of every exported resource, compared with the live object. Passes when at least 95% (`--threshold`) would not change and every remaining diff is explained. Groups the differences by cause, with values, who owns each differing field (managedFields) and who wrote the object after the export, and names the likely cause: the cluster changed since, a different cluster, one field set on many resources, or deleted resources. Reports custom resources whose CRD the cluster lacks. |

`pkg/` must not depend on CLI concerns; command-line code lives in `cmd/`. The module path is `setdrift.io/setdrift-engine` ([docs/contributing/vanity-import.md](https://github.com/setdrift/setdrift-engine/blob/main/docs/contributing/vanity-import.md)).

## What export leaves out of Pods

A bare Pod, one no controller owns, is exported as it is. What a webhook added to it when it was created would go with it, and the webhook would add it a second time when the Pod is created again. So export leaves out what these webhooks add, each field only when no field manager owns it, and adds an info finding on the Pod naming what went. The webhook adds it all back when the Pod is created.

| Webhook | How export tells it added the field | What export leaves out | Finding |
|---|---|---|---|
| Istio sidecar injection | The Pod's `sidecar.istio.io/status` annotation lists it | Its containers, volumes, labels and annotations, and the probes and scrape annotations it rewrote go back to what the Pod set | `ISTIO_SIDECAR_REMOVED` |
| Linkerd proxy injection | The Pod has the `linkerd.io/created-by` annotation | Its containers, volumes, labels and annotations | `LINKERD_PROXY_REMOVED` |
| EKS, for IRSA | The Pod's ServiceAccount is in the export with `eks.amazonaws.com/role-arn`, the `aws-iam-token` volume holds the token the webhook writes for it, and `AWS_ROLE_ARN` names that role | `AWS_ROLE_ARN`, `AWS_WEB_IDENTITY_TOKEN_FILE`, the `aws-iam-token` volume and its mounts | `EKS_IDENTITY_REMOVED` |
| EKS, for EKS Pod Identity | The Pod has the label `eks.amazonaws.com/pod-identity: enabled` that no one sent, and the `eks-pod-identity-token` volume as the webhook writes it | `AWS_CONTAINER_CREDENTIALS_FULL_URI`, `AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE`, the volume, its mounts and the label, and the workload identity socket (`eks-workload-identity-socket`, `SPIFFE_ENDPOINT_SOCKET`) when the association added it | `EKS_IDENTITY_REMOVED` |
| Azure Workload Identity | The Pod has the label `azure.workload.identity/use: "true"`, its ServiceAccount is in the export, and the token volume is the one the webhook writes, `azure-identity-token` up to v1.5 (what AKS runs) or `azure-workload-identity-reserved-` and a hash of the Pod's name from v1.6 | `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_FEDERATED_TOKEN_FILE`, `AZURE_AUTHORITY_HOST`, the token volume and its mounts, and the `azwi-proxy-init` and `azwi-proxy` containers when the Pod asks for the proxy with `azure.workload.identity/inject-proxy-sidecar` | `AZURE_IDENTITY_REMOVED` |
| Vault agent injector | The Pod has the annotation `vault.hashicorp.com/agent-inject-status: injected` that no one sent | The `vault-agent-init` and `vault-agent` containers, the secrets mounts in the app's containers, the volumes `home-init`, `home-sidecar`, `vault-secrets` and its `vault-secrets-custom-` copies, `vault-config`, `extra-secrets`, `vault-tls-secrets` and `vault-agent-cache`, `shareProcessNamespace` when the Pod asked for it with `vault.hashicorp.com/agent-share-process-namespace`, and the status annotation | `VAULT_AGENT_REMOVED` |
| Dapr sidecar injector | The Pod has the label `dapr.io/sidecar-injected: "true"` that no one sent, and a `daprd` container no one sent | The `daprd` container, in the containers or as a native sidecar in the init containers, the `dapr-identity-token`, `dapr-unix-domain-socket` and `dapr-components-unix-domain-socket` volumes, `DAPR_HTTP_PORT`, `DAPR_GRPC_PORT`, `APP_PROTOCOL` and the socket mount in the app's containers, `DAPR_COMPONENT_SOCKETS_FOLDER` and the sockets mount in the pluggable component containers, and the labels `dapr.io/sidecar-injected`, `dapr.io/app-id` and `dapr.io/metrics-enabled` | `DAPR_SIDECAR_REMOVED` |
| OpenTelemetry auto-instrumentation | The Pod's or its Namespace's `instrumentation.opentelemetry.io/inject-<language>` annotation asks for it, the Pod has managedFields, and no field manager owns the field, which holds exactly what the operator writes | For each language asked for, the init containers and volumes that copy the agent, and in each instrumented container the agent's mount and the env vars that point the app at it, like `JAVA_TOOL_OPTIONS`, `NODE_OPTIONS` or `PYTHONPATH`, with the `OTEL_*` env vars the operator adds to every container, the exporter's TLS volumes and mounts, and for Go the `opentelemetry-auto-instrumentation` sidecar, its `kernel-debug` volume and `shareProcessNamespace` | `OTEL_INSTRUMENTATION_REMOVED` |
| OpenTelemetry collector sidecar | The Pod has the label `sidecar.opentelemetry.io/injected` that no one sent | The `otc-container` container, in the containers or as a native sidecar in the init containers, the volumes only it mounted, and the label | `OTEL_SIDECAR_REMOVED` |
| Datadog admission controller | For library injection, the Pod's `internal.apm.datadoghq.com/injection-status` record that no one sent names the mode it used, `init_container`, `csi` or `image_volume`, and every init container and volume that mode adds is there with the image the record names, all or nothing per Pod. For config injection and standard tags, the Pod has managedFields, no field manager owns the field, and it holds exactly what the webhook writes, a whole set per container or none of it | Library injection's `datadog-init-apm-inject`, `datadog-lib-<language>-init` and `datadog-apm-inject-preload` init containers, the `datadog-auto-instrumentation`, `datadog-auto-instrumentation-etc` and `dd-lib-<language>` volumes (empty dirs, Datadog CSI volumes or image volumes) and their mounts, `LD_PRELOAD`, the `DD_INJECT_*` and `DD_INSTRUMENTATION_INSTALL_*` env vars, the tracer configs the Pod's annotation names, the env vars of its `<language>-lib.config.v1` annotations, and its `internal.apm.datadoghq.com/*` annotations. In a Pod a single step instrumentation target picked, the target's `DD_INSTRUMENTATION_APPLIED_TARGET` and tracer configs, the default `DD_TRACE_ENABLED`, `DD_LOGS_INJECTION`, `DD_TRACE_HEALTH_METRICS_ENABLED` and `DD_RUNTIME_METRICS_ENABLED`, language detection's env vars and `DD_SERVICE_K8S_ENV_SOURCE`. Config injection's `DD_AGENT_HOST` (the node's IP or, in service mode, the node Agent's Service), `DD_ENTITY_ID`, `DD_INTERNAL_POD_UID`, `DD_EXTERNAL_ENV`, `DD_TRACE_AGENT_URL` and `DD_DOGSTATSD_URL`, with its socket volumes and mounts. The `DD_ENV`, `DD_SERVICE` and `DD_VERSION` standard tags that match the Pod's `tags.datadoghq.com` labels | `DATADOG_INJECTION_REMOVED` |

For EKS, `AWS_REGION`, `AWS_DEFAULT_REGION` and `AWS_STS_REGIONAL_ENDPOINTS` go too when no one sent them, from the containers whose credentials went. Dapr injects a bare Pod only when an account it allows created it, `system:masters`, a workload controller, or one listed in `dapr_sidecar_injector.allowedServiceAccounts`.

What stays.

- **A field a manager owns -** Anything someone sent, even with the webhook's own name or value, like an `AWS_REGION` set in the Pod's manifest.
- **A Pod with no managedFields -** For EKS, Azure, OpenTelemetry auto-instrumentation and Datadog's config injection and standard tags, one read from files with `export --from-dir` keeps all of it, since there's no telling what someone sent. The other webhooks leave a record on the Pod, their annotation or label, so a Pod read from files loses what they added too.
- **Credentials that don't match -** For EKS and Azure, a container's env vars and mount go together or not at all, each holding exactly what the webhook writes for the Pod's ServiceAccount, so a Pod never keeps half its credentials. An `AZURE_AUTHORITY_HOST` other than a Microsoft Entra endpoint keeps them all, and so does a Pod whose ServiceAccount isn't in the export.
- **A volume still mounted -** A token volume a container still mounts stays, as one the user sent would, and so do Dapr's, OpenTelemetry's and Istio's volumes. Istio merges its volumes into the Pod by name, so one already there isn't added twice. Linkerd's and Vault's volumes stay only while a sidecar someone sent keeps the injector from running again, and each one's whole injected set stays then. Once the sidecar is gone, Linkerd's and Vault's injectors add their volumes back without checking for one of the same name, so they go even when a container someone sent mounts one, since a Pod created with one would be refused as a duplicate.
- **A Linkerd proxy someone sent -** Linkerd's injector skips a Pod that already has a proxy, so nothing would add the rest back. When someone sent a `linkerd-proxy` or `linkerd-init`, the whole injected set stays as on the live Pod, with `linkerd-init`, `linkerd-debug`, the volumes, labels and annotations like `linkerd.io/created-by`. There's no finding then.
- **Istio's status annotation with a container someone sent -** Istio injects a Pod that has a sidecar again. When a container the `sidecar.istio.io/status` annotation lists stays because someone sent it, the status annotation stays too. With it, Istio takes the Pod as injected before and merges the probes it rewrites into the sidecar's env, instead of adding a second copy.
- **Linkerd's config annotations -** The injector copies `linkerd.io/inject` and its `config.linkerd.io` annotations from the Namespace onto the Pod, and adds `config.linkerd.io/opaque-ports`. They go only when managedFields show no one sent them, since the injector adds them back when it runs again.
- **Values the user owns or that differ -** For Dapr and OpenTelemetry, an env var or mount someone sent stays, and so does one holding another value than the one the webhook writes for the Pod.
- **Values the operator added to -** An env var the user set that the OpenTelemetry Operator added its part to, like `JAVA_TOOL_OPTIONS`, `PYTHONPATH` or `OTEL_RESOURCE_ATTRIBUTES`, goes back to the user's value.
- **A sidecar someone sent -** A Pod copied with its `daprd` container already in it stays as it is, since the injector skips a Pod that has one. An `otc-container` someone sent stays. When someone sent a `vault-agent` or `vault-agent-init`, Vault's status annotation stays with it and the injector skips the Pod, so nothing would add the rest back. The whole injected set stays as on the live Pod, with both Vault containers, their volumes and the secrets mounts.
- **Dapr's pluggable components -** A Pod with `dapr.io/inject-pluggable-components: "true"` stays as it is. Each Component names the containers the injector adds for it, not the Pod, so export can't tell them from the app's.
- **OpenTelemetry asked for on the Namespace -** A request on the Namespace counts when the export holds that Namespace. The Pod's own annotation wins, `"false"` included. With no Namespace object in the export, nothing asked for on the Namespace is stripped. The env vars the Instrumentation's `spec.env` adds stay for now.
- **Datadog turned off -** A Pod labeled `admission.datadoghq.com/enabled: "false"` stays as it is. That label and the Pod's `admission.datadoghq.com/*` annotations are the user's, and the Cluster Agent needs them to add the rest back.
- **Datadog's `DD_EXTERNAL_ENV` from the user -** A container someone sent a `DD_EXTERNAL_ENV` keeps `DD_INTERNAL_POD_UID` too, since its value names it as `$(DD_INTERNAL_POD_UID)` and Kubernetes leaves a reference it can't resolve as it is. Any env var that stays keeps the ones it names this way.
- **Datadog's library injection with the user's `LD_PRELOAD` -** A container someone sent an `LD_PRELOAD` keeps the Pod's whole library injection, since the webhook adds its path to that value and a Pod left half injected would never be injected again.
- **Datadog on EKS Fargate -** The agent sidecar the Cluster Agent adds on EKS Fargate isn't stripped yet.
- **Azure's label and annotations -** `azure.workload.identity/use` and the Pod's `azure.workload.identity/*` annotations are the user's, and the webhook needs them to add the rest back.
- **Vault's and Dapr's annotations -** The Pod's `vault.hashicorp.com/*` annotations other than the status, and its `dapr.io/*` annotations, are the user's, and the injector needs them to add the rest back.

Rarely, an `OTEL_RESOURCE_ATTRIBUTES` the user set ends in attributes the operator doesn't write for a Pod, like ones from the Instrumentation. Export can't tell the operator's part from the user's there, so the value stays as it is, with the env vars it points at.

GKE Workload Identity doesn't change the Pod, its credentials come from the GKE metadata server, so export leaves those Pods as they are.

## Defaults in custom resources

The API server fills each custom resource with the defaults in its CustomResourceDefinition's schema on every write. So a Karpenter NodePool applied from Git without `spec.disruption` has one in the cluster, and the value can change with the operator's version. Export and diff take a default out only when they can prove no one sent it, and keep it otherwise.

| How it was applied | The proof | What goes |
|---|---|---|
| Server-side apply, like `kubectl apply --server-side`, Helm 4, Flux, or Argo CD with `ServerSideApply=true` | managedFields | A field holding its schema default that no field manager owns |
| Client-side apply, like `kubectl apply` or Argo CD's default sync | The `kubectl.kubernetes.io/last-applied-configuration` annotation, from the Update manager that owns it | A field holding its default that isn't in the annotation and that no other manager owns |
| `kubectl create`, or Helm 3 | None | Nothing, its defaults stay |
| Files with no managedFields, read with `--from-dir` | None | Nothing, the object stays as it is |

What always stays.

- **A value a manager sent -** Even when it equals the default.
- **A field the annotation holds -** The defaults nested inside it still go when no one sent them.
- **A list a manager owns in full -** With everything in it, since the API server records no finer ownership there.
- **What a manager owns of an object -** An object a manager owns part of keeps that part, and only its defaulted leaves go.

When it can't tell, the defaults stay.

- **The CustomResourceDefinition isn't in the capture -** There's no schema to read the defaults from.
- **The annotation doesn't parse -** Only managedFields are the proof then.
- **Another manager wrote the spec after the client-side apply -** Like Helm adopting an object `kubectl apply` made, so the annotation is no longer what was last sent.
- **A list whose length differs from the one sent -** A client-side apply replaces a custom resource's lists in full, so items are matched by place, and a list of another length keeps its items.

The annotation itself is removed from every object, see [Handle secrets](secrets.md). For custom kinds the redactor keeps only its shape, its keys and list lengths, so no value from it is held.

Built-in kinds go another way. Their defaults are a fixed list in the code, [defaults.go](../../pkg/normalize/defaults.go), from Kubernetes' own source, not read from a schema.

For example, the shop's NodePool, applied from Git with `kubectl apply`, client-side or `--server-side`, from a manifest that sets only `nodeClassRef` and `requirements`. The cluster has it like this.

```yaml
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: shop
spec:
  disruption:
    budgets:
    - nodes: 10%
    consolidateAfter: 0s
    consolidationPolicy: WhenEmptyOrUnderutilized
  template:
    spec:
      expireAfter: 720h
      nodeClassRef:
        group: karpenter.k8s.aws
        kind: EC2NodeClass
        name: shop
      requirements:
      - key: kubernetes.io/arch
        operator: In
        values:
        - amd64
```

The export writes it as it was sent.

```yaml
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: shop
spec:
  template:
    spec:
      nodeClassRef:
        group: karpenter.k8s.aws
        kind: EC2NodeClass
        name: shop
      requirements:
      - key: kubernetes.io/arch
        operator: In
        values:
        - amd64
```

Had it set `spec.disruption.consolidateAfter: 5m`, the export would keep that and drop the rest of `spec.disruption`.
