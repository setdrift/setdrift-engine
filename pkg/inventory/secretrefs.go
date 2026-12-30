// finds the Secrets the captured objects name, and the keys they name, from the objects alone, for a capture that reads no Secret
// workloads name them in env, envFrom, volumes, projected volumes and imagePullSecrets, Ingresses and Gateways for TLS, ingress-nginx in its auth annotations,
// ServiceAccounts in secrets, StorageClasses in their CSI parameters, and custom resources in secretRef, *SecretRef and secretName fields, like cert-manager, Flux and CSI drivers
// a Secret a controller writes, a cert-manager Certificate's, an ExternalSecret's target or a SecretProviderClass's synced one, says which controller

package inventory

import (
	"slices"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/redact"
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
	// the controller that writes the Secret, empty for one a person makes
	filledBy string
	// the controller that writes keys into a Secret a person makes, an ExternalSecret with creationPolicy Merge
	mergedBy string
	// the keys filledBy or mergedBy writes, nil with either set when it writes every key its given
	filledKeys []string
}

// the controllers that write a Secret an object names, by the object's group and kind
const (
	certManager     = "cert-manager"
	externalSecrets = "External Secrets Operator"
	secretsStoreCSI = "Secrets Store CSI Driver"
)

// csiSecretPrefix and csiSecretSuffix bound a StorageClass parameter naming a Secret for the CSI sidecars, as csi.storage.k8s.io/provisioner-secret-name, with -namespace in place of -name for its namespace
const (
	csiSecretPrefix = "csi.storage.k8s.io/"
	csiSecretSuffix = "-secret-name"
)

// ingress-nginx's annotations naming a Secret, as name or namespace/name, basic auth's and the client certificate CA's
const (
	nginxAuthSecret     = "nginx.ingress.kubernetes.io/auth-secret"
	nginxAuthSecretType = "nginx.ingress.kubernetes.io/auth-secret-type"
	nginxAuthTLSSecret  = "nginx.ingress.kubernetes.io/auth-tls-secret"
)

// SecretReferences takes the collected objects and gives back each Secret they name, with the keys named and who names them, sorted by namespace and name
// Secrets themselves and metadata and status are never searched, a reference without a name, like one templated, is skipped
func SecretReferences(objs []*resource.Object) []*snapshotv1alpha1.SecretReference {
	byKey := map[string]*snapshotv1alpha1.SecretReference{}
	// every holds each entry a controller writes every key of, as one reference that writes every key, like dataFrom, outweighs another that names its keys
	every := map[*snapshotv1alpha1.SecretReference]bool{}
	// going through each object that isnt a Secret
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		if gvk.Group == "" && gvk.Kind == "Secret" {
			continue
		}
		var found, filled []secretRef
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
		// invoking annotationRefs and storageClassRefs for the references outside spec, theyre defined below
		annotationRefs(o, add)
		storageClassRefs(o, add)
		// invoking controllerRefs for the Secrets a controller writes from this object, its defined below
		filled = controllerRefs(o)
		// dropping each reference walk found to a Secret a controller writes from this object, its entry from controllerRefs says so, like a Certificate's secretName
		// one that names keys stays, like a keystore's passwordSecretRef naming the Certificate's own Secret, as a person supplies that key
		found = slices.DeleteFunc(found, func(r secretRef) bool {
			return len(r.keys) == 0 && slices.ContainsFunc(filled, func(f secretRef) bool { return f.namespace == r.namespace && f.name == r.name })
		})
		// merging each reference into the one for its Secret
		for i, r := range append(found, filled...) {
			id := r.namespace + "/" + r.name
			// checking if the redactor took the name, if so the reference is its own entry, as two redacted names are likely two Secrets
			if strings.Contains(r.name, redact.Placeholder) {
				id += "\x00" + o.Ref() + "\x00" + strconv.Itoa(i)
			}
			ref := byKey[id]
			// checking if this Secret is new, if so its entry is started
			if ref == nil {
				ref = &snapshotv1alpha1.SecretReference{Namespace: r.namespace, Name: r.name}
				byKey[id] = ref
			}
			// checking if a controller writes it, if so the entry names the controller and the keys it writes
			// the keys stay in Keys with those other objects name, so a key only a person supplies is the one in Keys and not in FilledKeys
			// a controller that merges keys into it is kept apart, a person still makes that Secret
			if r.filledBy != "" || r.mergedBy != "" {
				if r.filledBy != "" {
					ref.FilledBy = r.filledBy
				} else {
					ref.MergedBy = r.mergedBy
				}
				every[ref] = every[ref] || len(r.filledKeys) == 0
				for _, k := range r.filledKeys {
					if !slices.Contains(ref.FilledKeys, k) {
						ref.FilledKeys = append(ref.FilledKeys, k)
					}
				}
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
		// checking if a controller writes every key, if so the keys others name for it are dropped, every key is filled
		if every[ref] {
			ref.FilledKeys = nil
		}
		// checking if a controller makes it, if so one that merges into it is the same one and doesnt make a person make it
		if ref.FilledBy != "" {
			ref.MergedBy = ""
		}
		slices.Sort(ref.Keys)
		slices.Sort(ref.FilledKeys)
		slices.Sort(ref.ReferencedBy)
		out = append(out, ref)
	}
	// sorting by who names them after the name, so redacted names keep one order
	slices.SortFunc(out, func(a, b *snapshotv1alpha1.SecretReference) int {
		if c := strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name); c != 0 {
			return c
		}
		return slices.Compare(a.ReferencedBy, b.ReferencedBy)
	})
	return out
}

// annotationRefs takes an object and calls add for each Secret ingress-nginx reads from its annotations, basic auth's users and the CA client certificates are checked against
// either annotation names the Secret as name or namespace/name
func annotationRefs(o *resource.Object, add func(name, ns string, keys []string, all bool)) {
	// checking if its an Ingress, the one kind ingress-nginx reads them on
	if o.GroupVersionKind().Kind != "Ingress" {
		return
	}
	anns := o.GetAnnotations()
	// checking if basic auth names a Secret, auth-map reads every key as a user, auth-file, the default, reads the key auth
	if v := anns[nginxAuthSecret]; v != "" {
		ns, name := splitRef(v)
		if anns[nginxAuthSecretType] == "auth-map" {
			add(name, ns, nil, true)
		} else {
			add(name, ns, []string{"auth"}, false)
		}
	}
	// checking if client certificates are checked against a CA Secret, its ca.crt key
	if v := anns[nginxAuthTLSSecret]; v != "" {
		ns, name := splitRef(v)
		add(name, ns, []string{"ca.crt"}, false)
	}
}

// splitRef takes namespace/name or name and gives back the two, the namespace empty for a name alone
func splitRef(v string) (string, string) {
	if ns, name, ok := strings.Cut(v, "/"); ok {
		return ns, name
	}
	return "", v
}

// storageClassRefs takes an object and calls add for each Secret a StorageClass's CSI parameters name, with the namespace its -namespace parameter gives
// a name or namespace templated from the claim, like ${pvc.name}, names no one Secret and is skipped, as is a name without a namespace, which the sidecars refuse
func storageClassRefs(o *resource.Object, add func(name, ns string, keys []string, all bool)) {
	gvk := o.GroupVersionKind()
	// checking if its a StorageClass
	if gvk.Group != "storage.k8s.io" || gvk.Kind != "StorageClass" {
		return
	}
	params, _ := o.Object["parameters"].(map[string]any)
	// going through each parameter naming a Secret
	for k, v := range params {
		name, _ := v.(string)
		if !strings.HasPrefix(k, csiSecretPrefix) || !strings.HasSuffix(k, csiSecretSuffix) {
			continue
		}
		ns, _ := params[strings.TrimSuffix(k, "-name")+"-namespace"].(string)
		// checking if either is templated or the namespace is missing, if so theres no one Secret to name
		if ns == "" || strings.Contains(name, "${") || strings.Contains(ns, "${") {
			continue
		}
		// the driver reads its own keys, so every key
		add(name, ns, nil, true)
	}
}

// controllerRefs takes an object and gives back each Secret a controller writes from it, cert-manager for a Certificate, External Secrets Operator for an ExternalSecret and the Secrets Store CSI Driver for a SecretProviderClass's secretObjects
// an ExternalSecret without target.name writes a Secret of its own name, as the operator does
// an ExternalSecret whose creationPolicy is None doesnt write its Secret, a person makes it with every key, so its reference has no filledBy, only the keys its data names
// one whose creationPolicy is Merge writes its keys into a Secret a person makes, so its reference has mergedBy and the keys it writes, and the person supplies the rest
func controllerRefs(o *resource.Object) []secretRef {
	gvk := o.GroupVersionKind()
	ns := o.GetNamespace()
	spec, _ := o.Object["spec"].(map[string]any)
	var out []secretRef
	// checking which kind it is
	switch {
	case gvk.Group == "cert-manager.io" && gvk.Kind == "Certificate":
		if name, _ := spec["secretName"].(string); name != "" {
			// invoking certManagerKeys for the keys it writes, its defined below
			keys := certManagerKeys(spec)
			out = append(out, secretRef{namespace: ns, name: name, keys: keys, filledBy: certManager, filledKeys: keys})
		}
	case gvk.Group == "external-secrets.io" && gvk.Kind == "ExternalSecret":
		target, _ := spec["target"].(map[string]any)
		name, _ := target["name"].(string)
		// checking if the target names none, if so its the ExternalSecret's name
		if name == "" {
			name = o.GetName()
		}
		var keys []string
		data, _ := spec["data"].([]any)
		// collecting each key data writes, dataFrom writes keys the remote secret holds, so every key
		for _, d := range data {
			if m, ok := d.(map[string]any); ok {
				if k, _ := m["secretKey"].(string); k != "" {
					keys = append(keys, k)
				}
			}
		}
		dataFrom, _ := spec["dataFrom"].([]any)
		all := len(dataFrom) > 0 || len(keys) == 0
		// checking the creationPolicy, Owner, the default, and Orphan make the Secret, Merge and None write into one a person made, or not at all
		policy, _ := target["creationPolicy"].(string)
		if policy == "None" {
			out = append(out, secretRef{namespace: ns, name: name, keys: keys, all: all})
			break
		}
		filled := slices.Clone(keys)
		template, _ := target["template"].(map[string]any)
		tdata, _ := template["data"].(map[string]any)
		// adding the keys a template writes
		for k := range tdata {
			filled = append(filled, k)
		}
		templateFrom, _ := template["templateFrom"].([]any)
		// checking if it writes keys it can't name, dataFrom's, or templateFrom's into data, the default target, if so its every key
		// invoking intoData to tell, its defined below, a templateFrom whose target is Annotations or Labels writes no data key
		if len(dataFrom) > 0 || slices.ContainsFunc(templateFrom, intoData) || len(filled) == 0 {
			filled = nil
		}
		ref := secretRef{namespace: ns, name: name, keys: keys, all: all, filledBy: externalSecrets, filledKeys: filled}
		// checking if it merges into a Secret a person makes, if so its the merger, not the maker
		if policy == "Merge" {
			ref.filledBy, ref.mergedBy = "", externalSecrets
		}
		out = append(out, ref)
	case gvk.Group == "secrets-store.csi.x-k8s.io" && gvk.Kind == "SecretProviderClass":
		objs, _ := spec["secretObjects"].([]any)
		// going through each Secret the driver syncs, with the keys its data names
		for _, so := range objs {
			m, _ := so.(map[string]any)
			name, _ := m["secretName"].(string)
			if name == "" {
				continue
			}
			var keys []string
			data, _ := m["data"].([]any)
			for _, d := range data {
				if dm, ok := d.(map[string]any); ok {
					if k, _ := dm["key"].(string); k != "" {
						keys = append(keys, k)
					}
				}
			}
			out = append(out, secretRef{namespace: ns, name: name, keys: keys, all: len(keys) == 0, filledBy: secretsStoreCSI, filledKeys: keys})
		}
	}
	return out
}

// intoData tells if an ExternalSecret's templateFrom entry writes the Secret's data, its target Data or left out, rather than its annotations or labels
func intoData(e any) bool {
	m, _ := e.(map[string]any)
	target, _ := m["target"].(string)
	return target == "" || strings.EqualFold(target, "Data")
}

// certManagerKeys takes a Certificate's spec and gives back the keys cert-manager writes in its Secret, the certificate's and those its keystores and additional output formats add
func certManagerKeys(spec map[string]any) []string {
	keys := []string{"ca.crt", "tls.crt", "tls.key"}
	stores, _ := spec["keystores"].(map[string]any)
	// checking each keystore asked for, a JKS one and a PKCS#12 one, each with its truststore
	for name, ext := range map[string]string{"jks": "jks", "pkcs12": "p12"} {
		if m, _ := stores[name].(map[string]any); m != nil {
			if create, _ := m["create"].(bool); create {
				keys = append(keys, "keystore."+ext, "truststore."+ext)
			}
		}
	}
	formats, _ := spec["additionalOutputFormats"].([]any)
	// adding the key of each additional output format
	for _, f := range formats {
		m, _ := f.(map[string]any)
		switch m["type"] {
		case "CombinedPEM":
			keys = append(keys, "tls-combined.pem")
		case "DER":
			keys = append(keys, "key.der")
		}
	}
	slices.Sort(keys)
	return keys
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
			// envFrom, and custom resources' and CSI's references, every key, or the key it names, like a cert-manager keystore's passwordSecretRef
			if key, _ := t["key"].(string); key != "" {
				add(name, ns, []string{key}, false)
			} else {
				add(name, ns, nil, true)
			}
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
