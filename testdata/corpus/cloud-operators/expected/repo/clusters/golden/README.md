# golden

Exported by SetDrift. kustomization.yaml includes everything that can be
applied: CRDs first, then cluster-scoped resources, then each namespace.
redacted/ and external-secrets/ are not included; see their READMEs.
cloud-resources/ is not included either: its objects manage real cloud
resources, and RESTORE.md says how to move each one.

## What SetDrift found

**Applied by hand: 6 resources.** No GitOps tool, Helm or operator manages
these, so this export is the only record of them. Adopt them into Git (export
with `--unmanaged-only` to write just these):

| Namespace | Resources |
|---|---|
| (cluster-scoped) | DeploymentRuntimeConfig shop-runtime; ManagedResourceActivationPolicy shop-aws; Namespace shop; Provider provider-aws-s3 |
| shop | AdoptedResource adopt-old-logs; Bucket acme-shop-old-logs |

**Warnings:**

- 7 objects have no metadata.namespace and are of kinds with no CustomResourceDefinition in the directory (DeploymentRuntimeConfig, Lock, ManagedResourceActivationPolicy, Provider), so they're exported as cluster-scoped (SCOPE_UNKNOWN)

## Applying to a new cluster

RESTORE.md is the full checklist: secrets to fill in, volumes to copy,
controllers to install first, and what lives outside Kubernetes. In short:

Point Argo CD or Flux at this directory, or:

    kubectl apply --server-side -k .
