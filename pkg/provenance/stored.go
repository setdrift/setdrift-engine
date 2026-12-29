// marks the platform's own objects in a stored snapshot that a snapshot from an earlier version left unmarked, so a reader of stored snapshots sees them as a live run does

package provenance

import (
	"strings"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// aksOwned are objects AKS makes for itself that a snapshot an earlier agent took can leave unmarked, keyed by namespace/kind/name, with the one field manager that writes them
// the managed cluster autoscaler runs in AKS's control plane and writes its status ConfigMap in kube-system, the stage marks it from aksManagers on a cluster confidently AKS
var aksOwned = map[string]string{
	"kube-system/ConfigMap/cluster-autoscaler-status": "cluster-autoscaler",
}

// MarkPlatformOwned takes a stored snapshot and marks the objects of an AKS snapshot that AKS makes for itself as the platform's, as the stage does on a live run, so a diff leaves them out with the platform's own
// only an object every field manager of which is the one AKS's component uses moves, one anyone else wrote stays as it is, and a snapshot of another platform is left alone
// it changes s
func MarkPlatformOwned(s *snapshotv1alpha1.Snapshot) {
	// checking if its an AKS snapshot, if not none of AKS's objects are in it
	if !strings.EqualFold(s.GetCluster().GetPlatform(), "aks") {
		return
	}
	for _, r := range s.GetResources() {
		manager, ok := aksOwned[r.GetNamespace()+"/"+r.GetKind()+"/"+r.GetName()]
		// checking if its one of AKS's unmarked objects, not already the platform's and written by someone, if not its left as it is
		if !ok || r.GetProvenance().GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM || len(r.GetFieldManagers()) == 0 {
			continue
		}
		only := true
		// checking every field manager is AKS's component, if not someone else wrote it and it stays theirs
		for _, fm := range r.GetFieldManagers() {
			if fm.GetManager() != manager {
				only = false
			}
		}
		if only {
			r.Provenance = &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "aks"}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
