# golden

Exported by SetDrift. kustomization.yaml includes everything that can be
applied: CRDs first, then cluster-scoped resources, then each namespace.
redacted/ and external-secrets/ are not included; see their READMEs.

## What SetDrift found

**Applied by hand: 1 resource.** No GitOps tool, Helm or operator manages these,
so this export is the only record of them. Adopt them into Git (export with
`--unmanaged-only` to write just these):

| Namespace | Resources |
|---|---|
| (cluster-scoped) | ManagedResourceActivationPolicy default |

**Warnings:**

- 1 object has no metadata.namespace and is of a kind with no CustomResourceDefinition in the directory (ManagedResourceActivationPolicy), so it's exported as cluster-scoped (SCOPE_UNKNOWN)
- ManagedResourceActivationPolicy default: applying the default ManagedResourceActivationPolicy activates every ManagedResourceDefinition its spec.activate matches, which can't be undone, so check spec.activate against the target cluster's provider.defaultActivations Helm value first, or leave it out (DEFAULT_ACTIVATION_POLICY)

## Applying to a new cluster

RESTORE.md is the full checklist: secrets to fill in, volumes to copy,
controllers to install first, and what lives outside Kubernetes. In short:

Point Argo CD or Flux at this directory, or:

    kubectl apply --server-side -k .
