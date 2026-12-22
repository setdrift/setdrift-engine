// reads what the agent keeps of Helm release records without decoding them, the release from a record's labels

package collect

import (
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// helmReleaseType is the type of the Secrets Helm keeps its release records in
const helmReleaseType = "helm.sh/release.v1"

// lastAppliedAnnotation is the annotation kubectl apply leaves, it holds the object as applied, a Secret's values included
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// helmRecord tells if o is one of Helm's release records, a Secret of Helm's type or a ConfigMap Helm owns, named sh.helm.release.v1.*
func helmRecord(o *resource.Object) bool {
	gvk := o.GroupVersionKind()
	// checking if its in the core group and named like a record, if not its no record
	if gvk.Group != "" || !strings.HasPrefix(o.GetName(), "sh.helm.release.v1.") {
		return false
	}
	t, _ := o.Object["type"].(string)
	return (gvk.Kind == "Secret" && t == helmReleaseType) || (gvk.Kind == "ConfigMap" && o.GetLabels()["owner"] == "helm")
}

// helmFromLabels takes a Secret and gives back the release it records, from the labels Helm puts on its release records, nil for any other Secret
// Helm labels each record with the release name, its status and its revision (version), but not the chart, which a restore takes from the release's objects instead
func helmFromLabels(o *resource.Object) *snapshotv1alpha1.HelmRelease {
	labels := o.GetLabels()
	// checking if its a release record of the deployed revision, the others are superseded or failed and not kept
	if t, _ := o.Object["type"].(string); t != helmReleaseType || labels["owner"] != "helm" || labels["status"] != "deployed" ||
		!strings.HasPrefix(o.GetName(), "sh.helm.release.v1.") || labels["name"] == "" {
		return nil
	}
	rev, err := strconv.ParseInt(labels["version"], 10, 32)
	// checking if the revision isnt a number, if so its left at zero
	if err != nil {
		rev = 0
	}
	return &snapshotv1alpha1.HelmRelease{Namespace: o.GetNamespace(), Name: labels["name"], Revision: int32(rev)}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
