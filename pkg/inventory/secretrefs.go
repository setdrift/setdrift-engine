// finds the Secrets the captured objects name, and the keys they name, from the objects alone, for a capture that reads no Secret
// workloads name them in env, envFrom, volumes, projected volumes and imagePullSecrets, Ingresses and Gateways for TLS,
// ServiceAccounts in secrets, and custom resources in secretRef, *SecretRef and secretName fields, like cert-manager, Flux and CSI drivers

package inventory

import (
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the keys a reference implies when it names no key, a pull secret's and a TLS certificate's
var (
	pullSecretKeys = []string{".dockerconfigjson"}
	tlsKeys        = []string{"tls.crt", "tls.key"}
)

// secretRef is one reference found, before references to the same Secret are merged
type secretRef struct {
	namespace, name string
	// the keys it names, nil with all set
	keys []string
	// it takes every key
	all bool
}

// SecretReferences takes the collected objects and gives back each Secret they name, with the keys named and who names them, sorted by namespace and name
// Secrets themselves and metadata and status are never searched, a reference without a name, like one templated, is skipped
func SecretReferences(objs []*resource.Object) []*snapshotv1alpha1.SecretReference {
	byKey := map[string]*snapshotv1alpha1.SecretReference{}
	// going through each object that isnt a Secret
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		if gvk.Group == "" && gvk.Kind == "Secret" {
			continue
		}
		var found []secretRef
		// add records one reference in the object's namespace, unless it names its own
		add := func(name, ns string, keys []string, all bool) {
			// checking if theres no name, if so theres no Secret to name
			if name == "" {
				return
			}
			// checking if no namespace was named, if so its the object's own
			if ns == "" {
				ns = o.GetNamespace()
			}
			found = append(found, secretRef{namespace: ns, name: name, keys: keys, all: all})
		}
		// searching every top-level field but metadata and status, invoking walk, its defined below
		for k, v := range o.Object {
			if k != "metadata" && k != "status" {
				walk(v, k, gvk.Kind, add)
			}
		}
		// merging each reference into the one for its Secret
		for _, r := range found {
			id := r.namespace + "/" + r.name
			ref := byKey[id]
			// checking if this Secret is new, if so its entry is started
			if ref == nil {
				ref = &snapshotv1alpha1.SecretReference{Namespace: r.namespace, Name: r.name}
				byKey[id] = ref
			}
			// adding the keys and the object, each once
			for _, k := range r.keys {
				if !slices.Contains(ref.Keys, k) {
					ref.Keys = append(ref.Keys, k)
				}
			}
			ref.AllKeys = ref.AllKeys || r.all
			if who := o.Ref(); !slices.Contains(ref.ReferencedBy, who) {
				ref.ReferencedBy = append(ref.ReferencedBy, who)
			}
		}
	}
	out := make([]*snapshotv1alpha1.SecretReference, 0, len(byKey))
	// sorting each entry's lists, then the entries
	for _, ref := range byKey {
		slices.Sort(ref.Keys)
		slices.Sort(ref.ReferencedBy)
		out = append(out, ref)
	}
	slices.SortFunc(out, func(a, b *snapshotv1alpha1.SecretReference) int {
		return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
	})
	return out
}

// walk takes a value, the field it was found under and the object's kind, and calls add for each Secret reference in it, then searches deeper
// a list passes its field down to each element, so imagePullSecrets' entries are seen under imagePullSecrets
func walk(v any, field, kind string, add func(name, ns string, keys []string, all bool)) {
	switch t := v.(type) {
	case []any:
		// searching each element under the list's field
		for _, e := range t {
			walk(e, field, kind, add)
		}
	case map[string]any:
		name, _ := t["name"].(string)
		ns, _ := t["namespace"].(string)
		// checking which field the map is, each names a Secret its own way
		switch {
		case field == "secretKeyRef":
			// env valueFrom, one key
			key, _ := t["key"].(string)
			add(name, "", nonEmpty(key), false)
		case field == "secretRef" || strings.HasSuffix(field, "SecretRef"):
			// envFrom, and custom resources' and CSI's references, every key
			add(name, ns, nil, true)
		case field == "secret" && name != "":
			// a projected volume's source, its items or every key
			keys, all := items(t)
			add(name, "", keys, all)
		case field == "imagePullSecrets":
			add(name, "", pullSecretKeys, false)
		case field == "certificateRefs":
			// a Gateway listener's certificate, a Secret unless it names another kind
			if k, _ := t["kind"].(string); k == "" || k == "Secret" {
				add(name, ns, tlsKeys, false)
			}
		case field == "secrets" && kind == "ServiceAccount":
			add(name, "", nil, true)
		}
		// checking if the map names a Secret by secretName, a volume, an Ingress TLS entry or a custom resource like a cert-manager Certificate
		if sn, ok := t["secretName"].(string); ok {
			keys, all := items(t)
			// checking if its an Ingress, if so its the TLS keys
			if kind == "Ingress" {
				keys, all = tlsKeys, false
			}
			add(sn, "", keys, all)
		}
		// searching each field
		for k, e := range t {
			walk(e, k, kind, add)
		}
	}
}

// items takes a secret volume or projected source and gives back the keys its items name, or all when it names none
func items(m map[string]any) ([]string, bool) {
	list, _ := m["items"].([]any)
	var keys []string
	// collecting each item's key
	for _, it := range list {
		if im, ok := it.(map[string]any); ok {
			if k, _ := im["key"].(string); k != "" {
				keys = append(keys, k)
			}
		}
	}
	return keys, len(keys) == 0
}

// nonEmpty gives back the key as a list, or nil when its empty
func nonEmpty(key string) []string {
	if key == "" {
		return nil
	}
	return []string{key}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
