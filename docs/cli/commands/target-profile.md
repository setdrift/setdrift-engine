# setdrift target-profile

Writes a target profile of an export's cluster: the file [`setdrift translate --target-profile`](translate.md#--target-profile) reads to know what the target cluster is. It says the cluster's platform, variant and region, and, for each object, what a trip to another platform changes, like a class's driver and parameters, a load balancer's certificate and health check, or a zone a workload is pinned to. Translating back to the cluster with it restores what it records. What it doesn't record takes the target's shape, as in any translation, like a class the cluster's claims name that the export doesn't hold. It only reads the export.

A translation doesn't remember where it came from. Going back is a translation like any other, and the profile is what says where back is.

## Synopsis

```sh
setdrift target-profile <path-to-export> [flags]
```

## Examples

Write the profile of an EKS cluster's export, translate it to GKE, and later translate the GKE cluster's export back with the profile:

```sh
setdrift target-profile acme-shop -o acme-shop-eks.yaml
setdrift translate acme-shop --to gke
setdrift translate acme-shop-gke --target-profile acme-shop-eks.yaml
```

Name the profile yourself, or write one for another platform, here EKS for a GKE cluster's export. It names only that platform, and you add what the cluster there should be.

```sh
setdrift target-profile acme-shop --name shop-prod -o shop-prod.yaml
setdrift target-profile acme-shop-gke --platform eks -o acme-shop-eks.yaml
```

The profile names each object it holds settings for, by kind, namespace and name:

```yaml
apiVersion: setdrift.io/v1alpha1
kind: TargetProfile
metadata:
  name: acme-shop
objects:
  Service/shop/web-lb:
    set:
      metadata.annotations.service.beta.kubernetes.io/aws-load-balancer-ssl-cert: arn:aws:acm:us-east-2:111122223333:certificate/0f2c1d8e
  StorageClass/fast:
    set:
      parameters:
        type: gp3
      provisioner: ebs.csi.eks.amazonaws.com
target:
  platform: eks
  region: us-east-2
```

## What it holds

| Object | What it holds |
|---|---|
| StorageClass, VolumeSnapshotClass | The platform's own driver and its parameters, and the default mark |
| SecretProviderClass | The platform's provider and its parameters, secret names only |
| Service | The platform's own load balancer annotations, like a certificate or health check, and its load balancer class |
| Ingress | The platform's own annotations and Ingress class |
| Pod templates | Node labels a workload selects that are the platform's own or name a zone or region |

The profile is checked as `--target-profile` checks it before it's written, so it always loads, and one with a value that looks like a secret isn't written. Edit it like any profile: add a `map` part, or required classes in `target`.

## Flags

### `--help`, `-h`

*on/off · default off*

Prints the command's help.

### `--name`

*text · default none*

The profile's name, its `metadata.name`. Left out, it's the export's directory name, like `acme-shop`.

### `--output`, `-o`

*text · default none*

The file to write the profile to. Left out, the profile goes to standard output.

### `--platform`

*text · default none*

The platform the profile is for, the export's own when left out. A profile for another platform names only that platform, since the export's objects say nothing of a cluster there. Exports made by SetDrift before v0.5.0 recorded on each translated class the class it was translated from, in `setdrift.io/source-class`. Those records are ignored, since each translation is source to destination, and the profile's first lines name the classes that carry one. Say the classes you want in `target.storage` or `objects`.

## See also

- [Target profiles](../target-profiles.md), what a profile holds and which answer wins
- [setdrift translate](translate.md), which reads the profile with `--target-profile`
- [setdrift export](export.md), which writes the export
