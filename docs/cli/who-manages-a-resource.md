# How SetDrift decides who manages a resource

For every resource it reads, SetDrift works out what deploys and manages it, so a change to the resource can go back to the right place. It trusts markers a tool writes itself and, when there are none, the tool Kubernetes recorded as the writer. A resource with neither is unmanaged, shown as applied by hand.

## The markers

SetDrift checks for these in order, and the first one found decides.

| Order | Manager | The marker | Shown as |
|---|---|---|---|
| 1 | The platform | Evidence its platform created the resource, like an EKS add-on, an OpenShift release manifest, or a kind, k3s, RKE2, Rancher Desktop, minikube or kubeadm component | `platform` (kept in the snapshot, not written to the export) |
| 2 | Flux | The label `kustomize.toolkit.fluxcd.io/name` or `helm.toolkit.fluxcd.io/name` | `Flux <namespace>/<name>` |
| 3 | Config Sync | The label `app.kubernetes.io/managed-by: configmanagement.gke.io` with the annotations `configsync.gke.io/resource-id` and `config.k8s.io/owning-inventory` | `Config Sync <namespace>/<name>` of the RootSync or RepoSync |
| 4 | Argo CD | The annotation `argocd.argoproj.io/tracking-id`, when it names this resource | `Argo CD <app>` |
| 5 | Helm | The annotation `meta.helm.sh/release-name`, which `helm install` and `helm upgrade` write | `Helm <namespace>/<release>` |
| 6 | Argo CD | A custom tracking label, if you name one with [`--argocd-instance-label`](commands/export.md#--argocd-instance-label) | `Argo CD <app>` |
| 7 | An operator | An owner reference to a custom resource | `operator <Kind>/<name>` |
| 8 | A pipeline | The annotation `setdrift.io/source-repo`, see [Source annotations](pipeline-integration/source-annotations.md) | `CI/CD <repo>//<path>` |
| — | None | None of the above | applied by hand |

A pipeline's annotations only decide when no marker above them does. On a resource Argo CD, Flux, Helm or an operator manages, SetDrift keeps them in the snapshot as extra evidence.

On GKE, what the fleet installs to run Config Sync is the platform's, since a new cluster in the fleet gets it again. That covers the `config-management-system`, `config-management-monitoring` and `resource-group-system` namespaces, the reconcilers, Config Sync's CRDs and the RBAC of the fleet's features. The fleet's RootSync is the platform's too, so it's not in the export, but its repository, revision and directory are your choice. `RESTORE.md` lists each RootSync and RepoSync with where it syncs from, so you can turn Config Sync on for the new cluster with the same source. What Config Sync syncs from your repository is the RootSync's or RepoSync's.

On k3s, the `traefik` and `traefik-crd` Helm releases that k3s installs from its own charts are the platform's, not Helm's, since a new k3s cluster installs them itself. A `helm install traefik` of yours, or a HelmChart of yours, stays Helm's.

On any cluster that runs Calico, the defaults Calico creates when it starts are the platform's while only Calico has written them. These are the `default` BGPConfiguration, ClusterInformation, FelixConfiguration and IPAMConfig, the `default-ipv4-ippool` and `default-ipv6-ippool` IPPools, and the `default`, `kube-admin` and `kube-baseline` Tiers. A new cluster's Calico creates its own. Once you change one with kubectl or another tool, it's your configuration, so it's exported and the export says so. Calico writes as `Go-http-client`, and so do `calicoctl` and Calico's API server, so a change made with those can't be told from Calico's own.

## When there's no marker

More checks run on a resource none of the markers name.

| Manager | The evidence | Shown as |
|---|---|---|
| SetDrift's agent | The labels `app.kubernetes.io/managed-by: setdrift-agent` and `app.kubernetes.io/name: setdrift-agent`, which an agent from v0.5.0 or earlier put on the Secret holding its signing key | `operator setdrift-agent` |
| Argo CD | Argo CD's controllers (`argocd-controller`, `argocd-application-controller`) are the only ones that wrote it, besides the cluster's own | `Argo CD` |
| Argo CD | Argo CD's server or CLI (`argocd-server`, `argocd`) are the only ones that wrote it, on the Secrets Argo CD creates at install (`argocd-initial-admin-secret`, `argocd-redis`), and on the `default` AppProject while it keeps the spec Argo CD gave it | `Argo CD` |
| Helm | A chart's hook (the `helm.sh/hook` annotation and `helm.sh/chart` label, with the release in `app.kubernetes.io/instance`) that only Helm wrote | `Helm <namespace>/<release>` |
| Helm | A namespace only Helm wrote, from `helm install --create-namespace` or a HelmRelease's `createNamespace` | `Helm` |
| actions-runner-controller | Its field manager is the only one that wrote it, on the listener objects it labels with their runner scale set | `operator AutoscalingRunnerSet/<namespace>/<name>` |
| OpenTofu or Terraform | Their Kubernetes or Helm provider is the only one that wrote it, the field manager `HashiCorp`, `Terraform` or `terraform-provider-*` | `CI/CD OpenTofu/Terraform` |
| Pulumi | Its Kubernetes provider is the only one that wrote it, the field manager `pulumi-kubernetes` or `pulumi-kubernetes-<suffix>` | `CI/CD Pulumi` |
| kapp | It's the only one that wrote it, the field manager `kapp`. The app is named from the `kapp.k14s.io/app` label and the app's record, a ConfigMap kapp keeps in the app's namespace | `CI/CD kapp/<namespace>/<app>`, or `CI/CD kapp` when the app's record wasn't read |
| cert-manager | A Secret with the `cert-manager.io/certificate-name` annotation that only cert-manager wrote, the one it issues for a Certificate | `operator Certificate/<namespace>/<name>` |
| A chart's certificate job | A Secret only `kube-webhook-certgen` wrote, the admission webhook certificate charts like ingress-nginx make in a hook job | `operator kube-webhook-certgen` |
| An operator | The label `app.kubernetes.io/managed-by` names something other than Helm or an apply tool, and only controllers wrote it, no person or apply tool | `operator <label value>` |

Argo CD leaves no tracking marker on some of what it applies, like a namespace from `CreateNamespace=true`. Kubernetes still records Argo CD as the writer, so SetDrift counts the resource as Argo CD's, and the snapshot's evidence says `inferred: writer`. The Application isn't known, so none is named. If anyone else writes the resource, kubectl included, it's applied by hand again, so a person's change isn't hidden. Flux isn't inferred this way: it labels everything it applies, and another common controller shares the name `helm-controller`. A namespace is the exception, since either controller creates it for a Helm release.

## What doesn't count

| Looks like a marker | Why SetDrift ignores it |
|---|---|
| `app.kubernetes.io/managed-by: Helm` | Chart templates set it on everything they render, whether or not Helm installed it |
| `app.kubernetes.io/instance` | Charts set it to the release name, and it's also the label Argo CD tracked with before 3.0, so it can't say which |
| An Argo CD tracking id that names a different resource | It was copied from that resource, so Argo CD doesn't manage this one. The export reports it. |
| kubectl's field manager | It says kubectl wrote the resource, the same for a person and a pipeline |
| A field manager a pipeline sets, like `kubectl apply --field-manager=github-actions` | Anyone can type that name, and SetDrift has no list of pipeline names to match. The apply tools in the table above are credited by their default field managers, but those name a tool, not the repository and path either, so they show as `CI/CD` with the tool's name and no source. To credit a pipeline with its repository and path, stamp the [source annotations](pipeline-integration/source-annotations.md) |

## When the manager is gone

SetDrift also checks that the manager a marker names still exists, the Argo CD Application, the Flux Kustomization or HelmRelease, the Helm release, or Config Sync's RootSync or RepoSync. If it's gone, the resource is reported (`MANAGER_NOT_FOUND`) and counted as unmanaged, since no tool manages it now. A resource whose RootSync or RepoSync is gone shows as `Config Sync` without a sync's name. When SetDrift can't see those objects at all, it skips the check. That happens with an Argo CD in another cluster, a RootSync or RepoSync in a namespace the snapshot didn't read, or credentials that can't list them.

## Changes the cluster makes

When the agent watches for changes, a write by one of the cluster's own controllers isn't a change made by hand. These include Kubernetes' controller manager and scheduler, the cluster autoscaler, and the components EKS, AKS and GKE run in the cluster. A resource with no marker in `kube-system`, `kube-public`, `kube-node-lease`, or GKE's `gmp-system`, `gmp-public` and `gke-managed-*` namespaces is the cluster's, unless someone is seen writing it with kubectl.

AKS's add-on manager writes with kubectl's field managers, so SetDrift recognizes its resources by the labels it puts on them (`addonmanager.kubernetes.io/mode`, `kubernetes.azure.com/managedby`), the platform row in the table above.

## When you change the platform's own resources

Some of the platform's resources are yours to change, and the change lasts. Examples are a label on the `default` namespace, an env var on EKS's `aws-node`, an EnsureExists add-on on AKS or GKE, or `gp2`'s default annotation. SetDrift tells who wrote each field from the resource's field managers. Once someone other than the platform and the cluster's own components writes a platform resource, the change is yours.

- The export carries only the fields you changed, not the resource. `kubectl apply --server-side` sets them on the new cluster's own copy and leaves the rest as its platform made it. `RESTORE.md` lists each resource and the fields.
- On Kubernetes' own namespaces (`default`, `kube-system`, `kube-public`, `kube-node-lease`), only the labels and annotations you set are exported.
- On EKS, `RESTORE.md` says to set an add-on's changed fields in its configuration values instead, since a change by hand makes the add-on's next update conflict. It names the fields, never their values.
- A writer that sets the platform's own labels (`addonmanager.kubernetes.io/mode`, `kubernetes.azure.com/managedby`, `kubernetes.io/cluster-service`) is the platform, whatever its field manager is called. AKS sets them on `kube-system` that way.
- AKS's add-on manager writes with kubectl's field managers. A `kubectl apply` to an EnsureExists add-on can merge into the same entry. A later write of an entry that doesn't set the platform's labels is yours, and that resource is exported whole. A later write of the entry that does set them can be the add-on manager on an upgrade or someone applying its manifest again. SetDrift can't tell which, so `RESTORE.md` asks (`PLATFORM_EDIT_UNKNOWN`). The same goes for a resource labeled `kubernetes.azure.com/managedby: aks` whose content is written again later by a writer that sets the platform's labels.
- A resource the add-on manager reconciles (`addonmanager.kubernetes.io/mode: Reconcile`) gets back only the fields of the add-on's manifest, which SetDrift reads from its `kubectl.kubernetes.io/last-applied-configuration`. A label you add to it, like a Pod Security level on `kube-system`, lasts and is kept. So does an item you add to one of its lists, like an env var, a port, a volume or a container. A change to a field of the manifest is put back, so it isn't kept.
- When the platform server-side applies a resource, like Eno on AKS's `coredns` or EKS on its add-ons, a field you change is taken from the platform's entry. The platform may apply it again, or may no longer apply it, and the cluster doesn't say which. So the change isn't kept, and `RESTORE.md` asks about it (`PLATFORM_EDIT_UNKNOWN`). A field the platform's apply still shares with you is the platform's, and a field it never applied is yours.
- When a platform resource's field managers were cleared, who changed it isn't known. It stays the platform's, and `RESTORE.md` asks about it (`PLATFORM_EDIT_UNKNOWN`).
- A webhook's CA bundle is the cluster's own CA. A cert injector's write of it isn't a change, and a changed webhook is exported without it, since the new cluster injects its own.

A change is kept only once it has lasted an hour, the longest documented interval at which a platform puts its resources back. The hour is measured to the earlier of the API server's clock, read once the capture is done, and the clock SetDrift runs on, and for each writer on its own. If the cluster doesn't give its time, as when a proxy strips the `Date` header from its responses, no change is kept. A newer change stays the platform's, and `RESTORE.md` asks whether to keep it (`PLATFORM_EDIT_RECENT`). When a resource is exported whole and holds a newer change beside one that lasted, it's exported with both, and `RESTORE.md` says to check it before you apply. To keep it, export again once the hour has passed. The agent's next snapshot after the hour keeps it on its own. If the platform puts the change back first, its field manager owns the fields again, and nothing is reported. When the platform and someone else have both written the resource within the hour, the change after the platform's write, something may be re-applying what the platform reverts. That's reported as a conflict (`PLATFORM_EDIT_CONFLICT`), with the time to export again if the change is still there.

## Where it shows

| Where | What you see |
|---|---|
| The export's summary | A count for each manager, like `helm 3`, `ci/cd 6`, `unmanaged 4` |
| The export's README and summary | The "Applied by hand" list, by namespace |
| `export --unmanaged-only` | Only the applied-by-hand resources are written |
| `diff` | Who manages each resource on each side, like `shop/web Deployment.apps (applied by hand)` |
| The snapshot | Each resource's manager and the markers it was decided from |
