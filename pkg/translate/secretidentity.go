// checks that a secret store and the ServiceAccount it reads as are on the same cloud on the target, and makes a mismatch a decision, never written silently
// a SecretProviderClass moved to the target's provider needs the target cloud's identity on the Pods' ServiceAccount, the AWS provider an IRSA role or Pod Identity, aws/secrets-store-csi-driver-provider-aws@4.0.0 server/server.go:167-176,
// Azure's a managed identity federated to it, Azure/secrets-store-csi-driver-provider-azure@v1.8.2 pkg/auth/auth.go:193-215, so a source identity kept on the ServiceAccount, or none, fails the mount
// an External Secrets store reads as the ServiceAccount its auth names, external-secrets/external-secrets@v3.0.0 apis/externalsecrets/v1/secretstore_aws_types.go:51, secretstore_azurekv_types.go:110 and secretstore_gcpsm_types.go:54

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/internal/text"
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
		if c := t.identityCloud(sa); c != t.tgt.Cloud {
			off = append(off, t.identityText(sa))
			keep = keep && c == src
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

// storeAccount gives back the ServiceAccount an External Secrets store reads as, by namespace/name, empty when its auth names none, like static credentials or the controller's own
// a ClusterSecretStore's names its namespace, one that doesn't is read in each ExternalSecret's, which isn't known here, so it's passed over
func storeAccount(o *unstructured.Unstructured) string {
	prov, _, _ := unstructured.NestedMap(o.Object, "spec", "provider")
	paths := map[string][]string{
		"aws":     {"auth", "jwt", "serviceAccountRef"},
		"azurekv": {"serviceAccountRef"},
		"gcpsm":   {"auth", "workloadIdentity", "serviceAccountRef"},
	}
	for _, k := range slices.Sorted(maps.Keys(paths)) {
		pm, _ := prov[k].(map[string]any)
		name, _, _ := unstructured.NestedString(pm, append(slices.Clone(paths[k]), "name")...)
		if name == "" {
			continue
		}
		ns := o.GetNamespace()
		if v, _, _ := unstructured.NestedString(pm, append(slices.Clone(paths[k]), "namespace")...); v != "" {
			ns = v
		}
		if ns == "" {
			return ""
		}
		return ns + "/" + name
	}
	return ""
}

// storeIdentities decides each External Secrets store whose ServiceAccount, on the target, has another cloud's identity than the secret manager the store reads, or none
// as-is writes the store as decided, for you to give the ServiceAccount the identity, leave-out takes the store out, there's no default
func (t *translator) storeIdentities() {
	for _, s := range t.stores {
		sa := storeAccount(s.o)
		if sa == "" || t.identityCloud(sa) == s.cloud {
			continue
		}
		ref := s.o.GetKind() + " " + qualified(s.o)
		what := fmt.Sprintf("%s reads %s's secret manager on %s as ServiceAccount %s, which there has %s. as-is writes it as decided, for you to give the ServiceAccount %s identity that may read the secrets; leave-out leaves the store out, and its ExternalSecrets stop syncing",
			ref, cloudName(t, s.cloud), t.tgt.Name, sa, identityWords(t, sa), text.A(cloudName(t, s.cloud)))
		if t.decide(Decision{Feature: "secret-identity/" + s.o.GetKind() + "/" + qualified(s.o), What: what, Options: []string{AsIs, LeaveOut}, Basis: Fingerprint([]any{s.o.Object, t.identityCloud(sa)})}) == LeaveOut {
			p := &t.r.Patches[t.patchOf(s.o)]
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
