# Restoring shop on EKS

The cross-cloud version of this export's RESTORE.md, for an EKS cluster. Follow this one instead of that one. Steps that are the same on any cluster point to its sections by name. Commands run from the cluster's directory (where that RESTORE.md is), with `SRC` and `DST` set as it says.

## What comes over, and what doesn't

Everything in the export comes over, translated for EKS (README.md says what changed), except these, and why.

| What | Why | What to do |
|---|---|---|
| Secret values | SetDrift never copies them | Supply them, below |
| Load balancer addresses | A new cluster gets new addresses | Point DNS and clients at the new ones once they're assigned |

## 1. Check the Kubernetes version

The source ran Kubernetes v1.37.0.

```sh
kubectl --context "$DST" version
```

If the target's version is older (clouds don't all offer the newest), the apply still goes ahead, and the API server refuses any object that uses a field or version it doesn't have yet. `setdrift verify` lists those.

## 2. Create the CRDs and install the controllers

The "CustomResourceDefinitions" and "Controllers to install first" sections of RESTORE.md are the same on any cluster. Follow them now.

## 3. Apply the translation

Apply this directory, not the generic set.

```sh
kubectl --context "$DST" apply --server-side -k translations/tx2e
```

## 4. Supply the secret values

The "Secrets" section of RESTORE.md, the same on any cluster.

## 5. Check the result

```sh
setdrift verify --context "$DST" .
```

Verify picks this translation for an EKS cluster and counts what's decided in translate-decisions.yaml as explained.
