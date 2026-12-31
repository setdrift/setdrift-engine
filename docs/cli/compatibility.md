# Compatibility

- Built against client-go v0.38 (Kubernetes 1.38), for any conformant cluster.
- Export and verify are tested end to end on each release, on EKS 1.37 (Auto Mode), AKS 1.36, GKE 1.36 (regular channel) and kind. Translate is tested on real clusters from time to time, not on every release, and those runs check that a translation applies, not yet how each cloud then behaves.
- Supported on EKS for the current version and the two before it (EKS n-2). AKS and GKE have no stated support window yet. The versions above are the ones tested.
- There's no minimum Kubernetes version yet. Two features need a newer cluster. Naming who you are in a refusal needs 1.28, and reading the service network from a ServiceCIDR needs 1.33. On an older cluster, those two fall back as [Permissions](permissions/kubernetes.md) says.
