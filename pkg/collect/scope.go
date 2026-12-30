// decides whether a manifest read from a directory is namespaced, from a table of the built-in kinds and the directory's own CustomResourceDefinitions
// a namespaced object with no namespace is applied by kubectl into the current namespace, so --from-dir gives it the default namespace

package collect

import (
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// NamespaceCleared is the code of the finding naming the cluster-scoped objects whose metadata.namespace --from-dir dropped
const NamespaceCleared = "NAMESPACE_CLEARED"

// defaultNamespace is the namespace kubectl applies a namespaced object to when neither the manifest nor the context names one
const defaultNamespace = "default"

// builtinScope says for each built-in kind whether its namespaced, true, or cluster-scoped, false
var builtinScope = map[schema.GroupKind]bool{
	{Group: "", Kind: "Binding"}:                                                      true,
	{Group: "", Kind: "ConfigMap"}:                                                    true,
	{Group: "", Kind: "Endpoints"}:                                                    true,
	{Group: "", Kind: "Event"}:                                                        true,
	{Group: "", Kind: "LimitRange"}:                                                   true,
	{Group: "", Kind: "PersistentVolumeClaim"}:                                        true,
	{Group: "", Kind: "Pod"}:                                                          true,
	{Group: "", Kind: "PodTemplate"}:                                                  true,
	{Group: "", Kind: "ReplicationController"}:                                        true,
	{Group: "", Kind: "ResourceQuota"}:                                                true,
	{Group: "", Kind: "Secret"}:                                                       true,
	{Group: "", Kind: "Service"}:                                                      true,
	{Group: "", Kind: "ServiceAccount"}:                                               true,
	{Group: "", Kind: "Namespace"}:                                                    false,
	{Group: "", Kind: "Node"}:                                                         false,
	{Group: "", Kind: "PersistentVolume"}:                                             false,
	{Group: "", Kind: "ComponentStatus"}:                                              false,
	{Group: "apps", Kind: "ControllerRevision"}:                                       true,
	{Group: "apps", Kind: "DaemonSet"}:                                                true,
	{Group: "apps", Kind: "Deployment"}:                                               true,
	{Group: "apps", Kind: "ReplicaSet"}:                                               true,
	{Group: "apps", Kind: "StatefulSet"}:                                              true,
	{Group: "extensions", Kind: "DaemonSet"}:                                          true,
	{Group: "extensions", Kind: "Deployment"}:                                         true,
	{Group: "extensions", Kind: "Ingress"}:                                            true,
	{Group: "extensions", Kind: "NetworkPolicy"}:                                      true,
	{Group: "extensions", Kind: "ReplicaSet"}:                                         true,
	{Group: "extensions", Kind: "PodSecurityPolicy"}:                                  false,
	{Group: "batch", Kind: "CronJob"}:                                                 true,
	{Group: "batch", Kind: "Job"}:                                                     true,
	{Group: "autoscaling", Kind: "HorizontalPodAutoscaler"}:                           true,
	{Group: "policy", Kind: "PodDisruptionBudget"}:                                    true,
	{Group: "policy", Kind: "PodSecurityPolicy"}:                                      false,
	{Group: "networking.k8s.io", Kind: "Ingress"}:                                     true,
	{Group: "networking.k8s.io", Kind: "NetworkPolicy"}:                               true,
	{Group: "networking.k8s.io", Kind: "IngressClass"}:                                false,
	{Group: "networking.k8s.io", Kind: "IPAddress"}:                                   false,
	{Group: "networking.k8s.io", Kind: "ServiceCIDR"}:                                 false,
	{Group: "discovery.k8s.io", Kind: "EndpointSlice"}:                                true,
	{Group: "coordination.k8s.io", Kind: "Lease"}:                                     true,
	{Group: "events.k8s.io", Kind: "Event"}:                                           true,
	{Group: "rbac.authorization.k8s.io", Kind: "Role"}:                                true,
	{Group: "rbac.authorization.k8s.io", Kind: "RoleBinding"}:                         true,
	{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"}:                         false,
	{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}:                  false,
	{Group: "storage.k8s.io", Kind: "CSIStorageCapacity"}:                             true,
	{Group: "storage.k8s.io", Kind: "CSIDriver"}:                                      false,
	{Group: "storage.k8s.io", Kind: "CSINode"}:                                        false,
	{Group: "storage.k8s.io", Kind: "StorageClass"}:                                   false,
	{Group: "storage.k8s.io", Kind: "VolumeAttachment"}:                               false,
	{Group: "storage.k8s.io", Kind: "VolumeAttributesClass"}:                          false,
	{Group: "authorization.k8s.io", Kind: "LocalSubjectAccessReview"}:                 true,
	{Group: "authorization.k8s.io", Kind: "SelfSubjectAccessReview"}:                  false,
	{Group: "authorization.k8s.io", Kind: "SelfSubjectRulesReview"}:                   false,
	{Group: "authorization.k8s.io", Kind: "SubjectAccessReview"}:                      false,
	{Group: "authentication.k8s.io", Kind: "TokenReview"}:                             false,
	{Group: "authentication.k8s.io", Kind: "SelfSubjectReview"}:                       false,
	{Group: "admissionregistration.k8s.io", Kind: "MutatingWebhookConfiguration"}:     false,
	{Group: "admissionregistration.k8s.io", Kind: "ValidatingWebhookConfiguration"}:   false,
	{Group: "admissionregistration.k8s.io", Kind: "ValidatingAdmissionPolicy"}:        false,
	{Group: "admissionregistration.k8s.io", Kind: "ValidatingAdmissionPolicyBinding"}: false,
	{Group: "admissionregistration.k8s.io", Kind: "MutatingAdmissionPolicy"}:          false,
	{Group: "admissionregistration.k8s.io", Kind: "MutatingAdmissionPolicyBinding"}:   false,
	{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}:                 false,
	{Group: "apiregistration.k8s.io", Kind: "APIService"}:                             false,
	{Group: "certificates.k8s.io", Kind: "CertificateSigningRequest"}:                 false,
	{Group: "certificates.k8s.io", Kind: "ClusterTrustBundle"}:                        false,
	{Group: "flowcontrol.apiserver.k8s.io", Kind: "FlowSchema"}:                       false,
	{Group: "flowcontrol.apiserver.k8s.io", Kind: "PriorityLevelConfiguration"}:       false,
	{Group: "node.k8s.io", Kind: "RuntimeClass"}:                                      false,
	{Group: "scheduling.k8s.io", Kind: "PriorityClass"}:                               false,
	{Group: "resource.k8s.io", Kind: "DeviceClass"}:                                   false,
	{Group: "resource.k8s.io", Kind: "ResourceSlice"}:                                 false,
	{Group: "resource.k8s.io", Kind: "ResourceClaim"}:                                 true,
	{Group: "resource.k8s.io", Kind: "ResourceClaimTemplate"}:                         true,
}

// crdScopes takes the objects read and gives back the scope each CustomResourceDefinition among them declares, true for Namespaced, by its group and kind
func crdScopes(objs []*resource.Object) map[schema.GroupKind]bool {
	scopes := map[schema.GroupKind]bool{}
	// going over the objects, looking for CustomResourceDefinitions
	for _, o := range objs {
		// checking if its a CustomResourceDefinition
		if gk := o.GroupVersionKind().GroupKind(); gk.Group != "apiextensions.k8s.io" || gk.Kind != "CustomResourceDefinition" {
			continue
		}
		group, _, _ := unstructured.NestedString(o.Object, "spec", "group")
		kind, _, _ := unstructured.NestedString(o.Object, "spec", "names", "kind")
		scope, _, _ := unstructured.NestedString(o.Object, "spec", "scope")
		// checking if it names a kind and a scope, if not its scope isnt known
		if kind == "" || (scope != "Namespaced" && scope != "Cluster") {
			continue
		}
		scopes[schema.GroupKind{Group: group, Kind: kind}] = scope == "Namespaced"
	}
	return scopes
}

// defaultNamespaces takes the objects read and gives each namespaced one with no namespace the default namespace, as kubectl apply would
// and takes the namespace off each object of a cluster-scoped kind, as the API server does
// it gives back a warning naming the objects it took a namespace off, an info finding counting those it placed, and a warning counting the objects with no namespace whose kind it cant place, which stay cluster-scoped
func defaultNamespaces(objs []*resource.Object) []*snapshotv1alpha1.Finding {
	// invoking crdScopes for the scopes the directory's own CustomResourceDefinitions declare, its defined above
	crds := crdScopes(objs)
	defaulted := 0
	unknown := map[string]int{}
	var cleared []string
	// going over the objects
	for _, o := range objs {
		gk := o.GroupVersionKind().GroupKind()
		namespaced, known := builtinScope[gk]
		// checking if its not a built-in kind, if so the directory's CustomResourceDefinitions are asked
		if !known {
			namespaced, known = crds[gk]
		}
		// checking if it has a namespace, if so its kept, unless the kind is cluster-scoped, which the API server ignores it on, as a Helm chart that sets .Release.Namespace everywhere writes
		if o.GetNamespace() != "" {
			if known && !namespaced {
				// invoking Ref to name it before the namespace goes, its defined in pkg/resource/resource.go
				cleared = append(cleared, o.Ref())
				o.SetNamespace("")
			}
			continue
		}
		// checking which of those it is
		switch {
		case !known:
			unknown[gk.Kind]++
		case namespaced:
			o.SetNamespace(defaultNamespace)
			defaulted++
		}
	}
	var findings []*snapshotv1alpha1.Finding
	// checking if any cluster-scoped object had a namespace, if so one warning names them, so a diff with the cluster or a later export matches them by name alone
	if len(cleared) > 0 {
		slices.Sort(cleared)
		// invoking text.Plural and text.Word for the wording, theyre defined in internal/text/text.go
		f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, NamespaceCleared,
			"%s of a cluster-scoped kind %s metadata.namespace, which the API server ignores, so it was dropped: %s",
			text.Plural(len(cleared), "object", "objects"), text.Word(len(cleared), "has", "have"), strings.Join(cleared, ", "))
		f.Count = int32(len(cleared))
		findings = append(findings, f)
	}
	// checking if any object was placed in the default namespace, if so one info finding says how many
	if defaulted > 0 {
		// invoking resource.NewFinding to build it, its defined in pkg/resource/resource.go, and text.Plural and text.Word for the wording, theyre defined in internal/text/text.go
		f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "NAMESPACE_DEFAULTED",
			"%s no metadata.namespace and %s exported to namespace %q, where kubectl apply puts them without -n",
			text.Plural(defaulted, "namespaced object has", "namespaced objects have"), text.Word(defaulted, "is", "are"), defaultNamespace)
		// the namespace and the count as fields, so a reader doesnt parse the message
		f.Namespace, f.Count = defaultNamespace, int32(defaulted)
		findings = append(findings, f)
	}
	// checking if any object of an unknown kind had no namespace, if so one warning says how many and of which kinds
	if len(unknown) > 0 {
		n := 0
		// adding up the objects of each unknown kind
		for _, c := range unknown {
			n += c
		}
		kinds := slices.Sorted(maps.Keys(unknown))
		f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "SCOPE_UNKNOWN",
			"%s no metadata.namespace and %s of %s with no CustomResourceDefinition in the directory (%s), so %s exported as cluster-scoped",
			text.Plural(n, "object has", "objects have"), text.Word(n, "is", "are"), text.Word(len(unknown), "a kind", "kinds"),
			strings.Join(kinds, ", "), text.Word(n, "it's", "they're"))
		// the count and the kinds as fields, so a reader doesnt parse the message
		f.Count, f.Kinds = int32(n), kinds
		findings = append(findings, f)
	}
	return findings
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
