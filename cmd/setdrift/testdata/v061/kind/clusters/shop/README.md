# shop

Exported by SetDrift. kustomization.yaml includes everything that can be
applied: CRDs first, then cluster-scoped resources, then each namespace.
redacted/ and external-secrets/ are not included; see their READMEs.

## What SetDrift found

**Applied by hand: 9 resources.** No GitOps tool, Helm or operator manages
these, so this export is the only record of them. Adopt them into Git (export
with `--unmanaged-only` to write just these):

| Namespace | Resources |
|---|---|
| (cluster-scoped) | CustomResourceDefinition widgets.acme.io; Namespace shop |
| shop | ConfigMap escaped, json-in-string, neutral, neutral-base64, neutral-cert, neutral-escaped, neutral-json |

## Applying to a new cluster

RESTORE.md is the full checklist: secrets to fill in, volumes to copy,
controllers to install first, and what lives outside Kubernetes. In short:

Argo CD and Flux apply CustomResourceDefinitions before the resources that use
them, so point them at this directory. With kubectl, apply the CRDs first:
kubectl rejects a custom resource whose definition does not exist yet, even when
the definition is in the same apply.

    kubectl apply --server-side -k crds/
    kubectl wait --for condition=established --timeout=60s -k crds/
    kubectl apply --server-side -k .

## Cluster profile

cluster_profile/README.md describes the cluster as infrastructure: its cloud,
networks (pod, service and node ranges, VPC, subnets), DNS, storage and system
components, each with where it was found. Start there to recreate the cluster on
another platform or cloud.

## The platform/local/kind set

This directory is generic: it applies to any Kubernetes cluster. The source ran
on kind, high confidence. For a cluster on the same platform,
platform/local/kind/ is the same export plus what only that platform serves (see
its README), and RESTORE.md says which of its steps are for that platform.
