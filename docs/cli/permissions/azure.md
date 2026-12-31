# Azure permissions

On AKS, SetDrift reads the cluster through the Kubernetes API, with the kubeconfig you give it. That needs a way to get the kubeconfig, and the [Kubernetes permissions](kubernetes.md), which AKS grants in one of two ways depending on how the cluster is set up. Only `export --cloud` calls Azure itself, to read what Azure holds about the cluster.

## Azure API calls

`export --cloud` on AKS signs in the standard Azure way (environment variables, a workload or managed identity, or your `az login`) and makes only these reads, each a GET on Azure Resource Manager.

| Action | Resource | Feeds | Without it |
|---|---|---|---|
| `Microsoft.ContainerService/managedClusters/read` | the cluster, and the subscription unless `--cloud-cluster` and `--cloud-resource-group` name it | finding the cluster that keeps its nodes in the nodes' resource group; its version, tier, network settings, add-ons, node pools, OIDC issuer and workload identity, for the AKS RESTORE.md | the export stops before reading the cluster, since every later step depends on it; without the list on the subscription, it asks for the flags |
| `Microsoft.ManagedIdentity/userAssignedIdentities/read` | the subscription | finding the managed identities service accounts name by client ID, listed since Azure has no lookup by client ID | recorded, and RESTORE.md lists the identities as not read |
| `Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials/read` | those identities | the federated credentials that trust this cluster's issuer, which the new cluster needs its own of | recorded, and that identity's credentials are left out |
| `Microsoft.Authorization/roleAssignments/read` | the subscription | each identity's role assignments, listed in RESTORE.md | recorded, and that identity's roles are left out |
| `Microsoft.Authorization/roleDefinitions/read` | the roles assigned | each role's name and permissions, for the identity report | the role is shown by its ID, and the report leaves it out |

The built-in **Reader** role on the subscription covers all five. The SetDrift Cloud Read role in the [template](#templates) has exactly these. A ServiceAccount names its identity with the `azure.workload.identity/client-id` annotation; with none of those, only the cluster is read.

## Getting a kubeconfig

`az aks get-credentials` needs, on the cluster:

| Action | For |
|---|---|
| `Microsoft.ContainerService/managedClusters/read` | reading the cluster |
| `Microsoft.ContainerService/managedClusters/listClusterUserCredential/action` | the user kubeconfig, with which you sign in as yourself through Microsoft Entra ID |

The built-in role **Azure Kubernetes Service Cluster User Role** has exactly these two.

## Kubernetes access on AKS

- **A cluster with Kubernetes RBAC (the default on AKS Standard; AKS Automatic uses Azure RBAC for Kubernetes) -** bind your Entra ID user or group to `setdrift-export` or `setdrift-verify` from the [Kubernetes page](kubernetes.md) with a ClusterRoleBinding. Azure needs no other setup.
- **A cluster with Azure RBAC for Kubernetes -** Azure decides each Kubernetes request as a data action, named `Microsoft.ContainerService/managedClusters/[<group>/]<resource>/<read|write>`. `read` is what a `get` or `list` needs, and `write` what a `patch` needs. For what SetDrift uses:

| Data action | Kubernetes request | For |
|---|---|---|
| `Microsoft.ContainerService/managedClusters/*/read` | `get`, `list` on every type | `export` and `diff`: every object; a narrower set, like the built-in reader's, skips and names the rest |
| `Microsoft.ContainerService/managedClusters/secrets/read` | `list` `secrets` | Secrets with key names only (each value is dropped as soon as it is read) and Helm's release records |
| `Microsoft.ContainerService/managedClusters/nodes/read` | `list` `nodes` | identifying the platform, the node summary and the cluster profile |
| `Microsoft.ContainerService/managedClusters/namespaces/read` | `list`, `get` `namespaces` | finding the namespaces you can read; checking `-n` |
| `Microsoft.ContainerService/managedClusters/customresources/read` | `get`, `list` on custom resources | custom resources (CRD instances) |
| `Microsoft.ContainerService/managedClusters/*/write` | `patch` on what the export holds | `verify`'s server-side apply with `dryRun=All`. Azure checks it as a write, though the dry-run is discarded |

The built-in roles cover most of it:

- **Azure Kubernetes Service RBAC Reader** covers the namespaced built-in types `export` and `diff` read, like pods, deployments, services and config maps. It doesn't allow Secrets, RBAC objects (Roles, RoleBindings), nodes, other cluster-scoped types such as storage classes and persistent volumes, or custom resources. SetDrift skips each of those and names it. For a full export, use the SetDrift Export role below.
- **Azure Kubernetes Service RBAC Writer** covers `verify` except RBAC objects. It also allows real changes, so for a read-mostly account use a custom role.

Azure does not say whether it treats a dry-run `patch` differently from any other; assume it needs `write`, as above. The `*/read` and `*/write` forms are wildcards over every resource; Microsoft's own AKS roles list each data action instead (`.../pods/read`, `.../apps/deployments/read`, ...), and a custom role can do the same where wildcards are not wanted, at the cost of missing the types it doesn't name.

## Templates

[setdrift-roles.json](https://github.com/setdrift/setdrift-engine/blob/main/deploy/permissions/azure/setdrift-roles.json) is an ARM template for a subscription deployment. It defines four custom roles:

| Role | Actions | Data actions | For |
|---|---|---|---|
| SetDrift Cluster Access | the kubeconfig actions | none | clusters with Kubernetes RBAC, with the [Kubernetes templates](kubernetes.md#templates) applied in the cluster |
| SetDrift Export | the kubeconfig actions | `*/read` | `export` and `diff` on clusters with Azure RBAC for Kubernetes |
| SetDrift Verify | the kubeconfig actions | `*/read`, `*/write` | `verify` on clusters with Azure RBAC for Kubernetes |
| SetDrift Cloud Read | the [Azure API calls](#azure-api-calls) | none | `export --cloud` |

```sh
az deployment sub create --location eastus --template-file setdrift-roles.json
az role assignment create --assignee <user, group or principal> --role "SetDrift Export" \
  --scope $(az aks show -g <resource group> -n <cluster> --query id -o tsv)
```
