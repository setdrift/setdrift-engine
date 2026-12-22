// lists Secrets by name and type only, through the metadata API, for Limits.Secrets SecretMetadata, so no Secret's data is ever sent to the collector
// the metadata API gives no type, so the built-in types are found with a field selector list each

package collect

import (
	"context"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// secretTypes are the Secret types a names-only list finds with a field selector, the built-in ones and Helm's release records
// a Secret of any other type is kept with no type
var secretTypes = []string{
	"Opaque",
	"kubernetes.io/service-account-token",
	"kubernetes.io/dockercfg",
	"kubernetes.io/dockerconfigjson",
	"kubernetes.io/basic-auth",
	"kubernetes.io/ssh-auth",
	"kubernetes.io/tls",
	"bootstrap.kubernetes.io/token",
	helmReleaseType,
}

// helmReleaseType is the type of the Secrets Helm keeps its release records in
const helmReleaseType = "helm.sh/release.v1"

// lastAppliedAnnotation is the annotation kubectl apply leaves, it holds the object as applied, a Secret's values included, so it never reaches a stub
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// listSecretNames lists the Secrets of info through the metadata API, as complete objects holding only metadata and type
// each is marked with a NOT_READ redaction of data, so a restore never applies it, and a Helm release record gives the release from its labels
// the metadata API still sends annotations, so the last-applied one, which can hold the values, is dropped as each item is decoded
// managed fields name the data keys, so only who wrote the Secret and when are kept
func (c *ClusterCollector) listSecretNames(ctx context.Context, info *typeInfo, denied func(ns string)) ([]*resource.Object, error) {
	var out []*resource.Object
	byUID := map[types.UID]*resource.Object{}
	// invoking eachMetadata to page through every Secret's metadata, its defined in cluster.go
	err := c.eachMetadata(ctx, info.gvr, info.namespaced, metav1.ListOptions{}, func(pom *metav1.PartialObjectMetadata) error {
		// invoking secretStub to keep only the safe metadata, its defined below
		o, err := secretStub(pom, info)
		if err != nil {
			return err
		}
		out = append(out, o)
		byUID[pom.UID] = o
		return nil
	}, denied)
	if err != nil {
		return nil, err
	}
	// listing the Secrets of each known type, to set the type the metadata API leaves out
	for _, t := range secretTypes {
		opts := metav1.ListOptions{FieldSelector: "type=" + t}
		// invoking eachMetadata for this type, a namespace that refuses it already refused the list above
		err := c.eachMetadata(ctx, info.gvr, info.namespaced, opts, func(pom *metav1.PartialObjectMetadata) error {
			// checking if this Secret is one of the listed ones, one created since isnt
			if o, ok := byUID[pom.UID]; ok {
				o.Object["type"] = t
			}
			return nil
		}, func(string) {})
		if err != nil {
			return nil, err
		}
	}
	// reading each Helm release record's release from its labels
	for _, o := range out {
		// invoking helmFromLabels, its defined below
		o.HelmRelease = helmFromLabels(o)
	}
	return out, nil
}

// secretStub takes a Secret's metadata and gives back the object a names-only list keeps, metadata and the NOT_READ redaction, no data
func secretStub(pom *metav1.PartialObjectMetadata, info *typeInfo) (*resource.Object, error) {
	meta := pom.ObjectMeta.DeepCopy()
	// checking if it carries the last-applied annotation, if so its dropped, it can hold the values
	delete(meta.Annotations, lastAppliedAnnotation)
	// keeping who wrote it and when, without the fields, which name the data keys
	for i := range meta.ManagedFields {
		meta.ManagedFields[i].FieldsV1 = nil
	}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(meta)
	if err != nil {
		return nil, err
	}
	u := &unstructured.Unstructured{Object: map[string]any{"metadata": m}}
	u.SetAPIVersion(info.gvr.GroupVersion().String())
	u.SetKind(info.kind)
	o := resource.New(u)
	o.Redactions = []*snapshotv1alpha1.Redaction{{Path: "data", Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_NOT_READ}}
	return o, nil
}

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
