// checks that a secret store and the ServiceAccount it reads as are on the same cloud on the target, and makes a mismatch a decision, never written silently
// a SecretProviderClass moved to the target's provider needs the target cloud's identity on the Pods' ServiceAccount, the AWS provider an IRSA role or Pod Identity, aws/secrets-store-csi-driver-provider-aws@4.0.0 server/server.go:167-176,
// Azure's a managed identity federated to it, Azure/secrets-store-csi-driver-provider-azure@v1.8.2 pkg/auth/auth.go:193-215, so a source identity kept on the ServiceAccount, or none, fails the mount
// an External Secrets store or generator reads as each ServiceAccount a serviceAccountRef in its spec names, saRefs in translate.go gives them, or as the controller's own when it names none

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// storeUse is an External Secrets store, the cloud it reads from on the target and its ServiceAccount, for secretIdentities
type storeUse struct {
	o     *unstructured.Unstructured
	cloud string
}

// identityCloud gives back the cloud of the identity a ServiceAccount has on the target, by namespace/name, the target profile's, the source's kept, or empty for none
func (t *translator) identityCloud(sa string) string {
	if _, ok := t.idTo[sa]; ok {
		return t.tgt.Cloud
	}
	if id, ok := t.kept[sa]; ok {
		return id.Cloud
	}
	return ""
}

// cloudOf gives back the cloud of the first platform owning a provider, empty when none does
func (t *translator) cloudOf(owners []platform.Distribution) string {
	for _, d := range owners {
		if p := t.m.For(d); p != nil {
			return p.Cloud
		}
	}
	return ""
}

// identityText says a ServiceAccount's identity on the target in words, like its AWS identity kept from the source, for the decisions
func (t *translator) identityText(sa string) string {
	c := t.identityCloud(sa)
	if c == "" {
		return sa + " with no cloud identity"
	}
	return fmt.Sprintf("%s with %s identity", sa, cloudName(t, c))
}

// cloudName names a cloud for people, like AWS
func cloudName(t *translator, c string) string {
	if cl := t.m.Cloud(c); cl != nil {
		return cl.Name
	}
	return c
}

// mounters gives back the ServiceAccounts of the Pod templates in a namespace that mount a SecretProviderClass, by namespace/name, sorted
func mounters(objs []*unstructured.Unstructured, ns, class string) []string {
	var out []string
	for _, o := range objs {
		base, ok := podSpecPath(o.GetKind())
		if !ok || o.GetNamespace() != ns {
			continue
		}
		vols, _, _ := unstructured.NestedSlice(o.Object, append(slices.Clone(base), "volumes")...)
		mounts := slices.ContainsFunc(vols, func(v any) bool {
			vm, _ := v.(map[string]any)
			drv, _, _ := unstructured.NestedString(vm, "csi", "driver")
			name, _, _ := unstructured.NestedString(vm, "csi", "volumeAttributes", "secretProviderClass")
			return drv == "secrets-store.csi.k8s.io" && name == class
		})
		if !mounts {
			continue
		}
		sa, _, _ := unstructured.NestedString(o.Object, append(slices.Clone(base), "serviceAccountName")...)
		if sa == "" {
			sa = "default"
		}
		if q := ns + "/" + sa; !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	slices.Sort(out)
	return out
}

// spcMoves tells if a SecretProviderClass's provider is another platform's and the target has a secret manager translate writes for, so secretProviderClass moves it
func (t *translator) spcMoves(o *unstructured.Unstructured) bool {
	prov, _, _ := unstructured.NestedString(o.Object, "spec", "provider")
	owners := append(t.m.SecretStoreProviderOwners(prov), t.m.SecretProviderClassOwners(prov)...)
	c := t.m.CloudOf(t.to)
	return t.foreign(owners) && c != nil && secretFormats[c.SecretManager.Format] != nil
}

// providerClass decides a SecretProviderClass once every ServiceAccount's identity is known, the class moves to the target's provider unless its mounters' identities aren't the target cloud's
// keep-source keeps it on the source's provider, offered when every mounter keeps that cloud's identity, equivalent moves it, leave-out takes it out, there's no default
func (t *translator) providerClass(o *unstructured.Unstructured, objs []*unstructured.Unstructured) {
	if !t.spcMoves(o) {
		return
	}
	ref := "SecretProviderClass " + qualified(o)
	p := &t.r.Patches[t.patchOf(o)]
	prov, _, _ := unstructured.NestedString(o.Object, "spec", "provider")
	src := t.cloudOf(append(t.m.SecretStoreProviderOwners(prov), t.m.SecretProviderClassOwners(prov)...))
	var off []string
	keep := true
	for _, sa := range mounters(objs, o.GetNamespace(), o.GetName()) {
		c := t.identityCloud(sa)
		// keep-source reads the source's provider, so every mounter needs the source cloud's identity, one with the target's can't read it
		keep = keep && c == src
		if c != t.tgt.Cloud {
			off = append(off, t.identityText(sa))
		}
	}
	if len(off) == 0 {
		t.secretProviderClass(p, ref, o)
		return
	}
	dst := cloudName(t, t.tgt.Cloud)
	options := []string{Equivalent, LeaveOut}
	what := fmt.Sprintf("%s moves to %s's secret manager, which the Pods mounting it read with their ServiceAccount's %s identity, but on %s they run as %s. equivalent writes it for %s's provider, for you to give them %s identity that may read the secrets, in the target profile's map.identities; leave-out leaves the class out, and Pods mounting it won't start",
		ref, dst, dst, t.tgt.Name, strings.Join(off, ", "), dst, text.A(dst))
	if keep {
		options = []string{KeepSource, Equivalent, LeaveOut}
		what += fmt.Sprintf("; keep-source keeps it on %s's provider as written, read with the %s identity they keep, with that provider installed on %s", cloudName(t, src), cloudName(t, src), t.tgt.Name)
	}
	switch t.decide(Decision{Feature: "secret-identity/" + o.GetKind() + "/" + qualified(o), What: what, Options: options, Basis: Fingerprint([]any{o.Object, off})}) {
	case KeepSource:
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s stays on %s's provider (%s), as decided (keep-source): install that Secrets Store CSI provider on %s, and its Pods read the secrets with the %s identity they keep", ref, cloudName(t, src), prov, t.tgt.Name, cloudName(t, src)))
	case LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
	default:
		// equivalent, or undecided, written as equivalent writes it for the user's choice to settle
		t.secretProviderClass(p, ref, o)
	}
}

// storeCloud gives back the cloud an External Secrets object reads on the target, as secretStore recorded it, empty when SetDrift doesn't know its provider, like Vault, Akeyless or a generator
func (t *translator) storeCloud(o *unstructured.Unstructured) string {
	for _, s := range t.stores {
		if s.o == o {
			return s.cloud
		}
	}
	return ""
}

// sourceCloud gives back the cloud of the identity a ServiceAccount had on the source, by namespace/name, from its annotations or an EKS Pod Identity association, empty for none, and ok false when the export doesn't show it
func (t *translator) sourceCloud(objs []*unstructured.Unstructured, sa string) (string, bool) {
	if _, ok := t.podIdentity[sa]; ok {
		return capability.AWS, true
	}
	for _, o := range objs {
		if o.GetKind() != "ServiceAccount" || o.GroupVersionKind().Group != "" || qualified(o) != sa {
			continue
		}
		id, _ := keptIdentity(t.m, o)
		return id.Cloud, true
	}
	return "", false
}

// credentialRef tells if a spec names a Secret holding credentials, a secretRef or a key ending in SecretRef at any depth, so its store doesn't run as the controller's identity
// a TLS client certificate isn't a credential the provider signs in with, so tls isn't looked in: Vault's tls.certSecretRef and keySecretRef only set up the connection,
// external-secrets/external-secrets@v3.0.0 apis/externalsecrets/v1/secretstore_vault_types.go:67-77 and 104-117, and Vault's auth.iam with neither jwt nor secretRef still signs as the controller's pod, providers/v1/vault/auth_iam.go:91-94
// a caProvider needs no skip, it names its CA by type, name, key and namespace, none a secretRef, apis/externalsecrets/v1/secretstore_types.go CAProvider
func credentialRef(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for k, it := range v {
			if k == "tls" {
				continue
			}
			if k == "secretRef" || strings.HasSuffix(k, "SecretRef") || credentialRef(it) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, credentialRef)
	}
	return false
}

// storeIdentities decides each External Secrets object that may read a cloud with a ServiceAccount's identity, when one it names has, on the target, another identity than it reads with, or may
// every object in External Secrets' API groups is read, and every serviceAccountRef in its spec, saRefs gives them, so a provider or generator SetDrift doesn't know is covered too
// a namespaced object reads as the ServiceAccount in its own namespace, a ClusterSecretStore in the ref's namespace when it names one, and one wildcard tells reads in the namespace of whatever uses it,
// which the export may not show, so it's always asked, external-secrets/external-secrets@v3.0.0 providers/v1/aws/auth/auth.go:278-281
// a store of a known cloud, or a generator the capability map names a cloud for, that names no ServiceAccount and no credential Secret runs as the External Secrets controller's own identity, which changes with the cluster, so it's asked too
// for a store of a known cloud the ServiceAccount needs that cloud's identity, for any other one its identity must be the one it had on the source
// as-is writes it as decided, for you to give the ServiceAccount the identity, leave-out takes it out, there's no default
func (t *translator) storeIdentities(objs []*unstructured.Unstructured) {
	byName := map[string][]string{}
	for _, o := range objs {
		if o.GetKind() == "ServiceAccount" && o.GroupVersionKind().Group == "" {
			byName[o.GetName()] = append(byName[o.GetName()], qualified(o))
		}
	}
	for _, o := range objs {
		if !esGroup(o) {
			continue
		}
		cloud := t.storeCloud(o)
		spec, _ := o.Object["spec"].(map[string]any)
		// checking if it's a generator, or a ClusterGenerator by the kind it names, if so the map says if its kind runs with a cloud identity, and whose
		// a ClusterGenerator names its generator's kind, external-secrets/external-secrets@v3.0.0 apis/generators/v1alpha1/types_cluster.go:26 and 32-66
		gen, local := o.GroupVersionKind().Group == "generators.external-secrets.io", false
		if gen {
			kind := o.GetKind()
			if kind == "ClusterGenerator" {
				kind, _, _ = unstructured.NestedString(spec, "kind")
			}
			local = t.m.LocalSecretGenerator(kind)
			if cloud == "" {
				cloud = t.cloudOf(t.m.SecretGeneratorOwners(kind))
			}
		}
		// lacks tells if a ServiceAccount, on the target, hasn't the identity the object reads with
		lacks := func(sa string) bool {
			if cloud != "" {
				return t.identityCloud(sa) != cloud
			}
			src, ok := t.sourceCloud(objs, sa)
			return !ok || src != "" && t.identityCloud(sa) != src
		}
		var off, wild []string
		refs := saRefs(spec)
		if len(refs) == 0 {
			// checking if it names no credential, if so it runs as the External Secrets controller's ServiceAccount, and its cloud identity, which changes on the target
			// only a generator kind or a provider the map knows runs with none is passed over, like Password or fake, any other, Vault's AWS IAM auth with no jwt and no secretRef among them, is asked about
			// a store's provider is the one key under spec.provider, external-secrets@v3.0.0 providers/v1/vault/auth_iam.go:91-94 signs with the pod's own AWS identity
			prov, store := spec["provider"].(map[string]any)
			if !store && !gen || local || credentialRef(spec) || !gen && len(prov) == 1 && t.m.LocalSecretProvider(slices.Collect(maps.Keys(prov))[0]) {
				continue
			}
			wild = append(wild, "the External Secrets controller's own ServiceAccount, as it names none, and the controller's cloud identity")
		}
		for _, ref := range refs {
			name := ref["name"].(string)
			if wildcard(o, ref) {
				known := byName[name]
				if len(known) == 0 {
					known = []string{"none the export shows"}
				}
				wild = append(wild, fmt.Sprintf("the ServiceAccount %s in the namespace of whatever uses it, of those the export shows %s", name, strings.Join(known, ", ")))
				for _, sa := range byName[name] {
					if lacks(sa) {
						off = append(off, t.identityText(sa))
					}
				}
				continue
			}
			ns := o.GetNamespace()
			if ns == "" {
				ns, _ = ref["namespace"].(string)
			}
			if sa := ns + "/" + name; lacks(sa) {
				off = append(off, t.identityText(sa))
			}
		}
		if len(off) == 0 && len(wild) == 0 {
			continue
		}
		off, wild = slices.Compact(slices.Sorted(slices.Values(off))), slices.Compact(slices.Sorted(slices.Values(wild)))
		ref := o.GetKind() + " " + qualified(o)
		reads := "reads its secrets"
		switch {
		case gen && cloud != "":
			reads = "calls " + cloudName(t, cloud)
		case gen:
			reads = "generates its secrets"
		case cloud != "":
			reads = fmt.Sprintf("reads %s's secret manager", cloudName(t, cloud))
		}
		what := fmt.Sprintf("%s %s on %s", ref, reads, t.tgt.Name)
		if len(wild) > 0 {
			what += " as " + strings.Join(wild, "; and ") + ", whose identity there SetDrift can't confirm"
		}
		if len(off) > 0 {
			what += ". It reads as " + strings.Join(off, ", ")
			if cloud == "" {
				what += ", not the identity it had on the source"
			}
		}
		need := "the identity it reads with"
		if cloud != "" {
			need = text.A(cloudName(t, cloud)) + " identity that may read the secrets"
		}
		what += fmt.Sprintf(". as-is writes it as decided, for you to give the ServiceAccount %s; leave-out leaves it out, and what uses it stops syncing", need)
		if t.decide(Decision{Feature: "secret-identity/" + o.GetKind() + "/" + qualified(o), What: what, Options: []string{AsIs, LeaveOut}, Basis: Fingerprint([]any{o.Object, off, wild})}) == LeaveOut {
			p := &t.r.Patches[t.patchOf(o)]
			p.Delete = true
			p.Why = append(p.Why, "left out, as decided: "+what)
		}
	}
}

// identityWords says the identity a ServiceAccount has on the target, like the AWS identity kept from the source, or no cloud identity
func identityWords(t *translator, sa string) string {
	c := t.identityCloud(sa)
	if c == "" {
		return "no cloud identity"
	}
	return cloudName(t, c) + " identity"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
