# Permissions

The agent reads, and never writes. It has no permission on Secrets, and stops if it gets one. This page lists what the chart grants, what the agent checks it can't do, and how to keep its RBAC and images in your own hands.

| Part | What it does | Where |
|---|---|---|
| The ClusterRoles | Grant `get`, `list` and `watch` on named resources, never Secrets | The chart and the role syncer, or [`deploy/agent/rbac.yaml`](../../deploy/agent/rbac.yaml) when you [apply it yourself](#apply-the-rbac-yourself) |
| The role syncer | Grants a new CRD within the hour, when its schema names no field like a credential | A CronJob the chart makes ([What changes the agent's RBAC](#what-changes-the-agents-rbac)) |
| The self-check | Stops the agent if it can do more than read | The agent, on start and before every snapshot |
| The unread groups check | Names every API group the agent can't read, with the command that grants it | Each snapshot's findings |
| The RBAC admission policy | Bounds what the role syncer can write, and refuses any binding that names the agent other than the chart's | The chart ([The boundary and what's left](#the-boundary-and-whats-left)) |
| The image admission policy | Refuses any image you didn't approve in the namespace | [`deploy/agent/admission-policy.yaml`](../../deploy/agent/admission-policy.yaml), a sample you apply |

## What it reads

The agent reads everything except Secrets, `aks.clusterconfig.azure.com`, `clusterconfig.azure.com`, `tap.linkerd.io` and the aggregated APIs you haven't opted in to, and it can't change anything or reach into pods or nodes. It also skips runtime state like Events and Leases. A CRD installed after the chart is readable after the role syncer's next run, within the hour, if its schema passes the check in [Which CRDs are read on their own](#which-crds-are-read-on-their-own). Any other CRD is opt-in. An aggregated API you opt in to can reach into workloads or return Secret contents, so opting in is your call. The table shows what the agent's ServiceAccount is granted, for the release `setdrift-agent`.

| Kind | API group | Resource | Verbs | Scope | For |
|---|---|---|---|---|---|
| ClusterRole | (core) | `configmaps`, `endpoints`, `limitranges`, `namespaces`, `nodes`, `persistentvolumeclaims`, `persistentvolumes`, `pods`, `podtemplates`, `replicationcontrollers`, `resourcequotas`, `serviceaccounts`, `services` | `get`, `list`, `watch` | the whole cluster | Capturing the cluster as `export` does, and watching for changes, metadata only. Endpoints, EndpointSlices, HorizontalPodAutoscalers and ResourceQuotas are watched whole, and the agent keeps only a hash of what each holds |
| ClusterRole `setdrift-agent` | the built-in groups (`apps`, `batch`, `networking.k8s.io`, `rbac.authorization.k8s.io`, `storage.k8s.io` and the rest) | each resource by name, like `deployments` and `statefulsets` in `apps` | `get`, `list`, `watch` | the whole cluster | The same |
| ClusterRole `setdrift-agent-crds`, written by the role syncer | each CRD's group, and the group of each resource in `rbac.extraApiResources` | each resource by name, from the CRDs and discovery, and only the ones you name in an aggregated API's group | `get`, `list`, `watch` | the whole cluster | The same, for custom resources |

The core resources are in the ClusterRole `setdrift-agent` too, so the first row is that role's first rule. With `rbac.syncRoles=false` there's no second ClusterRole. Each CRD's resources when the chart is installed or upgraded are then rules of `setdrift-agent` too, one for each group, with each resource named, and each resource in `rbac.extraApiResources` is a rule of its own that names it. No rule grants a whole group.

### Why the groups are named

### Why the resources are named

RBAC can only grant, never deny. A rule for every group (`*`) would also grant Secrets, and every subresource that reaches into a pod or node, like `pods/exec`, `pods/log` and `nodes/proxy`. So the roles name each group and each resource instead. A rule that names `orders` doesn't match `orders/status`, so no rule grants a subresource.

It never grants `aks.clusterconfig.azure.com` or `clusterconfig.azure.com`, whose ExtensionConfigs and FluxConfigs hold the protected settings and Git credentials Azure sends AKS and Arc clusters ([Microsoft's data exchange page](https://learn.microsoft.com/en-us/azure/azure-arc/kubernetes/conceptual-data-exchange)). It never grants `tap.linkerd.io` either, which streams live requests, not configuration. The chart refuses all three in `rbac.extraApiResources` and `rbac.renderedGroups`, the role syncer skips them, and the admission policy refuses them.

It grants none on Secrets, and the chart makes no Role. The agent can't create, change or delete anything. The enrollment token reaches the pod as a mounted volume, so the agent needs no access to its Secret. To apply this RBAC from a file yourself, see [Apply the RBAC yourself](#apply-the-rbac-yourself).

## What changes the agent's RBAC

A CRD installed after the chart would go unread under a list fixed at install, so a role syncer keeps the list in step with the cluster. It runs the agent's own image, once as a hook Job, `setdrift-agent-roles-now`, as soon as the chart is installed, upgraded or rolled back to, then hourly as a CronJob, `setdrift-agent-roles`, one run at a time. The hourly run is 5 minutes before the agent's hourly snapshot, so that snapshot reads what the run granted. The chart works the minute out from the `kube-system` namespace's UID, as the agent does, or takes it from `rbac.syncMinute`. New CRDs mostly arrive when a cluster is set up, so an hourly run keeps the syncer's footprint small. The syncer reads CRD and APIService definitions, never a custom resource, and writes one ClusterRole, `setdrift-agent-crds`, which the chart binds to the agent but never renders, so Helm and Argo CD never fight the syncer over it. The syncer cleans up after itself. The CronJob keeps its last run that passed and its last that failed, for `kubectl logs`, and deletes the rest with their pods. Each run tries once more before it fails. A run you start by hand, and a hook Job that failed, go a day after they end, and a failed uninstall hook goes after 10 minutes. Uninstalling leaves no Job, pod or role behind. Kubernetes keeps a CronJob's name to 52 characters, so for a release name longer than 46 characters the CronJob and the syncer's Jobs take its first 37 characters and 8 hex digits of its SHA-256 instead, like `<first 37>-1a2b3c4d-roles`. With a `capture.interval` that isn't written in whole hours, minutes and seconds, like `1.5h`, the chart can't work out the minute, so it fails and asks for `1h30m` or `rbac.syncMinute`.

| What changes | When | From where |
|---|---|---|
| The ClusterRole `setdrift-agent`, the core and built-in resources | `helm install` and `helm upgrade` | The chart |
| The ClusterRole `setdrift-agent-crds`, one rule per CRD group, naming each CRD that passes the check | On install, upgrade and rollback, then hourly, so a new CRD within the hour | The role syncer, by server-side apply under its own field manager, `setdrift-role-syncer`. It writes the whole rule list each run, so a deleted CRD's rule goes too |
| The resources in `rbac.extraApiResources` | The `helm upgrade` that sets them, by its hook Job | The role syncer, naming only those resources |
| The admission policy `setdrift-agent-rbac` and its binding | `helm install` and `helm upgrade` | The chart |
| Removing `setdrift-agent-crds` | `helm uninstall`, `helm rollback` or `helm upgrade` to a chart without the syncer, `rbac.syncRoles=false`, or Argo CD pruning the chart's objects | The Kubernetes garbage collector, since the role's owner is the chart's binding `setdrift-agent-crds`, which each of these deletes. On `helm uninstall` the chart's pre-delete hook Job deletes it at once too |

Each run skips, one at a time, any group or resource the admission policy would refuse, and logs it, so one bad CRD can't stop the rest. That includes a CRD in a group the API server serves itself, like `storage.k8s.io`, or a group without a dot, whose resources only the chart's own role names. A CRD's group that an aggregated API also serves is skipped, and only the resources you name in `rbac.extraApiResources` are read (see [Aggregated APIs are opt-in](#aggregated-apis-are-opt-in)). With `rbac.customResourceGroups=false` the syncer writes only the resources in `rbac.extraApiResources`. With `rbac.syncRoles=false` there's no syncer, and the chart looks the CRDs up when it's installed or upgraded, as before.

Between two runs, a new CRD is unread. Each snapshot names it in the `UNREAD_GROUPS` finding with the syncer's next run, like `at its next run, at 14:55 UTC`, or in an `UNREAD_CRD_NEEDS_OPTIN` finding when the syncer won't grant it on its own.

The syncer has its own ServiceAccount, `setdrift-agent-roles`, apart from the agent's, so the agent can't write its own role and the syncer can't read a custom resource.

| The syncer can | Why |
|---|---|
| `get` and `list` CRDs and APIServices | To find each group, and the aggregated ones |
| `get` the policy and binding `setdrift-agent-rbac`, by name | To check them before it writes |
| `get`, `create`, `update`, `patch`, `escalate` and `delete` the ClusterRole `setdrift-agent-crds`, by name | To write its role. `escalate` lets it name resources it can't read itself, and server-side apply sends even a create to the role's own name, so RBAC keeps every verb to that one role |
| `get` the ClusterRoleBinding `setdrift-agent-crds`, by name | To make it the role's owner |

It can't write admission policies, bindings or any other role, and its NetworkPolicy lets it reach the API server only.

## Which CRDs are read on their own

RBAC can't tell a CRD that holds credentials from one that doesn't, so the syncer reads each CRD's schema before it grants it. It grants a CRD on its own only when every served version's `openAPIV3Schema` passes all of these.

- It's structural all the way down. There's no `x-kubernetes-preserve-unknown-fields` anywhere, no field or list item that takes a value of any type, and no `additionalProperties: true`.
- Nothing holds whatever its keys or names say, whatever the field is called. That's a map of strings, like `labels` or `data`, and a list or map of name and value objects, like a container's `env` or Argo CD's `helm.parameters`. An object counts as a name and a value when it has a `value` field, or a field named like a name or a key with one other free string beside it, like `{key, data}` or `{name, val}`. A string named like a document counts too, like `values`, `valuesYaml`, `userData`, `script`, `cloudConfig` or a file's `content`, and so do encoded bytes, a string with `format: byte`. A key or a line there can be `DB_PASSWORD`.
- No field, at any depth, is named like a credential when it's a string, an int-or-string or a list of strings. The names are judged by their words, in any case and with any separator, like `password`, `passWord`, `pw`, `passwd`, `secret`, `token`, `apiKey` or `api_key`, `privateKey`, `pem`, `keyData`, `credentials`, `clientSecret`, `certKey` or `tlsKey`, `kubeconfig`, `bearer`, `authorization`, `pat`, `jwk`, `otp`, `seed`, `sas`, `connectionString`, `databaseUrl` and `webhookUrl`. A field is judged with its parent's name too, so `tls.key` counts. A boolean or a number named like one holds none, like cert-manager's `disableAccountKeyGeneration`.
- Under an object or list named like a credential, like `password`, `tokens` or `privateKey`, every free string is taken for the credential, like `password.value` or `privateKey.pem`. A free string is one without an enum, and not a Kubernetes quantity, like a NodePool's `limits`. Only an enum, a number, a boolean and a field that points elsewhere, like `secretName` or `existingSecret`, pass. So cert-manager's `privateKey` settings, whose fields are enums and a size, pass.
- A field that points to a credential kept elsewhere, like `secretRef` or `issuerRef`, holds a reference only when it has a name and isn't a name and a value, like `{name, key}` or `{group, kind, name}`. Anything else under it is taken for the credential, like `credentialsRef.data` or `secretRef.value`.

The syncer reads the API server's own types too, from `/openapi/v3`, at each run. These are the types the agent already reads in the built-in objects, under the same redaction, like a pod template, `ObjectMeta`'s labels and annotations, `ResourceRequirements`, `EnvVar` and `SecretKeySelector`. Only the types nested in the resources the chart's role reads count, never a kind's own fields, like a ConfigMap's `data`. A part of a CRD's schema that's a structural subset of one of them isn't checked further. Every field there is one of that type's fields, with a type it takes. So a NodePool's pod labels, taints and requirements, or a ServiceMonitor's `password` that's a `SecretKeySelector`, pass. A field named like a credential or a pointer is only ever taken for a reference type, like `SecretKeySelector` or `ObjectReference`, never an `EnvVar`, so `secretRef.value` stays opt-in. Everything else gets the checks above, so a literal `password` field or an unknown list of names and values stays opt-in. If the syncer can't read `/openapi/v3`, it checks every field, which grants less, never more. The agent reads the same types for its findings.

Of the CRDs SetDrift tests against, Karpenter's NodePool is granted on its own. cert-manager's Certificate stays opt-in for its literal `spec.keystores.jks.password`, and its Issuer for its encoded CA bundle and a DNS webhook's config, which takes any value. Gateway API's HTTPRoute stays opt-in for its header matches, each a name and a value. prometheus-operator's ServiceMonitor and PodMonitor stay opt-in for the free `type` beside their authorization's credentials, and for OAuth 2's `endpointParams`, a map of strings.

Any other CRD isn't granted, and each snapshot names it in its own `UNREAD_CRD_NEEDS_OPTIN` finding, a note, with why and the command that opts it in. You opt in with `rbac.extraApiResources`, one resource at a time, as for an aggregated API. The syncer never grants a CRD's group whole. Redaction still runs on every object the agent reads, opted in or not.

```text
opt-in: payments in shop.acme.example.com (Payment) isn't read unless you opt in, since its CRD's schema has a field named like a credential, spec.auth.password in v1. The role syncer grants a new CRD on its own only when every served version's schema is structural and names no field like a credential, so the objects it reads are ones redaction can judge field by field. To opt in to this resource, run helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 -n setdrift --reset-then-reuse-values --set-json 'rbac.extraApiResources=[{"group":"shop.acme.example.com","resource":"payments"}]'. With Argo CD or helm template, set rbac.extraApiResources in your values to [{group: shop.acme.example.com, resource: payments}]. The command also grants any resources the UNREAD_GROUPS finding names. Each command sets the whole list from what the agent reads now, so run one, then take the next from the following snapshot's findings.
```

Each snapshot records the resources in `rbac.extraApiResources` the agent was started with, so a command made from it keeps every opt-in (see [What a snapshot holds](#what-a-snapshot-holds)).

Before an install or upgrade with the syncer, the chart checks any ClusterRole `setdrift-agent-crds` already there. If someone else wrote it, or it's being deleted, held by a finalizer, aggregated or owned by anything but the chart's binding, the chart fails with the commands that clear it, rather than bind the agent to a role it didn't write.

## The boundary and what's left

RBAC alone can't limit what the syncer writes into its role, since `escalate` lets it grant anything. The boundary is the admission policy the chart installs, `setdrift-agent-rbac`, with a binding that denies. Each layer below narrows what a mistake or a compromise can reach.

| Layer | What it holds to |
|---|---|
| The admission policy, on the two ClusterRoles | `get`, `list` and `watch` only. No `*` group, no subresource, no URL, no resource named `secrets` in any group or case, none of the three groups the agent never reads in any spelling, no aggregation rule. The core group only in `setdrift-agent`, with each resource named. In `setdrift-agent-crds`, each resource named, and no group the API server serves itself or without a dot, in any case or with a trailing dot. `setdrift-agent` may grant every resource of other groups only as its second rule, after exactly the chart's core rule, the shape of an older chart's role, so a rollback works, and only for v0.6.1's built-in groups and groups no aggregated API serves. The syncer's role carries only `app.kubernetes.io/` labels, no finalizer, and no owner but the chart's binding, so no aggregating ClusterRole, like `view`, picks its rules up and nothing holds it back from deletion. An update that only removes labels, finalizers or owners is let through, so a stuck role can always be cleared |
| The admission policy, on the syncer's own role | `setdrift-agent-roles` holds exactly the chart's rules above, so no one can widen what the syncer may do while the policy is installed |
| The admission policy, on bindings | Only the chart's bindings `setdrift-agent`, `setdrift-agent-crds` and `setdrift-agent-roles` may name the agent or the syncer, by ServiceAccount, user name or the group of every ServiceAccount in `setdrift`, each to its own ClusterRole and ServiceAccount. That includes a RoleBinding in `setdrift` naming the ServiceAccount without a namespace, which Kubernetes reads as the binding's own |
| The admission policy, on the syncer | The syncer may write only `setdrift-agent-crds`, keyed on who asks, whatever RBAC allows |
| The syncer's own check | Before each write it checks the policy and its binding exist and are the chart's, field for field, with `validationActions: [Deny]`. If not, it writes nothing and its Job fails. A role `setdrift-agent-crds` it didn't write, or one held by a finalizer, it deletes and writes again |
| The agent's check | Before every snapshot it runs the same check, and while it fails each snapshot carries an `RBAC_POLICY_MISSING` finding, an error. When `setdrift-agent-crds` is being deleted, isn't only the syncer's, like one with a label or annotation outside `app.kubernetes.io/`, is missing 10 minutes after the chart made its binding, or is owned by an earlier binding than the one there now, or the syncer's last run failed, after one retry, each snapshot carries an `RBAC_SYNC_FAILED` finding, also an error. A binding made again, as `helm upgrade --force` or Argo CD's `Replace=true` do, gets a new UID, so the garbage collector deletes the role it owned, and the hook Job of that upgrade or sync writes it again. It still stops if it can read Secrets, write anything, read a group it never reads, or reach Secrets another way (see [What the agent must not do](#what-the-agent-must-not-do)) |
| `matchConditions` | Keep the policy to the chart's roles and bindings, the syncer's requests, and bindings in any namespace that name the agent, the syncer, or the group of every ServiceAccount in the agent's namespace. That's why the agent needs a dedicated namespace. A mistake in the policy can't refuse RBAC writes anywhere else in the cluster |

Some risk is left, and it's accepted while the layers keep narrowing it.

- **Cluster admins can remove the boundary.** Anyone who can delete or change admission policies can turn it off, and no admission policy can guard another. The agent's `RBAC_POLICY_MISSING` finding shows it, and `helm upgrade` puts it back.
- **A compromised syncer while the policy is gone could grant anything.** The syncer refuses to write without the policy, but a compromised one wouldn't. Its ServiceAccount, its NetworkPolicy and the finding are what's left between the two.
- **A compromised syncer while the policy binding is missing could add an aggregation label** to `setdrift-agent-crds`, like `rbac.authorization.k8s.io/aggregate-to-view`. That label hands the role's reads to the built-in `view`, `edit` and `admin` roles, and so to everyone who holds them, until the next honest sync, which deletes the role and writes it again without the label. The agent's `RBAC_SYNC_FAILED` finding names any label or annotation outside `app.kubernetes.io/` on the role in the meantime.
- **A compromised syncer with the policy in place** can still widen reads within the boundary, to the named resources of any group that isn't the core group or one the API server serves itself, an aggregated API's included. The policy sees the APIServices, but lets a named resource in an aggregated API's group through, since that's how an opt-in is written. It can also remove reads. It can't grant a write, a Secret or a subresource.
- **An APIService can take over a CRD's group** between two syncs. The syncer and the agent check the APIServices each run, but for up to an hour the agent can read resources an aggregated API now serves in that group, by the names the CRD had.
- **Custom resources that hold secrets in plain text** in a field with an ordinary name, like `spec.note`, pass the schema check, so they depend on the collector's redaction, which drops credential-shaped fields and checks for high-entropy values. So do the CRDs you opt in to.
- **A CRD can change its schema between two runs.** One granted when it passed the check stays granted until the next run, up to an hour, after a change that adds `x-kubernetes-preserve-unknown-fields`, a map of strings or a credential's field.
- **Anyone who can create CRDs widens what the agent reads**, within the boundary. That's consistent with reading everything but Secrets, and matters on a cluster shared by teams.
- **A new CRD is unread for up to an hour.** Each snapshot in that time names it in an `UNREAD_GROUPS` finding, with the syncer's next run. A `helm upgrade` runs the syncer at once.
- **Wildcards hold only during a rollback.** No role this chart renders grants a whole group, with `rbac.syncRoles=false` too. While a rollback to an older chart is in progress, the ClusterRole `setdrift-agent` grants every resource of its non-core groups, the shape of the older charts, which the policy allows for that role alone, as its second rule. A CRD's only subresources are `status` and `scale`, and the policy refuses an aggregated API's group there. Someone who can update that role could still add a CRD group, or `clusterconfig.azure.com` and `tap.linkerd.io`, which v0.6.1 didn't leave out, to that rule while the policy is installed. The policy can't tell an older chart from that edit, and the agent's own check stops it only if it can then read Secrets or write.
- **The policy lets a named resource in an aggregated API's group through.** That's how an opt-in is written. The syncer leaves those groups out each run but for the opt-ins, and the agent's check names them.
- **The policy has a size limit.** The API server limits what each policy expression may cost. The syncer's role passes with 5,000 CRD groups of four resources each, tested on kind, and fails short of 7,000, far past what clusters run. Past that the API server refuses the role, the syncer's run fails, and the agent raises `RBAC_SYNC_FAILED`.
- **A binding to a group every ServiceAccount is in**, like `system:authenticated`, isn't refused, since refusing those would block the cluster's own. The agent's own check stops it if that grants more than reads.
- **The images policy is a sample.** The admission policy that pins the agent's image digests ships as a file to apply, not as part of the chart (see [Admission policy](#admission-policy)).

## Groups it can't read

A named list can miss a group. It can be a CRD the role syncer hasn't added yet, a group the chart couldn't look up because it was rendered without a cluster, or an API that isn't a CRD. So the agent checks when it starts and before every snapshot. It reads the groups the cluster serves, and asks the API server which ones it can't list across the cluster. Each snapshot names them in one `UNREAD_GROUPS` finding, with the command that grants them, and the agent logs it as `not read`.

Some types the agent doesn't read on purpose, and they aren't counted. These are Secrets, the three groups it never reads, the groups that only compute metrics live (`metrics.k8s.io`, `custom.metrics.k8s.io` and `external.metrics.k8s.io`), the types it skips as runtime state, like Events and Leases, and the kinds your capture settings leave out. A core type it can't read shows only as a `LIST_FAILED` finding, since `rbac.extraApiResources` can't add one.

```text
the agent can't read 1 API group, so its objects aren't in this snapshot: shop.acme.example.com (Cart, Order). To read it, run helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 -n setdrift --reset-then-reuse-values. Each command sets the whole list from what the agent reads now, so run one, then take the next from the following snapshot's findings.
```

The command follows how the chart chose its custom resource groups.

| The chart | The command |
|---|---|
| Runs the role syncer, the default | A CRD that passes the schema check needs no command, the syncer adds it at its next run, which the finding names with where to look if it doesn't. Any other CRD gets its own `UNREAD_CRD_NEEDS_OPTIN` finding (see [Which CRDs are read on their own](#which-crds-are-read-on-their-own)). A resource that isn't a CRD's goes in `rbac.extraApiResources`, set with every resource listed there now, since a list set on the command line replaces the one there |
| Set `rbac.syncRoles=false`, and looked up the CRDs at install | A plain `helm upgrade` names every CRD's resources. A resource that isn't a CRD's goes in `rbac.extraApiResources`, the same way |
| Set `rbac.customResourceGroups=false` | Every resource goes in `rbac.extraApiResources`, CRDs' too, with the ones listed there now |
| Was rendered without a cluster, as under Argo CD | The `rbac.extraApiResources` items to add to your values, beside the ones listed there now |
| Set `rbac.create=false`, with a ClusterRole you apply yourself | A rule to add to that ClusterRole for each group, naming its resources |

The command uses `--reset-then-reuse-values`, as every upgrade should. With the Guarded install it passes `gatekeeper.serviceAccountKeys` too. When the agent can't tell its release, namespace or chart version, the command holds `RELEASE`, `NAMESPACE` or `CHART` to replace. A list too long for the command becomes the groups to add to your values file. Each command sets the whole list from what the agent reads now, so run one, then take the next from the following snapshot's findings. `setdrift diff` prints the finding under "Not readable by the agent, so not compared". The types it names still show one by one as `LIST_FAILED` findings.

## Aggregated APIs are opt-in

An aggregated API is a separate server the API server passes requests to, registered with an APIService, like a made-up `usage.acme.example.com` served by the Service `acme/usage-api`. The agent doesn't read one unless you opt in, even when a CRD has the same group, since the APIService takes over that group's version. Aggregated APIs can serve resources that reach into workloads, like a VM's console, or that return Secret contents, like OpenShift's imagestreams/secrets in image.openshift.io. So you opt in one resource at a time, in `rbac.extraApiResources`, never a whole group, a `*` or a subresource.

```yaml
rbac:
  extraApiResources:
    - group: usage.acme.example.com
      resource: usages
```

The chart refuses an item that names the core group, a group the API server serves itself, one of the groups the agent never reads, `*`, a subresource or `secrets`, and the role syncer and the admission policy refuse the same.

Each aggregated resource the agent can't read gets its own `UNREAD_AGGREGATED_RESOURCE` finding, marked optional, apart from `UNREAD_GROUPS`. It says what serves the resource, and gives the command and the `rbac.extraApiResources` item that opt in to that resource alone. The command also grants the resources `UNREAD_GROUPS` names. When the agent can't tell a group's resource names, the finding names the group and says how to list them. When the agent can't read the cluster's APIServices to tell whether a group is aggregated, and the group isn't built in, it's held back the same way, a CRD's group too, so no fix command grants it by surprise. Declining is a choice, not a gap.

```text
optional: usages in usage.acme.example.com (Usage) is served by an aggregated API, the Service acme/usage-api rather than the API server itself, so the agent doesn't read it unless you opt in. Aggregated APIs can serve resources that reach into workloads, like a VM's console, or that return Secret contents, like OpenShift's imagestreams/secrets in image.openshift.io, so the agent reads only the resources you name, one at a time, never a whole group or a subresource. To opt in to this resource, run helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 -n setdrift --reset-then-reuse-values --set-json 'rbac.extraApiResources=[{"group":"usage.acme.example.com","resource":"usages"}]'. With Argo CD or helm template, set rbac.extraApiResources in your values to [{group: usage.acme.example.com, resource: usages}]. The command also grants any resources the UNREAD_GROUPS finding names. Each command sets the whole list from what the agent reads now, so run one, then take the next from the following snapshot's findings.
```

### From rbac.extraApiGroups

Earlier charts took `rbac.extraApiGroups`, which granted every resource of each group. This chart refuses it, and the upgrade fails with the `rbac.extraApiResources` that names the same resources one by one, from the cluster's CRDs or, for an aggregated API, with the `kubectl api-resources` command that lists them. The chart never converts it for you, since that would grant whatever the group serves. Check each resource, then upgrade with the line the message gives, like this one.

```sh
helm upgrade setdrift-agent oci://ghcr.io/setdrift/charts/setdrift-agent --version 0.7.0 -n setdrift --reset-then-reuse-values \
  --set-json 'rbac.extraApiGroups=null' \
  --set-json 'rbac.extraApiResources=[{"group":"usage.acme.example.com","resource":"usages"}]'
```

A CRD's group needs no item with the role syncer, which reads every CRD.

To roll such a release back to v0.6.1 later, take its aggregated group out first (see [Rollback](rollback.md#from-an-aggregated-group-to-v061)).

### From an unlisted rbac.renderedGroups group

With `rbac.syncRoles=false` and no cluster to look the CRDs up in, as under Argo CD or `helm template`, earlier charts granted every resource of each group in [`rbac.renderedGroups`](settings.md#rbacrenderedgroups). This chart names each resource instead, and it knows the resources of the 22 default groups only. Any other group there fails the render with `rbac.renderedGroups: the chart doesn't know the resources of`, before anything changes in the cluster. Take the group out of `rbac.renderedGroups` and name each of its resources in [`rbac.extraApiResources`](settings.md#rbacextraapiresources). List them first.

```sh
kubectl api-resources --api-group=shop.acme.example.com -o name
```

Each line is a resource and its group, like `carts.shop.acme.example.com`, and the resource is the part before the first dot. Then set them in your values, beside the default groups you keep.

```yaml
rbac:
  syncRoles: false
  renderedGroups:
    - cert-manager.io
  extraApiResources:
    - group: shop.acme.example.com
      resource: carts
    - group: shop.acme.example.com
      resource: orders
```

A resource the group adds later shows in each snapshot's `UNREAD_GROUPS` finding, with the item to add. With `rbac.syncRoles` on, the default, the role syncer reads every CRD wherever the chart is rendered, so no list is needed.

## What the agent must not do

The agent checks its own permissions when it starts and before every snapshot. It asks the API server, with a SelfSubjectAccessReview for each permission below in every namespace, and a SelfSubjectRulesReview in its own namespace and in each one whose RoleBindings name its ServiceAccount, its groups or every authenticated user.

| It must not | Why |
|---|---|
| `get`, `list` or `watch` `secrets`, even one Secret by name | Reads Secret values |
| `create` `pods`, or `create`, `update` or `patch` Deployments, ReplicaSets, StatefulSets, DaemonSets, Jobs, CronJobs or ReplicationControllers | A new or changed pod can mount any Secret in its namespace |
| `update` or `patch` `pods` or `pods/ephemeralcontainers` | A changed image or an added container runs with the pod's Secrets |
| `create` or `get` `pods/exec`, `pods/attach` or `pods/portforward` | Reaches into a running pod that holds one |
| `create` or `get` `pods/proxy` or `services/proxy` | Reaches a pod's ports through the API server |
| `create` `serviceaccounts/token`, `impersonate` users, groups or ServiceAccounts | Becomes someone who can read Secrets |
| `bind` or `escalate` roles or ClusterRoles | Grants itself more |
| `get` or `create` `nodes/proxy` | Reaches the kubelet, and every pod on the node |

Past the list, the agent holds itself to reads. Any verb but `get`, `list` and `watch` that a SelfSubjectRulesReview shows, on any resource, stops it the same way, as does any URL past the discovery and health ones every client reads, like `/api`, `/apis`, `/version` and `/healthz`. So does a read of a group it never reads, in any spelling, or of every group (`*`), like one a binding to `system:authenticated` could give. The only writes it may hold are the self-reviews it makes these checks with. A binding in its own namespace that names its ServiceAccount without a namespace counts as naming it.

A rule limited to some names counts the same as one without them. If the agent holds any of them, it logs the refusal, sends it in its health report with SetDrift, and exits with a termination message that names each binding and how to remove it. Kubernetes restarts it, it checks again, and the pod stays in `CrashLoopBackOff` until the binding is gone. There's no setting to turn this off. [Troubleshooting](troubleshooting.md#the-agent-refuses-to-run) shows the message.

## Apply the RBAC yourself

Download the file from the release's tag, read it, and apply it. It grants `get`, `list` and `watch` only, and none on Secrets. Then install the chart with `rbac.create=false`, so the chart makes no RBAC of its own. The [Guarded install with your own bucket](install.md#guarded-install-with-your-own-bucket) does this, and it works with any install.

```sh
curl -fsSLO https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.7.0/deploy/agent/rbac.yaml
kubectl apply -f rbac.yaml
```

The file is the chart's own ClusterRole for a release named `setdrift-agent` in `setdrift`, rendered without a cluster, so its custom resources are those of the common groups in [`rbac.renderedGroups`](settings.md#rbacrenderedgroups). Every rule names its resources, and none grants a whole group. For each of your own CRDs' groups, add a rule like theirs that names its resources, from `kubectl api-resources --api-group=GROUP -o name`. A resource it doesn't list shows in each snapshot's `UNREAD_GROUPS` finding, with the rules to add. Compare the file between releases before you apply a new one, since a change in it is a change in what the agent can read.

```sh
diff <(curl -fsSL https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.6.1/deploy/agent/rbac.yaml) \
  <(curl -fsSL https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.7.0/deploy/agent/rbac.yaml)
```

## Tokens and exec

The chart makes two ValidatingAdmissionPolicies of its own, each with a binding that denies and `failurePolicy: Fail`, so an API server that can't run them refuses the request. They're named after the release and apply only in its namespace.

| Policy | Refuses |
|---|---|
| `setdrift-agent-tokens` | A token for the agent's ServiceAccount or the role syncer's, `setdrift-agent-roles`, from anyone but the kubelet, like `kubectl create token setdrift-agent`, and a legacy token Secret for either. A clone or snapshot of the claim that holds the agent's signing key. A pod or workload that runs as either ServiceAccount, or mounts or reads that claim, the enrollment Secret or `s3.credentialsSecret`, unless it runs as the chart runs it (see below). A copy made with `kubectl debug --copy-to`, and a debug container from anyone outside a break-glass group, too |
| `setdrift-agent-exec` | `kubectl exec`, `attach`, `port-forward` and `debug` in the agent's pod, the role syncer's Job pods, and the collector's and the gatekeeper's in the guarded install, from anyone outside a break-glass group. The first three arrive as `CONNECT`, a debug container as an `UPDATE` of `pods/ephemeralcontainers` |

Running as the chart runs it means it's the chart's Deployment, the agent's or the gatekeeper's, or a ReplicaSet or pod that Kubernetes' Deployment or ReplicaSet controller made from one. For the role syncer, it's the chart's CronJob `setdrift-agent-roles` or its hook Jobs `setdrift-agent-roles-now` and `setdrift-agent-roles-remove`, a Job the CronJob controller made from that CronJob, a run you make by hand with `kubectl create job --from=cronjob/setdrift-agent-roles` under a name that starts with `setdrift-agent-roles-`, or a pod the Job controller made from one of those Jobs. Its only bare arguments are `sync-roles` and `--remove`. A pod or ReplicaSet you make yourself is refused, even with the agent's image. Every container, init container and debug container has these.

- A SetDrift image repository, with the image's own command. No lifecycle hook, and no probe but the chart's own, so nothing runs another command in it. No `hostAliases` or `dnsConfig`.
- Only the chart's environment and what the clouds' identity webhooks add, for IRSA, EKS Pod Identity and Azure Workload Identity. A variable that says where a token is read from or sent, like `AWS_CONTAINER_CREDENTIALS_FULL_URI` or `AZURE_AUTHORITY_HOST`, has the webhook's own value. So `AWS_ENDPOINT_URL_STS`, `HTTPS_PROXY`, `SSL_CERT_FILE` or `GCE_METADATA_HOST` can't send a token or a snapshot elsewhere. `envFrom` names only `s3.credentialsSecret`.
- Only arguments the chart renders, each as `--flag=value`. Where a credential goes or is read from, like `--ingest-url`, `--s3-endpoint`, `--gate-address` or `--enrollment-token-file`, is what the chart renders.
- Only `emptyDir`, ConfigMap, downward API, its own claim and Secrets, and projected tokens for its own audiences (`setdrift-gatekeeper`, `sts.amazonaws.com`, `pods.eks.amazonaws.com` and `api://AzureADTokenExchange`).

The kubelet gets each pod's token for itself, as `system:node:<node>`, so SetDrift's pods still start. A sidecar injector, like a service mesh's, can't add a container to the agent's pod, so keep it out of the release's namespace. The exec policy knows SetDrift's pods by the names their Deployments give them, like `setdrift-agent-5d66db6984-wh85j`, and the role syncer's by the `setdrift-agent-roles-` its Jobs' names start with, so another pod in a namespace you share isn't covered. A release name longer than 46 letters is matched by its start, since Kubernetes cuts those pods' names.

### Break-glass

A member of a group in [`accessPolicies.breakGlassGroups`](settings.md#accesspoliciesbreakglassgroups), `setdrift:break-glass` by default, can still exec into SetDrift's pods. Reach it through impersonation, which needs `impersonate` on your user and on the group. Where the API server's audit log is on, it records each use under your own name.

```sh
kubectl -n setdrift exec deploy/setdrift-agent --as=$(kubectl auth whoami -o jsonpath='{.status.userInfo.username}') \
  --as-group=setdrift:break-glass -- /usr/bin/setdrift-agent --help
```

### What they can't reach

| Path | Why |
|---|---|
| Impersonating the agent, with `impersonate` on its ServiceAccount or on the user `system:serviceaccount:setdrift:setdrift-agent` | The API server acts as the agent before admission sees the request. Grant `impersonate` only to cluster admins |
| `nodes/proxy`, the kubelet's API | It execs into any pod on the node without the API server. The agent's own check refuses it for the agent. Grant it to no one else who doesn't need it |
| The cloud's access to a node, like SSH, AWS Systems Manager, `az vmss run-command` or GKE's node SSH | It runs on the node, outside Kubernetes |
| A pod that mounts the node's disk, with `hostPath` | It reads any volume on the node. Refuse it with Pod Security admission's `baseline` level on the namespace |
| Changing the Secrets or ConfigMaps the pods read, like the gatekeeper's signing keys or `s3.credentialsSecret` | It needs `update` on them, which you grant. Keep it to cluster admins |
| Deleting or changing the policies | A cluster admin can. Keep `validatingadmissionpolicies` writes to cluster admins. While either policy or its binding is missing or changed, each snapshot carries an `ACCESS_POLICY_MISSING` error |
| Kubernetes older than 1.30 | ValidatingAdmissionPolicy is v1 from 1.30, and the chart needs 1.30 or later, so it refuses to install on an older cluster |

Turn them off with [`accessPolicies.enabled=false`](settings.md#accesspoliciesenabled). Each snapshot then carries an `ACCESS_POLICY_MISSING` warning.

## Admission policy

The sample holds two ValidatingAdmissionPolicies, each with a binding that denies. It needs Kubernetes 1.30 or later.

With `rbac.syncRoles`, the default, the chart installs its own `setdrift-agent-rbac`, a stricter one that also bounds the role syncer (see [The boundary and what's left](#the-boundary-and-whats-left)), and the syncer and agent check it's the chart's, field for field. So apply only `setdrift-agent-images` from the sample, or the sample's `setdrift-agent-rbac` replaces the chart's, the syncer stops writing, and every snapshot carries an `RBAC_POLICY_MISSING` finding. The sample's `setdrift-agent-rbac` is for `rbac.create=false` or `rbac.syncRoles=false`. The images policy covers the syncer's CronJob and its uninstall Job too, since they run the agent's image.

| Policy | Refuses |
|---|---|
| `setdrift-agent-images` | A Pod, Deployment, ReplicaSet, StatefulSet, DaemonSet, Job or CronJob in `setdrift` whose image isn't in its `approved` list, by digest. Debug containers added with `kubectl debug` too |
| `setdrift-agent-rbac` | A RoleBinding or ClusterRoleBinding that names the agent's ServiceAccount, or the group of every ServiceAccount in `setdrift`, other than the chart's binding `setdrift-agent` to the ClusterRole `setdrift-agent`. A change to that ClusterRole that adds a verb past `get`, `list` and `watch`, reaches Secrets, a core wildcard or a core subresource, or aggregates other roles |

Download it, replace the zero digest in `approved` with the image digest you install, and apply it.

```sh
curl -fsSLO https://raw.githubusercontent.com/setdrift/setdrift-engine/v0.7.0/deploy/agent/admission-policy.yaml
sed -i.bak "s/sha256:0\{64\}/sha256:83fa5c109d0aaa0726c9496dc1434084513005e5ef028a12957fe1904b719ba4/" admission-policy.yaml
kubectl apply -f admission-policy.yaml
```

For the guarded install from the SetDrift app, apply [`deploy/gatekeeper/admission-policy.yaml`](../../deploy/gatekeeper/admission-policy.yaml) in place of the image policy. It has the same name, and approves both images, the collector's and the gatekeeper's, each by digest. The `setdrift-agent-rbac` policy still applies as it is. Install with `--set image.digest=<agent digest>`, so the collector runs the digest the policy approves.

A policy can't see what a role grants, so a binding to a wider group the agent is in, like `system:authenticated` or `system:serviceaccounts`, isn't refused. The agent's own check catches that one. Anyone who can delete the policies can turn them off, so keep that to your cluster admins.

## Next

- [Install](install.md#guarded-install-with-your-own-bucket), whose check shows each refusal
- [Upgrade](upgrade.md), for approving a new digest before an upgrade
- [Troubleshooting](troubleshooting.md), for `UNREAD_GROUPS` and the refusal message
