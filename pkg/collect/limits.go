// limits what a cluster capture reads: how much of each Secret and ConfigMap, and namespaces and kinds it never reads
// the hosted agent sets them, everything excluded is left out of the API requests themselves, not filtered after reading

package collect

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"

	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// SecretMode says how much of each Secret a capture reads
type SecretMode string

// the SecretMode values, from the most read to the least
const (
	// SecretValues reads each Secret in full, the redactor replaces the values right after collect, the CLI's behavior and the agent's before secret modes
	SecretValues SecretMode = "values"
	// SecretMetadata lists Secrets through the metadata API, so their data is never asked for, keeping name, namespace, labels, annotations and type
	// Kubernetes RBAC has no metadata-only permission, the list it needs would also return values to a client that asked for them
	SecretMetadata SecretMode = "metadata"
	// SecretNone never lists Secrets, the credentials need no permission on them
	SecretNone SecretMode = "none"
)

// SecretModes are the SecretMode values, for flag help and checks
var SecretModes = []SecretMode{SecretValues, SecretMetadata, SecretNone}

// ConfigMapMode says how much of each ConfigMap a capture reads
type ConfigMapMode string

// the ConfigMapMode values
const (
	// ConfigMapValues keeps ConfigMap values, the redactor replaces the ones it recognizes as secret, the default
	ConfigMapValues ConfigMapMode = "values"
	// ConfigMapKeys drops every ConfigMap value as each one is decoded, keeping the key names
	ConfigMapKeys ConfigMapMode = "keys"
)

// ConfigMapModes are the ConfigMapMode values, for flag help and checks
var ConfigMapModes = []ConfigMapMode{ConfigMapValues, ConfigMapKeys}

// ReadLimited is the code of the finding on a capture whose settings left something out, naming what
const ReadLimited = "READ_LIMITED"

// Limits are what a capture leaves out, the zero value leaves out nothing
type Limits struct {
	// how much of each Secret is read, empty is SecretValues
	Secrets SecretMode
	// how much of each ConfigMap is read, empty is ConfigMapValues
	ConfigMaps ConfigMapMode
	// namespaces never read, namespaced types are listed with a field selector that leaves them out, and their Namespace objects too
	ExcludeNamespaces []string
	// kinds never listed
	ExcludeKinds []schema.GroupKind
	// NoHelmDecode never decodes a Helm release record, its release is read from the record's labels and its data dropped as its decoded, the agent sets it
	// a ConfigMap record (HELM_DRIVER=configmap) loses its data the same way, it holds the release's values and rendered manifest
	NoHelmDecode bool
}

// the core types the limits name
var (
	secretsResource    = schema.GroupResource{Resource: "secrets"}
	namespacesResource = schema.GroupResource{Resource: "namespaces"}
	secretKind         = schema.GroupKind{Kind: "Secret"}
	configMapKind      = schema.GroupKind{Kind: "ConfigMap"}
)

// ParseSecretMode takes a flag value and gives back its SecretMode, an empty one is SecretValues
func ParseSecretMode(s string) (SecretMode, error) {
	// checking if its one of the modes
	if m := SecretMode(s); slices.Contains(SecretModes, m) {
		return m, nil
	}
	return "", fmt.Errorf("%q: use values, metadata or none", s)
}

// ParseConfigMapMode takes a flag value and gives back its ConfigMapMode
func ParseConfigMapMode(s string) (ConfigMapMode, error) {
	// checking if its one of the modes
	if m := ConfigMapMode(s); slices.Contains(ConfigMapModes, m) {
		return m, nil
	}
	return "", fmt.Errorf("%q: use values or keys", s)
}

// ParseNamespaces takes namespace names and checks each is one, giving them back without repeats
func ParseNamespaces(names []string) ([]string, error) {
	// checking each name is a namespace name
	for _, ns := range names {
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return nil, fmt.Errorf("%q is not a namespace name: %s", ns, strings.Join(errs, "; "))
		}
	}
	return dedupe(names), nil
}

// ParseKinds takes kinds written Kind for the core group or Kind.group, like ConfigMap or Certificate.cert-manager.io, and gives back each one
func ParseKinds(kinds []string) ([]schema.GroupKind, error) {
	var out []schema.GroupKind
	// reading each kind
	for _, k := range kinds {
		kind, group, _ := strings.Cut(k, ".")
		// checking if the kind part is a kind name, a word starting with a letter
		if !plainKind(kind) {
			return nil, fmt.Errorf("%q is not a kind: use Kind for the core group or Kind.group, like ConfigMap or Certificate.cert-manager.io", k)
		}
		out = append(out, schema.GroupKind{Group: group, Kind: kind})
	}
	return out, nil
}

// secrets gives back the Secret mode, SecretValues when unset
func (l Limits) secrets() SecretMode {
	// checking if its unset, if so Secrets are read in full as before
	if l.Secrets == "" {
		return SecretValues
	}
	return l.Secrets
}

// SkipKind tells if a kind is never listed, an excluded one, or Secrets with SecretNone
func (l Limits) SkipKind(gk schema.GroupKind) bool {
	// checking if its Secrets and theyre not read
	if gk == secretKind && l.secrets() == SecretNone {
		return true
	}
	// checking if its one of the excluded kinds, the kind compared without case, as people write it
	return slices.ContainsFunc(l.ExcludeKinds, func(x schema.GroupKind) bool {
		return x.Group == gk.Group && strings.EqualFold(x.Kind, gk.Kind)
	})
}

// SecretMetadataOnly tells if Secrets are listed through the metadata API, with no data
func (l Limits) SecretMetadataOnly() bool { return l.secrets() == SecretMetadata }

// FieldSelector gives back the field selector that leaves the excluded namespaces out of a list of a type, empty when nothing is left out
// a namespaced type gets metadata.namespace!=, the Namespaces type metadata.name!=, any other cluster-scoped type nothing, its objects are in no namespace
func (l Limits) FieldSelector(gr schema.GroupResource, namespaced bool) string {
	field := "metadata.namespace"
	// checking if its the Namespaces type, if so the excluded ones go by name
	if gr == namespacesResource {
		field = "metadata.name"
	} else if !namespaced {
		return ""
	}
	terms := make([]string, 0, len(l.ExcludeNamespaces))
	// adding a term per excluded namespace
	for _, ns := range l.ExcludeNamespaces {
		terms = append(terms, field+"!="+ns)
	}
	return strings.Join(terms, ",")
}

// Excluded tells if an object is in an excluded namespace, or is one, a check after the field selector in case a server ignores it
func (l Limits) Excluded(gr schema.GroupResource, u *unstructured.Unstructured) bool {
	return l.excluded(gr, u.GetNamespace(), u.GetName())
}

// excluded tells if an object of gr with the namespace and name is in an excluded namespace, or is one
func (l Limits) excluded(gr schema.GroupResource, namespace, name string) bool {
	// checking if its a Namespace, if so its own name counts
	if gr == namespacesResource {
		namespace = name
	}
	return namespace != "" && slices.Contains(l.ExcludeNamespaces, namespace)
}

// withSelector takes a field selector and adds the exclusions for a type to it
func (l Limits) withSelector(selector string, gr schema.GroupResource, namespaced bool) string {
	ex := l.FieldSelector(gr, namespaced)
	// checking if one of them is empty, if so the other stands alone
	if selector == "" || ex == "" {
		return selector + ex
	}
	return selector + "," + ex
}

// withoutExclusions takes a field selector and drops the terms withSelector added, keeping the caller's own, like status.phase
func (l Limits) withoutExclusions(selector string) string {
	var keep []string
	// keeping each term that isnt an exclusion
	for _, term := range strings.Split(selector, ",") {
		field, ns, ok := strings.Cut(term, "!=")
		// checking if its an exclusion term, one of the two fields with an excluded namespace
		if ok && (field == "metadata.namespace" || field == "metadata.name") && slices.Contains(l.ExcludeNamespaces, ns) {
			continue
		}
		keep = append(keep, term)
	}
	return strings.Join(keep, ",")
}

// Trim takes an object just decoded from a list or get and drops what the limits leave out, before any stage sees it
// with NoHelmDecode a Helm release record keeps no data, a Secret record's release comes from its labels instead
// with ConfigMapKeys a ConfigMap keeps its keys with empty values, each recorded as a NOT_READ redaction so a restore never applies it, and no last-applied annotation
func (l Limits) Trim(o *resource.Object) {
	gvk := o.GroupVersionKind()
	// checking if its a Helm release record and records arent decoded, if so its data goes, invoking helmRecord, its defined in secretnames.go
	if l.NoHelmDecode && helmRecord(o) {
		delete(o.Object, "data")
		delete(o.Object, "stringData")
		delete(o.Object, "binaryData")
		dropLastApplied(o)
		// checking if its a Secret record, if so its release is read from the labels, invoking helmFromLabels, its defined in secretnames.go
		if gvk.Kind == secretKind.Kind {
			o.HelmRelease = helmFromLabels(o)
		}
		return
	}
	// checking if its a ConfigMap whose values arent read
	if gvk.GroupKind() == configMapKind && l.ConfigMaps == ConfigMapKeys {
		blank(o, "data", &o.Redactions)
		blank(o, "binaryData", &o.Redactions)
		dropLastApplied(o)
	}
}

// dropLastApplied takes an object and removes the last-applied annotation, which holds the object as applied, its values included, telling if it was there
func dropLastApplied(o *resource.Object) bool {
	ann := o.GetAnnotations()
	// checking if the annotation is there
	if _, ok := ann[lastAppliedAnnotation]; !ok {
		return false
	}
	delete(ann, lastAppliedAnnotation)
	o.SetAnnotations(ann)
	return true
}

// blank takes an object and a map field and sets each value to empty, keeping the keys, recording a NOT_READ redaction per key in red
func blank(o *resource.Object, field string, red *[]*snapshotv1alpha1.Redaction) {
	m, ok := o.Object[field].(map[string]any)
	// checking if the field is missing or not a map, if so theres nothing to drop
	if !ok {
		return
	}
	keys := make([]string, 0, len(m))
	// emptying each value, collecting the keys so the redactions come out sorted
	for k := range m {
		m[k] = ""
		keys = append(keys, k)
	}
	slices.Sort(keys)
	// recording each key as not read
	for _, k := range keys {
		*red = append(*red, &snapshotv1alpha1.Redaction{Path: field + "." + k, Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_NOT_READ})
	}
}

// Describe gives back what the limits leave out, in words, empty when they leave out nothing
func (l Limits) Describe() string {
	var parts []string
	// checking how Secrets are read
	switch l.secrets() {
	case SecretMetadata:
		parts = append(parts, "Secret keys and values, Secrets were read by name and type only (secrets=metadata)")
	case SecretNone:
		parts = append(parts, "Secrets (secrets=none)")
	}
	// checking if ConfigMap values are dropped
	if l.ConfigMaps == ConfigMapKeys {
		parts = append(parts, "ConfigMap values (configmaps=keys)")
	}
	// checking if namespaces are excluded
	if len(l.ExcludeNamespaces) > 0 {
		parts = append(parts, "namespaces "+strings.Join(l.ExcludeNamespaces, ", "))
	}
	// checking if kinds are excluded
	if len(l.ExcludeKinds) > 0 {
		kinds := make([]string, 0, len(l.ExcludeKinds))
		// writing each kind as it was given
		for _, gk := range l.ExcludeKinds {
			kinds = append(kinds, strings.TrimSuffix(gk.Kind+"."+gk.Group, "."))
		}
		parts = append(parts, "kinds "+strings.Join(kinds, ", "))
	}
	return strings.Join(parts, "; ")
}

// unreadNamespaces gives back an Unread entry per excluded namespace, kind * for every type in it, so a diff never counts what is in it as deleted
// the kinds left out are recorded by tasks, with the kind discovery gives
func (l Limits) unreadNamespaces() []*snapshotv1alpha1.Unread {
	out := make([]*snapshotv1alpha1.Unread, 0, len(l.ExcludeNamespaces))
	// adding each excluded namespace
	for _, ns := range l.ExcludeNamespaces {
		out = append(out, &snapshotv1alpha1.Unread{Namespace: ns, Kind: snapshot.UnreadAllKinds})
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
