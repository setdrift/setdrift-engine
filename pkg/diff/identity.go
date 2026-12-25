// pairs the workload identity of two clusters on different clouds, a ServiceAccount bound to a cloud identity on both sides names it the way its own cloud does, IRSA's role ARN, GKE's Google service account or Azure's client ID
// so the identity annotations, and the pod label Azure's webhook needs, are set apart as each cluster's own values when both sides are bound, and stay a difference when only one side is

package diff

import (
	"fmt"
	"strings"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the ways a cloud binds a ServiceAccount outside the cluster, as the reasons and the (identity) binding field name them
const (
	EKSPodIdentity = "EKS Pod Identity"
	GKEDirectGrant = "a role GKE grants it directly"
)

// IdentityPaired starts the reason of a change whose identity fields were set apart, both sides bound to their own cloud's identity
const IdentityPaired = "identity bound on both sides"

// identitySide is what one side needs to tell if a ServiceAccount is bound to a cloud identity
type identitySide struct {
	// label names the side
	label string
	// dist is the side's platform, cloud its cloud's entry in the capability map
	dist  platform.Distribution
	cloud *capability.Cloud
	// entries are the side's resources by key
	entries map[Key]entry
	// inv is the side's inventory, for the bindings held in the cloud, EKS Pod Identity associations and GKE's direct grants
	inv *snapshotv1alpha1.Inventory
}

// identities pairs the two sides' workload identity, nil when the sides arent on two clouds the capability map knows
type identities struct {
	a, b identitySide
}

// pairIdentities takes the capability map, both snapshots, their resources and labels, and gives back what pairs their workload identity
// its nil unless both platforms are known with confidence and are on two different clouds, two clusters on one cloud name an identity the same way
//
//revive:disable-next-line:argument-limit the two sides' snapshot, resources and label, kept apart like compareFeatures
func pairIdentities(m *capability.Map, a, b *snapshotv1alpha1.Snapshot, as, bs map[Key]entry, la, lb string) *identities {
	// checking if theres no capability map, if so nothing is paired
	if m == nil {
		return nil
	}
	// invoking cloudOf for each side's platform, its defined in features.go
	pa, pb := cloudOf(a), cloudOf(b)
	if pa == "" || pb == "" {
		return nil
	}
	ca, cb := m.CloudOf(pa), m.CloudOf(pb)
	// checking if the map knows both clouds and they differ
	if ca == nil || cb == nil || ca.ID == cb.ID {
		return nil
	}
	return &identities{
		a: identitySide{label: la, dist: pa, cloud: ca, entries: as, inv: a.GetInventory()},
		b: identitySide{label: lb, dist: pb, cloud: cb, entries: bs, inv: b.GetInventory()},
	}
}

// sort takes the key of a changed resource, one of its fields and both sides of it, and tells if the field is only a side's own identity binding
// paired is true when it is and the ServiceAccount is bound on both sides, so its no difference, why says so
// when only one side is bound, paired is false and why says so, the field stays a difference, why is empty when the field isnt an identity field
func (p *identities) sort(k Key, f Field, ea, eb entry) (paired bool, why string) {
	// checking if the sides arent on two clouds, if so nothing pairs
	if p == nil {
		return false, ""
	}
	// invoking identityField for what the field is on the side its set on, it has to be unset on the other, its defined below
	kind, own := identityNone, &p.a
	switch {
	case f.A != nil && f.B == nil:
		kind = identityField(k.Kind, f.Path, f.A, p.a.cloud)
	case f.B != nil && f.A == nil:
		kind, own = identityField(k.Kind, f.Path, f.B, p.b.cloud), &p.b
	}
	// checking if its no identity field, if so it isnt the pairing's
	if kind == identityNone {
		return false, ""
	}
	// invoking runsAs for the ServiceAccount the field speaks for on each side, its defined below
	saA, saB := runsAs(k, f.Path, ea.decode()), runsAs(k, f.Path, eb.decode())
	// invoking bound for how each side binds it, its defined below
	ba, bb := p.a.bound(k.Namespace, saA, ea.obj.Namespace), p.b.bound(k.Namespace, saB, eb.obj.Namespace)
	// the ServiceAccount, said when the field is on a workload rather than on the ServiceAccount itself
	of := ""
	if k.Kind != "ServiceAccount" {
		of = " for ServiceAccount " + saA
		// checking if the two sides run as different ServiceAccounts, if so both are named
		if saB != saA {
			of = fmt.Sprintf(" for ServiceAccount %s in %s, %s in %s", saA, p.a.label, saB, p.b.label)
		}
	}
	// checking if its an annotation that only tunes the identity annotation, if so it pairs only when the side is bound by that annotation
	ownWay := ba
	if own == &p.b {
		ownWay = bb
	}
	if kind == identityTuning && ba != "" && bb != "" && ownWay != identityWay(own.dist) {
		return false, ""
	}
	// checking if both sides are bound, if so the two bindings are a pair
	if ba != "" && bb != "" {
		return true, fmt.Sprintf("%s%s: %s in %s, %s in %s", IdentityPaired, of, ba, p.a.label, bb, p.b.label)
	}
	// checking which side alone is bound, the other side is the one without
	with, without, way := &p.a, &p.b, ba
	switch {
	case ba != "" && bb == "":
	case bb != "" && ba == "":
		with, without, way = &p.b, &p.a, bb
	default:
		// neither side is bound, so its a label like any other
		return false, ""
	}
	why = fmt.Sprintf("identity bound in %s only%s (%s), %s binds none", with.label, of, way, without.label)
	// invoking hidden and checking if the side without may bind it in its cloud where its snapshot didnt look, if so thats said, its defined below
	if h := without.hidden(); h != "" {
		why += ", " + h
	}
	return false, why
}

// what identityField tells a field is
const (
	// identityNone is no identity field
	identityNone = iota
	// identityBinding is an identity annotation or the pod label, or a map holding only those
	identityBinding
	// identityTuning is an annotation that only tunes the identity annotation, like IRSA's token expiration, or a map holding only those
	identityTuning
)

// heldBinding takes the key of a resource in both and both sides of it, and gives back a field and why when its a ServiceAccount bound on one side only, in its cloud rather than by annotation, and not bound on the other
// an EKS Pod Identity association or a role GKE grants directly leaves the manifest as it is, so without it the two would match, empty when its none of those
func (p *identities) heldBinding(k Key, ea, eb entry) (*Field, string) {
	// checking if the sides arent on two clouds, or its no ServiceAccount, if so theres nothing held
	if p == nil || k.Kind != "ServiceAccount" || k.Group != "" {
		return nil, ""
	}
	// invoking bound for how each side binds it, its defined below
	ba, bb := p.a.bound(k.Namespace, k.Name, ea.obj.Namespace), p.b.bound(k.Namespace, k.Name, eb.obj.Namespace)
	with, without, way := &p.a, &p.b, ba
	f := Field{Path: "(identity) binding", A: ba}
	switch {
	case ba != "" && bb == "":
	case bb != "" && ba == "":
		with, without, way = &p.b, &p.a, bb
		f = Field{Path: "(identity) binding", B: bb}
	default:
		return nil, ""
	}
	// checking if its bound by its annotation, if so the annotation is the field that differs and sort says it
	if way == identityWay(with.dist) {
		return nil, ""
	}
	why := fmt.Sprintf("identity bound in %s only (%s), %s binds none", with.label, way, without.label)
	// invoking hidden and checking if the side without may bind it in its cloud where its snapshot didnt look, if so thats said, its defined below
	if h := without.hidden(); h != "" {
		why += ", " + h
	}
	return &f, why
}

// identityField takes a resource's kind, a field's path and its value on the side its set, and tells what the field is of that side's cloud identity, by the cloud's entry
// on a ServiceAccount its the identity's annotations, the annotations map when they're all it holds, on any object the pod label the cloud's webhook needs
func identityField(kind, path string, v any, c *capability.Cloud) int {
	binding := []string{c.Identity.Annotation, c.Identity.TenantAnnotation}
	// checking if its a ServiceAccount, if so its identity annotations may be the field
	if kind == "ServiceAccount" {
		all := append(append([]string{}, binding...), c.Identity.OptionalAnnotations...)
		switch {
		// checking if its one of the binding annotations, or a map holding them and the tuning ones, with the identity annotation
		case pathIn(path, "metadata.annotations", binding):
			return identityBinding
		case path == "metadata.annotations" && onlyKeys(v, all) && hasKey(v, c.Identity.Annotation):
			return identityBinding
		// checking if its a tuning annotation, or a map holding only those and the tenant
		case pathIn(path, "metadata.annotations", c.Identity.OptionalAnnotations), path == "metadata.annotations" && onlyKeys(v, all):
			return identityTuning
		}
	}
	// checking if the cloud has a pod label, if not theres nothing more to pair
	if c.Identity.PodLabel == "" {
		return identityNone
	}
	labels := []string{c.Identity.PodLabel}
	// the labels of the object itself or of its Pod template, a Deployment's, a Job's or a CronJob's
	for _, at := range []string{"metadata.labels", "spec.template.metadata.labels", "spec.jobTemplate.spec.template.metadata.labels"} {
		// checking if its the pod label at that place, or a labels map holding only it
		if pathIn(path, at, labels) || (path == at && onlyKeys(v, labels)) {
			return identityBinding
		}
	}
	return identityNone
}

// hasKey tells if v is a map with the key
func hasKey(v any, key string) bool {
	mv, _ := v.(map[string]any)
	_, ok := mv[key]
	return ok
}

// pathIn tells if path is one of keys under the map at, as compareKeys writes it, like metadata.annotations["iam.gke.io/gcp-service-account"]
func pathIn(path, at string, keys []string) bool {
	// going through the keys, looking for the one the path names
	for _, key := range keys {
		// invoking join to write the path the same way, its defined in diff.go
		if key != "" && path == join(at, key) {
			return true
		}
	}
	return false
}

// onlyKeys tells if v is a map whose keys are all among keys
func onlyKeys(v any, keys []string) bool {
	mv, ok := v.(map[string]any)
	if !ok || len(mv) == 0 {
		return false
	}
	// going through the map's keys, looking for one thats not an identity key
	for k := range mv {
		found := false
		for _, key := range keys {
			found = found || (key != "" && k == key)
		}
		if !found {
			return false
		}
	}
	return true
}

// runsAs takes a resource's key, the path of its identity field and its decoded manifest, and gives back the ServiceAccount the field speaks for
// a ServiceAccount speaks for itself, a Pod or a Pod template runs as its serviceAccountName, default when it names none
func runsAs(k Key, path string, m any) string {
	// checking if its the ServiceAccount itself
	if k.Kind == "ServiceAccount" {
		return k.Name
	}
	// the Pod template the labels are on, the steps before metadata.labels
	prefix, _, _ := strings.Cut(path, "metadata.labels")
	var steps []string
	// checking if the labels are below the object itself, a Pod template, if so those are the steps down to it
	if prefix != "" {
		steps = strings.Split(strings.TrimSuffix(prefix, "."), ".")
	}
	// invoking mapKey to read the spec's serviceAccountName there, its defined in diff.go
	v, _ := mapKey(m, append(steps, "spec", "serviceAccountName")...)
	// checking if it names one, if not the older serviceAccount field may
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	v, _ = mapKey(m, append(steps, "spec", "serviceAccount")...)
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return "default"
}

// bound takes a ServiceAccount's namespace as the result keys it, its name, and its namespace on this side, and gives back how its bound to the side's cloud identity, empty when it isnt
// an annotation binds it in the cluster, an EKS Pod Identity association or a role GKE grants it directly binds it in the cloud, seen only when the snapshot read the cloud
func (s identitySide) bound(keyNamespace, name, namespace string) string {
	e, ok := s.entries[Key{Kind: "ServiceAccount", Namespace: keyNamespace, Name: name}]
	// checking if the side has the ServiceAccount, if so its annotation may bind it, invoking kube.ManifestAnnotation, its defined in internal/kube/kube.go
	if ok && kube.ManifestAnnotation(e.manifest, s.cloud.Identity.Annotation) != "" {
		return identityWay(s.dist)
	}
	sa := namespace + "/" + name
	// going through the side's EKS Pod Identity associations, for one naming the ServiceAccount
	for _, a := range s.inv.GetAws().GetPodIdentityAssociations() {
		if a.GetNamespace()+"/"+a.GetServiceAccount() == sa {
			return EKSPodIdentity
		}
	}
	// going through the roles GKE grants ServiceAccounts directly, to the ServiceAccount or to every one of its namespace
	for _, g := range s.inv.GetGcp().GetDirectGrants() {
		if g.GetServiceAccount() == sa || g.GetServiceAccount() == namespace+"/*" {
			return GKEDirectGrant
		}
	}
	return ""
}

// hidden says how the side could bind a ServiceAccount in its cloud where its snapshot didnt look, empty when the snapshot read the cloud or the cloud binds only by annotation
func (s identitySide) hidden() string {
	switch {
	case s.dist == platform.EKS && s.inv.GetAws() == nil:
		return "though its snapshot didn't read AWS (--cloud), so an EKS Pod Identity association can't be seen"
	case s.dist == platform.GKE && s.inv.GetGcp() == nil:
		return "though its snapshot didn't read Google Cloud (--cloud), so a role GKE grants it directly can't be seen"
	}
	return ""
}

// identityWay gives back the name of the way a platform's ServiceAccount annotation binds an identity, as the profile's workload identity line names it
func identityWay(d platform.Distribution) string {
	switch d {
	case platform.EKS:
		return "IRSA"
	case platform.AKS:
		return "Azure Workload Identity"
	case platform.GKE:
		return "GKE Workload Identity"
	}
	return string(d)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
