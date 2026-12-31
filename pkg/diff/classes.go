// pairs what two clusters on different clouds name each their own way, a claim's storage class, an Ingress's or a Service's class, and each cloud's load balancer annotations
// a storage class pairs when both are the same storage tier, a class when the feature table marks the controllers serving them as counterparts, and an annotation of a side's own cloud's load balancer, unset on the other, is that cloud's setting
// a class named on one side only pairs with the one the other side gets without it, a claim's bound volume's class or the cluster's default, an Ingress's default IngressClass, else what the side's cloud serves naming none
// what pairs is set apart as each cluster's own values, so only the difference in intent counts, and a load balancer whose exposure differs, internal on one side and public on the other, always counts

package diff

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the reasons of a change whose fields the cloud pairing set apart start with these
const (
	// StoragePaired starts the reason of a claim whose two storage classes are the same tier
	StoragePaired = "storage class paired"
	// IngressClassPaired and LoadBalancerClassPaired start the reason of an Ingress or Service whose two classes are served by counterpart controllers
	IngressClassPaired      = "ingress class paired"
	LoadBalancerClassPaired = "load balancer class paired"
	// LoadBalancerSettings starts the reason of a Service or Ingress whose annotations are each cloud's load balancer settings
	LoadBalancerSettings = "each cloud's load balancer settings"
)

// ingressClassAnnotation is the older way an Ingress names its class
const ingressClassAnnotation = "kubernetes.io/ingress.class"

// templateClass matches the storage class of a StatefulSet's claim template, as compareKeys writes its path
var templateClass = regexp.MustCompile(`^spec\.volumeClaimTemplates\[[^\]]+\]\.spec\.storageClassName$`)

// the annotations a cluster marks its default StorageClass and IngressClass with
const (
	defaultStorageClass     = "storageclass.kubernetes.io/is-default-class"
	defaultStorageClassBeta = "storageclass.beta.kubernetes.io/is-default-class"
	defaultIngressClass     = "ingressclass.kubernetes.io/is-default-class"
)

// cloudSide is what one side needs for the pairing, its label, platform and StorageClasses
type cloudSide struct {
	// label names the side
	label string
	// dist is the side's platform
	dist platform.Distribution
	// classes are the side's StorageClasses by name, the platform's own included, which the comparison otherwise leaves out
	classes map[string]capability.StorageClass
	// storageDefault is the class a claim naming none gets on the side and storageBy what says so, the cluster's marked default, else its platform's
	// its empty when the side has none or the snapshot cant tell which, and storageBy then says why
	storageDefault, storageBy string
	// ingressDefaults are the IngressClasses the cluster marks default
	ingressDefaults []string
	// ingress are the side's IngressClasses, their params and its Ingresses, which an Ingress's exposure is read with
	// a snapshot holding no IngressClass didn't read them, so a class is taken to load no params
	ingress *capability.IngressFacts
}

// cloudPairs pairs what the two sides name each their own cloud's way, nil when the sides arent on two clouds the capability map knows
type cloudPairs struct {
	m    *capability.Map
	a, b cloudSide
}

// pairClouds takes the capability map, both snapshots and their labels, and gives back what pairs their classes and load balancer settings
// its nil unless both platforms are known with confidence and are on two different clouds, two clusters on one cloud name them the same way
func pairClouds(m *capability.Map, a, b *snapshotv1alpha1.Snapshot, la, lb string) *cloudPairs {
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
	// invoking sideOf for each side, its defined below
	return &cloudPairs{m: m, a: sideOf(m, a, la, pa), b: sideOf(m, b, lb, pb)}
}

// sideOf takes the capability map, a snapshot, its label and platform, and gives back what the pairing needs of it, its classes and the defaults it marks
func sideOf(m *capability.Map, s *snapshotv1alpha1.Snapshot, label string, d platform.Distribution) cloudSide {
	// invoking storageClasses for the side's classes and marked defaults, its defined below
	classes, marked, own := storageClasses(s)
	cs := cloudSide{label: label, dist: d, classes: classes}
	pl := m.For(d)
	builtin := ""
	if pl != nil && pl.Translate.DefaultClass != nil {
		builtin = pl.Translate.DefaultClass.Name
	}
	_, shown := classes[builtin]
	switch {
	case len(marked) == 1:
		cs.storageDefault, cs.storageBy = marked[0], "the cluster's default class"
	case len(marked) > 1:
		cs.storageBy = "several classes are marked default in " + label
	case own || (builtin != "" && shown):
		// the snapshot holds the cluster's own classes and none is marked default, so a claim naming none gets none
		cs.storageBy = "no class is marked default in " + label
	case builtin != "":
		cs.storageDefault, cs.storageBy = builtin, pl.Name+"'s default class"
	case pl != nil:
		cs.storageBy = pl.Name + " marks no class default"
	}
	// invoking ingressFacts for what the side's Ingress controllers read, its defined below
	cs.ingress = ingressFacts(s)
	// going through the snapshot's IngressClasses, keeping those marked default
	for _, r := range s.GetResources() {
		if r.GetKind() == "IngressClass" && strings.HasPrefix(r.GetApiVersion(), "networking.k8s.io/") {
			var o struct {
				Metadata struct {
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
			}
			if json.Unmarshal([]byte(r.GetManifestJson()), &o) == nil && o.Metadata.Annotations[defaultIngressClass] == "true" {
				cs.ingressDefaults = append(cs.ingressDefaults, r.GetName())
			}
		}
	}
	return cs
}

// ingressFacts gives back what a snapshot's Ingress controllers read, its IngressClasses, IngressClassParams, NginxIngressControllers and Ingresses
func ingressFacts(s *snapshotv1alpha1.Snapshot) *capability.IngressFacts {
	var objs []map[string]any
	for _, r := range s.GetResources() {
		switch r.GetKind() {
		case "IngressClass", "IngressClassParams", "NginxIngressController", "Ingress", "Deployment":
			var o map[string]any
			if json.Unmarshal([]byte(r.GetManifestJson()), &o) == nil {
				objs = append(objs, o)
			}
		}
	}
	f := capability.NewIngressFacts(objs)
	// a side holds no IngressClass for certain only when it read the whole cluster's, so a class it didn't read, like the chart's alb under -n, is one whose params are unknown
	f.NoClasses = len(f.Classes) == 0 && readIngressClasses(s.GetScope())
	// checking if the side read its GKE cluster from the cloud, the cluster's version says the read went through, if so its add-ons are known
	if g := s.GetInventory().GetGcp(); g.GetKubernetesVersion() != "" {
		f.Addons, f.AddonsRead = g.GetAddons(), true
	}
	return f
}

// readIngressClasses tells if a read scope read every IngressClass, the whole cluster, listed when the scope lists types, and neither skipped nor unread, a snapshot that doesn't say isn't taken as one
// a refused or excluded type is recorded as unread with no namespace, by its kind, or by its group with no kind
func readIngressClasses(sc *snapshotv1alpha1.ReadScope) bool {
	const group, kind = "networking.k8s.io", "IngressClass"
	if sc.GetMode() != snapshot.ScopeCluster {
		return false
	}
	for _, s := range sc.GetSkipped() {
		if s.GetKind() == kind {
			return false
		}
	}
	for _, u := range sc.GetUnread() {
		if u.GetNamespace() == "" && (u.GetKind() == kind || u.GetKind() == snapshot.UnreadAllKinds || u.GetGroup() == group && u.GetKind() == "") {
			return false
		}
	}
	// checking if the scope lists the types it read, if so IngressClass must be among them
	if l := sc.GetListed(); len(l) > 0 {
		return slices.ContainsFunc(l, func(t *snapshotv1alpha1.ListedType) bool { return t.GetGroup() == group && t.GetKind() == kind })
	}
	return true
}

// mapOf gives back string annotations as a manifest holds them
func mapOf(ann map[string]string) map[string]any {
	out := make(map[string]any, len(ann))
	for k, v := range ann {
		out[k] = v
	}
	return out
}

// storageClasses gives back a snapshot's StorageClasses by name, each its provisioner and parameters, the platform's own too
// with the names of those marked default, sorted, and if any is the platform's own, which says the snapshot read the cluster's classes
func storageClasses(s *snapshotv1alpha1.Snapshot) (out map[string]capability.StorageClass, marked []string, own bool) {
	out = map[string]capability.StorageClass{}
	// going through the snapshot's resources, keeping the StorageClasses
	for _, r := range s.GetResources() {
		if r.GetKind() != "StorageClass" || !strings.HasPrefix(r.GetApiVersion(), "storage.k8s.io/") {
			continue
		}
		var m struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Provisioner string            `json:"provisioner"`
			Parameters  map[string]string `json:"parameters"`
		}
		// checking if the manifest parses, one that doesnt says nothing about its class
		if err := json.Unmarshal([]byte(r.GetManifestJson()), &m); err != nil {
			continue
		}
		out[r.GetName()] = capability.StorageClass{Provisioner: m.Provisioner, Parameters: m.Parameters}
		// checking if its marked default, by either annotation, and if the platform made it
		if ann := m.Metadata.Annotations; ann[defaultStorageClass] == "true" || ann[defaultStorageClassBeta] == "true" {
			marked = append(marked, r.GetName())
		}
		own = own || r.GetProvenance().GetSource() == snapshotv1alpha1.Source_SOURCE_PLATFORM
	}
	slices.Sort(marked)
	return out, marked, own
}

// tier takes a StorageClass name and gives back the storage tier it is on the side, with the tier's entry, from the side's own class, else the class the side's platform is known to have by that name, empty when neither says
func (s cloudSide) tier(m *capability.Map, name string) (string, *capability.StorageTier) {
	// checking if the side has the class, if so its provisioner and parameters tell, invoking TierOf, its defined in pkg/capability/readers.go
	if c, ok := s.classes[name]; ok {
		return m.TierOf(c.Provisioner, c.Parameters)
	}
	// invoking BuiltinClass for a class the side's platform comes with or names by that name, its defined in pkg/capability/capability.go
	if owner, b := m.BuiltinClass(name, s.dist); b != nil && owner == s.dist {
		return m.TierOf(b.Class.Provisioner, b.Class.Parameters)
	}
	return "", nil
}

// cloudChange is the pairing of one resource in both, what it set apart and why
type cloudChange struct {
	p      *cloudPairs
	k      Key
	ea, eb entry
	// ma and mb are both sides' decoded manifests
	ma, mb any
	// why are the reasons said once each
	why []string
	// settings are the annotation keys set apart as each side's own cloud's load balancer settings, the first side's then the second's
	settings [2][]string
	// lb is set when a class or an annotation of the load balancer was set apart, so its exposure is checked
	lb bool
	// implied is the ingress class each side's Ingress naming none was paired as, so its exposure is read by it
	implied [2]string
}

// change takes the key of a resource in both and both sides of it, and gives back its pairing, nil when the sides arent on two clouds
func (p *cloudPairs) change(k Key, ea, eb entry) *cloudChange {
	if p == nil {
		return nil
	}
	return &cloudChange{p: p, k: k, ea: ea, eb: eb, ma: ea.decode(), mb: eb.decode()}
}

// loadBalancer tells if the key is a Service's or an Ingress's, whose classes and annotations are a load balancer's
func loadBalancer(k Key) bool {
	return (k.Kind == "Service" && k.Group == "") || (k.Kind == "Ingress" && (k.Group == "networking.k8s.io" || k.Group == "extensions"))
}

// split takes a resource's differing fields and gives them back with an annotations map set on one side only split into one field per annotation, so each is sorted on its own
// only a Service's or an Ingress's, the load balancer annotations are among them
func (c *cloudChange) split(raw []Field) []Field {
	if c == nil || !loadBalancer(c.k) {
		return raw
	}
	var out []Field
	for _, f := range raw {
		ma, okA := f.A.(map[string]any)
		mb, okB := f.B.(map[string]any)
		// checking if its the annotations map on one side only, if not it stays as it is
		if f.Path != "metadata.annotations" || (okA == okB) || (okA && f.B != nil) || (okB && f.A != nil) {
			out = append(out, f)
			continue
		}
		m, first := ma, true
		if okB {
			m, first = mb, false
		}
		// going through its keys, sorted, each a field of its own on the side that sets it, join and step are defined in diff.go
		sorted := slices.Sorted(maps.Keys(m))
		// invoking redact.SiblingLabels to show a key that looks like a secret as its stand-in, its defined in pkg/redact/label.go
		labels := redact.SiblingLabels(sorted)
		for _, key := range sorted {
			g := Field{Path: join(f.Path, shown(labels, key)), Keys: step(f.Keys, "f:"+key)}
			if first {
				g.A = m[key]
			} else {
				g.B = m[key]
			}
			out = append(out, g)
		}
	}
	return out
}

// sort takes one differing field of the resource and tells if its only each cloud's own way of naming the same thing, a storage class of the same tier, a counterpart class or a side's own load balancer setting
func (c *cloudChange) sort(f Field) bool {
	if c == nil {
		return false
	}
	switch {
	case (c.k.Kind == "PersistentVolumeClaim" && c.k.Group == "" && f.Path == "spec.storageClassName") ||
		(c.k.Kind == "StatefulSet" && c.k.Group == "apps" && templateClass.MatchString(f.Path)):
		// invoking storage to pair the two classes by tier, its defined below
		sa, _ := f.A.(string)
		sb, _ := f.B.(string)
		return c.storage(sa, sb, c.k.Kind == "PersistentVolumeClaim")
	case !loadBalancer(c.k):
		return false
	case c.k.Kind == "Ingress" && (f.Path == "spec.ingressClassName" || f.Path == join("metadata.annotations", ingressClassAnnotation)):
		// invoking ingressClass for the class each side names, its defined below, and classes to pair them
		return c.classes(ingressClass(c.ma), ingressClass(c.mb), false)
	case c.k.Kind == "Service" && f.Path == "spec.loadBalancerClass":
		sa, _ := f.A.(string)
		sb, _ := f.B.(string)
		return c.classes(sa, sb, true)
	}
	// invoking annotationKey and checking if its an annotation set on one side only, if so it may be that side's own cloud's setting, its defined below
	key, ok := annotationKey(f.Path)
	if !ok || (f.A == nil) == (f.B == nil) {
		return false
	}
	own, other, i := c.p.a, c.p.b, 0
	if f.A == nil {
		own, other, i = c.p.b, c.p.a, 1
	}
	owners := append(c.p.m.ServiceAnnotationOwners(key), c.p.m.IngressAnnotationOwners(key)...)
	// checking if its the side's own cloud's annotation and not the other's, if so its that cloud's setting, one of the other cloud's still counts
	if !slices.Contains(owners, own.dist) || slices.Contains(owners, other.dist) {
		return false
	}
	c.settings[i] = append(c.settings[i], key)
	c.lb = true
	return true
}

// storage takes the storage class each side names, and if its a claim, and tells if theyre the same tier, saying why either way when both tiers are known
// a class named on one side only pairs with the class the other side's claim gets, its bound volume's, else the cluster's default
func (c *cloudChange) storage(sa, sb string, claim bool) bool {
	if sa == "" && sb == "" {
		return false
	}
	// na and nb write each side's class in the reasons, by what says so when its the one the claim gets
	na, nb := sa, sb
	if sa == "" || sb == "" {
		// invoking unnamed for the class the side naming none gets, its defined below
		i, s, e := 0, c.p.a, c.ea
		if sb == "" {
			i, s, e = 1, c.p.b, c.eb
		}
		cls, by := unnamed(s, e, claim)
		if cls == "" {
			// the side naming one, so the reason names its class
			other, name := c.p.a.label, sa
			if i == 0 {
				other, name = c.p.b.label, sb
			}
			if by != "" {
				c.why = appendOnce(c.why, fmt.Sprintf("storage class %s named in %s only, and %s", name, other, by))
			}
			return false
		}
		w := fmt.Sprintf("%s (none named, %s)", cls, by)
		if i == 0 {
			sa, na = cls, w
		} else {
			sb, nb = cls, w
		}
	}
	// invoking tier for what each class is on its own side, its defined above
	ta, _ := c.p.a.tier(c.p.m, sa)
	tb, _ := c.p.b.tier(c.p.m, sb)
	if ta == "" || tb == "" {
		return false
	}
	if ta == tb {
		c.why = appendOnce(c.why, fmt.Sprintf("%s, both %s: %s in %s, %s in %s", StoragePaired, ta, na, c.p.a.label, nb, c.p.b.label))
		return true
	}
	c.why = appendOnce(c.why, fmt.Sprintf("storage tier differs: %s is %s in %s, %s is %s in %s", na, ta, c.p.a.label, nb, tb, c.p.b.label))
	return false
}

// unnamed takes a side, its entry and if its a claim, and gives back the class a claim naming none gets there and what says so
// a bound claim's is its volume's class, else the side's default, empty when theres none or the snapshot cant tell, the second value then says why
func unnamed(s cloudSide, e entry, claim bool) (string, string) {
	if claim && e.volume.GetStorageClass() != "" {
		return e.volume.GetStorageClass(), "its bound volume's class"
	}
	return s.storageDefault, s.storageBy
}

// classes takes the ingress class, or load balancer class when lb is set, each side names, and tells if the controllers serving them are counterparts in the feature table, saying why either way when both are known
// a class named on one side only pairs with the controller that serves one naming none on the other, the cluster's default IngressClass, else its cloud's own
func (c *cloudChange) classes(ca, cb string, lb bool) bool {
	if ca == cb {
		return false
	}
	what, paired := "ingress class", IngressClassPaired
	if lb {
		what, paired = "load balancer class", LoadBalancerClassPaired
	}
	// invoking classOf for the row serving each side's class, its defined below
	fa, na := c.classOf(0, ca, lb)
	fb, nb := c.classOf(1, cb, lb)
	if fa == nil || fb == nil {
		return false
	}
	named := fmt.Sprintf("%s in %s, %s in %s", na, c.p.a.label, nb, c.p.b.label)
	// invoking Counterparts both ways, a row stands for the other when either names it, its defined in pkg/capability/features.go
	if slices.Contains(c.p.m.Counterparts(fa, c.p.a.dist, c.p.b.dist), fb) || slices.Contains(c.p.m.Counterparts(fb, c.p.b.dist, c.p.a.dist), fa) {
		c.why = appendOnce(c.why, fmt.Sprintf("%s, counterparts: %s", paired, named))
		c.lb = true
		return true
	}
	c.why = appendOnce(c.why, fmt.Sprintf("%ses aren't counterparts: %s", what, named))
	return false
}

// classOf takes a side, by its index, the ingress or load balancer class it names and lb, and gives back the row serving it there and how the reasons write it, nil when no row does
// a side naming none is served by the IngressClass the cluster marks default, else by the row of its platform serving one naming none, and an Ingress keeps the class it was taken as for its exposure
func (c *cloudChange) classOf(i int, cls string, lb bool) (*capability.Feature, string) {
	s := []cloudSide{c.p.a, c.p.b}[i]
	if cls != "" {
		// invoking ClassFeature for the row serving the class on its side, its defined in pkg/capability/features.go
		f := c.p.m.ClassFeature(cls, lb, s.dist)
		if f == nil {
			return nil, ""
		}
		return f, fmt.Sprintf("%s (%s)", cls, f.Title)
	}
	// checking if the cluster marks an IngressClass default, if so a new Ingress naming none gets it, several marked cant tell which
	if !lb && len(s.ingressDefaults) > 0 {
		if len(s.ingressDefaults) > 1 {
			return nil, ""
		}
		d := s.ingressDefaults[0]
		f := c.p.m.ClassFeature(d, false, s.dist)
		if f == nil {
			return nil, ""
		}
		c.implied[i] = d
		return f, fmt.Sprintf("none named (the cluster's default IngressClass %s, %s)", d, f.Title)
	}
	// invoking NoClassFeature for the row of the side's platform serving one naming none, its defined in pkg/capability/features.go
	f, d := c.p.m.NoClassFeature(lb, s.dist)
	if f == nil {
		return nil, ""
	}
	c.implied[i] = d
	return f, fmt.Sprintf("none named (%s by default)", f.Title)
}

// volumes takes a claim's volume fields, those compareVolumes gives, and gives back those that count and those set apart, the bound volume's class and driver when the claim's classes are the same tier
func (c *cloudChange) volumes(vol []Field) (fields, env []Field) {
	if c == nil || c.k.Kind != "PersistentVolumeClaim" || c.k.Group != "" || c.ea.volume == nil || c.eb.volume == nil {
		return vol, nil
	}
	// the class each claim names, else its bound volume's, the cluster's default
	sa, sb := c.ea.volume.GetStorageClass(), c.eb.volume.GetStorageClass()
	if v, ok := mapKey(c.ma, "spec", "storageClassName"); ok {
		sa, _ = v.(string)
	}
	if v, ok := mapKey(c.mb, "spec", "storageClassName"); ok {
		sb, _ = v.(string)
	}
	ta, sta := c.p.a.tier(c.p.m, sa)
	tb, stb := c.p.b.tier(c.p.m, sb)
	paired := ta != "" && ta == tb
	for _, f := range vol {
		switch {
		case paired && f.Path == "(volume) storageClass":
			// the claims name no class, and each cluster's default is the same tier
			c.why = appendOnce(c.why, fmt.Sprintf("%s, both %s: %s in %s, %s in %s", StoragePaired, ta, sa, c.p.a.label, sb, c.p.b.label))
			env = append(env, f)
		case paired && f.Path == "(volume) driver" && slices.Contains(sta.Provisioners, c.ea.volume.GetDriver()) && slices.Contains(stb.Provisioners, c.eb.volume.GetDriver()):
			// each volume is from its own class's driver
			env = append(env, f)
		default:
			fields = append(fields, f)
		}
	}
	return fields, env
}

// exposure gives back a field that counts, and why, when a class or annotation of the load balancer was set apart and its exposure differs between the sides, or cant be read on one, nil when its the same
// setting apart each cloud's annotations must never hide an internal load balancer becoming public
func (c *cloudChange) exposure() (*Field, string) {
	if c == nil || !c.lb {
		return nil, ""
	}
	// read gives back one side's exposure and what it went by, an Ingress naming no class by the class it was paired as
	read := func(s cloudSide, m any, implied string) (string, string) {
		ann := annotations(m)
		if c.k.Kind == "Ingress" {
			ing, _ := m.(map[string]any)
			// invoking IngressExposure with the side's IngressClasses and their params, its defined in pkg/capability/readers.go
			if ingressClass(m) != "" || implied == "" || c.p.m.IngressServedBy(ing, s.dist, s.ingress) != nil {
				return c.p.m.IngressExposure(ing, s.dist, s.ingress)
			}
			// an Ingress naming no class that no controller the side shows serves is read as the class it was paired as
			x, w := c.p.m.IngressExposure(map[string]any{"metadata": map[string]any{"annotations": mapOf(ann)}, "spec": map[string]any{"ingressClassName": implied}}, s.dist, s.ingress)
			return x, "none named, taken as " + w
		}
		cls, _ := mapKey(m, "spec", "loadBalancerClass")
		cs, _ := cls.(string)
		scheme := ""
		if s.ingress != nil {
			scheme = s.ingress.LBCScheme
		}
		return c.p.m.ServiceExposure(cs, ann, s.dist, scheme)
	}
	xa, wa := read(c.p.a, c.ma, c.implied[0])
	xb, wb := read(c.p.b, c.mb, c.implied[1])
	// checking if both sides read the same, if so its no difference, unknown on both only when both carry the same class and the same exposure keys and values
	// two unknowns from different keys, like AWS's legacy internal key True against Azure's internal key True, may build different load balancers
	// an Ingress whose controller runs as an add-on unread on either side may be served on one and not the other, so its never the same
	if xa == xb && (xa != "" || c.sameExposureKeys() && !c.addonUnknown()) {
		return nil, ""
	}
	// unread says an exposure that cant be read
	unread := func(x string) string {
		if x == "" {
			return "unknown"
		}
		return x
	}
	return &Field{Path: "(load balancer) exposure", A: unread(xa), B: unread(xb)},
		fmt.Sprintf("load balancer exposure differs: %s in %s (%s), %s in %s (%s)", unread(xa), c.p.a.label, wa, unread(xb), c.p.b.label, wb)
}

// addonUnknown tells if an Ingress's controller runs as a cloud add-on whose state either side's snapshot doesn't show
func (c *cloudChange) addonUnknown() bool {
	if c.k.Kind != "Ingress" {
		return false
	}
	for _, side := range []struct {
		s cloudSide
		m any
	}{{c.p.a, c.ma}, {c.p.b, c.mb}} {
		ing, _ := side.m.(map[string]any)
		// invoking IngressAddon for the add-on's state, its defined in pkg/capability/ingress.go
		if c.p.m.IngressAddon(c.p.m.IngressServedBy(ing, side.s.dist, side.s.ingress), side.s.dist, side.s.ingress) == capability.AddonUnknown {
			return true
		}
	}
	return false
}

// sameExposureKeys tells if both sides name the same load balancer class and carry the same annotations any platform reads exposure from, with the same values
func (c *cloudChange) sameExposureKeys() bool {
	class := func(m any) string {
		if c.k.Kind == "Ingress" {
			return ingressClass(m)
		}
		v, _ := mapKey(m, "spec", "loadBalancerClass")
		s, _ := v.(string)
		return s
	}
	// keys gives back a side's annotations any platform reads exposure from, invoking ReadsExposure, its defined in pkg/capability/readers.go
	keys := func(m any) map[string]string {
		out := map[string]string{}
		for k, v := range annotations(m) {
			if c.p.m.ReadsExposure(k) {
				out[k] = v
			}
		}
		return out
	}
	return class(c.ma) == class(c.mb) && maps.Equal(keys(c.ma), keys(c.mb))
}

// reasons gives back what the pairing tells about the resource, its storage and class reasons, then the load balancer settings each side keeps
func (c *cloudChange) reasons() []string {
	if c == nil {
		return nil
	}
	out := c.why
	var parts []string
	// going through both sides, naming the settings each keeps
	for i, s := range []cloudSide{c.p.a, c.p.b} {
		if len(c.settings[i]) > 0 {
			parts = append(parts, strings.Join(c.settings[i], ", ")+" in "+s.label)
		}
	}
	if len(parts) > 0 {
		out = append(out, LoadBalancerSettings+": "+strings.Join(parts, "; "))
	}
	return out
}

// ingressClass gives back the class an Ingress's manifest names, by ingressClassName, else the older annotation
func ingressClass(m any) string {
	if v, ok := mapKey(m, "spec", "ingressClassName"); ok {
		if s, _ := v.(string); s != "" {
			return s
		}
	}
	return annotations(m)[ingressClassAnnotation]
}

// annotations gives back a manifest's annotations, those with string values
func annotations(m any) map[string]string {
	v, _ := mapKey(m, "metadata", "annotations")
	mv, _ := v.(map[string]any)
	out := make(map[string]string, len(mv))
	for k, x := range mv {
		if s, ok := x.(string); ok {
			out[k] = s
		}
	}
	return out
}

// annotationKey takes a field's path and gives back the annotation it is, as join writes it, false when its not one annotation
func annotationKey(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "metadata.annotations")
	if !ok || rest == "" {
		return "", false
	}
	// checking if its written in brackets, quoted, like metadata.annotations["alb.ingress.kubernetes.io/scheme"]
	if strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") {
		k, err := strconv.Unquote(rest[1 : len(rest)-1])
		return k, err == nil
	}
	// otherwise its an identifier-like key after a dot
	if k, ok := strings.CutPrefix(rest, "."); ok && plainKey.MatchString(k) {
		return k, true
	}
	return "", false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
